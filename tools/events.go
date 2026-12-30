package tools

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	appie "github.com/gwillem/appie-go"

	"github.com/aaearon/ah-mcp/events"
)

const (
	maxWatchedProducts = 20
	noOrderInterval    = 30 * time.Minute
	orderInterval      = 5 * time.Minute // while there is an open order
	receiptWindow      = 25              // receipts compared per check
)

// EventTypes returns the event types that clients can subscribe to.
func EventTypes(deps Deps) []events.Type {
	return []events.Type{
		{
			Name:  "bonus.week_published",
			Title: "Next bonus week published",
			Description: "The offers and the folder of the next bonus week can be seen. They are not valid yet: that is from start_date. " +
				"Albert Heijn usually publishes on Friday for a week that starts on Monday; around holidays the days differ. " +
				"Use ah_get_bonus_offers with week='next' to read them, and previously_bought=true for what the user usually buys.",
			InputSchema:   objectSchema(nil),
			PayloadSchema: weekSchema,
			Interval:      bonusCheckInterval,
			ParseArgs:     noArgs,
			Check:         withClient(deps, checkBonusPublished),
		},
		{
			Name:  "bonus.week_started",
			Title: "Bonus week started",
			Description: "A new bonus week began, usually on Monday: its offers are valid now, in the store and online. " +
				"Use ah_get_bonus_offers to read them, and previously_bought=true for what the user usually buys.",
			InputSchema:   objectSchema(nil),
			PayloadSchema: weekSchema,
			Interval:      time.Hour,
			ParseArgs:     noArgs,
			Check:         withClient(deps, checkBonusStarted),
		},
		{
			Name:  "bonus_box.published",
			Title: "New Bonus Box",
			Description: "The member's personal Bonus Box of a new bonus week is available, with offers to choose from. " +
				"Use ah_get_bonus_box with the start_date to see them. Activating offers is limited and cannot be undone, so it is up to the user.",
			InputSchema: objectSchema(nil),
			PayloadSchema: objectSchema(map[string]any{
				"start_date": dateSchema, "end_date": dateSchema, "offers": intSchema, "activations_left": intSchema,
			}, "start_date", "end_date", "offers", "activations_left"),
			Interval:  bonusCheckInterval,
			ParseArgs: noArgs,
			Check:     withClient(deps, checkBonusBox),
		},
		{
			Name:  "product.bonus_started",
			Title: "Product on bonus",
			Description: "One of the given products went on bonus, or its bonus deal changed. " +
				"Get product IDs from ah_search_products.",
			InputSchema: objectSchema(map[string]any{
				"product_ids": map[string]any{
					"type": "array", "items": map[string]any{"type": "integer", "minimum": 1},
					"minItems": 1, "maxItems": maxWatchedProducts,
					"description": "IDs of the products to watch",
				},
			}, "product_ids"),
			PayloadSchema: objectSchema(map[string]any{
				"product_id": intSchema, "title": stringSchema, "bonus_mechanism": stringSchema,
				"price": numberSchema, "bonus_price": numberSchema,
			}, "product_id", "title"),
			Interval:  time.Hour,
			ParseArgs: productArgs,
			Check:     withClient(deps, checkProducts),
		},
		{
			Name:  "order.status_changed",
			Title: "Order status changed",
			Description: "An online order was placed, or its delivery status changed, for example to DELIVERED. " +
				"Use ah_get_order_details to read the order.",
			InputSchema: objectSchema(map[string]any{
				"statuses": map[string]any{
					"type": "array", "items": map[string]any{"type": "string", "enum": orderStatuses},
					"description": "Only changes to one of these statuses; all if left out",
				},
			}),
			PayloadSchema: objectSchema(map[string]any{
				"order_id": intSchema, "status": stringSchema, "previous_status": stringSchema,
				"delivery_date": stringSchema, "time_window": stringSchema,
			}, "order_id", "status"),
			Interval:  noOrderInterval,
			ParseArgs: orderArgs,
			Check:     withClient(deps, checkOrders),
		},
		{
			Name:  "order.closing_soon",
			Title: "Order closes soon",
			Description: "The deadline for changing an online order is near. After it, products can no longer be added or removed. " +
				"If status is REOPENED, the user has not confirmed the changes to the order yet, which is only possible in the AH app.",
			InputSchema: objectSchema(map[string]any{
				"hours_before": map[string]any{
					"type": "integer", "minimum": 1, "maximum": maxHoursBefore, "default": defaultHoursBefore,
					"description": "How many hours before the deadline",
				},
			}),
			PayloadSchema: objectSchema(map[string]any{
				"order_id": intSchema, "status": stringSchema, "closing_time": map[string]any{"type": "string", "format": "date-time"},
				"delivery_date": stringSchema, "total_price": numberSchema,
			}, "order_id", "status", "closing_time"),
			Interval:  noOrderInterval,
			ParseArgs: closingArgs,
			Check:     withClient(deps, checkClosing),
		},
		{
			Name:  "delivery_slot.available",
			Title: "Delivery slot available",
			Description: "A delivery slot for the user's address became available on the given day, for example because another customer cancelled. " +
				"Slots that are available at the start of the subscription are not reported: see ah_get_delivery_slots. " +
				"Choosing a slot is only possible in the AH app.",
			InputSchema: objectSchema(map[string]any{
				"date": map[string]any{"type": "string", "format": "date", "description": "The day of the delivery (YYYY-MM-DD)"},
				"from": map[string]any{"type": "string", "description": "Earliest start of the slot, Dutch time (HH:MM)"},
				"to":   map[string]any{"type": "string", "description": "Latest end of the slot, Dutch time (HH:MM)"},
			}, "date"),
			PayloadSchema: objectSchema(map[string]any{
				"date": dateSchema,
				"slots": map[string]any{"type": "array", "items": objectSchema(map[string]any{
					"start": stringSchema, "end": stringSchema, "price": numberSchema,
				}, "start", "end")},
			}, "date", "slots"),
			Interval:  10 * time.Minute,
			ParseArgs: slotArgs,
			Check:     withClient(deps, checkSlots),
		},
		{
			Name:        "receipt.created",
			Title:       "New receipt",
			Description: "A receipt (kassabon) of a purchase in a store became available. Use ah_get_receipt_details to read it.",
			InputSchema: objectSchema(nil),
			PayloadSchema: objectSchema(map[string]any{
				"receipt_id": stringSchema, "date": stringSchema, "total_amount": numberSchema,
			}, "receipt_id", "date", "total_amount"),
			Interval:  30 * time.Minute,
			ParseArgs: noArgs,
			Check:     withClient(deps, checkReceipts),
		},
	}
}

var (
	stringSchema = map[string]any{"type": "string"}
	dateSchema   = map[string]any{"type": "string", "format": "date"}
	intSchema    = map[string]any{"type": "integer"}
	numberSchema = map[string]any{"type": "number"}
	weekSchema   = objectSchema(map[string]any{
		"start_date": dateSchema, "end_date": dateSchema, "folder_url": stringSchema,
	}, "start_date", "end_date")
)

func objectSchema(properties map[string]any, required ...string) map[string]any {
	if properties == nil {
		properties = map[string]any{}
	}
	schema := map[string]any{"type": "object", "properties": properties, "additionalProperties": false}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

type checkFunc func(ctx context.Context, c *appie.Client, args json.RawMessage, prev events.State) (events.Result, error)

func withClient(deps Deps, check checkFunc) func(context.Context, json.RawMessage, events.State) (events.Result, error) {
	return func(ctx context.Context, args json.RawMessage, prev events.State) (events.Result, error) {
		if !deps.IsAuthenticated() {
			return events.Result{}, events.ErrForbidden
		}
		if err := deps.RefreshIfNeeded(ctx); err != nil {
			return events.Result{}, err
		}
		c, err := deps.GetClient()
		if err != nil {
			return events.Result{}, err
		}
		res, err := check(ctx, c, args, prev)
		if errors.Is(err, appie.ErrNotAuthenticated) {
			err = events.ErrForbidden
		}
		return res, err
	}
}

func decodeArgs(raw json.RawMessage, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

func noArgs(raw json.RawMessage) (json.RawMessage, error) {
	return json.RawMessage("{}"), decodeArgs(raw, &struct{}{})
}

type productEventArgs struct {
	ProductIDs []int `json:"product_ids"`
}

func productArgs(raw json.RawMessage) (json.RawMessage, error) {
	var args productEventArgs
	if err := decodeArgs(raw, &args); err != nil {
		return nil, err
	}
	slices.Sort(args.ProductIDs)
	args.ProductIDs = slices.Compact(args.ProductIDs)
	if n := len(args.ProductIDs); n == 0 || n > maxWatchedProducts || args.ProductIDs[0] < 1 {
		return nil, fmt.Errorf("product_ids must hold 1 to %d product IDs", maxWatchedProducts)
	}
	return json.Marshal(args)
}

// counted is a state value with a version. The version makes a value that comes
// back, such as a repeated deal, a new event.
type counted struct {
	n     int
	value string
}

func parseCounted(s string) counted {
	n, value, _ := strings.Cut(s, ":")
	i, _ := strconv.Atoi(n)
	return counted{i, value}
}

func (c counted) next(value string) counted {
	if c.value == value {
		return c
	}
	return counted{c.n + 1, value}
}

func (c counted) String() string { return strconv.Itoa(c.n) + ":" + c.value }

func checkProducts(ctx context.Context, c *appie.Client, raw json.RawMessage, prev events.State) (events.Result, error) {
	var args productEventArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return events.Result{}, err
	}
	products, err := c.GetProductsByIDs(ctx, args.ProductIDs)
	if err != nil {
		return events.Result{}, err
	}
	res := events.Result{State: events.State{}}
	for _, id := range args.ProductIDs {
		key := strconv.Itoa(id)
		old, known := prev[key]
		if known {
			res.State[key] = old // kept if AH leaves the product out this time
		}
		i := slices.IndexFunc(products, func(p appie.Product) bool { return p.ID == id })
		if i < 0 {
			continue
		}
		p := products[i]
		deal := ""
		if p.IsBonus {
			deal = cmp.Or(p.BonusMechanism, "BONUS")
		}
		value := parseCounted(old).next(deal).String()
		res.State[key] = value
		if !known || value == old || deal == "" {
			continue
		}
		data := map[string]any{"product_id": id, "title": p.Title, "bonus_mechanism": deal, "price": cmp.Or(p.Price.Was, p.Price.Now)}
		if p.Price.Now > 0 {
			data["bonus_price"] = p.Price.Now
		}
		res.Changes = append(res.Changes, events.Change{Key: key, Value: value, Time: time.Now(), Data: data})
	}
	return res, nil
}

func checkOrders(ctx context.Context, c *appie.Client, raw json.RawMessage, prev events.State) (events.Result, error) {
	var args orderEventArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return events.Result{}, err
	}
	orders, err := c.GetFulfillments(ctx)
	if err != nil {
		return events.Result{}, err
	}
	open := len(orders)
	if len(prev) > 0 { // an order that was open may have closed
		closed, err := c.GetFulfillments(ctx, appie.WithStatus(appie.FulfillmentClosed))
		if err != nil {
			return events.Result{}, err
		}
		orders = append(orders, closed...)
	}
	res := events.Result{State: events.State{}}
	if open > 0 {
		res.Next = orderInterval
	}
	for i, o := range orders {
		key := strconv.Itoa(o.OrderID)
		old, known := prev[key]
		isOpen := i < open
		if !isOpen && !known {
			continue // history
		}
		before := parseCounted(old)
		value := before.next(o.Status).String()
		if isOpen {
			res.State[key] = value
		}
		if prev == nil || value == old || len(args.Statuses) > 0 && !slices.Contains(args.Statuses, o.Status) {
			continue
		}
		data := map[string]any{"order_id": o.OrderID, "status": o.Status}
		if known {
			data["previous_status"] = before.value
		}
		if o.Delivery.Slot.Date != "" {
			data["delivery_date"] = o.Delivery.Slot.Date
		}
		if o.Delivery.Slot.TimeDisplay != "" {
			data["time_window"] = o.Delivery.Slot.TimeDisplay
		}
		res.Changes = append(res.Changes, events.Change{Key: key, Value: value, Time: time.Now(), Data: data})
	}
	return res, nil
}

func checkReceipts(ctx context.Context, c *appie.Client, _ json.RawMessage, prev events.State) (events.Result, error) {
	res := events.Result{State: events.State{}}
	oldest := ""
	for _, date := range prev {
		if oldest == "" || date < oldest {
			oldest = date
		}
	}
	overlap := false
	n := 0
	for r, err := range c.Receipts(ctx) { // newest first
		if err != nil {
			return events.Result{}, err
		}
		if n++; n > receiptWindow {
			break
		}
		at := parseReceiptDate(r.Date)
		date := at.UTC().Format(time.RFC3339)
		res.State[r.TransactionID] = date
		if _, known := prev[r.TransactionID]; known {
			overlap = true
			continue
		}
		// An older receipt can move into the window when another one is deleted.
		if prev == nil || date < oldest {
			continue
		}
		res.Changes = append(res.Changes, events.Change{
			Key: r.TransactionID, Value: date, ID: r.TransactionID, Time: at,
			Data: map[string]any{"receipt_id": r.TransactionID, "date": r.Date, "total_amount": r.TotalAmount},
		})
	}
	slices.Reverse(res.Changes)
	// No known receipt left: too many new ones, or another account logged in.
	res.Gap = len(prev) > 0 && !overlap
	return res, nil
}

// parseReceiptDate parses a receipt date, which AH sends with or without a zone.
func parseReceiptDate(s string) time.Time {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t
	}
	loc, err := time.LoadLocation("Europe/Amsterdam")
	if err != nil {
		loc = time.UTC
	}
	if t, err := time.ParseInLocation("2006-01-02T15:04:05", s, loc); err == nil {
		return t
	}
	return time.Now() // still report the receipt
}

// The event types that clients can subscribe to: EventTypes, their schemas, and
// what wraps a check and parses arguments for more than one event. The check of
// each event, with its arguments, is in event_checks.go.

package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"time"

	appie "github.com/gwillem/appie-go"

	"github.com/aaearon/ah-mcp/events"
)

// noOrderInterval is how often the order events are checked while there is no open order.
const noOrderInterval = 30 * time.Minute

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

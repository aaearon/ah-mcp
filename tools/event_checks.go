// The checks behind the event types of events.go, grouped per event: its
// arguments, then its check.

package tools

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	appie "github.com/gwillem/appie-go"

	"github.com/aaearon/ah-mcp/events"
)

// --- shared state ---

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

// --- bonus.week_published and bonus.week_started ---

func weekData(p bonusPeriod) map[string]any {
	data := map[string]any{"start_date": p.StartDate, "end_date": p.EndDate}
	if p.FolderURL != "" {
		data["folder_url"] = p.FolderURL
	}
	return data
}

// checkBonusPublished reports a period once its offers are there. AH can show the period
// itself hours earlier.
func checkBonusPublished(ctx context.Context, c *appie.Client, _ json.RawMessage, prev events.State) (events.Result, error) {
	periods, err := getBonusPeriods(ctx, c)
	if err != nil {
		return events.Result{}, err
	}
	const key = "latest"
	latest := prev[key]
	var res events.Result
	for _, p := range periods {
		if p.StartDate <= latest {
			continue
		}
		filled, err := hasOffers(ctx, c, p)
		if err != nil {
			return events.Result{}, err
		}
		if !filled {
			break
		}
		latest = p.StartDate
		if prev != nil {
			res.Changes = append(res.Changes, events.Change{Key: key, Value: latest, ID: latest, Time: time.Now(), Data: weekData(p)})
		}
	}
	res.State = events.State{key: latest}
	res.Next = nextBonusCheck(periods, latest, time.Now())
	return res, nil
}

// hasOffers looks for one offer, because a full week takes a request per category.
func hasOffers(ctx context.Context, c *appie.Client, p bonusPeriod) (bool, error) {
	var failure error
	for _, category := range p.categories() {
		sec, err := getBonusSection(ctx, c, category, p.StartDate)
		if err != nil {
			failure = err
			continue
		}
		if len(sec.BonusGroupOrProducts) > 0 {
			return true, nil
		}
	}
	return false, failure
}

func checkBonusStarted(ctx context.Context, c *appie.Client, _ json.RawMessage, prev events.State) (events.Result, error) {
	periods, err := getBonusPeriods(ctx, c)
	if err != nil {
		return events.Result{}, err
	}
	return bonusStarted(periods, time.Now(), prev), nil
}

// bonusStarted reports the period that today is in, once.
func bonusStarted(periods []bonusPeriod, now time.Time, prev events.State) events.Result {
	const key = "current"
	current := prev[key]
	var res events.Result
	if p, err := pickBonusPeriod(periods, "", dutchDate(now)); err == nil && p.StartDate > current {
		current = p.StartDate
		if prev != nil {
			res.Changes = []events.Change{{Key: key, Value: current, ID: current, Time: now, Data: weekData(p)}}
		}
	}
	res.State = events.State{key: current}
	res.Next = untilMorning(now)
	return res
}

// --- bonus_box.published ---

// checkBonusBox reports the first check that finds offers in the box of a new period.
func checkBonusBox(ctx context.Context, c *appie.Client, _ json.RawMessage, prev events.State) (events.Result, error) {
	periods, err := getBonusPeriods(ctx, c)
	if err != nil {
		return events.Result{}, err
	}
	const key = "latest"
	latest := prev[key]
	var res events.Result
	for _, p := range periods {
		if p.StartDate <= latest {
			continue
		}
		box, err := getBonusBox(ctx, c, p)
		if err != nil {
			return events.Result{}, err
		}
		if len(box.Offers) == 0 {
			continue
		}
		latest = p.StartDate
		if prev != nil {
			res.Changes = append(res.Changes, events.Change{
				Key: key, Value: latest, ID: latest, Time: time.Now(),
				Data: map[string]any{
					"start_date": p.StartDate, "end_date": p.EndDate,
					"offers": len(box.Offers), "activations_left": box.ActivationsLeft,
				},
			})
		}
	}
	res.State = events.State{key: latest}
	res.Next = nextBonusCheck(periods, latest, time.Now())
	return res, nil
}

// --- product.bonus_started ---

const maxWatchedProducts = 20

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

// --- order.status_changed ---

var orderStatuses = []string{
	string(appie.FulfillmentSubmitted), string(appie.FulfillmentSubmittedWithETA), string(appie.FulfillmentReopened),
	string(appie.FulfillmentDelivered), string(appie.FulfillmentCancelled),
}

const orderInterval = 5 * time.Minute // while there is an open order

type orderEventArgs struct {
	Statuses []string `json:"statuses,omitempty"`
}

func orderArgs(raw json.RawMessage) (json.RawMessage, error) {
	var args orderEventArgs
	if err := decodeArgs(raw, &args); err != nil {
		return nil, err
	}
	for _, s := range args.Statuses {
		if !slices.Contains(orderStatuses, s) {
			return nil, fmt.Errorf("unknown status %q; use %s", s, strings.Join(orderStatuses, ", "))
		}
	}
	slices.Sort(args.Statuses)
	args.Statuses = slices.Compact(args.Statuses)
	return json.Marshal(args)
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

// --- order.closing_soon ---

const (
	defaultHoursBefore = 4
	maxHoursBefore     = 48
)

type closingEventArgs struct {
	HoursBefore int `json:"hours_before"`
}

func closingArgs(raw json.RawMessage) (json.RawMessage, error) {
	args := closingEventArgs{HoursBefore: defaultHoursBefore}
	if err := decodeArgs(raw, &args); err != nil {
		return nil, err
	}
	if args.HoursBefore < 1 || args.HoursBefore > maxHoursBefore {
		return nil, fmt.Errorf("hours_before must be 1 to %d", maxHoursBefore)
	}
	return json.Marshal(args)
}

func checkClosing(ctx context.Context, c *appie.Client, raw json.RawMessage, prev events.State) (events.Result, error) {
	var args closingEventArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return events.Result{}, err
	}
	orders, err := c.GetFulfillments(ctx)
	if err != nil {
		return events.Result{}, err
	}
	return closingSoon(orders, time.Duration(args.HoursBefore)*time.Hour, time.Now(), prev), nil
}

// closingSoon reports each order once, when its deadline is less than before away. The
// state holds the deadline that was reported, so a new deadline is reported again.
func closingSoon(orders []appie.Fulfillment, before time.Duration, now time.Time, prev events.State) events.Result {
	res := events.Result{State: events.State{}}
	for _, o := range orders {
		closing, err := time.Parse(time.RFC3339, o.ClosingDateTime)
		if err != nil {
			continue
		}
		key := strconv.Itoa(o.OrderID)
		res.State[key] = prev[key]
		if wait := closing.Add(-before).Sub(now); wait > 0 {
			if res.Next == 0 || wait < res.Next {
				res.Next = min(wait, noOrderInterval)
			}
			continue
		}
		if prev[key] == o.ClosingDateTime {
			continue
		}
		res.State[key] = o.ClosingDateTime
		if prev == nil || !now.Before(closing) {
			continue
		}
		data := map[string]any{"order_id": o.OrderID, "status": o.Status, "closing_time": o.ClosingDateTime}
		if o.TotalPrice > 0 {
			data["total_price"] = o.TotalPrice
		}
		if o.Delivery.Slot.Date != "" {
			data["delivery_date"] = o.Delivery.Slot.Date
		}
		res.Changes = append(res.Changes, events.Change{
			Key: key, Value: o.ClosingDateTime, ID: key + "|" + o.ClosingDateTime, Time: now, Data: data,
		})
	}
	return res
}

// --- delivery_slot.available ---

type slotEventArgs struct {
	Date string `json:"date"`
	From string `json:"from,omitempty"`
	To   string `json:"to,omitempty"`
}

func slotArgs(raw json.RawMessage) (json.RawMessage, error) {
	var args slotEventArgs
	if err := decodeArgs(raw, &args); err != nil {
		return nil, err
	}
	if _, err := time.Parse(time.DateOnly, args.Date); err != nil {
		return nil, fmt.Errorf("date must be a day as YYYY-MM-DD")
	}
	for _, t := range []string{args.From, args.To} {
		if _, err := time.Parse("15:04", t); t != "" && (err != nil || len(t) != 5) {
			return nil, fmt.Errorf("from and to must be times as HH:MM")
		}
	}
	return json.Marshal(args)
}

func checkSlots(ctx context.Context, c *appie.Client, raw json.RawMessage, prev events.State) (events.Result, error) {
	var args slotEventArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return events.Result{}, err
	}
	days, err := getDeliverySlots(ctx, c)
	if err != nil {
		return events.Result{}, err
	}
	return newSlots(days, args, time.Now(), prev), nil
}

// newSlots reports the slots that were not available before, together in one event.
func newSlots(days []ahSlotDay, args slotEventArgs, now time.Time, prev events.State) events.Result {
	const key = "slots"
	before := parseCounted(prev[key])
	known := strings.Split(before.value, " ")

	var available []string
	var added []map[string]any
	// The error means that the day is not in the response: no slots.
	matching, _ := formatDeliverySlots(days, args.Date, true, len(days))
	for _, day := range matching {
		for _, s := range day.Slots {
			if args.From != "" && s.Start < args.From || args.To != "" && s.End > args.To {
				continue
			}
			id := s.Start + "-" + s.End
			available = append(available, id)
			if !slices.Contains(known, id) {
				slot := map[string]any{"start": s.Start, "end": s.End}
				if s.Price != nil {
					slot["price"] = *s.Price
				}
				added = append(added, slot)
			}
		}
	}
	value := before.next(strings.Join(available, " ")).String()
	res := events.Result{State: events.State{key: value}}
	if prev != nil && len(added) > 0 {
		res.Changes = []events.Change{{Key: key, Value: value, Time: now, Data: map[string]any{"date": args.Date, "slots": added}}}
	}
	return res
}

// --- receipt.created ---

const receiptWindow = 25 // receipts compared per check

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
	loc := amsterdam()
	if t, err := time.ParseInLocation("2006-01-02T15:04:05", s, loc); err == nil {
		return t
	}
	return time.Now() // still report the receipt
}

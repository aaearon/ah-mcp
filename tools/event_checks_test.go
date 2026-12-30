package tools

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	appie "github.com/gwillem/appie-go"

	"github.com/aaearon/ah-mcp/events"
)

func bonusWeek(start, end string) string {
	return fmt.Sprintf(`{"bonusStartDate":%q,"bonusEndDate":%q,"bonusFolderUrl":"https://folder.example/%s",
	 "tabs":[{"urlMetadataList":[{"bonusType":"NATIONAL","description":"Zuivel"},{"bonusType":"NATIONAL","description":"Vlees"}]}]}`, start, end, start)
}

func TestBonusWeekEvent(t *testing.T) {
	f := newEventFixture(t)
	const name = "bonus.week_published"
	this, next := bonusWeek("2026-12-28", "2027-01-03"), bonusWeek("2027-01-04", "2027-01-10")
	f.periods, f.filled = this, []string{"2026-12-28"}
	res := f.check(t, name, `{}`, nil)
	wantChanges(t, res)
	f.periods = this + "," + next // AH shows the week, but its offers follow later that day
	res = f.check(t, name, `{}`, res.State)
	wantChanges(t, res)
	f.filled = append(f.filled, "2027-01-04")
	res = f.check(t, name, `{}`, res.State)
	wantChanges(t, res, `{"end_date":"2027-01-10","folder_url":"https://folder.example/2027-01-04","start_date":"2027-01-04"}`)
	f.periods = next // the week begins
	wantChanges(t, f.check(t, name, `{}`, res.State))
}

func TestProductEvent(t *testing.T) {
	f := newEventFixture(t)
	const name, args = "product.bonus_started", `{"product_ids":[2,1,2]}`
	const melk, melkBonus = `{"webshopId":1,"title":"Melk","priceBeforeBonus":2}`, `{"webshopId":1,"title":"Melk","priceBeforeBonus":2,"currentPrice":1,"isBonus":true,"bonusMechanism":"1+1 GRATIS"}`
	const kaas = `,{"webshopId":2,"title":"Kaas","priceBeforeBonus":5,"currentPrice":4,"isBonus":true}`
	const want = `{"bonus_mechanism":"1+1 GRATIS","bonus_price":1,"price":2,"product_id":1,"title":"Melk"}`

	f.products = melk + kaas
	res := f.check(t, name, args, nil)
	wantChanges(t, res) // Kaas was on bonus already
	f.products = melkBonus + kaas
	res = f.check(t, name, args, res.State)
	wantChanges(t, res, want)
	first := res.Changes[0].Value
	f.products = kaas[1:] // AH leaves a product out
	res = f.check(t, name, args, res.State)
	wantChanges(t, res)
	f.products = melk + kaas
	res = f.check(t, name, args, res.State)
	wantChanges(t, res) // the end of a deal is no event
	f.products = melkBonus + kaas
	res = f.check(t, name, args, res.State)
	wantChanges(t, res, want)
	if res.Changes[0].Value == first {
		t.Error("the same deal in a later week must be a new event")
	}

	for _, bad := range []string{`{}`, `{"product_ids":[]}`, `{"product_ids":[0]}`, `{"product_ids":[1],"x":1}`, `{"product_ids":"1"}`} {
		if _, err := f.types[name].ParseArgs(json.RawMessage(bad)); err == nil {
			t.Errorf("%s was accepted", bad)
		}
	}
}

func order(id int, status string) string {
	return fmt.Sprintf(`{"orderId":%d,"delivery":{"status":%q,"slot":{"date":"2027-01-02"}}}`, id, status)
}

func TestOrderEvent(t *testing.T) {
	f := newEventFixture(t)
	const name = "order.status_changed"
	f.open, f.closed = order(1, "SUBMITTED"), order(9, "DELIVERED")
	res := f.check(t, name, `{}`, nil)
	wantChanges(t, res)
	f.open = order(1, "REOPENED") + "," + order(2, "SUBMITTED")
	res = f.check(t, name, `{}`, res.State)
	wantChanges(t, res,
		`{"delivery_date":"2027-01-02","order_id":1,"previous_status":"SUBMITTED","status":"REOPENED"}`,
		`{"delivery_date":"2027-01-02","order_id":2,"status":"SUBMITTED"}`)
	f.open, f.closed = order(2, "SUBMITTED"), order(1, "DELIVERED")+","+order(9, "DELIVERED")
	res = f.check(t, name, `{}`, res.State)
	wantChanges(t, res, `{"delivery_date":"2027-01-02","order_id":1,"previous_status":"REOPENED","status":"DELIVERED"}`)
	wantChanges(t, f.check(t, name, `{}`, res.State))

	// The first order ever is an event too.
	f.open, f.closed = "", ""
	res = f.check(t, name, `{}`, nil)
	f.open = order(3, "SUBMITTED")
	wantChanges(t, f.check(t, name, `{}`, res.State), `{"delivery_date":"2027-01-02","order_id":3,"status":"SUBMITTED"}`)
}

func receipt(id, date string) string {
	return fmt.Sprintf(`{"id":%q,"dateTime":%q,"totalAmount":{"amount":3.5}}`, id, date)
}

func TestReceiptEvent(t *testing.T) {
	f := newEventFixture(t)
	const name = "receipt.created"
	b, c, d := receipt("b", "2026-12-20T10:00:00"), receipt("c", "2026-12-21T10:00:00"), receipt("d", "2026-12-22T10:00:00")
	f.receipts = b
	res := f.check(t, name, `{}`, nil)
	wantChanges(t, res)
	f.receipts = d + "," + c + "," + b
	res = f.check(t, name, `{}`, res.State)
	wantChanges(t, res,
		`{"date":"2026-12-21T10:00:00","receipt_id":"c","total_amount":3.5}`,
		`{"date":"2026-12-22T10:00:00","receipt_id":"d","total_amount":3.5}`)
	f.receipts = d + "," + b + "," + receipt("a", "2026-12-01T10:00:00") // c deleted, a moves up
	wantChanges(t, f.check(t, name, `{}`, res.State))
	f.receipts = receipt("z", "2026-12-30T10:00:00") // another account
	if res = f.check(t, name, `{}`, res.State); !res.Gap {
		t.Error("no known receipt left, want a gap")
	}
}

func TestOrderEventStatuses(t *testing.T) {
	f := newEventFixture(t)
	const name, args = "order.status_changed", `{"statuses":["DELIVERED"]}`
	f.open = order(1, "SUBMITTED")
	res := f.check(t, name, args, nil)
	f.open = order(1, "REOPENED") + "," + order(2, "SUBMITTED")
	res = f.check(t, name, args, res.State)
	wantChanges(t, res)
	f.open, f.closed = order(2, "SUBMITTED"), order(1, "DELIVERED")
	wantChanges(t, f.check(t, name, args, res.State),
		`{"delivery_date":"2027-01-02","order_id":1,"previous_status":"REOPENED","status":"DELIVERED"}`)
	if _, err := f.types[name].ParseArgs(json.RawMessage(`{"statuses":["LOST"]}`)); err == nil {
		t.Error("an unknown status was accepted")
	}
}

func TestClosingSoon(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	at := func(hours int) string { return now.Add(time.Duration(hours) * time.Hour).Format(time.RFC3339) }
	orders := func(closing ...string) (list []appie.Fulfillment) {
		for i, c := range closing {
			list = append(list, appie.Fulfillment{OrderID: i + 1, Status: "SUBMITTED", ClosingDateTime: c})
		}
		return list
	}
	check := func(list []appie.Fulfillment, now time.Time, prev events.State, want ...int) events.State {
		t.Helper()
		res := closingSoon(list, 4*time.Hour, now, prev)
		var got []int
		for _, c := range res.Changes {
			got = append(got, c.Data["order_id"].(int))
		}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("got orders %v, want %v", got, want)
		}
		return res.State
	}
	list := orders(at(3), at(6), at(-1), "")
	state := check(list, now, nil) // subscribed too late for order 1
	state = check(list, now.Add(time.Hour), state)
	state = check(list, now.Add(3*time.Hour), state, 2)
	state = check(list, now.Add(4*time.Hour), state) // once
	list[1].ClosingDateTime = at(30)                 // moved to the next day
	state = check(list, now.Add(5*time.Hour), state)
	state = check(list, now.Add(27*time.Hour), state, 2)
	list = append(list, appie.Fulfillment{OrderID: 5, ClosingDateTime: at(28)}, appie.Fulfillment{OrderID: 6, ClosingDateTime: at(26)})
	check(list, now.Add(27*time.Hour), state, 5) // order 6 closed before it was seen
}

func slotDay(slots ...string) []ahSlotDay {
	// 1 January 2027 in the Netherlands; each slot is "HH booked" in UTC and lasts an hour.
	text := ""
	for _, s := range slots {
		var hour int
		var booked bool
		fmt.Sscanf(s, "%d %t", &hour, &booked)
		text += fmt.Sprintf(`,{"startTime":"2027-01-01T%02d:00:00Z","endTime":"2027-01-01T%02d:00:00Z","isFullyBooked":%t,"serviceCharge":{"price":{"amount":3}}}`, hour, hour+1, booked)
	}
	if text != "" {
		text = text[1:]
	}
	var days []ahSlotDay
	if err := json.Unmarshal([]byte(`[{"date":"2026-12-31T23:00:00Z","slots":[`+text+`]}]`), &days); err != nil {
		panic(err)
	}
	return days
}

func TestNewSlots(t *testing.T) {
	args := slotEventArgs{Date: "2027-01-01", From: "08:00", To: "12:00"}
	check := func(days []ahSlotDay, prev events.State, want ...string) (events.State, string) {
		t.Helper()
		res := newSlots(days, args, time.Now(), prev)
		wantChanges(t, res, want...)
		if len(res.Changes) == 0 {
			return res.State, ""
		}
		return res.State, res.Changes[0].Value
	}
	eight := `{"date":"2027-01-01","slots":[{"end":"09:00","price":3,"start":"08:00"}]}`
	state, _ := check(slotDay("7 true", "8 false"), nil)
	state, first := check(slotDay("6 false", "7 false", "8 false", "11 false"), state, eight) // 07:00 and 12:00 are out of range
	state, _ = check(slotDay("7 false", "8 false"), state)
	state, _ = check(slotDay("7 true", "8 false"), state)
	state, second := check(slotDay("7 false", "8 false"), state, eight)
	if first == second {
		t.Error("a slot that frees up again must be a new event")
	}
	state, _ = check(nil, state)
	check(slotDay("7 false", "8 false"), state,
		`{"date":"2027-01-01","slots":[{"end":"09:00","price":3,"start":"08:00"},{"end":"10:00","price":3,"start":"09:00"}]}`)

	f := newEventFixture(t)
	for _, bad := range []string{`{}`, `{"date":"tomorrow"}`, `{"date":"2027-01-01","from":"8:00"}`, `{"date":"2027-01-01","to":"25:00"}`} {
		if _, err := f.types["delivery_slot.available"].ParseArgs(json.RawMessage(bad)); err == nil {
			t.Errorf("%s was accepted", bad)
		}
	}
}

func TestBonusBoxEvent(t *testing.T) {
	f := newEventFixture(t)
	const name = "bonus_box.published"
	this, next := `{"bonusStartDate":"2026-12-28","bonusEndDate":"2027-01-03"}`, `{"bonusStartDate":"2027-01-04","bonusEndDate":"2027-01-10"}`
	f.periods, f.box = this, map[string]int{"2026-12-28": 4}
	res := f.check(t, name, `{}`, nil)
	wantChanges(t, res)
	f.periods += "," + next // the week is there, but the box is not filled yet
	res = f.check(t, name, `{}`, res.State)
	wantChanges(t, res)
	f.box["2027-01-04"] = 3
	res = f.check(t, name, `{}`, res.State)
	wantChanges(t, res, `{"activations_left":5,"end_date":"2027-01-10","offers":3,"start_date":"2027-01-04"}`)
	wantChanges(t, f.check(t, name, `{}`, res.State))
}

func TestBonusStarted(t *testing.T) {
	loc := amsterdam()
	// After a holiday, the second week starts on a Tuesday.
	periods := []bonusPeriod{{StartDate: "2026-05-18", EndDate: "2026-05-25"}, {StartDate: "2026-05-26", EndDate: "2026-05-31"}}
	res := bonusStarted(periods, time.Date(2026, 5, 22, 12, 0, 0, 0, loc), nil)
	res = bonusStarted(periods, time.Date(2026, 5, 25, 23, 59, 0, 0, loc), res.State)
	wantChanges(t, res)
	res = bonusStarted(periods, time.Date(2026, 5, 26, 0, 1, 0, 0, loc), res.State)
	wantChanges(t, res, `{"end_date":"2026-05-31","start_date":"2026-05-26"}`)
	wantChanges(t, bonusStarted(periods, time.Date(2026, 5, 27, 0, 0, 0, 0, loc), res.State))
	wantChanges(t, bonusStarted(nil, time.Date(2026, 5, 27, 0, 0, 0, 0, loc), res.State))
}

func TestCheckTimes(t *testing.T) {
	periods := []bonusPeriod{{StartDate: "2026-12-28", EndDate: "2027-01-03", NextVisibleFrom: "2027-01-01"}, {StartDate: "2027-01-04", EndDate: "2027-01-10"}}
	at := func(day, hour int) time.Time { return time.Date(2026, 12, day, hour, 0, 0, 0, amsterdam()) }
	for _, tc := range []struct {
		latest string
		now    time.Time
		want   time.Duration
	}{
		{"2026-12-28", at(30, 12), 36 * time.Hour}, {"2026-12-28", at(31, 23), time.Hour},
		{"2026-12-28", at(32, 0), bonusCheckInterval}, {"2026-12-28", at(32, 15), bonusCheckInterval}, // AH can publish at any hour
		{"2027-01-04", at(32, 16), 12 * time.Hour},
		{"2027-01-04", at(45, 0), bonusCheckInterval}, // the periods are out of date
	} {
		if got := nextBonusCheck(periods, tc.latest, tc.now); got != tc.want {
			t.Errorf("%v: got %v, want %v", tc.now, got, tc.want)
		}
	}
	if a, b := untilMorning(at(30, 5)), untilMorning(at(30, 7)); a != 2*time.Hour || b != 24*time.Hour {
		t.Errorf("until morning: got %v and %v", a, b)
	}

	now := at(30, 12)
	closing := func(hours ...float64) (list []appie.Fulfillment) {
		for i, h := range hours {
			list = append(list, appie.Fulfillment{OrderID: i + 1, ClosingDateTime: now.Add(time.Duration(h * float64(time.Hour))).Format(time.RFC3339)})
		}
		return list
	}
	for _, tc := range []struct {
		orders []appie.Fulfillment
		want   time.Duration
	}{
		{nil, 0}, {closing(1), 0}, {closing(20, 9), noOrderInterval}, {closing(20, 4.25), 15 * time.Minute}, {closing(4.25, 20), 15 * time.Minute},
	} {
		if got := closingSoon(tc.orders, 4*time.Hour, now, nil).Next; got != tc.want {
			t.Errorf("%+v: got %v, want %v", tc.orders, got, tc.want)
		}
	}
}

func TestNextWeekSaysWhenItAppears(t *testing.T) {
	periods := []bonusPeriod{{StartDate: "2026-12-28", EndDate: "2027-01-03", NextVisibleFrom: "2027-01-01"}}
	for _, arg := range []string{"next", "2027-01-05"} {
		if _, err := pickBonusPeriod(periods, arg, "2026-12-30"); err == nil || !strings.Contains(err.Error(), "Friday 1 January 2027") {
			t.Errorf("%s: got %v", arg, err)
		}
	}
	if _, err := pickBonusPeriod(periods, "2026-01-01", "2026-12-30"); err == nil || strings.Contains(err.Error(), "Friday") {
		t.Errorf("a week in the past: got %v", err)
	}
}

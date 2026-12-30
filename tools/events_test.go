package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	appie "github.com/gwillem/appie-go"

	"github.com/aaearon/ah-mcp/events"
)

// eventFixture is a fake AH whose answers a test changes between checks.
type eventFixture struct {
	products, open, closed, receipts, periods string
	loggedOut                                 bool
	box                                       map[string]int // offers by start of the period
	filled                                    []string       // starts of periods with offers
	types                                     map[string]events.Type
}

func newEventFixture(t *testing.T) *eventFixture {
	f := &eventFixture{types: map[string]events.Type{}}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch {
		case strings.Contains(r.URL.Path, "/products"):
			fmt.Fprintf(w, "[%s]", f.products)
		case strings.Contains(r.URL.Path, "/bonuspage/v2/section"):
			offers := ""
			if slices.Contains(f.filled, r.URL.Query().Get("date")) && r.URL.Query().Get("category") == "Vlees" {
				offers = `{"product":{"webshopId":1,"title":"Kip"}}`
			}
			fmt.Fprintf(w, `{"bonusGroupOrProducts":[%s]}`, offers)
		case strings.Contains(r.URL.Path, "/metadata"):
			fmt.Fprintf(w, `{"periods":[%s]}`, f.periods)
		case strings.Contains(string(body), "posReceiptsPage"):
			fmt.Fprintf(w, `{"data":{"posReceiptsPage":{"posReceipts":[%s]}}}`, f.receipts)
		case strings.Contains(string(body), "bonusPersonalPromotionBundles"):
			offers := ""
			for start, n := range f.box {
				if strings.Contains(string(body), `"periodStart":"`+start+`"`) {
					offers = strings.TrimSuffix(strings.Repeat(`{"title":"Kaas","activationStatus":"ACTIVATABLE"},`, n), ",")
				}
			}
			fmt.Fprintf(w, `{"data":{"bonusPersonalPromotionBundles":[{"maximumActivations":5}],"bonusPromotions":[%s]}}`, offers)
		case strings.Contains(string(body), "CLOSED"):
			fmt.Fprintf(w, `{"data":{"orderFulfillments":{"result":[%s]}}}`, f.closed)
		default:
			fmt.Fprintf(w, `{"data":{"orderFulfillments":{"result":[%s]}}}`, f.open)
		}
	}))
	t.Cleanup(ts.Close)
	client := appie.New(appie.WithBaseURL(ts.URL))
	for _, typ := range EventTypes(Deps{
		GetClient:       func() (*appie.Client, error) { return client, nil },
		IsAuthenticated: func() bool { return !f.loggedOut },
		RefreshIfNeeded: func(context.Context) error { return nil },
	}) {
		f.types[typ.Name] = typ
	}
	return f
}

func (f *eventFixture) check(t *testing.T, name, args string, prev events.State) events.Result {
	t.Helper()
	canonical, err := f.types[name].ParseArgs(json.RawMessage(args))
	if err != nil {
		t.Fatal(err)
	}
	res, err := f.types[name].Check(context.Background(), canonical, prev)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func wantChanges(t *testing.T, res events.Result, want ...string) {
	t.Helper()
	var got []string
	for _, c := range res.Changes {
		data, _ := json.Marshal(c.Data)
		got = append(got, string(data))
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got changes\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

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

func TestEventsNeedLogin(t *testing.T) {
	f := newEventFixture(t)
	f.loggedOut = true
	for name, typ := range f.types {
		if _, err := typ.Check(context.Background(), json.RawMessage(`{"product_ids":[1]}`), nil); err != events.ErrForbidden {
			t.Errorf("%s: got %v, want ErrForbidden", name, err)
		}
	}
}

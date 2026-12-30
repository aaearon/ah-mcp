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

func TestEventsNeedLogin(t *testing.T) {
	f := newEventFixture(t)
	f.loggedOut = true
	for name, typ := range f.types {
		if _, err := typ.Check(context.Background(), json.RawMessage(`{"product_ids":[1]}`), nil); err != events.ErrForbidden {
			t.Errorf("%s: got %v, want ErrForbidden", name, err)
		}
	}
}

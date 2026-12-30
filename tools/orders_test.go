package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	appie "github.com/gwillem/appie-go"
	"github.com/mark3labs/mcp-go/server"
)

// recordingServer is a fake AH API that is safe for concurrent requests.
func recordingServer(t *testing.T, handle func(r recordedRequest) (int, string)) (*httptest.Server, func() []recordedRequest) {
	t.Helper()
	var mu sync.Mutex
	var reqs []recordedRequest
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		rec := recordedRequest{r.Method, r.URL.Path, string(body)}
		mu.Lock()
		reqs = append(reqs, rec)
		mu.Unlock()
		status, resp := handle(rec)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, resp)
	}))
	t.Cleanup(ts.Close)
	return ts, func() []recordedRequest {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(reqs)
	}
}

// ordersAH is like fakeAH but safe for tools that send requests concurrently.
func ordersAH(t *testing.T, handle func(r recordedRequest) (int, string)) (*server.MCPServer, func() []recordedRequest) {
	t.Helper()
	ts, reqs := recordingServer(t, handle)
	client := appie.New(appie.WithBaseURL(ts.URL))
	s := server.NewMCPServer("test", "test")
	Register(s, Deps{
		GetClient:       func() (*appie.Client, error) { return client, nil },
		IsAuthenticated: func() bool { return true },
		RefreshIfNeeded: func(context.Context) error { return nil },
	})
	return s, reqs
}

func gqlVars(r recordedRequest) (v struct {
	Status  string `json:"status"`
	Size    int    `json:"size"`
	OrderID int    `json:"orderId"`
	Offset  int    `json:"offset"`
}) {
	var body struct {
		Variables json.RawMessage `json:"variables"`
	}
	_ = json.Unmarshal([]byte(r.Body), &body)
	_ = json.Unmarshal(body.Variables, &v)
	return v
}

func gqlFulfillments(entries ...string) string {
	return `{"data":{"orderFulfillments":{"result":[` + strings.Join(entries, ",") + `]}}}`
}

func gqlDetail(id int, status string, lines ...string) string {
	return fmt.Sprintf(`{"data":{"orderFulfillment":{"orderId":%d,"closingDateTime":"2026-12-01T22:00:00Z",
	 "totalPrice":{"totalPrice":{"amount":12.5},"discount":{"amount":1.5}},
	 "delivery":{"status":%q},"orderLines":[%s]}}}`, id, status, strings.Join(lines, ","))
}

func orderLine(pid, qty, allocated int) string {
	return fmt.Sprintf(`{"quantity":%d,"allocatedQuantity":%d,"product":{"id":%d,"title":"P%d","priceV2":{"now":{"amount":2}}}}`, qty, allocated, pid, pid)
}

const gqlNullDetail = `{"data":{"orderFulfillment":null}}`

func decode[T any](t *testing.T, s string) T {
	t.Helper()
	var v T
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatalf("%v: %s", err, s)
	}
	return v
}

func TestPastOrders(t *testing.T) {
	s, reqs := ordersAH(t, func(recordedRequest) (int, string) {
		return 200, gqlFulfillments(
			`{"orderId":5,"shoppingType":"DELIVERY","totalPrice":{"totalPrice":{"amount":9.5}},"delivery":{"status":"DELIVERED","slot":{"date":"2026-12-01","timeDisplay":"08:00 - 10:00"}}}`,
			`{"orderId":4,"delivery":{"status":"CANCELLED"}}`)
	})
	text, isErr := callTool(t, s, "ah_get_orders", map[string]any{"past": true, "limit": "1"})
	if isErr {
		t.Fatal(text)
	}
	got := decode[[]map[string]any](t, text)
	want := map[string]any{"id": 5.0, "date": "2026-12-01", "time_window": "08:00 - 10:00", "total_price": 9.5, "status": "DELIVERED", "shopping_type": "DELIVERY"}
	if len(got) != 1 || fmt.Sprint(got[0]) != fmt.Sprint(want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if v := gqlVars(reqs()[0]); v.Status != "CLOSED" || v.Size != 1 {
		t.Errorf("got variables %+v, want CLOSED size 1", v)
	}
}

func TestPastOrdersNone(t *testing.T) {
	s, _ := ordersAH(t, func(recordedRequest) (int, string) { return 200, gqlFulfillments() })
	if text, isErr := callTool(t, s, "ah_get_orders", map[string]any{"past": true}); isErr || text != "[]" {
		t.Errorf("got %q", text)
	}
}

func TestFrequentItems(t *testing.T) {
	day := func(offset int) string { return time.Now().AddDate(0, 0, offset).Format(time.DateOnly) }
	var inFlight, peak atomic.Int32
	s, reqs := ordersAH(t, func(r recordedRequest) (int, string) {
		if strings.Contains(r.Path, "details-grouped-by-taxonomy") {
			return 200, `{"orderId":100,"groupedProductsInTaxonomy":[{"orderedProducts":[{"quantity":1,"product":{"webshopId":30,"title":"P30"}}]}]}`
		}
		if strings.Contains(r.Body, "FetchPosReceipts") {
			return 200, `{"data":{"posReceiptsPage":{"posReceipts":[]}}}`
		}
		v := gqlVars(r)
		if strings.Contains(r.Body, "FetchFullOrderFulfillment") {
			n := inFlight.Add(1)
			defer inFlight.Add(-1)
			for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
			}
			time.Sleep(10 * time.Millisecond)
			return 200, gqlDetail(v.OrderID, "CANCELLED", orderLine(30, 1, 1), orderLine(20, 2, 2), orderLine(20, 1, 1), orderLine(10, 1, 1), `{"quantity":1}`)
		}
		if v.Status == "OPEN" {
			return 200, gqlFulfillments(fmt.Sprintf(`{"orderId":100,"delivery":{"slot":{"date":%q}}}`, day(2)))
		}
		var entries []string
		for i := 1; i <= 12; i++ {
			entries = append(entries, fmt.Sprintf(`{"orderId":%d,"delivery":{"slot":{"date":%q}}}`, i, day(i-30)))
		}
		return 200, gqlFulfillments(entries...)
	})
	text, isErr := callTool(t, s, "ah_get_frequent_items", nil)
	if isErr {
		t.Fatal(text)
	}
	notDue := false
	want := []frequentProduct{
		{ProductName: "P30", ProductID: 30, Count: 13, OnlineCount: 13, LastBoughtDate: day(2), IntervalDays: 1, Due: &notDue},
		{ProductName: "P10", ProductID: 10, Count: 12, OnlineCount: 12, LastBoughtDate: day(-18), IntervalDays: 1, DaysSinceLast: 18, Due: &notDue},
		{ProductName: "P20", ProductID: 20, Count: 12, OnlineCount: 12, LastBoughtDate: day(-18), IntervalDays: 1, DaysSinceLast: 18, Due: &notDue},
	}
	if got := decode[frequentResult](t, text).Products; !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
	if p := peak.Load(); p < 2 || p > 5 {
		t.Errorf("peak concurrency %d, want 2..5", p)
	}
	for _, r := range reqs() {
		if v := gqlVars(r); v.Status == "CLOSED" && v.Size != 50 {
			t.Errorf("CLOSED size %d, want 50", v.Size)
		}
	}
	if d := s.GetTool("ah_get_frequent_items").Tool.Description; !strings.Contains(d, "50") {
		t.Errorf("description does not mention the 50 order cap: %s", d)
	}
}

func TestFrequentItemsPastOrdersError(t *testing.T) {
	s, _ := ordersAH(t, func(r recordedRequest) (int, string) {
		if gqlVars(r).Status == "CLOSED" {
			return 200, `{"errors":[{"message":"boom"}]}`
		}
		return 200, gqlFulfillments()
	})
	if text, isErr := callTool(t, s, "ah_get_frequent_items", map[string]any{"source": "online"}); !isErr || !strings.Contains(text, "boom") {
		t.Errorf("got isErr=%v %s", isErr, text)
	}
}

func TestOrderDetailsFallsBackToFulfillment(t *testing.T) {
	for name, primary := range map[string]struct {
		status int
		body   string
	}{
		"not found": {404, `{}`},
		"no items":  {200, `{"orderId":7}`},
	} {
		s, _ := ordersAH(t, func(r recordedRequest) (int, string) {
			switch {
			case strings.Contains(r.Path, "details-grouped-by-taxonomy"):
				return primary.status, primary.body
			case strings.Contains(r.Body, "FetchOrderInvoice"):
				return 200, `{"data":{"orderFulfillment":{"costOverview":{"invoiceId":"INV1"}}}}`
			default:
				return 200, gqlDetail(7, "DELIVERED", orderLine(11, 2, 0), `{"quantity":1}`)
			}
		})
		text, isErr := callTool(t, s, "ah_get_order_details", map[string]any{"order_id": "7"})
		if isErr {
			t.Fatal(name, text)
		}
		want := `{"id":"7","state":"DELIVERED","invoice_id":"INV1","total_price":12.5,"total_discount":1.5,
		 "items":[{"product_id":11,"name":"P11","quantity":2,"delivered_quantity":0,"price":2}]}`
		if got := fmt.Sprint(decode[map[string]any](t, text)); got != fmt.Sprint(decode[map[string]any](t, want)) {
			t.Errorf("%s: got %s", name, text)
		}
	}
}

func TestOrderDetailsFallbackFails(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   int
		body     string
		fallback string
		wantErr  bool
	}{
		{"both fail", 404, `{}`, gqlNullDetail, true},
		{"unsubmitted empty order", 200, `{"orderId":7}`, gqlNullDetail, false},
		{"empty order, fallback broken", 200, `{"orderId":7}`, `{"errors":[{"message":"boom"}]}`, true},
		{"other primary error", 500, `{}`, gqlDetail(7, "DELIVERED"), true},
	} {
		s, _ := ordersAH(t, func(r recordedRequest) (int, string) {
			if strings.Contains(r.Path, "details-grouped-by-taxonomy") {
				return tc.status, tc.body
			}
			return 200, tc.fallback
		})
		text, isErr := callTool(t, s, "ah_get_order_details", map[string]any{"order_id": "7"})
		if isErr != tc.wantErr {
			t.Errorf("%s: got isErr=%v %s", tc.name, isErr, text)
		}
	}
}

func TestReceiptsStopsAtLimit(t *testing.T) {
	handle := func(r recordedRequest) (int, string) {
		var page []string
		for i := range 100 {
			page = append(page, fmt.Sprintf(`{"id":"r%d","dateTime":"2026-12-01T10:00:00Z","totalAmount":{"amount":1}}`, gqlVars(r).Offset+i))
		}
		if gqlVars(r).Offset >= 200 {
			page = nil
		}
		return 200, `{"data":{"posReceiptsPage":{"posReceipts":[` + strings.Join(page, ",") + `]}}}`
	}
	for _, tc := range []struct {
		args          map[string]any
		want, fetches int
	}{
		{map[string]any{"limit": "3"}, 3, 1},
		{map[string]any{"limit": "0"}, 10, 1},
		{map[string]any{"limit": "-1"}, 10, 1},
		{map[string]any{"limit": "150"}, 150, 2},
	} {
		s, reqs := ordersAH(t, handle)
		text, isErr := callTool(t, s, "ah_get_receipts", tc.args)
		if isErr {
			t.Fatal(text)
		}
		if got := decode[[]map[string]any](t, text); len(got) != tc.want || len(reqs()) != tc.fetches {
			t.Errorf("%v: got %d receipts in %d requests, want %d in %d", tc.args, len(got), len(reqs()), tc.want, tc.fetches)
		}
	}
}

func TestReceiptDetailsProductID(t *testing.T) {
	s, _ := ordersAH(t, func(r recordedRequest) (int, string) {
		if strings.Contains(r.Body, "query Convert") {
			return 200, `{"data":{"p0":555,"p1":-1}}`
		}
		return 200, `{"data":{"posReceiptDetails":{"id":"r1","products":[
		 {"id":1,"name":"MELK","quantity":1,"amount":{"amount":1}},
		 {"id":2,"name":"KAAS","quantity":1,"amount":{"amount":2}}]}}}`
	})
	text, isErr := callTool(t, s, "ah_get_receipt_details", map[string]any{"id": "r1"})
	if isErr {
		t.Fatal(text)
	}
	got := decode[struct{ Items []map[string]any }](t, text)
	if len(got.Items) != 2 || got.Items[0]["product_id"] != 555.0 {
		t.Fatalf("got %s", text)
	}
	if _, ok := got.Items[1]["product_id"]; ok {
		t.Errorf("unresolved item has a product_id: %s", text)
	}
	if d := s.GetTool("ah_get_receipt_details").Tool.Description; !strings.Contains(d, "ah_get_product") {
		t.Errorf("description does not mention product_id use: %s", d)
	}
}

func TestClosingTime(t *testing.T) {
	s, _ := ordersAH(t, func(recordedRequest) (int, string) {
		return 200, gqlFulfillments(`{"orderId":1,"closingDateTime":"2027-01-01T22:00:00Z"}`, `{"orderId":2}`)
	})
	for _, tool := range []string{"ah_get_orders"} {
		text, isErr := callTool(t, s, tool, nil)
		if isErr {
			t.Fatal(text)
		}
		got := decode[[]map[string]any](t, text)
		if got[0]["closing_time"] != "2027-01-01T22:00:00Z" {
			t.Errorf("%s: got %s", tool, text)
		}
		if _, ok := got[1]["closing_time"]; ok {
			t.Errorf("%s: empty closing_time not omitted: %s", tool, text)
		}
	}
}

func TestUpdateOrderItemsVerifies(t *testing.T) {
	item := func(pid, qty int) map[string]any { return map[string]any{"product_id": pid, "quantity": qty} }
	for _, tc := range []struct {
		name    string
		after   string // ordered products on re-read
		reread  int
		wantErr bool
		want    []string
		absent  []string
	}{
		{"applied", `{"quantity":3,"product":{"webshopId":111}}`, 200, false, []string{"Cart updated"}, nil},
		{"unchanged", `{"quantity":1,"product":{"webshopId":111}},{"quantity":1,"product":{"webshopId":222}}`, 200, true,
			[]string{"111", "222", "not applied", "AH app"}, nil},
		{"partly applied", `{"quantity":3,"product":{"webshopId":111}},{"quantity":1,"product":{"webshopId":222}}`, 200, true,
			[]string{"222", "not applied"}, []string{"111"}},
		{"reread fails", ``, 500, false, []string{"sent", "could not be verified"}, nil},
	} {
		var written atomic.Bool
		s, _ := ordersAH(t, func(r recordedRequest) (int, string) {
			if r.Method == "PUT" {
				written.Store(true)
				return 200, `{}`
			}
			if written.Load() {
				return tc.reread, `{"id":1,"orderedProducts":[` + tc.after + `]}`
			}
			return 200, `{"id":1}`
		})
		text, isErr := callTool(t, s, "ah_update_cart_items", map[string]any{
			"items": []any{item(111, 1), item(111, 2), item(222, 0)},
		})
		if isErr != tc.wantErr {
			t.Errorf("%s: got isErr=%v %s", tc.name, isErr, text)
		}
		for _, w := range tc.want {
			if !strings.Contains(text, w) {
				t.Errorf("%s: %q missing %q", tc.name, text, w)
			}
		}
		for _, a := range tc.absent {
			if strings.Contains(text, a) {
				t.Errorf("%s: %q should not mention %q", tc.name, text, a)
			}
		}
	}
}

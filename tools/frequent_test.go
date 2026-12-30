package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	appie "github.com/gwillem/appie-go"
)

// fakeShop is a fake AH account with online orders and in-store receipts.
type fakeShop struct {
	open, past []fakeOrder
	receipts   []fakeReceipt // newest first
	pos        map[int]int   // till product id -> webshop id
	titles     map[int]string
	failLists  map[string]bool // "OPEN", "CLOSED", "RECEIPTS"
	failNames  bool
}

type fakeOrder struct {
	id           int
	date, status string
	products     []int
	fail         bool
}

type fakeReceipt struct {
	id, date string
	lines    []fakeLine
	fail     bool
}

type fakeLine struct {
	pos  int
	name string
}

const gqlBoom = `{"errors":[{"message":"boom"}]}`

var (
	receiptIDRe = regexp.MustCompile(`"id":"(r[^"]*)"`)
	convertRe   = regexp.MustCompile(`(p\d+): productConvertId\(sourceId: (\d+)\)`)
)

func (f *fakeShop) handle(r recordedRequest) (int, string) {
	marshal := func(v any) string { b, _ := json.Marshal(v); return string(b) }
	switch {
	case strings.Contains(r.Path, "product/search/v2/products"):
		if f.failNames {
			return 500, `{}`
		}
		out := []map[string]any{}
		for id, title := range f.titles {
			out = append(out, map[string]any{"webshopId": id, "title": title})
		}
		return 200, marshal(out)
	case strings.Contains(r.Path, "details-grouped-by-taxonomy"):
		for _, o := range f.open {
			if !strings.Contains(r.Path, fmt.Sprintf("/%d/", o.id)) {
				continue
			}
			if o.fail {
				return 500, `{}`
			}
			var products []string
			for _, p := range o.products {
				products = append(products, fmt.Sprintf(`{"quantity":1,"product":{"webshopId":%d,"title":"P%d"}}`, p, p))
			}
			return 200, fmt.Sprintf(`{"orderId":%d,"groupedProductsInTaxonomy":[{"orderedProducts":[%s]}]}`, o.id, strings.Join(products, ","))
		}
	case strings.Contains(r.Body, "FetchFullOrderFulfillment"):
		for _, o := range f.past {
			if o.id != gqlVars(r).OrderID {
				continue
			}
			if o.fail {
				return 200, gqlBoom
			}
			var lines []string
			for _, p := range o.products {
				lines = append(lines, orderLine(p, 1, 1))
			}
			return 200, gqlDetail(o.id, "CLOSED", lines...)
		}
	case strings.Contains(r.Body, "FetchPosReceipts"):
		if f.failLists["RECEIPTS"] {
			return 200, gqlBoom
		}
		var entries []string
		for _, rc := range f.receipts {
			entries = append(entries, fmt.Sprintf(`{"id":%q,"dateTime":%q}`, rc.id, rc.date+"T10:00:00"))
		}
		return 200, `{"data":{"posReceiptsPage":{"posReceipts":[` + strings.Join(entries, ",") + `]}}}`
	case strings.Contains(r.Body, "FetchReceipt("):
		id := receiptIDRe.FindStringSubmatch(r.Body)[1]
		for _, rc := range f.receipts {
			if rc.id != id {
				continue
			}
			if rc.fail {
				return 200, gqlBoom
			}
			lines := []map[string]any{}
			for _, l := range rc.lines {
				lines = append(lines, map[string]any{"id": l.pos, "quantity": 2, "name": l.name})
			}
			return 200, marshal(map[string]any{"data": map[string]any{"posReceiptDetails": map[string]any{"id": id, "products": lines}}})
		}
	case strings.Contains(r.Body, "productConvertId"):
		data := map[string]any{}
		for _, m := range convertRe.FindAllStringSubmatch(r.Body, -1) {
			pos, _ := strconv.Atoi(m[2])
			if id, ok := f.pos[pos]; ok {
				data[m[1]] = id
			}
		}
		return 200, marshal(map[string]any{"data": data})
	default:
		status := gqlVars(r).Status
		if f.failLists[status] {
			return 200, gqlBoom
		}
		orders := f.past
		if status == "OPEN" {
			orders = f.open
		}
		var entries []string
		for _, o := range orders {
			entries = append(entries, fmt.Sprintf(`{"orderId":%d,"delivery":{"status":%q,"slot":{"date":%q}}}`, o.id, o.status, o.date))
		}
		return 200, gqlFulfillments(entries...)
	}
	return 404, `{}`
}

var testToday = time.Date(2026, 12, 30, 15, 0, 0, 0, time.UTC)

// collect runs the fetching and counting against f as of testToday.
func collect(t *testing.T, f *fakeShop, p frequentParams) (*frequentResult, []recordedRequest, error) {
	t.Helper()
	ts, reqs := recordingServer(t, f.handle)
	client := appie.New(appie.WithBaseURL(ts.URL))
	res, err := collectFrequentItems(context.Background(), client, p, testToday)
	return res, reqs(), err
}

func defaultParams() frequentParams {
	return frequentParams{months: 3, source: "all", minCount: 1, limit: 50}
}

func mustCollect(t *testing.T, f *fakeShop, p frequentParams) (*frequentResult, []recordedRequest) {
	t.Helper()
	res, reqs, err := collect(t, f, p)
	if err != nil {
		t.Fatal(err)
	}
	return res, reqs
}

func countRequests(reqs []recordedRequest, substr string) (n int) {
	for _, r := range reqs {
		if strings.Contains(r.Path+r.Body, substr) {
			n++
		}
	}
	return n
}

func mixedShop() *fakeShop {
	return &fakeShop{
		open: []fakeOrder{{id: 100, date: "2027-01-02", status: "SUBMITTED", products: []int{30}}},
		past: []fakeOrder{{id: 1, date: "2026-12-01", status: "DELIVERED", products: []int{30, 20}}},
		receipts: []fakeReceipt{
			{id: "r2", date: "2026-12-20", lines: []fakeLine{{111, "AH MELK"}, {111, "AH MELK"}, {0, "Ah Blad Ruco"}, {222, "TILL BROOD"}}},
			{id: "r1", date: "2026-11-20", lines: []fakeLine{{0, "AH BLAD RUCO"}, {222, "TILL BROOD"}}},
		},
		pos:    map[int]int{111: 30, 222: 40},
		titles: map[int]string{40: "AH Brood"},
	}
}

func TestFrequentCombinesBothSources(t *testing.T) {
	res, reqs := mustCollect(t, mixedShop(), defaultParams())
	notDue := false
	want := []frequentProduct{
		{ProductName: "P30", ProductID: 30, Count: 3, OnlineCount: 2, InStoreCount: 1, LastBoughtDate: "2027-01-02", IntervalDays: 16, Due: &notDue},
		{ProductName: "AH Brood", ProductID: 40, Count: 2, InStoreCount: 2, LastBoughtDate: "2026-12-20", DaysSinceLast: 10},
		{ProductName: "Ah Blad Ruco", Count: 2, InStoreCount: 2, LastBoughtDate: "2026-12-20", DaysSinceLast: 10},
		{ProductName: "P20", ProductID: 20, Count: 1, OnlineCount: 1, LastBoughtDate: "2026-12-01", DaysSinceLast: 29},
	}
	if !reflect.DeepEqual(res.Products, want) {
		t.Errorf("got %+v\nwant %+v", res.Products, want)
	}
	if res.FromDate != "2026-09-30" || res.OnlineOrders != 2 || res.StoreReceipts != 2 || len(res.Warnings) != 0 {
		t.Errorf("got %+v", res)
	}
	if n := countRequests(reqs, "product/search/v2/products"); n != 1 {
		t.Errorf("%d name lookups, want 1", n)
	}
	b, _ := json.Marshal(res.Products[2])
	if strings.Contains(string(b), "product_id") {
		t.Errorf("product_id not omitted: %s", b)
	}
}

func TestFrequentSourceFilter(t *testing.T) {
	p := defaultParams()
	p.source = "online"
	res, reqs := mustCollect(t, mixedShop(), p)
	if res.OnlineOrders != 2 || res.StoreReceipts != 0 || len(res.Products) != 2 || countRequests(reqs, "PosReceipt") != 0 {
		t.Errorf("online: %+v", res)
	}
	if countRequests(reqs, "product/search/v2/products") != 0 {
		t.Error("online products need no name lookup")
	}
	p.source = "in_store"
	res, reqs = mustCollect(t, mixedShop(), p)
	if res.OnlineOrders != 0 || res.StoreReceipts != 2 || countRequests(reqs, "Fulfillment") != 0 {
		t.Errorf("in_store: %+v", res)
	}
}

func TestFrequentStartDateAndCancelled(t *testing.T) {
	f := &fakeShop{
		past: []fakeOrder{
			{id: 1, date: "2026-11-30", status: "DELIVERED", products: []int{1}},
			{id: 2, date: "2026-11-29", status: "DELIVERED", products: []int{2}},
			{id: 3, date: "2026-12-10", status: "CANCELLED", products: []int{3}},
		},
		receipts: []fakeReceipt{
			{id: "r2", date: "2026-11-30", lines: []fakeLine{{0, "IN"}}},
			{id: "r1", date: "2026-11-29", lines: []fakeLine{{0, "OUT"}}},
			{id: "r0", date: "2026-12-15", lines: []fakeLine{{0, "AFTER OLD"}}},
		},
	}
	p := defaultParams()
	p.months = 1
	res, reqs := mustCollect(t, f, p)
	var names []string
	for _, it := range res.Products {
		names = append(names, it.ProductName)
	}
	if !slices.Equal(names, []string{"IN", "P1"}) || res.OnlineOrders != 1 || res.StoreReceipts != 1 {
		t.Errorf("got %v %+v", names, res)
	}
	if n := countRequests(reqs, "FetchReceipt("); n != 1 {
		t.Errorf("%d receipt details, want 1", n)
	}
}

func TestFrequentReceiptCap(t *testing.T) {
	f := &fakeShop{}
	for i := range 101 {
		f.receipts = append(f.receipts, fakeReceipt{id: fmt.Sprintf("r%d", i), date: "2026-12-01"})
	}
	p := defaultParams()
	p.source = "in_store"
	res, reqs := mustCollect(t, f, p)
	if res.StoreReceipts != 100 || countRequests(reqs, "FetchPosReceipts") != 1 {
		t.Errorf("got %d receipts, %d pages", res.StoreReceipts, countRequests(reqs, "FetchPosReceipts"))
	}
}

func TestFrequentMinCountAndLimit(t *testing.T) {
	p := defaultParams()
	p.minCount, p.limit = 2, 1
	res, _ := mustCollect(t, mixedShop(), p)
	if len(res.Products) != 1 || res.Products[0].ProductID != 30 {
		t.Errorf("got %+v", res.Products)
	}
}

func TestFrequentNameLookupFailureKeepsTillText(t *testing.T) {
	for name, f := range map[string]*fakeShop{"error": mixedShop(), "no title": mixedShop()} {
		if name == "error" {
			f.failNames = true
		} else {
			f.titles = map[int]string{40: ""}
		}
		res, _ := mustCollect(t, f, defaultParams())
		if !slices.ContainsFunc(res.Products, func(p frequentProduct) bool { return p.ProductID == 40 && p.ProductName == "TILL BROOD" }) {
			t.Errorf("%s: got %+v", name, res.Products)
		}
	}
}

func TestFrequentSingleFailures(t *testing.T) {
	f := mixedShop()
	f.receipts[0].fail = true
	f.past[0].fail = true
	res, _ := mustCollect(t, f, defaultParams())
	want := []string{"1 online order(s) could not be read", "1 store receipt(s) could not be read"}
	if res.OnlineOrders != 1 || res.StoreReceipts != 1 || !slices.Equal(res.Warnings, want) {
		t.Errorf("got %+v", res)
	}
}

func TestFrequentFailingSource(t *testing.T) {
	for list, check := range map[string]func(*frequentResult) bool{
		"OPEN":     func(r *frequentResult) bool { return r.OnlineOrders == 0 && r.StoreReceipts == 2 },
		"CLOSED":   func(r *frequentResult) bool { return r.OnlineOrders == 0 && r.StoreReceipts == 2 },
		"RECEIPTS": func(r *frequentResult) bool { return r.OnlineOrders == 2 && r.StoreReceipts == 0 },
	} {
		f := mixedShop()
		f.failLists = map[string]bool{list: true}
		res, _ := mustCollect(t, f, defaultParams())
		if !check(res) || len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "boom") {
			t.Errorf("%s: got %+v", list, res)
		}
	}
}

func TestFrequentEverythingFails(t *testing.T) {
	lists := mixedShop()
	lists.failLists = map[string]bool{"CLOSED": true, "RECEIPTS": true}
	details := mixedShop()
	details.open = nil
	details.past[0].fail = true
	details.receipts[0].fail, details.receipts[1].fail = true, true
	for name, f := range map[string]*fakeShop{"lists": lists, "details": details} {
		if res, _, err := collect(t, f, defaultParams()); err == nil || !strings.Contains(err.Error(), "boom") {
			t.Errorf("%s: got %+v, %v", name, res, err)
		}
	}
}

func TestFrequentArguments(t *testing.T) {
	recent := time.Now().AddDate(0, 0, -10).Format(time.DateOnly)
	f := &fakeShop{past: []fakeOrder{
		{id: 1, date: recent, status: "DELIVERED", products: []int{1, 2}},
		{id: 2, date: recent, status: "DELIVERED", products: []int{1}},
	}}
	s, _ := ordersAH(t, f.handle)
	for name, tc := range map[string]struct {
		args map[string]any
		want int
	}{
		"default min_count 3":  {nil, 0},
		"min_count":            {map[string]any{"min_count": 2}, 1},
		"strings":              {map[string]any{"min_count": "1", "limit": "1", "months": "1"}, 1},
		"old argument":         {map[string]any{"min_order_count": "2"}, 1},
		"min_count beats old":  {map[string]any{"min_count": 1, "min_order_count": 3}, 2},
		"limit clamped to one": {map[string]any{"min_count": 1, "limit": 0}, 1},
	} {
		text, isErr := callTool(t, s, "ah_get_frequent_items", tc.args)
		if isErr {
			t.Fatal(name, text)
		}
		if got := decode[frequentResult](t, text); len(got.Products) != tc.want {
			t.Errorf("%s: %d products, want %d", name, len(got.Products), tc.want)
		}
	}
	for months, want := range map[int]int{0: 1, 99: 12} {
		text, _ := callTool(t, s, "ah_get_frequent_items", map[string]any{"months": months})
		from, err := time.Parse(time.DateOnly, decode[frequentResult](t, text).FromDate)
		if err != nil {
			t.Fatal(err)
		}
		if days := int(time.Since(from).Hours() / 24); days < want*28-1 || days > want*31+1 {
			t.Errorf("months=%d: from_date %v", months, from)
		}
	}
	if text, isErr := callTool(t, s, "ah_get_frequent_items", map[string]any{"source": "web"}); !isErr {
		t.Errorf("unknown source accepted: %s", text)
	}
}

func TestFrequentToolDefinition(t *testing.T) {
	s, _ := ordersAH(t, (&fakeShop{}).handle)
	tool := s.GetTool("ah_get_frequent_items").Tool
	a := tool.Annotations
	for name, h := range map[string]struct {
		got  *bool
		want bool
	}{
		"readOnly": {a.ReadOnlyHint, true}, "destructive": {a.DestructiveHint, false},
		"idempotent": {a.IdempotentHint, true}, "openWorld": {a.OpenWorldHint, true},
	} {
		if h.got == nil || *h.got != h.want {
			t.Errorf("%s hint: got %v, want %v", name, h.got, h.want)
		}
	}
	for _, p := range []string{"months", "min_count", "limit"} {
		if m, ok := tool.InputSchema.Properties[p].(map[string]any); !ok || m["type"] != "integer" {
			t.Errorf("%s: %v", p, tool.InputSchema.Properties[p])
		}
	}
	if m, ok := tool.InputSchema.Properties["source"].(map[string]any); !ok || m["enum"] == nil {
		t.Errorf("source: %v", tool.InputSchema.Properties["source"])
	}
	if m, ok := tool.InputSchema.Properties["due_only"].(map[string]any); !ok || m["type"] != "boolean" || m["default"] != false {
		t.Errorf("due_only: %v", tool.InputSchema.Properties["due_only"])
	}
	for _, s := range []string{"due=true", "estimate", "not stock", "3 times"} {
		if !strings.Contains(tool.Description, s) {
			t.Errorf("description lacks %q", s)
		}
	}
	if _, ok := tool.InputSchema.Properties["min_order_count"]; ok {
		t.Error("min_order_count still declared")
	}
}

func TestCadence(t *testing.T) {
	const today = "2026-12-30"
	for name, tc := range map[string]struct {
		dates           []string
		interval, since int
		due             bool
	}{
		"one date":             {[]string{"2026-12-20"}, 0, 10, false},
		"two dates":            {[]string{"2026-12-10", "2026-12-20"}, 0, 10, false},
		"same day duplicates":  {[]string{"2026-12-10", "2026-12-20", "2026-12-20", "2026-12-10"}, 0, 10, false},
		"duplicates ignored":   {[]string{"2026-12-01", "2026-12-11", "2026-12-11", "2026-12-21"}, 10, 9, false},
		"even number of gaps":  {[]string{"2026-12-01", "2026-12-05", "2026-12-15"}, 7, 15, true},
		"half rounds up":       {[]string{"2026-12-01", "2026-12-05", "2026-12-10"}, 5, 20, false},
		"odd number of gaps":   {[]string{"2026-11-01", "2026-11-03", "2026-11-13", "2026-12-23"}, 10, 7, false},
		"unsorted":             {[]string{"2026-12-23", "2026-11-03", "2026-12-03", "2026-11-13"}, 20, 7, false},
		"future date":          {[]string{"2026-12-13", "2026-12-23", "2027-01-02"}, 10, 0, false},
		"today":                {[]string{"2026-12-28", "2026-12-29", "2026-12-30"}, 1, 0, false},
		"one day short":        {[]string{"2026-12-01", "2026-12-11", "2026-12-21"}, 10, 9, false},
		"exactly the interval": {[]string{"2026-11-30", "2026-12-10", "2026-12-20"}, 10, 10, true},
		"three intervals":      {[]string{"2026-11-10", "2026-11-20", "2026-11-30"}, 10, 30, true},
		"over three intervals": {[]string{"2026-11-09", "2026-11-19", "2026-11-29"}, 10, 31, false},
		"across a DST change":  {[]string{"2026-03-28", "2026-03-29", "2026-03-30"}, 1, 275, false},
	} {
		dates := slices.Clone(tc.dates)
		interval, since, due := cadence(dates, today)
		if interval != tc.interval || since != tc.since || due != tc.due {
			t.Errorf("%s: got %d, %d, %v, want %d, %d, %v", name, interval, since, due, tc.interval, tc.since, tc.due)
		}
		if !slices.Equal(dates, tc.dates) {
			t.Errorf("%s: input changed to %v", name, dates)
		}
	}
}

// dueShop has a receipt for every product on each of the days ago it was bought.
func dueShop(today time.Time, bought map[string][]int) *fakeShop {
	f := &fakeShop{}
	for name, days := range bought {
		for _, d := range days {
			date := today.AddDate(0, 0, -d).Format(time.DateOnly)
			f.receipts = append(f.receipts, fakeReceipt{id: fmt.Sprintf("r%d", len(f.receipts)), date: date, lines: []fakeLine{{0, name}}})
		}
	}
	slices.SortStableFunc(f.receipts, func(a, b fakeReceipt) int { return strings.Compare(b.date, a.date) })
	return f
}

func TestFrequentDueOnly(t *testing.T) {
	f := dueShop(time.Now().In(amsterdam()), map[string][]int{
		"LATE":    {40, 30, 20},         // 2 times its interval
		"ON TIME": {30, 20, 10},         // 1 time
		"ALSO":    {15, 10, 5},          // 1 time
		"EARLY":   {25, 15, 5},          // not due
		"STOPPED": {64, 54, 44},         // over 3 times
		"UNKNOWN": {50, 40},             // too few dates
		"OFTEN":   {24, 22, 20, 18, 6},  // 3 times, 5 purchases
		"RARELY":  {80, 60, 40, 30, 30}, // min_count counts receipts
	})
	s, _ := ordersAH(t, f.handle)
	names := func(args map[string]any) (out []string) {
		text, isErr := callTool(t, s, "ah_get_frequent_items", args)
		if isErr {
			t.Fatal(text)
		}
		for _, p := range decode[frequentResult](t, text).Products {
			out = append(out, p.ProductName)
		}
		return out
	}
	for name, tc := range map[string]struct {
		args map[string]any
		want []string
	}{
		"due only":        {map[string]any{"due_only": true}, []string{"OFTEN", "LATE", "RARELY", "ALSO", "ON TIME"}},
		"string":          {map[string]any{"due_only": "true"}, []string{"OFTEN", "LATE", "RARELY", "ALSO", "ON TIME"}},
		"limit after":     {map[string]any{"due_only": true, "limit": 2}, []string{"OFTEN", "LATE"}},
		"min_count first": {map[string]any{"due_only": true, "min_count": 4}, []string{"OFTEN", "RARELY"}},
	} {
		if got := names(tc.args); !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %v, want %v", name, got, tc.want)
		}
	}
	want := []string{"OFTEN", "RARELY", "ALSO", "EARLY", "ON TIME", "LATE", "STOPPED"}
	if got := names(map[string]any{"due_only": false}); !slices.Equal(got, want) {
		t.Errorf("without due_only: got %v, want %v", got, want)
	}
}

func TestFrequentDueOnlyOrderAfterNameLookup(t *testing.T) {
	f := &fakeShop{pos: map[int]int{111: 1, 222: 2}, titles: map[int]string{1: "Zout", 2: "Appel"}}
	for i, date := range []string{"2026-12-20", "2026-12-10", "2026-11-30"} {
		f.receipts = append(f.receipts, fakeReceipt{id: fmt.Sprintf("r%d", i), date: date, lines: []fakeLine{{111, "A"}, {222, "B"}}})
	}
	p := defaultParams()
	p.dueOnly = true
	res, _ := mustCollect(t, f, p)
	if len(res.Products) != 2 || res.Products[0].ProductName != "Appel" {
		t.Errorf("got %+v", res.Products)
	}
}

func TestFrequentCadenceFields(t *testing.T) {
	f := dueShop(testToday, map[string][]int{"KNOWN": {15, 10, 5}, "UNKNOWN": {5, 5}})
	res, _ := mustCollect(t, f, defaultParams())
	got := map[string]string{}
	for _, p := range res.Products {
		b, _ := json.Marshal(p)
		got[p.ProductName] = string(b)
	}
	if !strings.Contains(got["KNOWN"], `"interval_days":5,"days_since_last":5,"due":true`) {
		t.Errorf("known: %s", got["KNOWN"])
	}
	if s := got["UNKNOWN"]; strings.Contains(s, "interval_days") || strings.Contains(s, `"due"`) || !strings.Contains(s, `"days_since_last":5`) {
		t.Errorf("unknown: %s", s)
	}
}

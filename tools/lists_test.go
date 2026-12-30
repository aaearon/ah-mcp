package tools

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	appie "github.com/gwillem/appie-go"
	"github.com/mark3labs/mcp-go/server"
)

// fakeAHLists is fakeAH for product and basket tools. Recorded paths include the query string.
func fakeAHLists(t *testing.T, handle func(r recordedRequest) (int, string)) (*server.MCPServer, *[]recordedRequest) {
	t.Helper()
	GlobalCache.Invalidate("")
	t.Cleanup(func() { GlobalCache.Invalidate("") })
	var reqs []recordedRequest
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		rec := recordedRequest{r.Method, r.URL.RequestURI(), string(body)}
		reqs = append(reqs, rec)
		status, resp := handle(rec)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, resp)
	}))
	t.Cleanup(ts.Close)
	client := appie.New(appie.WithBaseURL(ts.URL))
	deps := Deps{
		GetClient:       func() (*appie.Client, error) { return client, nil },
		IsAuthenticated: func() bool { return true },
		RefreshIfNeeded: func(context.Context) error { return nil },
	}
	s := server.NewMCPServer("test", "test")
	RegisterProductTools(s, deps)
	RegisterBasketTools(s, deps)
	return s, &reqs
}

const bonusMetadataJSON = `{"periods":[
 {"bonusStartDate":"2000-01-03","bonusEndDate":"2000-01-09","tabs":[{"urlMetadataList":[
  {"bonusType":"NATIONAL","description":"Zuivel"},{"bonusType":"NATIONAL","description":"Vlees"}]}]},
 {"bonusStartDate":"2099-01-05","bonusEndDate":"2099-01-11","tabs":[{"urlMetadataList":[
  {"bonusType":"NATIONAL","description":"Zuivel"},{"bonusType":"NATIONAL","description":"Vlees"}]}]}]}`

func bonusSectionJSON(id int, title string) string {
	b, _ := json.Marshal(map[string]any{"bonusGroupOrProducts": []any{
		map[string]any{"product": map[string]any{"webshopId": id, "title": title, "isBonus": true, "currentPrice": 1.0}},
	}})
	return string(b)
}

// bonusHandler serves the bonus endpoints; the categories named in failing answer 500.
func bonusHandler(failing ...string) func(recordedRequest) (int, string) {
	return func(r recordedRequest) (int, string) {
		if strings.Contains(r.Path, "/metadata") {
			return 200, bonusMetadataJSON
		}
		if strings.Contains(r.Path, "/section/spotlight") {
			return 200, bonusSectionJSON(99, "Spotlight")
		}
		for _, f := range failing {
			if strings.Contains(r.Path, "category="+f) {
				return 500, `{}`
			}
		}
		if strings.Contains(r.Path, "category=Vlees") {
			return 200, bonusSectionJSON(2, "Kip")
		}
		return 200, bonusSectionJSON(1, "Melk")
	}
}

func bonusTitles(t *testing.T, s *server.MCPServer, args map[string]any) []string {
	t.Helper()
	text, isErr := callTool(t, s, "ah_get_bonus_offers", args)
	if isErr {
		t.Fatal(text)
	}
	var got []struct {
		Title string `json:"title"`
	}
	if err := json.Unmarshal([]byte(text), &got); err != nil {
		t.Fatal(err)
	}
	var titles []string
	for _, g := range got {
		titles = append(titles, g.Title)
	}
	return titles
}

func TestBonusOffersKeepsWorkingCategories(t *testing.T) {
	for _, week := range []string{"current", "next"} {
		s, _ := fakeAHLists(t, bonusHandler("Vlees"))
		got := bonusTitles(t, s, map[string]any{"week": week})
		if strings.Join(got, ",") != "Melk" {
			t.Errorf("week=%s: got %v, want [Melk]", week, got)
		}
	}
}

func TestBonusOffersSpotlightWhenEveryCategoryFails(t *testing.T) {
	s, _ := fakeAHLists(t, bonusHandler("Zuivel", "Vlees"))
	if got := bonusTitles(t, s, nil); strings.Join(got, ",") != "Spotlight" {
		t.Errorf("got %v, want [Spotlight]", got)
	}
}

func TestNextWeekBonusErrorsWhenEveryCategoryFails(t *testing.T) {
	s, _ := fakeAHLists(t, bonusHandler("Zuivel", "Vlees"))
	if text, isErr := callTool(t, s, "ah_get_bonus_offers", map[string]any{"week": "next"}); !isErr {
		t.Errorf("want error, got %s", text)
	}
}

func TestNextWeekBonusCachesOnlyCompleteResults(t *testing.T) {
	for _, tc := range []struct {
		failing []string
		cached  bool
	}{{nil, true}, {[]string{"Vlees"}, false}} {
		s, reqs := fakeAHLists(t, bonusHandler(tc.failing...))
		bonusTitles(t, s, map[string]any{"week": "next"})
		n := len(*reqs)
		bonusTitles(t, s, map[string]any{"week": "next"})
		if got := len(*reqs) == n; got != tc.cached {
			t.Errorf("failing=%v: cached=%v, want %v", tc.failing, got, tc.cached)
		}
	}
}

func TestBonusBoxEndpoints(t *testing.T) {
	const empty = `{"sectionType":"EMPTY","bonusGroupOrProducts":[]}`
	full := func(name string) string {
		return `{"sectionType":"` + name + `","bonusGroupOrProducts":[{"product":{"webshopId":1}}]}`
	}
	type reply struct {
		status int
		body   string
	}
	fail := reply{500, `{}`}
	for _, tc := range []struct {
		name    string
		v1, v2  reply
		want    string
		wantErr bool
	}{
		{"v1 content", reply{200, full("V1")}, reply{200, full("V2")}, `"V1"`, false},
		{"v1 empty", reply{200, empty}, reply{200, full("V2")}, `"V2"`, false},
		{"v1 fails", fail, reply{200, full("V2")}, `"V2"`, false},
		{"both empty", reply{200, empty}, reply{200, empty}, `"EMPTY"`, false},
		{"only v1 succeeds", reply{200, empty}, fail, `"EMPTY"`, false},
		{"only v2 succeeds", fail, reply{200, empty}, `"EMPTY"`, false},
		{"both fail", fail, reply{502, `{}`}, "502", true},
	} {
		s, reqs := fakeAHLists(t, func(r recordedRequest) (int, string) {
			if strings.HasPrefix(r.Path, "/mobile-services/bonuspage/v1/personal?bonusStartDate=2027-01-04") {
				return tc.v1.status, tc.v1.body
			}
			if strings.HasPrefix(r.Path, "/mobile-services/bonuspage/v2/section/personal?") {
				return tc.v2.status, tc.v2.body
			}
			return 404, `{}`
		})
		text, isErr := callTool(t, s, "ah_get_bonus_box", map[string]any{"date": "2027-01-04"})
		if isErr != tc.wantErr || !strings.Contains(text, tc.want) {
			t.Errorf("%s: isErr=%v text=%s", tc.name, isErr, text)
		}
		if tc.name == "v1 content" && len(*reqs) != 1 {
			t.Errorf("%s: got %d requests, want 1", tc.name, len(*reqs))
		}
	}
}

// favoriteListHandler serves list L1 with products 11 and 22.
func favoriteListHandler(r recordedRequest) (int, string) {
	switch {
	case strings.Contains(r.Body, "favoriteListProductsDeleteV2"):
		return 200, `{"data":{"favoriteListProductsDeleteV2":{"status":"SUCCESS"}}}`
	case r.Path == "/graphql":
		return 200, `{"data":{"favoriteListV2":[{"id":"L1","items":[
		 {"id":"a","productId":11,"quantity":2},{"id":"b","productId":22,"quantity":1}]}]}}`
	case strings.Contains(r.Path, "/product/search/v2/products"):
		return 200, `[{"webshopId":11,"title":"Melk"}]`
	case r.Method == "GET":
		return 200, `{"id":7,"state":"NEW"}`
	default:
		return 200, `{}`
	}
}

func TestFavoriteListToOrder(t *testing.T) {
	s, reqs := fakeAHLists(t, favoriteListHandler)
	if text, isErr := callTool(t, s, "ah_favorite_list_to_order", map[string]any{"list_id": "L1"}); isErr {
		t.Fatal(text)
	}
	if !slices.ContainsFunc(*reqs, func(r recordedRequest) bool { return strings.Contains(r.Path, "/order/v1/summaries/active") }) {
		t.Error("the active order was not read")
	}
	req, items := lastWrite(t, *reqs)
	quantities := map[int]int{}
	for _, it := range items {
		quantities[it.ProductID] = it.Quantity
	}
	if !strings.Contains(req.Path, "/order/") || len(items) != 2 || quantities[11] != 2 {
		t.Errorf("wrote %s %+v", req.Path, items)
	}
	if _, isErr := callTool(t, s, "ah_favorite_list_to_order", nil); !isErr {
		t.Error("want error without list_id")
	}
}

func TestFavoriteListToOrderNeedsProducts(t *testing.T) {
	s, reqs := fakeAHLists(t, func(recordedRequest) (int, string) {
		return 200, `{"data":{"favoriteListV2":[{"id":"L1","items":[]}]}}`
	})
	if text, isErr := callTool(t, s, "ah_favorite_list_to_order", map[string]any{"list_id": "L1"}); !isErr || len(*reqs) != 1 {
		t.Errorf("empty list: got %q after %d requests", text, len(*reqs))
	}
}

func TestClearFavoriteList(t *testing.T) {
	s, reqs := fakeAHLists(t, favoriteListHandler)
	for _, args := range []map[string]any{{"list_id": "L1"}, {"confirm": "yes"}} {
		if _, isErr := callTool(t, s, "ah_clear_favorite_list", args); !isErr {
			t.Errorf("%v: want error", args)
		}
	}
	if len(*reqs) != 0 {
		t.Fatalf("requests sent without confirmation: %+v", *reqs)
	}
	if text, isErr := callTool(t, s, "ah_clear_favorite_list", map[string]any{"list_id": "L1", "confirm": "yes"}); isErr {
		t.Fatal(text)
	}
	last := (*reqs)[len(*reqs)-1]
	if !strings.Contains(last.Body, "favoriteListProductsDeleteV2") || !strings.Contains(last.Body, `["a","b"]`) {
		t.Errorf("last request %s", last.Body)
	}
}

func TestShoppingListItemsHaveNames(t *testing.T) {
	for _, lookupFails := range []bool{false, true} {
		s, _ := fakeAHLists(t, func(r recordedRequest) (int, string) {
			if lookupFails && strings.Contains(r.Path, "/product/search/") {
				return 500, `{}`
			}
			return favoriteListHandler(r)
		})
		text, isErr := callTool(t, s, "ah_get_shopping_list_items", map[string]any{"list_id": "L1"})
		if isErr {
			t.Fatal(text)
		}
		var got []map[string]any
		if err := json.Unmarshal([]byte(text), &got); err != nil {
			t.Fatal(err)
		}
		if len(got) != 2 {
			t.Fatalf("got %v", got)
		}
		var want any = "Melk"
		if lookupFails {
			want = nil
		}
		if got[0]["name"] != want || got[1]["name"] != nil {
			t.Errorf("lookupFails=%v: got %v", lookupFails, got)
		}
	}
}

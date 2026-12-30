package tools

import (
	"encoding/json"
	"strings"
	"testing"
)

type searchResult struct {
	Query    string        `json:"query"`
	Products []productItem `json:"products"`
	Error    string        `json:"error"`
}

func TestSearchProducts(t *testing.T) {
	GlobalCache.Invalidate("")
	s, reqs := fakeAHLists(t, func(r recordedRequest) (int, string) {
		if strings.Contains(r.Path, "query=stuk") {
			return 500, `{}`
		}
		return 200, `{"products":[{"webshopId":1,"title":"Kaas","priceBeforeBonus":5,"currentPrice":4,"isBonus":true,"bonusMechanism":"20%","images":[{"url":"https://ah/kaas.jpg"}]},
		 {"webshopId":2,"title":"Melk","priceBeforeBonus":1.5}],"page":{"totalElements":2}}`
	})
	search := func(args map[string]any) ([]searchResult, bool) {
		t.Helper()
		text, isErr := callTool(t, s, "ah_search_products", args)
		var got []searchResult
		if err := json.Unmarshal([]byte(text), &got); err != nil && !isErr {
			t.Fatalf("%v: %s", err, text)
		}
		return got, isErr
	}

	got, isErr := search(map[string]any{"queries": []any{"kaas", "stuk"}})
	if isErr || len(got) != 2 || got[0].Query != "kaas" || got[1].Error == "" {
		t.Fatalf("one failing query must not hide the other: %+v", got)
	}
	if p := got[0].Products; len(p) != 2 || p[0].Price != 5 || p[0].BonusPrice != 4 || p[1].Price != 1.5 || p[1].IsBonus {
		t.Errorf("got %+v", p)
	}

	if text, _ := callTool(t, s, "ah_search_products", map[string]any{"queries": []any{"kaas"}}); strings.Contains(text, "kaas.jpg") {
		t.Errorf("a list must not spend tokens on image URLs: %s", text)
	}

	// A search for bonus products must not come from the cache of the general one.
	n := len(*reqs)
	if _, isErr := search(map[string]any{"queries": `["kaas"]`, "bonus": "true"}); isErr || len(*reqs) != n+1 {
		t.Errorf("%d new requests, want 1", len(*reqs)-n)
	}
	if _, isErr := search(map[string]any{"queries": []any{"kaas"}}); isErr || len(*reqs) != n+1 {
		t.Error("a repeated search was not cached")
	}
	if got, isErr := search(map[string]any{"query": "kaas"}); isErr || len(got) != 1 {
		t.Errorf("the old query argument: %+v", got)
	}
	for _, args := range []map[string]any{nil, {"queries": []any{}}, {"queries": []any{"stuk"}}, {"queries": strings.Split("abcdefghijk", "")}} {
		if _, isErr := search(args); !isErr {
			t.Errorf("%v: want an error", args)
		}
	}
}

func TestGetProducts(t *testing.T) {
	GlobalCache.Invalidate("")
	s, reqs := fakeAHLists(t, func(r recordedRequest) (int, string) {
		if strings.Contains(r.Body, `"productId":2`) {
			return 200, `{"data":{"product":null}}`
		}
		if strings.Contains(r.Body, "tradeItem") {
			return 200, `{"data":{"product":{"tradeItem":{"nutritions":[{"nutrients":[{"type":"FAT","name":"Vet","value":"3 g"}]}]}}}}`
		}
		return 200, `{"data":{"product":{"id":1,"title":"Melk","priceV2":{"now":{"amount":1},"was":{"amount":2},"discount":{"description":"1+1"}},"imagePack":[{"large":{"url":"https://ah/melk.jpg"}}],"availability":{"online":{"status":"AVAILABLE"}}}}}`
	})
	text, isErr := callTool(t, s, "ah_get_products", map[string]any{"product_ids": "[1, 2]"})
	var got []map[string]any
	if err := json.Unmarshal([]byte(text), &got); err != nil || isErr {
		t.Fatalf("%v: %s", err, text)
	}
	if len(got) != 2 || got[0]["price"] != 2.0 || got[0]["bonus_price"] != 1.0 || got[1]["id"] != 2.0 || got[1]["error"] == nil {
		t.Errorf("got %s", text)
	}
	if got[0]["image_url"] != "https://ah/melk.jpg" {
		t.Errorf("no image: %s", text)
	}
	if strings.Contains(text, "nutritional_info") {
		t.Errorf("nutrition was not asked: %s", text)
	}
	n := len(*reqs)
	text, _ = callTool(t, s, "ah_get_products", map[string]any{"product_ids": []any{1.0}, "include_nutritional_info": true})
	if !strings.Contains(text, "Vet") || len(*reqs) == n {
		t.Errorf("the cached product without nutrition was used: %s", text)
	}
	if _, isErr := callTool(t, s, "ah_get_products", map[string]any{"product_ids": []any{2.0}}); !isErr {
		t.Error("only unknown products: want an error")
	}
}

package tools

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestLastChanceStoreErrors(t *testing.T) {
	const boom = `{"errors":[{"message":"boom"}]}`
	for name, tc := range map[string]struct {
		member, stores string
		args           map[string]any
		want           []string
	}{
		"member fails":      {boom, `{}`, nil, []string{"boom", "postal_code"}},
		"no address":        {`{"data":{"member":{}}}`, `{}`, nil, []string{"No address known", "postal_code", "ah_search_stores"}},
		"search fails":      {`{}`, boom, map[string]any{"postal_code": "1011AB"}, []string{"boom", "1011AB", "store_id"}},
		"no store near":     {`{}`, `{"data":{"storesSearch":{"result":[]}}}`, map[string]any{"postal_code": "1011AB"}, []string{"No AH store found near 1011AB", "postal_code"}},
		"no store near own": {`{"data":{"member":{"address":{"postalCode":"9999ZZ"}}}}`, `{"data":{"storesSearch":{"result":[]}}}`, nil, []string{"No AH store found near 9999ZZ"}},
	} {
		s, _ := fakeAH(t, func(r recordedRequest) (int, string) {
			if strings.Contains(r.Body, "storesSearch") {
				return 200, tc.stores
			}
			return 200, tc.member
		})
		text, isErr := callTool(t, s, "ah_get_last_chance_items", tc.args)
		for _, want := range tc.want {
			if !isErr || !strings.Contains(text, want) {
				t.Errorf("%s: got isError=%v %q, want %q", name, isErr, text, want)
			}
		}
	}
}

func TestLastChanceLimit(t *testing.T) {
	bargains := strings.TrimSuffix(strings.Repeat(`{"product":{"id":1}},`, 120), ",")
	s, _ := fakeAH(t, func(recordedRequest) (int, string) {
		return 200, fmt.Sprintf(`{"data":{"bargainItems":[%s]}}`, bargains)
	})
	for limit, want := range map[int]int{0: 1, 500: 100} {
		text, isErr := callTool(t, s, "ah_get_last_chance_items", map[string]any{"store_id": 5, "limit": limit})
		var got []any
		if err := json.Unmarshal([]byte(text), &got); err != nil || isErr || len(got) != want {
			t.Errorf("limit %d: got %d items, want %d (%v)", limit, len(got), want, err)
		}
	}
}

func TestDescriptionsStoresAndLimits(t *testing.T) {
	s, _ := fakeAH(t, shoppingListHandler)
	for tool, most := range map[string]string{
		"ah_get_last_chance_items": "max 100",
		"ah_get_receipts":          "max 100",
		"ah_get_orders":            "max 100",
		"ah_get_previously_bought": "max 100",
		"ah_search_recipes":        "max 30",
	} {
		limit, _ := s.GetTool(tool).Tool.InputSchema.Properties["limit"].(map[string]any)
		if d, _ := limit["description"].(string); !strings.Contains(d, most) {
			t.Errorf("%s: limit %q, want %q", tool, d, most)
		}
	}
	tool := s.GetTool("ah_get_last_chance_items").Tool
	if !strings.Contains(tool.Description, "ah_search_stores") || !strings.Contains(tool.Description, "own address") {
		t.Error(tool.Description)
	}
	store, _ := tool.InputSchema.Properties["store_id"].(map[string]any)
	if d, _ := store["description"].(string); strings.Contains(d, "Required") {
		t.Error(d)
	}
}

package tools

import (
	"encoding/json"
	"strings"
	"testing"
)

const (
	checkTool  = "ah_check_shopping_list_items"
	removeTool = "ah_remove_from_shopping_list"
)

type sentItem struct {
	patchItem
	StrikeThrough *bool `json:"strikeThrough"`
}

// sentItems decodes the single PATCH in reqs, or returns nil if nothing was written.
func sentItems(t *testing.T, reqs []recordedRequest) []sentItem {
	t.Helper()
	var writes []recordedRequest
	for _, r := range reqs {
		if r.Method != "GET" {
			writes = append(writes, r)
		}
	}
	if len(writes) == 0 {
		return nil
	}
	if len(writes) != 1 || writes[0].Method != "PATCH" || !strings.HasSuffix(writes[0].Path, "/shoppinglist/v2/items") {
		t.Fatalf("want one PATCH of the shopping list, got %+v", writes)
	}
	var body struct {
		Items []sentItem `json:"items"`
	}
	if err := json.Unmarshal([]byte(writes[0].Body), &body); err != nil {
		t.Fatal(err)
	}
	return body.Items
}

func TestCheckShoppingListItems(t *testing.T) {
	melk := patchItem{ProductID: 11, Description: "Melk", Quantity: 2, Type: "SHOPPABLE", OriginCode: "PRD"}
	kaas := patchItem{ProductID: 22, Description: "Kaas", Quantity: 1, Type: "SHOPPABLE", OriginCode: "PRD"}
	bloemen := patchItem{Description: "verse bloemen", Quantity: 1, Type: "SHOPPABLE", OriginCode: "PRD"}
	for _, tc := range []struct {
		name   string
		args   map[string]any
		want   []patchItem
		strike bool
		text   []string
	}{
		{"native arrays, checked by default",
			map[string]any{"product_ids": []any{float64(11)}, "names": []any{"Verse Bloemen"}},
			[]patchItem{melk, bloemen}, true, []string{"Ticked off", "Melk", "verse bloemen"}},
		{"JSON strings",
			map[string]any{"product_ids": "[11]", "names": `["verse bloemen"]`},
			[]patchItem{melk, bloemen}, true, []string{"Ticked off"}},
		{"untick",
			map[string]any{"product_ids": []any{float64(22)}, "checked": false},
			[]patchItem{kaas}, false, []string{"Put back", "Kaas"}},
		{"untick with a string boolean",
			map[string]any{"product_ids": "[22]", "checked": "false"},
			[]patchItem{kaas}, false, []string{"Put back", "Kaas"}},
		{"some missing",
			map[string]any{"product_ids": "[11,99]", "names": `["wijn"]`},
			[]patchItem{melk}, true, []string{"Melk", "Not on the list", "product 99", "wijn"}},
		{"already ticked items are not sent",
			map[string]any{"product_ids": "[11,22]"},
			[]patchItem{melk}, true, []string{"Ticked off: Melk", "Already ticked off: Kaas"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, reqs := fakeAH(t, shoppingListHandler)
			text, isErr := callTool(t, s, checkTool, tc.args)
			if isErr {
				t.Fatal(text)
			}
			for _, want := range tc.text {
				if !strings.Contains(text, want) {
					t.Errorf("result %q does not mention %q", text, want)
				}
			}
			got := sentItems(t, *reqs)
			if len(got) != len(tc.want) {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
			for i, it := range got {
				if it.patchItem != tc.want[i] || it.StrikeThrough == nil || *it.StrikeThrough != tc.strike {
					t.Errorf("item %d: got %+v, want %+v strikeThrough=%v", i, it, tc.want[i], tc.strike)
				}
			}
		})
	}
}

func TestCheckShoppingListItemsSendsNothing(t *testing.T) {
	for _, tc := range []struct {
		name    string
		args    map[string]any
		isError bool
		text    string
	}{
		{"no ids or names", nil, true, "at least one"},
		{"empty arrays", map[string]any{"product_ids": []any{}, "names": "[]"}, true, "at least one"},
		{"bad JSON", map[string]any{"product_ids": "11"}, true, "JSON array"},
		{"none match", map[string]any{"product_ids": "[99]", "names": `["wijn"]`}, true, "product 99, wijn"},
		{"id 0 is not a free-text item", map[string]any{"product_ids": "[0]"}, true, "product 0"},
		{"names do not match products", map[string]any{"names": `["Melk"]`}, true, "Melk"},
		{"already ticked off", map[string]any{"product_ids": "[22]"}, false, "Already ticked off: Kaas"},
		{"already on the list", map[string]any{"product_ids": "[11]", "checked": false}, false, "Already on the list: Melk"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, reqs := fakeAH(t, func(r recordedRequest) (int, string) {
				// A product item with a description, which names must not match.
				if r.Method == "GET" {
					return 200, strings.Replace(shoppingListJSON, `"quantity":2,`, `"quantity":2,"description":"Melk",`, 1)
				}
				return 200, `{}`
			})
			text, isErr := callTool(t, s, checkTool, tc.args)
			if isErr != tc.isError || !strings.Contains(text, tc.text) {
				t.Errorf("got isError=%v %q, want isError=%v mentioning %q", isErr, text, tc.isError, tc.text)
			}
			if got := sentItems(t, *reqs); got != nil {
				t.Errorf("sent %+v", got)
			}
		})
	}
}

func TestRemoveFromShoppingListReportsWhatWasRemoved(t *testing.T) {
	s, reqs := fakeAH(t, shoppingListHandler)
	text, isErr := callTool(t, s, removeTool, map[string]any{"product_ids": "[11,99]", "names": `["Verse bloemen","wijn"]`})
	if isErr {
		t.Fatal(text)
	}
	if want := "Removed from shopping list: Melk, verse bloemen. Not on the list: product 99, wijn."; text != want {
		t.Errorf("got %q, want %q", text, want)
	}
	if got := sentItems(t, *reqs); len(got) != 2 {
		t.Errorf("got %+v, want 2 items", got)
	}

	s, reqs = fakeAH(t, shoppingListHandler)
	text, isErr = callTool(t, s, removeTool, map[string]any{"product_ids": "[99]"})
	if !isErr || !strings.Contains(text, "product 99") || sentItems(t, *reqs) != nil {
		t.Errorf("got isError=%v %q, want an error naming product 99 and no write", isErr, text)
	}
}

func TestShoppingListInOrderMode(t *testing.T) {
	const orderMode = `{"code":"ERROR","message":"Server in order mode"}`
	for _, failing := range []string{"GET", "PATCH"} {
		for tool, args := range map[string]map[string]any{
			checkTool:                           {"product_ids": "[11]"},
			removeTool:                          {"product_ids": "[11]"},
			"ah_clear_shopping_list":            {"confirm": "yes"},
			"ah_add_to_shopping_list":           {"items": `[{"product_id":11,"quantity":1}]`},
			"ah_add_free_text_to_shopping_list": {"name": "wijn"},
			"ah_get_shopping_list":              nil,
			"ah_shopping_list_to_order":         nil,
		} {
			noPatch := tool == "ah_get_shopping_list" || tool == "ah_shopping_list_to_order"
			// Free text is added without reading the list first.
			if failing == "PATCH" && noPatch || failing == "GET" && tool == "ah_add_free_text_to_shopping_list" {
				continue
			}
			s, _ := fakeAH(t, func(r recordedRequest) (int, string) {
				if r.Method == failing {
					return 400, orderMode
				}
				return shoppingListHandler(r)
			})
			text, isErr := callTool(t, s, tool, args)
			for _, want := range []string{"part of the active order", "ah_get_cart", "ah_update_cart_item", "ah_update_cart_items"} {
				if !isErr || !strings.Contains(text, want) {
					t.Errorf("%s, failing %s: got isError=%v %q, want %q", tool, failing, isErr, text, want)
					break
				}
			}
		}
	}
}

func TestGetShoppingListOutput(t *testing.T) {
	s, _ := fakeAH(t, func(recordedRequest) (int, string) {
		return 200, `{"items":[
		 {"listItemId":5,"position":1,"quantity":2,"strikedthrough":true,"description":"x","productDetails":{"product":{"webshopId":11,"title":"Melk"}}},
		 {"quantity":1,"description":"verse bloemen"}]}`
	})
	text, isErr := callTool(t, s, "ah_get_shopping_list", nil)
	if isErr {
		t.Fatal(text)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(text), &got); err != nil {
		t.Fatal(err)
	}
	gotJSON, _ := json.Marshal(got)
	want := `{"items":[{"checked":true,"item_id":5,"name":"Melk","position":1,"product_id":11,"quantity":2},{"name":"verse bloemen","position":0,"quantity":1}],"regular_total":0,"total":0,"total_is_estimate":false,"unpriced":1}`
	if string(gotJSON) != want {
		t.Errorf("got %s, want %s", gotJSON, want)
	}
}

func TestShoppingListToolSchemas(t *testing.T) {
	s, _ := fakeAH(t, shoppingListHandler)
	for tool, want := range map[string][4]bool{ // read-only, destructive, idempotent, open world
		checkTool:              {false, false, true, true},
		removeTool:             {false, true, true, true},
		"ah_get_shopping_list": {true, false, true, true},
	} {
		st := s.GetTool(tool)
		if st == nil {
			t.Fatalf("tool %s is not registered", tool)
		}
		a := st.Tool.Annotations
		for i, hint := range []*bool{a.ReadOnlyHint, a.DestructiveHint, a.IdempotentHint, a.OpenWorldHint} {
			if hint == nil || *hint != want[i] {
				t.Errorf("%s: hint %d is %v, want %v", tool, i, hint, want[i])
			}
		}
	}
	schema, err := json.Marshal(s.GetTool(checkTool).Tool.InputSchema.Properties)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"items":{"type":"integer"}`, `"items":{"type":"string"}`, `"type":"boolean"`, `"default":true`} {
		if !strings.Contains(string(schema), want) {
			t.Errorf("schema %s lacks %s", schema, want)
		}
	}
}

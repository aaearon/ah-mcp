package tools

import (
	"encoding/json"
	"strings"
	"testing"
)

// What AH returns for the main shopping list: no type or originCode.
const shoppingListJSON = `{"items":[
 {"quantity":2,"strikedthrough":false,"productDetails":{"product":{"webshopId":11,"title":"Melk"}}},
 {"quantity":1,"strikedthrough":true,"productDetails":{"product":{"webshopId":22,"title":"Kaas"}}},
 {"quantity":1,"strikedthrough":false,"description":"verse bloemen"}]}`

func shoppingListHandler(r recordedRequest) (int, string) {
	switch {
	case r.Method == "GET" && strings.HasSuffix(r.Path, "/shoppinglist/v2/items"):
		return 200, shoppingListJSON
	case r.Method == "GET":
		return 200, `{"id":1,"state":"NEW"}`
	default:
		return 200, `{}`
	}
}

type patchItem struct {
	ProductID   int    `json:"productId"`
	Description string `json:"description"`
	Quantity    int    `json:"quantity"`
	Type        string `json:"type"`
	OriginCode  string `json:"originCode"`
}

func lastWrite(t *testing.T, reqs []recordedRequest) (recordedRequest, []patchItem) {
	t.Helper()
	last := reqs[len(reqs)-1]
	if last.Method == "GET" {
		t.Fatalf("no write request was sent: %+v", reqs)
	}
	var body struct {
		Items []patchItem `json:"items"`
	}
	if err := json.Unmarshal([]byte(last.Body), &body); err != nil {
		t.Fatal(err)
	}
	return last, body.Items
}

func TestShoppingListRemovalSendsFieldsAHRequires(t *testing.T) {
	for _, tc := range []struct {
		tool string
		args map[string]any
		want int
	}{
		{"ah_remove_from_shopping_list", map[string]any{"product_ids": "[11]"}, 1},
		{"ah_remove_from_shopping_list", map[string]any{"names": `["Verse bloemen"]`}, 1},
		{"ah_clear_shopping_list", map[string]any{"confirm": "yes"}, 3},
	} {
		s, reqs := fakeAH(t, shoppingListHandler)
		if text, isErr := callTool(t, s, tc.tool, tc.args); isErr {
			t.Fatalf("%s: %s", tc.tool, text)
		}
		_, items := lastWrite(t, *reqs)
		if len(items) != tc.want {
			t.Fatalf("%s: got %d items, want %d", tc.tool, len(items), tc.want)
		}
		for _, it := range items {
			if it.Quantity != 0 || it.Type == "" || it.OriginCode == "" || it.Description == "" {
				t.Errorf("%s: AH rejects this item with 400: %+v", tc.tool, it)
			}
		}
	}
}

func TestShoppingListToOrderUsesMainListUncheckedProducts(t *testing.T) {
	cart := fakeCart{}
	s, _ := fakeAH(t, cart.over(shoppingListHandler))
	if text, isErr := callTool(t, s, "ah_shopping_list_to_order", nil); isErr {
		t.Fatal(text)
	}
	if len(cart.quantities) != 1 || cart.quantities[11] != 2 {
		t.Errorf("cart holds %v, want only product 11 x2", cart.quantities)
	}
}

func TestOrderHistoryNotModifiableAfterCutOff(t *testing.T) {
	s, _ := fakeAH(t, func(recordedRequest) (int, string) {
		return 200, `{"data":{"orderFulfillments":{"result":[{"orderId":7,"modifiable":true,"isAfterCutOff":true,
		 "delivery":{"status":"SUBMITTED","slot":{"date":"2027-01-02","timeDisplay":"08:00 - 10:00"}}}]}}}`
	})
	for _, tool := range []string{"ah_get_orders"} {
		text, isErr := callTool(t, s, tool, nil)
		if isErr {
			t.Fatal(text)
		}
		var got []struct {
			Status     string `json:"status"`
			TimeWindow string `json:"time_window"`
			Modifiable *bool  `json:"modifiable"`
		}
		if err := json.Unmarshal([]byte(text), &got); err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || got[0].Modifiable == nil || *got[0].Modifiable || got[0].Status != "SUBMITTED" || got[0].TimeWindow != "08:00 - 10:00" {
			t.Errorf("%s: got %+v", tool, got)
		}
	}
}

package tools

import (
	"strings"
	"testing"
)

func TestAddToShoppingListKeepsWhatIsThere(t *testing.T) {
	// The list has 2 of product 11, and 1 of product 22 ticked off.
	s, reqs := fakeAH(t, shoppingListHandler)
	text, isErr := callTool(t, s, "ah_add_to_shopping_list", map[string]any{
		"items": `[{"product_id":11,"quantity":1},{"product_id":22,"quantity":3},{"product_id":33,"quantity":1},{"product_id":33,"quantity":1}]`,
	})
	if isErr {
		t.Fatal(text)
	}
	got := map[int]int{}
	for _, r := range *reqs {
		if r.Method == "PATCH" {
			_, items := lastWrite(t, []recordedRequest{r})
			for _, it := range items {
				got[it.ProductID] = it.Quantity
			}
		}
	}
	if len(got) != 3 || got[11] != 3 || got[22] != 3 || got[33] != 2 {
		t.Errorf("AH sets quantities, so it must get the totals 11:3, 22:3, 33:2; got %v", got)
	}
}

func TestShoppingListNamesFreeText(t *testing.T) {
	s, _ := fakeAH(t, shoppingListHandler)
	if text, _ := callTool(t, s, "ah_get_shopping_list", nil); !strings.Contains(text, "verse bloemen") {
		t.Errorf("got %s", text)
	}
}

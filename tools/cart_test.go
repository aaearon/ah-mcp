package tools

import (
	"encoding/json"
	"strings"
	"testing"
)

// fakeCart keeps what is PUT in the order, on top of another handler. With ignore
// it answers OK and keeps nothing, as AH can do with a reopened order.
type fakeCart struct {
	quantities    map[int]int
	ignore        bool
	failReadAfter bool // the order cannot be read back after a write
	wrote         bool
}

func (f *fakeCart) over(next func(recordedRequest) (int, string)) func(recordedRequest) (int, string) {
	f.quantities = map[int]int{}
	return func(r recordedRequest) (int, string) {
		switch {
		case r.Method == "PUT" && strings.Contains(r.Path, "/order/v1/items"):
			var body struct {
				Items []patchItem `json:"items"`
			}
			if err := json.Unmarshal([]byte(r.Body), &body); err != nil {
				return 400, `{}`
			}
			f.wrote = true
			if !f.ignore {
				for _, it := range body.Items {
					f.quantities[it.ProductID] = it.Quantity
				}
			}
			return 200, `{}`
		case strings.Contains(r.Path, "/order/v1/summaries/active"):
			if f.wrote && f.failReadAfter {
				return 500, `{}`
			}
			products := []map[string]any{}
			for id, q := range f.quantities {
				products = append(products, map[string]any{"quantity": q, "product": map[string]any{"webshopId": id}})
			}
			b, _ := json.Marshal(map[string]any{"id": 7, "state": "NEW", "orderedProducts": products,
				"totalPrice": map[string]any{"priceTotalPayable": 12.5}})
			return 200, string(b)
		}
		return next(r)
	}
}

func TestListToOrderChecksTheCart(t *testing.T) {
	for _, tc := range []struct {
		tool    string
		args    map[string]any
		handler func(recordedRequest) (int, string)
		set     string
		ids     string
	}{
		{"ah_shopping_list_to_order", nil, shoppingListHandler, "1 product(s) set", "11"},
		{"ah_favorite_list_to_order", map[string]any{"list_id": "L1"}, favoriteListHandler, "2 product(s) set", "11, 22"},
	} {
		for _, c := range []struct {
			cart    fakeCart
			isError bool
			want    []string
		}{
			{fakeCart{}, false, []string{tc.set, "€12.50"}},
			{fakeCart{ignore: true}, true, []string{"not applied for product id(s) " + tc.ids + ".", "AH app"}},
			{fakeCart{failReadAfter: true}, false, []string{"could not be verified", "ah_get_cart"}},
		} {
			s, _ := fakeAH(t, c.cart.over(tc.handler))
			text, isErr := callTool(t, s, tc.tool, tc.args)
			for _, want := range c.want {
				if isErr != c.isError || !strings.Contains(text, want) {
					t.Errorf("%s: got isError=%v %q, want %q", tc.tool, isErr, text, want)
				}
			}
		}
	}
}

func TestCartCountsAProductOnce(t *testing.T) {
	cart := fakeCart{}
	s, _ := fakeAH(t, cart.over(shoppingListHandler))
	text, isErr := callTool(t, s, "ah_update_cart_items", map[string]any{
		"items": `[{"product_id":11,"quantity":1},{"product_id":11,"quantity":2}]`,
	})
	if isErr || !strings.Contains(text, "1 product(s) set") || cart.quantities[11] != 3 {
		t.Errorf("got isError=%v %q, cart %v", isErr, text, cart.quantities)
	}
}

func TestShoppingListToOrderSaysItReplacesQuantities(t *testing.T) {
	s, _ := fakeAH(t, shoppingListHandler)
	if d := s.GetTool("ah_shopping_list_to_order").Tool.Description; !strings.Contains(d, "replaces the cart quantity") {
		t.Error(d)
	}
}

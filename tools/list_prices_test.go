package tools

import (
	"encoding/json"
	"strings"
	"testing"

	appie "github.com/gwillem/appie-go"
)

func listProduct(id, quantity int, checked bool) mainListItem {
	it := mainListItem{Quantity: quantity, StrikedThrough: checked}
	it.ProductDetails.Product.WebshopID = id
	return it
}

func TestPriceShoppingList(t *testing.T) {
	plain := func(id int, price float64) appie.Product {
		return appie.Product{ID: id, UnitSize: "1 l", Price: appie.Price{Now: price}}
	}
	bonus := func(id int, was, now float64) appie.Product {
		return appie.Product{ID: id, IsBonus: true, BonusMechanism: "2+1 gratis", Price: appie.Price{Was: was, Now: now}}
	}
	freeText := mainListItem{Quantity: 1, Description: "bloemen"}

	for _, tc := range []struct {
		name     string
		items    []mainListItem
		products []appie.Product
		want     string
	}{
		{"empty list", nil, nil,
			`{"items":[],"total":0,"regular_total":0,"total_is_estimate":false,"unpriced":0}`},
		{"ticked items are priced but not counted",
			[]mainListItem{listProduct(1, 2, false), listProduct(2, 5, true)},
			[]appie.Product{plain(1, 1.5), bonus(2, 3, 2)},
			`{"items":[{"position":0,"name":"","product_id":1,"quantity":2,"unit":"1 l","price":1.5},` +
				`{"position":0,"name":"","product_id":2,"quantity":5,"checked":true,"price":3,"bonus_price":2,"is_bonus":true,"bonus_mechanism":"2+1 gratis"}],` +
				`"total":3,"regular_total":3,"total_is_estimate":false,"unpriced":0}`},
		{"free text and unknown product",
			[]mainListItem{freeText, listProduct(9, 1, false), listProduct(8, 1, true), {Quantity: 1, Description: "x", StrikedThrough: true}},
			nil,
			`{"items":[{"position":0,"name":"bloemen","quantity":1},{"position":0,"name":"","product_id":9,"quantity":1},` +
				`{"position":0,"name":"","product_id":8,"quantity":1,"checked":true},{"position":0,"name":"x","quantity":1,"checked":true}],` +
				`"total":0,"regular_total":0,"total_is_estimate":false,"unpriced":2}`},
		{"bonus",
			[]mainListItem{listProduct(1, 3, false), listProduct(2, 1, false)},
			[]appie.Product{bonus(1, 2.5, 2), plain(2, 1)},
			`{"items":[{"position":0,"name":"","product_id":1,"quantity":3,"price":2.5,"bonus_price":2,"is_bonus":true,"bonus_mechanism":"2+1 gratis"},` +
				`{"position":0,"name":"","product_id":2,"quantity":1,"unit":"1 l","price":1}],` +
				`"total":7,"regular_total":8.5,"total_is_estimate":true,"unpriced":0}`},
		{"zero bonus price",
			[]mainListItem{listProduct(1, 2, false)},
			[]appie.Product{bonus(1, 2.5, 0)},
			`{"items":[{"position":0,"name":"","product_id":1,"quantity":2,"price":2.5,"is_bonus":true,"bonus_mechanism":"2+1 gratis"}],` +
				`"total":5,"regular_total":5,"total_is_estimate":true,"unpriced":0}`},
		{"bonus price that appie filled in with the regular price",
			[]mainListItem{listProduct(1, 1, false)},
			[]appie.Product{bonus(1, 2.5, 2.5)},
			`{"items":[{"position":0,"name":"","product_id":1,"quantity":1,"price":2.5,"is_bonus":true,"bonus_mechanism":"2+1 gratis"}],` +
				`"total":2.5,"regular_total":2.5,"total_is_estimate":true,"unpriced":0}`},
		{"product without a price",
			[]mainListItem{listProduct(1, 2, false)},
			[]appie.Product{bonus(1, 0, 0)},
			`{"items":[{"position":0,"name":"","product_id":1,"quantity":2,"is_bonus":true,"bonus_mechanism":"2+1 gratis"}],` +
				`"total":0,"regular_total":0,"total_is_estimate":false,"unpriced":1}`},
		{"rounding",
			[]mainListItem{listProduct(1, 3, false), listProduct(2, 1, false)},
			[]appie.Product{plain(1, 0.1), plain(2, 0.2)},
			`{"items":[{"position":0,"name":"","product_id":1,"quantity":3,"unit":"1 l","price":0.1},` +
				`{"position":0,"name":"","product_id":2,"quantity":1,"unit":"1 l","price":0.2}],` +
				`"total":0.5,"regular_total":0.5,"total_is_estimate":false,"unpriced":0}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := json.Marshal(priceShoppingList(tc.items, tc.products))
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want {
				t.Errorf("got  %s\nwant %s", got, tc.want)
			}
		})
	}
}

func TestGetShoppingListPrices(t *testing.T) {
	const products = `[{"webshopId":11,"title":"Melk","salesUnitSize":"1 l","currentPrice":1,"priceBeforeBonus":1.29,"isBonus":true,"bonusMechanism":"2e halve prijs"},
	 {"webshopId":22,"title":"Kaas","currentPrice":5}]`
	for _, tc := range []struct {
		name   string
		status int
		want   []string
	}{
		{"priced", 200, []string{`"bonus_price":1,`, `"total":2,"regular_total":2.58,"total_is_estimate":true,"unpriced":1}`}},
		{"price request fails", 500, []string{`"name":"Melk"`, `"name":"Kaas"`, `"total":0,"regular_total":0,"total_is_estimate":false,"unpriced":2}`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, reqs := fakeAH(t, func(r recordedRequest) (int, string) {
				if strings.HasSuffix(r.Path, "/product/search/v2/products") {
					return tc.status, products
				}
				return shoppingListHandler(r)
			})
			text, isErr := callTool(t, s, "ah_get_shopping_list", nil)
			if isErr {
				t.Fatal(text)
			}
			for _, want := range tc.want {
				if !strings.Contains(text, want) {
					t.Errorf("got %s, want %s", text, want)
				}
			}
			if len(*reqs) != 2 {
				t.Errorf("got %+v, want the list and one product request", *reqs)
			}
		})
	}
}

func TestGetEmptyShoppingList(t *testing.T) {
	s, reqs := fakeAH(t, func(recordedRequest) (int, string) { return 200, `{"items":[]}` })
	text, isErr := callTool(t, s, "ah_get_shopping_list", nil)
	if want := `{"items":[],"total":0,"regular_total":0,"total_is_estimate":false,"unpriced":0}`; isErr || text != want {
		t.Errorf("got isError=%v %s, want %s", isErr, text, want)
	}
	if len(*reqs) != 1 {
		t.Errorf("got %+v, want no product request", *reqs)
	}
}

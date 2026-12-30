package tools

import (
	"encoding/json"
	"testing"
)

func TestAHPrice(t *testing.T) {
	for in, want := range map[string]struct {
		price, bonus float64
		isBonus      bool
		mechanism    string
	}{
		`null`: {},
		`{"now":{"amount":3},"was":{"amount":4}}`:                                  {price: 3},
		`{"now":{"amount":3},"discount":{"description":"1+1"}}`:                    {3, 3, true, "1+1"},
		`{"now":{"amount":3},"was":{"amount":4},"discount":{"description":"1+1"}}`: {4, 3, true, "1+1"},
		`{"now":null,"was":{"amount":4},"discount":{"description":"1+1"}}`:         {4, 0, true, "1+1"},
	} {
		var p *ahPrice
		if err := json.Unmarshal([]byte(in), &p); err != nil {
			t.Fatal(err)
		}
		price, bonus, isBonus, mechanism := p.prices()
		if price != want.price || bonus != want.bonus || isBonus != want.isBonus || mechanism != want.mechanism {
			t.Errorf("%s: got %v %v %v %q", in, price, bonus, isBonus, mechanism)
		}
	}
}

package tools

import (
	"strings"
	"testing"
)

const purchasesJSON = `{"data":{"productSearch":{"products":[
 {"id":582868,"title":"Arla Biologisch volle melk 1L 3-pack","brand":"Arla","category":"Zuivel, eieren/Volle melk","salesUnitSize":"3 stuks","priceV2":{"now":{"amount":5.18},"was":{"amount":6.57},"discount":{"description":"BONUS"}},"availability":{"isOrderable":true}},
 {"id":2,"title":"Kaas","priceV2":{"now":{"amount":3},"was":{"amount":3},"discount":null},"availability":{"isOrderable":false}},
 {"id":3,"title":"Oud","priceV2":null,"availability":null},
 {"id":4,"title":"Actie","priceV2":{"now":{"amount":2},"was":null,"discount":{"description":"2e halve prijs"}}}],
 "page":{"totalElements":120,"totalPages":3}}}}`

func TestPreviouslyBought(t *testing.T) {
	var vars map[string]any
	s := fakeGraphQL(t, RegisterPurchaseTools, func(r gqlRequest) string {
		if !strings.Contains(r.Query, "previouslyBought: true") {
			t.Errorf("query: %s", r.Query)
		}
		vars = r.Variables
		return purchasesJSON
	})
	text, isErr := callTool(t, s, "ah_get_previously_bought", nil)
	if isErr {
		t.Fatal(text)
	}
	assertJSON(t, vars, `{"query":"","size":50,"page":0}`)
	assertJSON(t, text, `{"total":120,"page":1,"total_pages":3,"products":[
	 {"id":582868,"title":"Arla Biologisch volle melk 1L 3-pack","brand":"Arla","category":"Zuivel, eieren/Volle melk","unit":"3 stuks","price":6.57,"bonus_price":5.18,"is_bonus":true,"bonus_mechanism":"BONUS","orderable":true},
	 {"id":2,"title":"Kaas","brand":"","category":"","unit":"","price":3,"is_bonus":false,"orderable":false},
	 {"id":3,"title":"Oud","brand":"","category":"","unit":"","price":0,"is_bonus":false,"orderable":false},
	 {"id":4,"title":"Actie","brand":"","category":"","unit":"","price":2,"bonus_price":2,"is_bonus":true,"bonus_mechanism":"2e halve prijs","orderable":false}]}`)
}

func TestPreviouslyBoughtParams(t *testing.T) {
	var vars map[string]any
	s := fakeGraphQL(t, RegisterPurchaseTools, func(r gqlRequest) string {
		vars = r.Variables
		return `{"data":{"productSearch":null}}`
	})
	for _, tc := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"limit": "500", "page": "3", "query": "melk"}, `{"query":"melk","size":100,"page":2}`},
		{map[string]any{"limit": "0", "page": "0"}, `{"query":"","size":1,"page":0}`},
	} {
		text, isErr := callTool(t, s, "ah_get_previously_bought", tc.args)
		if isErr {
			t.Fatal(text)
		}
		assertJSON(t, vars, tc.want)
		if !strings.Contains(text, `"products": []`) {
			t.Errorf("got %s", text)
		}
	}
}

func TestPreviouslyBoughtGraphQLError(t *testing.T) {
	s := fakeGraphQL(t, RegisterPurchaseTools, func(gqlRequest) string {
		return `{"errors":[{"message":"boom"}]}`
	})
	text, isErr := callTool(t, s, "ah_get_previously_bought", nil)
	if !isErr || !strings.Contains(text, "boom") {
		t.Errorf("got %q isErr=%v", text, isErr)
	}
}

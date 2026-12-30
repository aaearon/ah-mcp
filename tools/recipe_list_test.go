package tools

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	appie "github.com/gwillem/appie-go"
	"github.com/mark3labs/mcp-go/server"
)

const listRecipeJSON = `{"data":{"recipe":{"title":"Gehaktballen &amp; saus","ingredients":[
 {"id":1,"text":"400 g gehakt","name":{"singular":"half-om-halfgehakt","plural":null}},
 {"id":2,"text":"1 snufje zout en peper","name":{"singular":"zout en peper","plural":null}},
 {"id":3,"text":"50 g ongezouten boter","name":{"singular":"ongezouten boter","plural":null}},
 {"id":4,"text":"2 uien","name":{"singular":"ui","plural":"uien"}},
 {"id":5,"text":"1 el cr&egrave;me fra&icirc;che","name":{"singular":"crème fraîche","plural":null}},
 {"id":6,"text":"1 sjalot","name":{"singular":"sjalot","plural":"sjalotten"}},
 {"id":7,"text":"1 takje salie","name":{"singular":"salie","plural":null}}]}}}`

// Ui and sjalot share product 11 (already on the list twice), gehakt needs 2 packs.
const listSuggestionsJSON = `{"data":{"recipeProductSuggestionsV2":[
 {"optional":false,"ingredient":{"id":1,"name":"half-om-halfgehakt"},"productSuggestion":{"quantity":2,"product":{"id":100,"title":"AH Half-om-half gehakt","salesUnitSize":"300 g","priceV2":{"now":{"amount":3.5},"was":{"amount":4},"discount":{"description":"BONUS"}},"availability":{"isOrderable":true}}}},
 {"optional":true,"ingredient":{"id":2,"name":"zout en peper"},"productSuggestion":null},
 {"optional":false,"ingredient":{"id":3,"name":"ongezouten boter"},"productSuggestion":{"quantity":0,"product":{"id":300,"title":"AH Roomboter","salesUnitSize":"250 g","priceV2":{"now":{"amount":2.5},"was":null,"discount":null}}}},
 {"optional":false,"ingredient":{"id":4,"name":"ui"},"productSuggestion":{"quantity":1,"product":{"id":11,"title":"AH Uien","salesUnitSize":"1 kg","priceV2":{"now":{"amount":1.2}}}}},
 {"optional":false,"ingredient":{"id":5,"name":"crème fraîche"},"productSuggestion":null},
 {"optional":false,"ingredient":{"id":6,"name":"sjalot"},"productSuggestion":{"quantity":null,"product":{"id":11,"title":"AH Uien","salesUnitSize":"1 kg","priceV2":{"now":{"amount":1.2}}}}}]}}`

func fakeRecipeList(t *testing.T, recipe, suggestions string) (*server.MCPServer, *[]recordedRequest) {
	t.Helper()
	var reqs []recordedRequest
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		rec := recordedRequest{r.Method, r.URL.Path, string(body)}
		reqs = append(reqs, rec)
		w.Header().Set("Content-Type", "application/json")
		resp := `{}`
		switch {
		case strings.Contains(rec.Body, "recipeProductSuggestionsV2"):
			resp = suggestions
		case strings.Contains(rec.Body, "recipe(id:"):
			resp = recipe
		case r.Method == "GET":
			resp = shoppingListJSON
		}
		_, _ = io.WriteString(w, resp)
	}))
	t.Cleanup(ts.Close)
	client := appie.New(appie.WithBaseURL(ts.URL))
	s := server.NewMCPServer("test", "test")
	Register(s, Deps{
		GetClient:       func() (*appie.Client, error) { return client, nil },
		IsAuthenticated: func() bool { return true },
		RefreshIfNeeded: func(context.Context) error { return nil },
	})
	return s, &reqs
}

func graphQLVariables(t *testing.T, r recordedRequest) string {
	t.Helper()
	var req recipeRequest
	if err := json.Unmarshal([]byte(r.Body), &req); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(req.Variables)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func writtenQuantities(t *testing.T, reqs []recordedRequest) map[int]int {
	t.Helper()
	got := map[int]int{}
	for _, r := range reqs {
		if r.Method == "PATCH" {
			_, items := lastWrite(t, []recordedRequest{r})
			for _, it := range items {
				got[it.ProductID] = it.Quantity
			}
		}
	}
	return got
}

const (
	entryGehakt = `{"ingredient":"400 g gehakt","product_id":100,"product":"AH Half-om-half gehakt","unit":"300 g","quantity":2,"price":4,"bonus_price":3.5,"is_bonus":true}`
	entryBoter  = `{"ingredient":"50 g ongezouten boter","product_id":300,"product":"AH Roomboter","unit":"250 g","quantity":1,"price":2.5,"is_bonus":false}`
	entryUi     = `{"ingredient":"2 uien","product_id":11,"product":"AH Uien","unit":"1 kg","quantity":1,"price":1.2,"is_bonus":false}`
	entrySjalot = `{"ingredient":"1 sjalot","product_id":11,"product":"AH Uien","unit":"1 kg","quantity":1,"price":1.2,"is_bonus":false}`
)

func TestAddRecipeToShoppingList(t *testing.T) {
	s, reqs := fakeRecipeList(t, listRecipeJSON, listSuggestionsJSON)
	text, isErr := callTool(t, s, "ah_add_recipe_to_shopping_list", map[string]any{"recipe_id": float64(1202418)})
	if isErr {
		t.Fatal(text)
	}
	assertJSON(t, text, `{"recipe":"Gehaktballen & saus",
	 "added":[`+entryGehakt+`,`+entryBoter+`,`+entryUi+`,`+entrySjalot+`],
	 "pantry":["1 snufje zout en peper"],"skipped":[],
	 "not_found":["1 el crème fraîche","1 takje salie"],"dry_run":false}`)

	if got := graphQLVariables(t, (*reqs)[0]); got != `{"id":1202418}` {
		t.Errorf("recipe variables: %s", got)
	}
	if got := graphQLVariables(t, (*reqs)[1]); got != `{"options":{"recipeId":1202418}}` {
		t.Errorf("suggestion variables: %s", got)
	}
	got := writtenQuantities(t, *reqs)
	if len(got) != 3 || got[100] != 2 || got[300] != 1 || got[11] != 3 {
		t.Errorf("want 100:2, 300:1, 11:3 (2 on the list + 1 shared pack), got %v", got)
	}
}

func TestAddRecipeToShoppingListServingsSkipDryRun(t *testing.T) {
	for _, args := range []map[string]any{
		{"recipe_id": float64(5), "servings": float64(8), "dry_run": true, "skip": []any{"Zout", "uien", "boter"}},
		{"recipe_id": "5", "servings": "8", "dry_run": "true", "skip": `["Zout","uien","boter"]`},
	} {
		s, reqs := fakeRecipeList(t, listRecipeJSON, listSuggestionsJSON)
		text, isErr := callTool(t, s, "ah_add_recipe_to_shopping_list", args)
		if isErr {
			t.Fatal(text)
		}
		assertJSON(t, text, `{"recipe":"Gehaktballen & saus","servings":8,
		 "added":[`+entryGehakt+`,`+entrySjalot+`],"pantry":[],
		 "skipped":["1 snufje zout en peper","50 g ongezouten boter","2 uien"],
		 "not_found":["1 el crème fraîche","1 takje salie"],"dry_run":true}`)
		if got := graphQLVariables(t, (*reqs)[0]); got != `{"id":5,"servings":8}` {
			t.Errorf("recipe variables: %s", got)
		}
		if got := graphQLVariables(t, (*reqs)[1]); got != `{"options":{"numberOfServings":8,"recipeId":5}}` {
			t.Errorf("suggestion variables: %s", got)
		}
		if len(*reqs) != 2 {
			t.Errorf("dry run must only read: %+v", *reqs)
		}
	}
}

func TestSkipMatchesWholeWords(t *testing.T) {
	for _, tc := range []struct {
		skip, name string
		want       bool
	}{
		{"zout", "zout en peper", true},
		{"zout", "ongezouten boter", false},
		{"Peper Zout", "zout en peper", true},
		{"zwarte peper", "zout en peper", false},
		{"gehakt", "half-om-halfgehakt", false},
		{"crème", "Crème fraîche", true},
		{"", "zout", false},
		{" - ", "zout", false},
	} {
		if got := skips([]string{tc.skip}, tc.name); got != tc.want {
			t.Errorf("skips(%q, %q) = %v", tc.skip, tc.name, got)
		}
	}
}

func TestPacksPerProduct(t *testing.T) {
	for _, tc := range []struct {
		packs []int
		want  int
	}{
		{[]int{1, 1, 1}, 1},
		{[]int{2, 1}, 2},
		{[]int{2, 3, 1}, 5},
		{[]int{60, 60}, 99},
		{[]int{150}, 99},
	} {
		total := map[int]int{}
		for _, p := range tc.packs {
			addPacks(total, 1, p)
		}
		finishPacks(total)
		if total[1] != tc.want {
			t.Errorf("%v: got %d, want %d", tc.packs, total[1], tc.want)
		}
	}
}

func TestAddRecipeToShoppingListNothingToAdd(t *testing.T) {
	s, reqs := fakeRecipeList(t,
		`{"data":{"recipe":{"title":"Water","ingredients":[{"id":1,"text":"water","name":null}]}}}`,
		`{"data":{"recipeProductSuggestionsV2":[{"optional":true,"ingredient":{"id":1,"name":"water"},"productSuggestion":null}]}}`)
	text, isErr := callTool(t, s, "ah_add_recipe_to_shopping_list", map[string]any{"recipe_id": 1})
	if isErr {
		t.Fatal(text)
	}
	assertJSON(t, text, `{"recipe":"Water","added":[],"pantry":["water"],"skipped":[],"not_found":[],"dry_run":false}`)
	if len(*reqs) != 2 {
		t.Errorf("nothing to add, so the list is left alone: %+v", *reqs)
	}
}

func TestAddRecipeToShoppingListErrors(t *testing.T) {
	ok := map[string]any{"recipe_id": 1}
	for _, tc := range []struct {
		args                      map[string]any
		recipe, suggestions, want string
		requests                  int
	}{
		{map[string]any{}, `{}`, `{}`, "recipe_id", 0},
		{map[string]any{"recipe_id": 1, "servings": 0}, `{}`, `{}`, "servings", 0},
		{map[string]any{"recipe_id": 1, "servings": 51}, `{}`, `{}`, "servings", 0},
		{map[string]any{"recipe_id": 1, "servings": 2.5}, `{}`, `{}`, "servings", 0},
		{map[string]any{"recipe_id": 1, "skip": "zout"}, `{}`, `{}`, "skip", 0},
		{map[string]any{"recipe_id": 1, "skip": []any{1}}, `{}`, `{}`, "skip", 0},
		{map[string]any{"recipe_id": 1, "dry_run": "yes please"}, `{}`, `{}`, "dry_run", 0},
		{ok, `{"data":{"recipe":null}}`, `{}`, "may not exist", 1},
		{ok, listRecipeJSON, `{"errors":[{"message":"boom"}]}`, "boom", 2},
	} {
		s, reqs := fakeRecipeList(t, tc.recipe, tc.suggestions)
		text, isErr := callTool(t, s, "ah_add_recipe_to_shopping_list", tc.args)
		if !isErr || !strings.Contains(text, tc.want) {
			t.Errorf("%v: got isErr=%v %q, want error with %q", tc.args, isErr, text, tc.want)
		}
		if len(*reqs) != tc.requests {
			t.Errorf("%v: %d requests, want %d", tc.args, len(*reqs), tc.requests)
		}
	}
}

func TestRecipeToolAnnotations(t *testing.T) {
	s, _ := fakeRecipeList(t, `{}`, `{}`)
	for name, want := range map[string][4]bool{
		"ah_search_recipes":              {true, false, true, true},
		"ah_get_recipe":                  {true, false, true, true},
		"ah_add_recipe_to_shopping_list": {false, false, false, true},
	} {
		tool := s.GetTool(name)
		if tool == nil {
			t.Fatalf("tool %s is not registered", name)
		}
		a := tool.Tool.Annotations
		for i, hint := range []*bool{a.ReadOnlyHint, a.DestructiveHint, a.IdempotentHint, a.OpenWorldHint} {
			if hint == nil || *hint != want[i] {
				t.Errorf("%s: hint %d is %v, want %v", name, i, hint, want[i])
			}
		}
	}
}

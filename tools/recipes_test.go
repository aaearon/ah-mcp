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

type recipeRequest struct {
	Query     string         `json:"query"`
	Variables map[string]any `json:"variables"`
}

func fakeRecipes(t *testing.T, resp string) (*server.MCPServer, *[]recipeRequest) {
	t.Helper()
	var reqs []recipeRequest
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req recipeRequest
		body, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(body, &req); err != nil {
			t.Error(err)
		}
		reqs = append(reqs, req)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, resp)
	}))
	t.Cleanup(ts.Close)
	client := appie.New(appie.WithBaseURL(ts.URL))
	s := server.NewMCPServer("test", "test")
	RegisterRecipeTools(s, Deps{
		GetClient:       func() (*appie.Client, error) { return client, nil },
		IsAuthenticated: func() bool { return true },
		RefreshIfNeeded: func(context.Context) error { return nil },
	})
	return s, &reqs
}

func TestSearchRecipes(t *testing.T) {
	s, reqs := fakeRecipes(t, `{"data":{"recipeSearchV2":{"page":{"total":42},"result":[{"id":123,"title":"Pasta &amp; pesto","slug":"pasta-pesto"}]}}}`)
	query := `pasta") { x }`
	text, isErr := callTool(t, s, "ah_search_recipes", map[string]any{"query": query, "limit": "5", "page": "3"})
	if isErr {
		t.Fatal(text)
	}
	assertJSON(t, text, `{"total":42,"recipes":[{"id":123,"title":"Pasta & pesto","url":"https://www.ah.nl/allerhande/recept/R-R123/pasta-pesto"}]}`)

	req := (*reqs)[0]
	if req.Variables["q"] != query || strings.Contains(req.Query, "pasta") {
		t.Errorf("user text must be a variable only: %+v", req)
	}
	for _, want := range []string{"$q: String!", "searchText: $q", "size: 5", "start: 10"} {
		if !strings.Contains(req.Query, want) {
			t.Errorf("query lacks %q: %s", want, req.Query)
		}
	}
}

func TestSearchRecipesClampsPaging(t *testing.T) {
	for _, tc := range []struct {
		args        map[string]any
		size, start string
	}{
		{map[string]any{"query": "soep"}, "size: 10,", "start: 0)"},
		{map[string]any{"query": "soep", "limit": "100", "page": "2"}, "size: 30,", "start: 30)"},
		{map[string]any{"query": "soep", "limit": "-4", "page": "-1"}, "size: 1,", "start: 0)"},
	} {
		s, reqs := fakeRecipes(t, `{"data":{"recipeSearchV2":{"page":{"total":0},"result":[]}}}`)
		text, isErr := callTool(t, s, "ah_search_recipes", tc.args)
		if isErr {
			t.Fatal(text)
		}
		assertJSON(t, text, `{"total":0,"recipes":[]}`)
		if q := (*reqs)[0].Query; !strings.Contains(q, tc.size) || !strings.Contains(q, tc.start) {
			t.Errorf("%v: want %q %q in %s", tc.args, tc.size, tc.start, q)
		}
	}
}

func TestGetRecipe(t *testing.T) {
	s, reqs := fakeRecipes(t, `{"data":{"recipe":{"id":7,"title":"Stamppot &amp; worst","description":"Lekker &eacute;n snel",
	 "cookTime":40,"ovenTime":25,"waitTime":null,"servings":{"number":4,"type":"personen"},
	 "ingredients":[
	  {"text":"2 tenen knoflook","quantity":2,"quantityUnit":{"singular":"teen","plural":"tenen"},"name":{"singular":"knoflook","plural":"knoflook"}},
	  {"text":"&#188; tl geraspte nootmuskaat","quantity":0.25,"quantityUnit":{"singular":"tl","plural":null},"name":{"singular":"nootmuskaat","plural":null}},
	  {"text":"zout","quantity":null,"quantityUnit":null,"name":null}],
	 "preparation":{"steps":["Kook de aardappelen &amp; prak."]},
	 "nutritions":{"energy":{"value":745,"unit":"kcal"},"protein":{"value":27.5,"unit":"g"},"carbohydrates":null,"fat":null}}}}`)
	text, isErr := callTool(t, s, "ah_get_recipe", map[string]any{"recipe_id": "7"})
	if isErr {
		t.Fatal(text)
	}
	assertJSON(t, text, `{"id":7,"title":"Stamppot & worst","description":"Lekker én snel",
	 "cook_time_minutes":40,"oven_time_minutes":25,"servings":{"number":4,"type":"personen"},
	 "ingredients":[
	  {"text":"2 tenen knoflook","name":"knoflook","quantity":2,"unit":"tenen"},
	  {"text":"¼ tl geraspte nootmuskaat","name":"nootmuskaat","quantity":0.25,"unit":"tl"},
	  {"text":"zout"}],
	 "steps":["Kook de aardappelen & prak."],
	 "nutrition_per_serving":{"energy":"745 kcal","protein":"27.5 g"}}`)

	if req := (*reqs)[0]; req.Variables["id"] != float64(7) {
		t.Errorf("variables: %+v", req.Variables)
	}
}

func TestGetRecipeWithNullObjects(t *testing.T) {
	s, _ := fakeRecipes(t, `{"data":{"recipe":{"id":7,"title":"Leeg","description":null,"servings":null,"ingredients":null,"preparation":null,"nutritions":null}}}`)
	text, isErr := callTool(t, s, "ah_get_recipe", map[string]any{"recipe_id": 7})
	if isErr {
		t.Fatal(text)
	}
	assertJSON(t, text, `{"id":7,"title":"Leeg","description":"","ingredients":[],"steps":[]}`)
}

func TestGetRecipeServings(t *testing.T) {
	const resp = `{"data":{"recipe":{"id":7,"title":"Soep","servings":{"number":4,"type":"personen"}}}}`
	for _, tc := range []struct {
		servings any
		variable any
		want     string
	}{
		{nil, nil, `"number":4`},
		{float64(6), float64(6), `"number":6`},
		{"6", float64(6), `"number":6`},
	} {
		s, reqs := fakeRecipes(t, resp)
		args := map[string]any{"recipe_id": "7"}
		if tc.servings != nil {
			args["servings"] = tc.servings
		}
		text, isErr := callTool(t, s, "ah_get_recipe", args)
		if isErr {
			t.Fatal(text)
		}
		if !strings.Contains(strings.ReplaceAll(text, ": ", ":"), tc.want) {
			t.Errorf("servings %v: want %s in %s", tc.servings, tc.want, text)
		}
		req := (*reqs)[0]
		if req.Variables["servings"] != tc.variable {
			t.Errorf("servings %v: variables %+v", tc.servings, req.Variables)
		}
		for _, want := range []string{"$servings: Int", "recipe(id: $id, servings: $servings)"} {
			if !strings.Contains(req.Query, want) {
				t.Errorf("query lacks %q: %s", want, req.Query)
			}
		}
	}
}

func TestRecipeErrors(t *testing.T) {
	for _, tc := range []struct {
		tool, resp, want string
		args             map[string]any
		requests         int
	}{
		{"ah_get_recipe", `{"data":{"recipe":null},"errors":[{"message":"Subgraph errors redacted"}]}`, "may not exist", map[string]any{"recipe_id": "9"}, 1},
		{"ah_get_recipe", `{"data":{"recipe":null}}`, "may not exist", map[string]any{"recipe_id": "9"}, 1},
		{"ah_get_recipe", `{}`, "recipe_id", map[string]any{"recipe_id": "abc"}, 0},
		{"ah_get_recipe", `{}`, "recipe_id", map[string]any{"recipe_id": "0"}, 0},
		{"ah_get_recipe", `{}`, "servings", map[string]any{"recipe_id": "9", "servings": 51}, 0},
		{"ah_get_recipe", `{}`, "servings", map[string]any{"recipe_id": "9", "servings": "many"}, 0},
		{"ah_search_recipes", `{}`, "query is required", map[string]any{}, 0},
		{"ah_search_recipes", `{"errors":[{"message":"boom"}]}`, "boom", map[string]any{"query": "soep"}, 1},
	} {
		s, reqs := fakeRecipes(t, tc.resp)
		text, isErr := callTool(t, s, tc.tool, tc.args)
		if !isErr || !strings.Contains(text, tc.want) {
			t.Errorf("%s %v: got isErr=%v %q, want error with %q", tc.tool, tc.args, isErr, text, tc.want)
		}
		if len(*reqs) != tc.requests {
			t.Errorf("%s %v: %d requests, want %d", tc.tool, tc.args, len(*reqs), tc.requests)
		}
	}
}

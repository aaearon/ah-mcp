package tools

import (
	"context"
	"fmt"
	"html"
	"math"
	"strconv"
	"strings"

	appie "github.com/gwillem/appie-go"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// RegisterRecipeTools registers Allerhande recipe MCP tools.
func RegisterRecipeTools(s *server.MCPServer, deps Deps) {
	registerSearchRecipes(s, deps)
	registerGetRecipe(s, deps)
	registerAddRecipeToShoppingList(s, deps)
}

func recipeClient(ctx context.Context, deps Deps) (*appie.Client, *mcp.CallToolResult) {
	if !deps.IsAuthenticated() {
		return nil, notAuthResult()
	}
	if err := refreshTokens(ctx, deps); err != nil {
		return nil, errResult(fmt.Sprintf("Token refresh failed: %v", err))
	}
	c, err := deps.GetClient()
	if err != nil {
		return nil, errResult(fmt.Sprintf("Client error: %v", err))
	}
	return c, nil
}

// recipeVariables returns the variables of a recipe query; 0 servings means AH's default.
func recipeVariables(id, servings int) map[string]any {
	vars := map[string]any{"id": id}
	if servings > 0 {
		vars["servings"] = servings
	}
	return vars
}

// recipeServingsArg reads the optional servings argument; 0 means not given.
func recipeServingsArg(req mcp.CallToolRequest) (int, error) {
	raw := req.GetArguments()["servings"]
	if raw == nil || raw == "" {
		return 0, nil
	}
	n, err := strconv.ParseFloat(fmt.Sprint(raw), 64)
	if err != nil || n != math.Trunc(n) || n < 1 || n > 50 {
		return 0, fmt.Errorf("servings must be a whole number from 1 to 50")
	}
	return int(n), nil
}

// --- ah_search_recipes ---

func registerSearchRecipes(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_search_recipes",
		mcp.WithTitleAnnotation("Albert Heijn: Search Recipes"),
		mcp.WithReadOnlyHintAnnotation(true),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
		mcp.WithOpenWorldHintAnnotation(true),
		mcp.WithDescription(
			"Search Albert Heijn Allerhande recipes. Dutch search terms give the best results, "+
				"e.g. 'pasta', 'ovenschotel kip', 'vegetarische curry'. "+
				"Returns the total number of matches and id, title, url per recipe. "+
				"Use ah_get_recipe with an id for ingredients and preparation.",
		),
		mcp.WithString("query",
			mcp.Required(),
			mcp.Description("Search query, preferably in Dutch"),
		),
		mcp.WithString("limit",
			mcp.Description("Maximum number of results to return (default 10, max 30)"),
		),
		mcp.WithString("page",
			mcp.Description("Result page, starting at 1 (default 1)"),
		),
	)
	s.AddTool(tool, func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		c, fail := recipeClient(ctx, deps)
		if fail != nil {
			return fail, nil
		}
		query := req.GetString("query", "")
		if query == "" {
			return errResult("query is required"), nil
		}
		limit := min(max(req.GetInt("limit", 10), 1), 30)
		page := max(req.GetInt("page", 1), 1)

		// size has the custom type PageSize and the type of start is unknown, so both are inlined.
		gql := fmt.Sprintf(`query($q: String!) { recipeSearchV2(searchText: $q, size: %d, start: %d) { page { total } result { id title slug } } }`,
			limit, (page-1)*limit)
		var resp struct {
			RecipeSearchV2 struct {
				Page struct {
					Total int `json:"total"`
				} `json:"page"`
				Result []struct {
					ID    int    `json:"id"`
					Title string `json:"title"`
					Slug  string `json:"slug"`
				} `json:"result"`
			} `json:"recipeSearchV2"`
		}
		if err := withRetry(ctx, "ah_search_recipes", func() error {
			return c.DoGraphQL(ctx, gql, map[string]any{"q": query}, &resp)
		}); err != nil {
			LogError("ah_search_recipes", "search failed query=%q err=%v", query, err)
			return errResult(fmt.Sprintf("Recipe search failed: %v", err)), nil
		}

		type item struct {
			ID    int    `json:"id"`
			Title string `json:"title"`
			URL   string `json:"url"`
		}
		recipes := make([]item, 0, len(resp.RecipeSearchV2.Result))
		for _, r := range resp.RecipeSearchV2.Result {
			recipes = append(recipes, item{
				ID:    r.ID,
				Title: html.UnescapeString(r.Title),
				URL:   fmt.Sprintf("https://www.ah.nl/allerhande/recept/R-R%d/%s", r.ID, r.Slug),
			})
		}
		return jsonResult(map[string]any{"total": resp.RecipeSearchV2.Page.Total, "recipes": recipes})
	})
}

// --- ah_get_recipe ---

const recipeQuery = `query($id: Int!, $servings: Int) { recipe(id: $id, servings: $servings) { id title description cookTime ovenTime waitTime servings { number type } ingredients { text quantity quantityUnit { singular plural } name { singular plural } } preparation { steps } nutritions { energy { value unit } protein { value unit } carbohydrates { value unit } fat { value unit } } } }`

type recipeWord struct {
	Singular string `json:"singular"`
	Plural   string `json:"plural"`
}

func (w *recipeWord) form(quantity float64) string {
	if w == nil {
		return ""
	}
	if quantity > 1 && w.Plural != "" {
		return w.Plural
	}
	return w.Singular
}

type recipeNutrient struct {
	Value *float64 `json:"value"`
	Unit  string   `json:"unit"`
}

func (n *recipeNutrient) String() string {
	if n == nil || n.Value == nil {
		return ""
	}
	return strings.TrimSpace(strconv.FormatFloat(*n.Value, 'f', -1, 64) + " " + n.Unit)
}

type recipeServings struct {
	Number int    `json:"number"`
	Type   string `json:"type"`
}

type recipeIngredient struct {
	Text     string  `json:"text"`
	Name     string  `json:"name,omitempty"`
	Quantity float64 `json:"quantity,omitempty"`
	Unit     string  `json:"unit,omitempty"`
}

type recipeNutrition struct {
	Energy        string `json:"energy,omitempty"`
	Protein       string `json:"protein,omitempty"`
	Carbohydrates string `json:"carbohydrates,omitempty"`
	Fat           string `json:"fat,omitempty"`
}

func registerGetRecipe(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_get_recipe",
		mcp.WithTitleAnnotation("Albert Heijn: Recipe Details"),
		mcp.WithReadOnlyHintAnnotation(true),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
		mcp.WithOpenWorldHintAnnotation(true),
		mcp.WithDescription(
			"Get an Albert Heijn Allerhande recipe: times, ingredients, preparation steps and nutrition per serving. "+
				"Ingredient quantities are for the number of servings in the result. "+
				"If the user cooks for a different number, pass servings: AH scales the ingredients, so do not scale them by hand. "+
				"To shop for the recipe, use ah_add_recipe_to_shopping_list.",
		),
		mcp.WithString("recipe_id",
			mcp.Required(),
			mcp.Description("Numeric recipe ID from ah_search_recipes"),
		),
		mcp.WithNumber("servings",
			mcp.Description("Number of servings to scale the ingredients to (default: the recipe's own)"),
			mcp.Min(1),
			mcp.Max(50),
		),
	)
	s.AddTool(tool, func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		c, fail := recipeClient(ctx, deps)
		if fail != nil {
			return fail, nil
		}
		id := req.GetInt("recipe_id", 0)
		if id <= 0 {
			return errResult("recipe_id must be a positive integer"), nil
		}
		servings, err := recipeServingsArg(req)
		if err != nil {
			return errResult(err.Error()), nil
		}

		var resp struct {
			Recipe *struct {
				ID          int             `json:"id"`
				Title       string          `json:"title"`
				Description string          `json:"description"`
				CookTime    int             `json:"cookTime"`
				OvenTime    int             `json:"ovenTime"`
				WaitTime    int             `json:"waitTime"`
				Servings    *recipeServings `json:"servings"`
				Ingredients []struct {
					Text         string      `json:"text"`
					Quantity     float64     `json:"quantity"`
					QuantityUnit *recipeWord `json:"quantityUnit"`
					Name         *recipeWord `json:"name"`
				} `json:"ingredients"`
				Preparation *struct {
					Steps []string `json:"steps"`
				} `json:"preparation"`
				Nutritions *struct {
					Energy        *recipeNutrient `json:"energy"`
					Protein       *recipeNutrient `json:"protein"`
					Carbohydrates *recipeNutrient `json:"carbohydrates"`
					Fat           *recipeNutrient `json:"fat"`
				} `json:"nutritions"`
			} `json:"recipe"`
		}
		if err := withRetry(ctx, "ah_get_recipe", func() error {
			return c.DoGraphQL(ctx, recipeQuery, recipeVariables(id, servings), &resp)
		}); err != nil {
			LogError("ah_get_recipe", "failed id=%d err=%v", id, err)
			return errResult(fmt.Sprintf("Failed to get recipe %d (it may not exist): %v", id, err)), nil
		}
		r := resp.Recipe
		if r == nil {
			return errResult(fmt.Sprintf("Recipe %d not found, it may not exist", id)), nil
		}

		out := struct {
			ID          int                `json:"id"`
			Title       string             `json:"title"`
			Description string             `json:"description"`
			CookTime    int                `json:"cook_time_minutes,omitempty"`
			OvenTime    int                `json:"oven_time_minutes,omitempty"`
			WaitTime    int                `json:"wait_time_minutes,omitempty"`
			Servings    *recipeServings    `json:"servings,omitempty"`
			Ingredients []recipeIngredient `json:"ingredients"`
			Steps       []string           `json:"steps"`
			Nutrition   *recipeNutrition   `json:"nutrition_per_serving,omitempty"`
		}{
			ID:          r.ID,
			Title:       html.UnescapeString(r.Title),
			Description: html.UnescapeString(r.Description),
			CookTime:    r.CookTime,
			OvenTime:    r.OvenTime,
			WaitTime:    r.WaitTime,
			Servings:    r.Servings,
			Ingredients: make([]recipeIngredient, 0, len(r.Ingredients)),
			Steps:       []string{},
		}
		for _, in := range r.Ingredients {
			out.Ingredients = append(out.Ingredients, recipeIngredient{
				Text:     html.UnescapeString(in.Text),
				Name:     in.Name.form(in.Quantity),
				Quantity: in.Quantity,
				Unit:     in.QuantityUnit.form(in.Quantity),
			})
		}
		// AH scales the ingredients but keeps reporting the default number of servings.
		if servings > 0 {
			if out.Servings == nil {
				out.Servings = &recipeServings{}
			}
			out.Servings.Number = servings
		}
		if r.Preparation != nil {
			for _, step := range r.Preparation.Steps {
				out.Steps = append(out.Steps, html.UnescapeString(step))
			}
		}
		if n := r.Nutritions; n != nil {
			out.Nutrition = &recipeNutrition{
				Energy:        n.Energy.String(),
				Protein:       n.Protein.String(),
				Carbohydrates: n.Carbohydrates.String(),
				Fat:           n.Fat.String(),
			}
		}
		return jsonResult(out)
	})
}

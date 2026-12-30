package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"slices"
	"strings"
	"unicode"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// --- ah_add_recipe_to_shopping_list ---

const recipeListQuery = `query($id: Int!, $servings: Int) { recipe(id: $id, servings: $servings) { title ingredients { id text name { singular plural } } } }`

const recipeSuggestionsQuery = `query($options: RecipeProductSuggestionV2Input!) { recipeProductSuggestionsV2(options: $options) { optional ingredient { id name } productSuggestion { quantity product { id title salesUnitSize priceV2 { now { amount } was { amount } discount { description } } availability { isOrderable } } } } }`

const maxPacks = 99

type recipeSuggestion struct {
	Optional   bool `json:"optional"`
	Ingredient *struct {
		ID int `json:"id"`
	} `json:"ingredient"`
	ProductSuggestion *struct {
		Quantity int `json:"quantity"`
		Product  *struct {
			ID            int    `json:"id"`
			Title         string `json:"title"`
			SalesUnitSize string `json:"salesUnitSize"`
			PriceV2       *struct {
				Now      *ahAmount `json:"now"`
				Discount *struct {
					Description string `json:"description"`
				} `json:"discount"`
			} `json:"priceV2"`
		} `json:"product"`
	} `json:"productSuggestion"`
}

type recipeListEntry struct {
	Ingredient string  `json:"ingredient"`
	ProductID  int     `json:"product_id"`
	Product    string  `json:"product"`
	Unit       string  `json:"unit"`
	Quantity   int     `json:"quantity"`
	Price      float64 `json:"price"`
	IsBonus    bool    `json:"is_bonus"`
}

func words(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r)
	})
}

// skips reports whether all words of a skip entry occur in one of the names.
func skips(skip []string, names ...string) bool {
	for _, entry := range skip {
		want := words(entry)
		if len(want) == 0 {
			continue
		}
		for _, name := range names {
			have := words(name)
			if !slices.ContainsFunc(want, func(w string) bool { return !slices.Contains(have, w) }) {
				return true
			}
		}
	}
	return false
}

// addPacks counts an ingredient towards its product. One pack is assumed to cover
// all ingredients that need just one, so those only mark the product.
func addPacks(totals map[int]int, productID, packs int) {
	if packs <= 1 {
		packs = 0
	}
	totals[productID] += packs
}

func finishPacks(totals map[int]int) {
	for id, n := range totals {
		totals[id] = min(max(n, 1), maxPacks)
	}
}

// skipArg reads skip, which arrives as an array or as a string holding a JSON array.
func skipArg(req mcp.CallToolRequest) ([]string, error) {
	var data []byte
	switch v := req.GetArguments()["skip"].(type) {
	case nil:
		return nil, nil
	case string:
		if v == "" {
			return nil, nil
		}
		data = []byte(v)
	default:
		data, _ = json.Marshal(v)
	}
	var skip []string
	if err := json.Unmarshal(data, &skip); err != nil {
		return nil, fmt.Errorf("skip must be an array of strings: %v", err)
	}
	return skip, nil
}

func registerAddRecipeToShoppingList(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_add_recipe_to_shopping_list",
		mcp.WithTitleAnnotation("Albert Heijn: Add Recipe to Shopping List"),
		mcp.WithReadOnlyHintAnnotation(false),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(false),
		mcp.WithOpenWorldHintAnnotation(true),
		mcp.WithDescription(
			"Put what an Allerhande recipe needs on the main shopping list in one step, using AH's product suggestions. "+
				"Quantities are added to what is already on the list. "+
				"Pass skip for ingredients the user already has, and dry_run to show the choice first without changing the list. "+
				"Tell the user about the pantry items (basics such as oil and salt, assumed to be at home) "+
				"and the not_found items (no product suggested); neither is added. "+
				"Add the ones they are missing with ah_search_products and ah_add_to_shopping_list.",
		),
		mcp.WithNumber("recipe_id",
			mcp.Required(),
			mcp.Description("Numeric recipe ID from ah_search_recipes"),
		),
		mcp.WithNumber("servings",
			mcp.Description("Number of servings to shop for (default: the recipe's own)"),
			mcp.Min(1),
			mcp.Max(50),
		),
		mcp.WithArray("skip",
			mcp.Description(`Ingredients the user already has, e.g. ["boter", "ui"]; matches whole words in the ingredient name`),
			mcp.WithStringItems(),
		),
		mcp.WithBoolean("dry_run",
			mcp.Description("Only show what would be added (default false)"),
			mcp.DefaultBool(false),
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
		skip, err := skipArg(req)
		if err != nil {
			return errResult(err.Error()), nil
		}
		// An unreadable dry_run must not fall back to writing.
		dryRun := req.GetBool("dry_run", false)
		if req.GetArguments()["dry_run"] != nil && dryRun != req.GetBool("dry_run", true) {
			return errResult("dry_run must be true or false"), nil
		}

		var recipe struct {
			Recipe *struct {
				Title       string `json:"title"`
				Ingredients []struct {
					ID   int         `json:"id"`
					Text string      `json:"text"`
					Name *recipeWord `json:"name"`
				} `json:"ingredients"`
			} `json:"recipe"`
		}
		if err := withRetry(ctx, "ah_add_recipe_to_shopping_list", func() error {
			return c.DoGraphQL(ctx, recipeListQuery, recipeVariables(id, servings), &recipe)
		}); err != nil {
			LogError("ah_add_recipe_to_shopping_list", "recipe failed id=%d err=%v", id, err)
			return errResult(fmt.Sprintf("Failed to get recipe %d (it may not exist): %v", id, err)), nil
		}
		if recipe.Recipe == nil {
			return errResult(fmt.Sprintf("Recipe %d not found, it may not exist", id)), nil
		}

		options := map[string]any{"recipeId": id}
		if servings > 0 {
			options["numberOfServings"] = servings
		}
		var resp struct {
			Suggestions []recipeSuggestion `json:"recipeProductSuggestionsV2"`
		}
		if err := withRetry(ctx, "ah_add_recipe_to_shopping_list", func() error {
			return c.DoGraphQL(ctx, recipeSuggestionsQuery, map[string]any{"options": options}, &resp)
		}); err != nil {
			LogError("ah_add_recipe_to_shopping_list", "suggestions failed id=%d err=%v", id, err)
			return errResult(fmt.Sprintf("Failed to get products for recipe %d: %v", id, err)), nil
		}
		suggestions := map[int]recipeSuggestion{}
		for _, sg := range resp.Suggestions {
			if sg.Ingredient != nil {
				suggestions[sg.Ingredient.ID] = sg
			}
		}

		out := struct {
			Recipe   string            `json:"recipe"`
			Servings int               `json:"servings,omitempty"`
			Added    []recipeListEntry `json:"added"`
			Pantry   []string          `json:"pantry"`
			Skipped  []string          `json:"skipped"`
			NotFound []string          `json:"not_found"`
			DryRun   bool              `json:"dry_run"`
		}{
			Recipe:   html.UnescapeString(recipe.Recipe.Title),
			Servings: servings,
			Added:    []recipeListEntry{},
			Pantry:   []string{},
			Skipped:  []string{},
			NotFound: []string{},
			DryRun:   dryRun,
		}
		quantities := map[int]int{}
		for _, in := range recipe.Recipe.Ingredients {
			text := html.UnescapeString(in.Text)
			sg := suggestions[in.ID]
			switch {
			case in.Name != nil && skips(skip, html.UnescapeString(in.Name.Singular), html.UnescapeString(in.Name.Plural)):
				out.Skipped = append(out.Skipped, text)
			case sg.Optional:
				out.Pantry = append(out.Pantry, text)
			case sg.ProductSuggestion == nil || sg.ProductSuggestion.Product == nil:
				out.NotFound = append(out.NotFound, text)
			default:
				p := sg.ProductSuggestion.Product
				entry := recipeListEntry{
					Ingredient: text,
					ProductID:  p.ID,
					Product:    html.UnescapeString(p.Title),
					Unit:       p.SalesUnitSize,
					Quantity:   min(max(sg.ProductSuggestion.Quantity, 1), maxPacks),
				}
				if price := p.PriceV2; price != nil {
					if price.Now != nil {
						entry.Price = price.Now.Amount
					}
					entry.IsBonus = price.Discount != nil
				}
				out.Added = append(out.Added, entry)
				addPacks(quantities, p.ID, entry.Quantity)
			}
		}
		finishPacks(quantities)

		if !dryRun && len(quantities) > 0 {
			if err := addToMainShoppingList(ctx, c, quantities); err != nil {
				LogError("ah_add_recipe_to_shopping_list", "add failed id=%d err=%v", id, err)
				return errResult(fmt.Sprintf("Failed to add to the shopping list: %v", err)), nil
			}
		}
		return jsonResult(out)
	})
}

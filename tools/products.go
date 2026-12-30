package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	appie "github.com/gwillem/appie-go"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// RegisterProductTools registers the tools to find products.
func RegisterProductTools(s *server.MCPServer, deps Deps) {
	registerSearchProducts(s, deps)
	registerGetProducts(s, deps)
}

// AH answers 429 to many requests at once.
const productConcurrency = 5

// productItem is a product in a list. price is the regular price.
type productItem struct {
	ID             int     `json:"id"`
	Title          string  `json:"title"`
	Price          float64 `json:"price"`
	BonusPrice     float64 `json:"bonus_price,omitempty"`
	Unit           string  `json:"unit,omitempty"`
	IsBonus        bool    `json:"is_bonus"`
	BonusMechanism string  `json:"bonus_mechanism,omitempty"`
	ImageURL       string  `json:"image_url,omitempty"`
}

// prices returns the regular price, and the bonus price if there is one.
func prices(p appie.Product) (price, bonusPrice float64) {
	if !p.IsBonus {
		return p.Price.Now, 0
	}
	if p.Price.Was == 0 {
		return p.Price.Now, p.Price.Now
	}
	return p.Price.Was, p.Price.Now
}

func imageURL(p appie.Product) string {
	if len(p.Images) == 0 {
		return ""
	}
	return p.Images[0].URL
}

func summarize(products []appie.Product) []productItem {
	items := make([]productItem, 0, len(products))
	for _, p := range products {
		price, bonusPrice := prices(p)
		items = append(items, productItem{
			ID: p.ID, Title: p.Title, Price: price, BonusPrice: bonusPrice, Unit: p.UnitSize,
			IsBonus: p.IsBonus, BonusMechanism: p.BonusMechanism, ImageURL: imageURL(p),
		})
	}
	return items
}

// parallel runs f for 0 to n-1, a few at a time.
func parallel(n, limit int, f func(i int)) {
	sem := make(chan struct{}, limit)
	var wg sync.WaitGroup
	for i := range n {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			f(i)
		})
	}
	wg.Wait()
}

// --- ah_search_products ---

const maxQueries = 10

func registerSearchProducts(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_search_products",
		readTool,
		mcp.WithTitleAnnotation("Albert Heijn: Search Products"),
		mcp.WithDescription(
			"Search Albert Heijn products by keyword, up to 10 keywords in one call. "+
				"Dutch terms give the best results, e.g. 'melk' (milk), 'kaas' (cheese), 'kip' (chicken). "+
				"Set bonus=true for products on bonus only. "+
				"Returns the products per query with id, title, price (regular), bonus_price, unit, is_bonus, bonus_mechanism and image_url.",
		),
		mcp.WithArray("queries",
			mcp.Required(),
			mcp.WithStringItems(),
			mcp.Description(`Keywords to search for, each separately, e.g. ["halfvolle melk", "pindakaas"]`),
		),
		mcp.WithInteger("limit",
			mcp.Description("Maximum number of products per query (default 10, max 30)"),
		),
		mcp.WithBoolean("bonus",
			mcp.DefaultBool(false),
			mcp.Description("Only products that are on bonus now (default false)"),
		),
	)
	addTool(s, deps, tool, func(ctx context.Context, req mcp.CallToolRequest, c *appie.Client) (*mcp.CallToolResult, error) {
		queries, err := listArg[string](req, "queries")
		if err != nil {
			return errResult(err.Error()), nil
		}
		if query := req.GetString("query", ""); query != "" { // clients that know an older version
			queries = append(queries, query)
		}
		if len(queries) == 0 || len(queries) > maxQueries {
			return errResult(fmt.Sprintf("queries must hold 1 to %d keywords", maxQueries)), nil
		}
		limit := min(max(req.GetInt("limit", 10), 1), 30)
		bonus := req.GetBool("bonus", false)

		type result struct {
			Query    string        `json:"query"`
			Products []productItem `json:"products"`
			Error    string        `json:"error,omitempty"`
		}
		results := make([]result, len(queries))
		start := time.Now()
		parallel(len(queries), productConcurrency, func(i int) {
			results[i] = result{Query: queries[i], Products: []productItem{}}
			cacheKey := SearchCacheKey(queries[i], limit, bonus)
			if cached, ok := GlobalCache.Get(cacheKey); ok && json.Unmarshal(cached, &results[i].Products) == nil {
				return
			}
			var products []appie.Product
			if err := withRetry(ctx, "ah_search_products", func() (err error) {
				products, err = c.SearchProductsFiltered(ctx, appie.SearchOptions{Query: queries[i], Limit: limit, Bonus: bonus})
				return err
			}); err != nil {
				LogError("ah_search_products", "query=%q err=%v", queries[i], err)
				results[i].Error = err.Error()
				return
			}
			results[i].Products = summarize(products)
			if data, err := json.Marshal(results[i].Products); err == nil {
				GlobalCache.Set(cacheKey, data, CacheTTLSearch)
			}
		})
		LogInfo("ah_search_products", "queries=%d duration=%v", len(queries), time.Since(start))

		for _, r := range results {
			if r.Error == "" {
				return jsonResult(results)
			}
		}
		return errResult("Search failed: " + results[0].Error), nil
	})
}

// --- ah_get_products ---

const maxProducts = 20

func registerGetProducts(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_get_products",
		readTool,
		mcp.WithTitleAnnotation("Albert Heijn: Product Details"),
		mcp.WithDescription(
			"Get the details of one or more Albert Heijn products by ID, up to 20 in one call: "+
				"brand, category, description, price, unit price, bonus, Nutri-Score and availability. "+
				"Set include_nutritional_info=true for calories, fat, protein, etc. "+
				"Get the IDs from ah_search_products.",
		),
		mcp.WithArray("product_ids",
			mcp.Required(),
			mcp.WithIntegerItems(),
			mcp.Description("Product IDs, e.g. [123456, 789012]"),
		),
		mcp.WithBoolean("include_nutritional_info",
			mcp.DefaultBool(false),
			mcp.Description("Include nutritional values (default false)"),
		),
	)
	addTool(s, deps, tool, func(ctx context.Context, req mcp.CallToolRequest, c *appie.Client) (*mcp.CallToolResult, error) {
		ids, err := listArg[int](req, "product_ids")
		if err != nil {
			return errResult(err.Error()), nil
		}
		if len(ids) == 0 || len(ids) > maxProducts {
			return errResult(fmt.Sprintf("product_ids must hold 1 to %d product IDs", maxProducts)), nil
		}
		nutrition := req.GetBool("include_nutritional_info", false)

		type result struct {
			ID                   int                     `json:"id"`
			Title                string                  `json:"title,omitempty"`
			Brand                string                  `json:"brand,omitempty"`
			Category             string                  `json:"category,omitempty"`
			ShortDescription     string                  `json:"short_description,omitempty"`
			Price                float64                 `json:"price,omitempty"`
			BonusPrice           float64                 `json:"bonus_price,omitempty"`
			UnitSize             string                  `json:"unit_size,omitempty"`
			UnitPriceDescription string                  `json:"unit_price_description,omitempty"`
			IsBonus              bool                    `json:"is_bonus"`
			BonusMechanism       string                  `json:"bonus_mechanism,omitempty"`
			NutriScore           string                  `json:"nutri_score,omitempty"`
			IsAvailable          bool                    `json:"is_available"`
			PropertyIcons        []string                `json:"property_icons,omitempty"`
			NutritionalInfo      []appie.NutritionalInfo `json:"nutritional_info,omitempty"`
			ImageURL             string                  `json:"image_url,omitempty"`
			Error                string                  `json:"error,omitempty"`
		}
		results := make([]result, len(ids))
		parallel(len(ids), productConcurrency, func(i int) {
			cacheKey := ProductCacheKey(ids[i], nutrition)
			if cached, ok := GlobalCache.Get(cacheKey); ok && json.Unmarshal(cached, &results[i]) == nil {
				return
			}
			var p *appie.Product
			if err := withRetry(ctx, "ah_get_products", func() (err error) {
				if nutrition {
					p, err = c.GetProductFull(ctx, ids[i])
				} else {
					p, err = c.GetProduct(ctx, ids[i])
				}
				return err
			}); err != nil {
				LogError("ah_get_products", "id=%d err=%v", ids[i], err)
				results[i] = result{ID: ids[i], Error: err.Error()}
				return
			}
			price, bonusPrice := prices(*p)
			results[i] = result{
				ID: p.ID, Title: p.Title, Brand: p.Brand, Category: p.Category, ShortDescription: p.ShortDescription,
				Price: price, BonusPrice: bonusPrice, UnitSize: p.UnitSize, UnitPriceDescription: p.UnitPriceDescription,
				IsBonus: p.IsBonus, BonusMechanism: p.BonusMechanism, NutriScore: p.NutriScore, IsAvailable: p.IsAvailable,
				PropertyIcons: p.PropertyIcons, NutritionalInfo: p.NutritionalInfo, ImageURL: imageURL(*p),
			}
			if data, err := json.Marshal(results[i]); err == nil {
				GlobalCache.Set(cacheKey, data, CacheTTLProduct)
			}
		})
		for _, r := range results {
			if r.Error == "" {
				return jsonResult(results)
			}
		}
		return errResult("Failed to get the products: " + results[0].Error), nil
	})
}

package tools

import (
	"context"
	"fmt"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

const previouslyBoughtQuery = `query($query: String!, $size: Int, $page: Int) {
  productSearch(input: {query: $query, previouslyBought: true, size: $size, page: $page}) {
    products { id title brand category salesUnitSize priceV2 { now { amount } was { amount } discount { description } } availability { isOrderable } }
    page { totalElements totalPages }
  }
}`

// RegisterPurchaseTools registers purchase history MCP tools.
func RegisterPurchaseTools(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_get_previously_bought",
		mcp.WithTitleAnnotation("Albert Heijn: Previously Bought"),
		mcp.WithDescription(
			"List every product the member has bought before, both online and in store, with current price and bonus. "+
				"For how often something is ordered online, use ah_get_frequent_items.",
		),
		mcp.WithString("limit",
			mcp.Description("Products per page (default 50, max 100)"),
		),
		mcp.WithString("page",
			mcp.Description("Page number, starting at 1 (default 1)"),
		),
		mcp.WithString("query",
			mcp.Description("Optional text filter, e.g. 'melk'"),
		),
	)
	s.AddTool(tool, func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if !deps.IsAuthenticated() {
			return notAuthResult(), nil
		}
		if err := refreshTokens(ctx, deps); err != nil {
			return errResult(fmt.Sprintf("Token refresh failed: %v", err)), nil
		}
		c, err := deps.GetClient()
		if err != nil {
			return errResult(fmt.Sprintf("Client error: %v", err)), nil
		}

		limit := min(max(req.GetInt("limit", 50), 1), 100)
		page := max(req.GetInt("page", 1), 1)

		var resp struct {
			ProductSearch struct {
				Products []struct {
					ID            int    `json:"id"`
					Title         string `json:"title"`
					Brand         string `json:"brand"`
					Category      string `json:"category"`
					SalesUnitSize string `json:"salesUnitSize"`
					PriceV2       *struct {
						Now      *ahAmount `json:"now"`
						Was      *ahAmount `json:"was"`
						Discount *struct {
							Description string `json:"description"`
						} `json:"discount"`
					} `json:"priceV2"`
					Availability *struct {
						IsOrderable bool `json:"isOrderable"`
					} `json:"availability"`
				} `json:"products"`
				Page struct {
					TotalElements int `json:"totalElements"`
					TotalPages    int `json:"totalPages"`
				} `json:"page"`
			} `json:"productSearch"`
		}
		variables := map[string]any{"query": req.GetString("query", ""), "size": limit, "page": page - 1}
		if err := withRetry(ctx, "ah_get_previously_bought", func() error {
			return c.DoGraphQL(ctx, previouslyBoughtQuery, variables, &resp)
		}); err != nil {
			return errResult(fmt.Sprintf("Failed to get previously bought products: %v", err)), nil
		}

		type item struct {
			ID             int     `json:"id"`
			Title          string  `json:"title"`
			Brand          string  `json:"brand"`
			Category       string  `json:"category"`
			Unit           string  `json:"unit"`
			Price          float64 `json:"price"`
			BonusPrice     float64 `json:"bonus_price,omitempty"`
			IsBonus        bool    `json:"is_bonus"`
			BonusMechanism string  `json:"bonus_mechanism,omitempty"`
			Orderable      bool    `json:"orderable"`
		}
		search := resp.ProductSearch
		products := make([]item, 0, len(search.Products))
		for _, p := range search.Products {
			it := item{
				ID:        p.ID,
				Title:     p.Title,
				Brand:     p.Brand,
				Category:  p.Category,
				Unit:      p.SalesUnitSize,
				Orderable: p.Availability != nil && p.Availability.IsOrderable,
			}
			if price := p.PriceV2; price != nil {
				if price.Now != nil {
					it.Price = price.Now.Amount
				}
				if price.Discount != nil {
					it.IsBonus = true
					it.BonusMechanism = price.Discount.Description
					it.BonusPrice = it.Price
					if price.Was != nil && price.Was.Amount > 0 {
						it.Price = price.Was.Amount
					}
				}
			}
			products = append(products, it)
		}
		return jsonResult(map[string]any{
			"total":       search.Page.TotalElements,
			"page":        page,
			"total_pages": search.Page.TotalPages,
			"products":    products,
		})
	})
}

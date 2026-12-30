package tools

import (
	"context"
	"fmt"
	"time"

	appie "github.com/gwillem/appie-go"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// RegisterStoreTools registers the tools for stores.
func RegisterStoreTools(s *server.MCPServer, deps Deps) {
	registerSearchStores(s, deps)
	registerGetLastChanceItems(s, deps)
}

// --- ah_search_stores ---

func registerSearchStores(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_search_stores",
		readTool,
		mcp.WithTitleAnnotation("Albert Heijn: Search Stores"),
		mcp.WithDescription(
			"Find Albert Heijn stores near a Dutch postal code. "+
				"If no postal_code is given, automatically uses the address from the member profile. "+
				"Returns store id (use this for ah_get_last_chance_items), name, type, and address.",
		),
		mcp.WithString("postal_code",
			mcp.Description("Dutch postal code, e.g. '1234AB'. Optional — falls back to member address."),
		),
	)
	addTool(s, deps, tool, func(ctx context.Context, req mcp.CallToolRequest, c *appie.Client) (*mcp.CallToolResult, error) {
		postalCode := req.GetString("postal_code", "")

		// Auto-resolve from member profile when not provided.
		if postalCode == "" {
			member, mErr := c.GetMember(ctx)
			if mErr != nil {
				return errResult("No postal_code provided and could not fetch member address: " + mErr.Error()), nil
			}
			postalCode = member.Address.PostalCode
			if postalCode == "" {
				return errResult("No postal_code provided and member profile has no address on file."), nil
			}
		}

		stores, err := c.SearchStores(ctx, postalCode)
		if err != nil {
			return errResult(fmt.Sprintf("Store search failed for %s: %v", postalCode, err)), nil
		}
		if len(stores) == 0 {
			return mcp.NewToolResultText(fmt.Sprintf("No AH stores found near %s.", postalCode)), nil
		}

		type storeEntry struct {
			ID         int    `json:"id"`
			Name       string `json:"name"`
			Type       string `json:"type,omitempty"`
			Street     string `json:"street,omitempty"`
			City       string `json:"city,omitempty"`
			PostalCode string `json:"postal_code,omitempty"`
		}
		results := make([]storeEntry, 0, len(stores))
		for _, st := range stores {
			results = append(results, storeEntry{
				ID:         st.ID,
				Name:       st.Name,
				Type:       st.StoreType,
				Street:     fmt.Sprintf("%s %s", st.Address.Street, st.Address.HouseNumber),
				City:       st.Address.City,
				PostalCode: st.Address.PostalCode,
			})
		}
		return jsonResult(results)
	})
}

// --- ah_get_last_chance_items ---

func registerGetLastChanceItems(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_get_last_chance_items",
		readTool,
		mcp.WithTitleAnnotation("Albert Heijn: Last-Chance Items"),
		mcp.WithDescription(
			"Get last-chance / vandaag-af / clearance items from an Albert Heijn store. "+
				"Requires a store_id (use ah_search_products to find stores, or provide postal_code to find the nearest store). "+
				"Uses the dedicated bargainItems GraphQL endpoint which returns today-only markdown deals.",
		),
		mcp.WithInteger("limit",
			mcp.Description("Maximum number of results to return (default 20)"),
		),
		mcp.WithInteger("store_id",
			mcp.Description("AH store ID (integer). Required to retrieve bargain items."),
		),
		mcp.WithString("postal_code",
			mcp.Description("Dutch postal code (e.g. '1234AB') to find the nearest store when store_id is not known."),
		),
	)
	addTool(s, deps, tool, func(ctx context.Context, req mcp.CallToolRequest, c *appie.Client) (*mcp.CallToolResult, error) {
		limit := req.GetInt("limit", 20)
		storeID := req.GetInt("store_id", 0)

		// If store_id not provided, try to resolve from postal_code.
		if storeID == 0 {
			postalCode := req.GetString("postal_code", "")
			if postalCode == "" {
				// Try member's address as last resort.
				member, mErr := c.GetMember(ctx)
				if mErr == nil && member.Address.PostalCode != "" {
					postalCode = member.Address.PostalCode
				}
			}
			if postalCode != "" {
				stores, sErr := c.SearchStores(ctx, postalCode)
				if sErr == nil && len(stores) > 0 {
					storeID = stores[0].ID
				}
			}
		}

		if storeID == 0 {
			// NOTE: The bargainItems GraphQL endpoint is store-specific and
			// requires a store ID. Without one we cannot retrieve last-chance
			// items. Ask the user to supply store_id or postal_code.
			return errResult(
				"Cannot retrieve last-chance items without a store. " +
					"Please provide store_id or postal_code. " +
					"Example: {\"store_id\": 1234} or {\"postal_code\": \"1011AB\"}",
			), nil
		}

		bargains, err := c.GetBargains(ctx, storeID)
		if err != nil {
			return errResult(fmt.Sprintf("Failed to get bargains for store %d: %v", storeID, err)), nil
		}

		type item struct {
			ID                 int     `json:"id"`
			Title              string  `json:"title"`
			Brand              string  `json:"brand,omitempty"`
			Category           string  `json:"category,omitempty"`
			MarkdownType       string  `json:"markdown_type,omitempty"`
			DiscountPercentage float64 `json:"discount_percentage,omitempty"`
			ExpirationDate     string  `json:"expiration_date,omitempty"`
			Stock              int     `json:"stock,omitempty"`
			PriceWas           string  `json:"price_was,omitempty"`
			PriceNow           string  `json:"price_now"`
		}
		results := make([]item, 0, len(bargains))
		for i, b := range bargains {
			if i >= limit {
				break
			}
			// Parse expiration date for display
			expDate := b.ExpirationDate
			if t, err := time.Parse(time.RFC3339, expDate); err == nil {
				expDate = t.Format("2006-01-02")
			}
			results = append(results, item{
				ID:                 b.Product.ID,
				Title:              b.Product.Title,
				Brand:              b.Product.Brand,
				Category:           b.Category,
				MarkdownType:       b.MarkdownType,
				DiscountPercentage: b.MarkdownPercentage,
				ExpirationDate:     expDate,
				Stock:              b.Stock,
				PriceWas:           b.PriceWas,
				PriceNow:           b.PriceNow,
			})
		}
		return jsonResult(results)
	})
}

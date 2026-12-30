package tools

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	appie "github.com/gwillem/appie-go"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// RegisterFavoriteTools registers the tools for favourite lists.
func RegisterFavoriteTools(s *server.MCPServer, deps Deps) {
	registerGetFavoriteLists(s, deps)
	registerAddToFavoriteList(s, deps)
	registerRemoveFromFavoriteList(s, deps)
	registerGetFavoriteListItems(s, deps)
	registerFavoriteListToOrder(s, deps)
	registerClearFavoriteList(s, deps)
}

// --- ah_get_favorite_lists ---

func registerGetFavoriteLists(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_get_favorite_lists",
		readTool,
		mcp.WithTitleAnnotation("Albert Heijn: View Favourite Lists"),
		mcp.WithDescription(
			"List all Albert Heijn favorite/saved shopping lists with their names and item counts. "+
				"Use the returned list ID with ah_add_to_favorite_list or ah_remove_from_favorite_list.",
		),
	)
	addTool(s, deps, tool, func(ctx context.Context, req mcp.CallToolRequest, c *appie.Client) (*mcp.CallToolResult, error) {
		lists, err := c.GetShoppingLists(ctx, 0)
		if err != nil {
			return errResult(fmt.Sprintf("Failed to get favorite lists: %v", err)), nil
		}

		type entry struct {
			ID        string `json:"id"`
			Name      string `json:"name"`
			ItemCount int    `json:"item_count"`
		}
		results := make([]entry, 0, len(lists))
		for _, l := range lists {
			results = append(results, entry{ID: l.ID, Name: l.Name, ItemCount: l.ItemCount})
		}
		return jsonResult(results)
	})
}

// --- ah_add_to_favorite_list ---

func registerAddToFavoriteList(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_add_to_favorite_list",
		addingTool,
		mcp.WithTitleAnnotation("Albert Heijn: Add to Favourite List"),
		mcp.WithDescription(
			"Add products to a named Albert Heijn favorite list. "+
				"Get list_id from ah_get_favorite_lists.",
		),
		mcp.WithString("list_id",
			mcp.Required(),
			mcp.Description("Favorite list ID from ah_get_favorite_lists"),
		),
		mcp.WithArray("items",
			mcp.Required(),
			mcp.Description(`Products to add, e.g. [{"product_id": 123456, "quantity": 2}]`),
			mcp.Items(quantityItemSchema(1)),
		),
	)
	addTool(s, deps, tool, func(ctx context.Context, req mcp.CallToolRequest, c *appie.Client) (*mcp.CallToolResult, error) {
		listID := req.GetString("list_id", "")
		if listID == "" {
			return errResult("list_id is required"), nil
		}

		items, err := quantityItems(req, 1)
		if err != nil {
			return errResult(err.Error()), nil
		}
		listItems := make([]appie.ListItem, 0, len(items))
		for _, it := range items {
			listItems = append(listItems, appie.ListItem{ProductID: it.ProductID, Quantity: *it.Quantity})
		}
		if err := c.AddToFavoriteList(ctx, listID, listItems); err != nil {
			return errResult(fmt.Sprintf("Failed to add to favorite list: %v", err)), nil
		}
		return mcp.NewToolResultText(fmt.Sprintf("Added %d item(s) to favorite list %s.", len(listItems), listID)), nil
	})
}

// --- ah_remove_from_favorite_list ---

func registerRemoveFromFavoriteList(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_remove_from_favorite_list",
		changingTool,
		mcp.WithTitleAnnotation("Albert Heijn: Remove from Favourite List"),
		mcp.WithDescription(
			"Remove products from a named Albert Heijn favorite list. "+
				"Get list_id from ah_get_favorite_lists.",
		),
		mcp.WithString("list_id",
			mcp.Required(),
			mcp.Description("Favorite list ID from ah_get_favorite_lists"),
		),
		mcp.WithArray("product_ids",
			mcp.WithIntegerItems(),
			mcp.Required(),
			mcp.Description("JSON array of product IDs to remove, e.g. [123456, 789012]"),
		),
	)
	addTool(s, deps, tool, func(ctx context.Context, req mcp.CallToolRequest, c *appie.Client) (*mcp.CallToolResult, error) {
		listID := req.GetString("list_id", "")
		if listID == "" {
			return errResult("list_id is required"), nil
		}

		productIDs, err := listArg[int](req, "product_ids")
		if err != nil {
			return errResult(err.Error()), nil
		}
		if len(productIDs) == 0 {
			return errResult("product_ids must hold at least one product ID"), nil
		}

		if err := c.RemoveFromFavoriteList(ctx, listID, productIDs); err != nil {
			return errResult(fmt.Sprintf("Failed to remove from favorite list: %v", err)), nil
		}
		return mcp.NewToolResultText(fmt.Sprintf("Removed %d product(s) from favorite list %s.", len(productIDs), listID)), nil
	})
}

// --- ah_get_favorite_list_items ---

func registerGetFavoriteListItems(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_get_favorite_list_items",
		readTool,
		mcp.WithTitleAnnotation("Albert Heijn: View Favourite List Items"),
		mcp.WithDescription(
			"Get the items inside a specific Albert Heijn favorite/saved list. "+
				"Get list_id from ah_get_favorite_lists. "+
				"Returns id, product_id, name, and quantity for each item.",
		),
		mcp.WithString("list_id",
			mcp.Required(),
			mcp.Description("Favorite list ID from ah_get_favorite_lists"),
		),
	)
	addTool(s, deps, tool, func(ctx context.Context, req mcp.CallToolRequest, c *appie.Client) (*mcp.CallToolResult, error) {
		listID := strings.TrimSpace(req.GetString("list_id", ""))
		if listID == "" {
			return errResult("list_id is required"), nil
		}

		items, err := c.GetShoppingListItems(ctx, listID)
		if err != nil {
			return errResult(fmt.Sprintf("Failed to get favorite list items: %v", err)), nil
		}

		type entry struct {
			ID        string `json:"id"`
			ProductID int    `json:"product_id,omitempty"`
			Name      string `json:"name,omitempty"`
			Quantity  int    `json:"quantity"`
		}
		var pids []int
		for _, it := range items {
			if it.Name == "" && it.ProductID > 0 {
				pids = append(pids, it.ProductID)
			}
		}
		titles := map[int]string{}
		products, pErr := c.GetProductsByIDs(ctx, pids)
		if pErr != nil {
			LogWarn("ah_get_favorite_list_items", "product names unavailable: %v", pErr)
		}
		for _, p := range products {
			titles[p.ID] = p.Title
		}
		results := make([]entry, 0, len(items))
		for _, it := range items {
			results = append(results, entry{ID: it.ID, ProductID: it.ProductID, Name: cmp.Or(it.Name, titles[it.ProductID]), Quantity: it.Quantity})
		}
		return jsonResult(results)
	})
}

// --- ah_favorite_list_to_order ---

func registerFavoriteListToOrder(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_favorite_list_to_order",
		changingTool,
		mcp.WithTitleAnnotation("Albert Heijn: Favourite List to Cart"),
		mcp.WithDescription(
			"Add all products of an Albert Heijn favorite list to the online order (cart). "+
				"For products already in the cart, the list quantity replaces the cart quantity. "+
				"Get list_id from ah_get_favorite_lists. Use ah_get_cart to review the result.",
		),
		mcp.WithString("list_id",
			mcp.Required(),
			mcp.Description("Favorite list ID from ah_get_favorite_lists"),
		),
	)
	addTool(s, deps, tool, func(ctx context.Context, req mcp.CallToolRequest, c *appie.Client) (*mcp.CallToolResult, error) {
		listID := strings.TrimSpace(req.GetString("list_id", ""))
		if listID == "" {
			return errResult("list_id is required"), nil
		}

		items, err := c.GetShoppingListItems(ctx, listID)
		if err != nil {
			return errResult(fmt.Sprintf("Failed to read favorite list: %v", err)), nil
		}
		if !slices.ContainsFunc(items, func(it appie.ListItem) bool { return it.ProductID > 0 }) {
			return errResult("no products on this favorite list"), nil
		}

		// GetOrder must be called first to cache the active order ID for the header.
		if _, err := c.GetOrder(ctx); err != nil {
			return errResult(fmt.Sprintf("Failed to get active order: %v", err)), nil
		}
		if err := c.FavoriteListToOrder(ctx, listID); err != nil {
			return errResult(fmt.Sprintf("Failed to move favorite list to order: %v", err)), nil
		}
		return mcp.NewToolResultText(fmt.Sprintf("Products from favorite list %s added to your online order. Use ah_get_cart to review.", listID)), nil
	})
}

// --- ah_clear_favorite_list ---

func registerClearFavoriteList(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_clear_favorite_list",
		changingTool,
		mcp.WithTitleAnnotation("Albert Heijn: Clear Favourite List"),
		mcp.WithDescription(
			"Remove ALL items from an Albert Heijn favorite list. "+
				"Get list_id from ah_get_favorite_lists. "+
				"Irreversible — requires confirm=\"yes\".",
		),
		mcp.WithString("list_id",
			mcp.Required(),
			mcp.Description("Favorite list ID from ah_get_favorite_lists"),
		),
		mcp.WithString("confirm",
			mcp.Enum("yes"),
			mcp.Required(),
			mcp.Description("Must be \"yes\" to confirm clearing the list"),
		),
	)
	addTool(s, deps, tool, func(ctx context.Context, req mcp.CallToolRequest, c *appie.Client) (*mcp.CallToolResult, error) {
		if req.GetString("confirm", "") != "yes" {
			return errResult("confirm must be \"yes\" to clear the favorite list"), nil
		}

		listID := strings.TrimSpace(req.GetString("list_id", ""))
		if listID == "" {
			return errResult("list_id is required"), nil
		}

		if err := c.ClearFavoriteList(ctx, listID); err != nil {
			return errResult(fmt.Sprintf("Failed to clear favorite list: %v", err)), nil
		}
		return mcp.NewToolResultText(fmt.Sprintf("Favorite list %s cleared.", listID)), nil
	})
}

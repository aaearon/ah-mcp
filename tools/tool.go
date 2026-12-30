package tools

import (
	"context"
	"encoding/json"
	"fmt"

	appie "github.com/gwillem/appie-go"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// Instructions tell the model what applies to more than one tool.
const Instructions = `Tools for the user's own account at Albert Heijn (AH), a Dutch supermarket. Prices are in euros.

- For a morning brief or a regular check, start with ah_get_overview: one call that says whether anything needs the user.
- Three places hold products. The shopping list (boodschappenlijst) is for shopping. The cart is the active online order. Favourite lists (lijstjes) are saved lists. If the user does not say which, use the shopping list.
- Find product IDs with ah_search_products; Dutch terms work best. Never guess an ID.
- For a recipe, use ah_search_recipes and then ah_add_recipe_to_shopping_list.
- For what the user usually buys, use ah_get_frequent_items. For which of that is on bonus, use ah_get_bonus_offers with previously_bought=true.
- These tools cannot place an order, book a delivery slot, or submit a changed order. The user does that in the AH app.`

// Deps is what the tools need from the server.
type Deps struct {
	// RemoteMode says that the server cannot open a browser for the user.
	RemoteMode bool
	// IsAuthenticated reports whether there is a login that AH has not refused.
	IsAuthenticated func() bool
	// RefreshIfNeeded renews the access token if it is about to expire. Call it before
	// GetClient, whose client does not do so.
	RefreshIfNeeded func(ctx context.Context) error
	GetClient       func() (*appie.Client, error)
	// StartOAuthFlow starts a login. It returns the URL to open and a channel that
	// receives the outcome.
	StartOAuthFlow func() (loginURL string, done <-chan error, err error)
	Logout         func() error
	ServerVersion  string
	AppieVersion   string // version of the appie-go library
}

// Register registers all tools.
func Register(s *server.MCPServer, deps Deps) {
	RegisterLoginTool(s, deps)
	RegisterOverviewTool(s, deps)
	RegisterMemberTools(s, deps)
	RegisterProductTools(s, deps)
	RegisterBonusTools(s, deps)
	RegisterRecipeTools(s, deps)
	RegisterShoppingListTools(s, deps)
	RegisterFavoriteTools(s, deps)
	RegisterCartTools(s, deps)
	RegisterOrderTools(s, deps)
	RegisterDeliveryTools(s, deps)
	RegisterReceiptTools(s, deps)
	RegisterPurchaseTools(s, deps)
	RegisterStoreTools(s, deps)
	RegisterInfoTool(s, deps)
}

// toolHandler is a tool that needs the AH account.
type toolHandler func(ctx context.Context, req mcp.CallToolRequest, c *appie.Client) (*mcp.CallToolResult, error)

// addTool registers a tool that needs the AH account. It answers for h when there is
// no login.
func addTool(s *server.MCPServer, deps Deps, tool mcp.Tool, h toolHandler) {
	s.AddTool(tool, func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if !deps.IsAuthenticated() {
			return notAuthResult(), nil
		}
		if err := deps.RefreshIfNeeded(ctx); err != nil {
			return errResult(fmt.Sprintf("Token refresh failed: %v", err)), nil
		}
		c, err := deps.GetClient()
		if err != nil {
			return errResult(fmt.Sprintf("Client error: %v", err)), nil
		}
		return h(ctx, req, c)
	})
}

// The hints tell clients when to ask the user before a call. Every tool starts its
// options with one of these.
var (
	// readTool only reads.
	readTool = hints(true, false, true)
	// addingTool adds something; calling it twice adds it twice.
	addingTool = hints(false, false, false)
	// switchingTool sets something that can be set back.
	switchingTool = hints(false, false, true)
	// changingTool overwrites or removes something.
	changingTool = hints(false, true, true)
)

func hints(readOnly, destructive, idempotent bool) mcp.ToolOption {
	return func(t *mcp.Tool) {
		t.Annotations.ReadOnlyHint = mcp.ToBoolPtr(readOnly)
		t.Annotations.DestructiveHint = mcp.ToBoolPtr(destructive)
		t.Annotations.IdempotentHint = mcp.ToBoolPtr(idempotent)
		t.Annotations.OpenWorldHint = mcp.ToBoolPtr(true)
	}
}

// listArg reads an array argument. Some clients send it as a string that holds a
// JSON array. A missing argument is an empty list.
func listArg[T any](req mcp.CallToolRequest, key string) ([]T, error) {
	var data []byte
	switch v := req.GetArguments()[key].(type) {
	case nil:
		return nil, nil
	case string:
		data = []byte(v)
	default:
		var err error
		if data, err = json.Marshal(v); err != nil {
			return nil, fmt.Errorf("%s: %w", key, err)
		}
	}
	if len(data) == 0 {
		return nil, nil
	}
	var list []T
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, fmt.Errorf("%s must be a JSON array of the declared type: %w", key, err)
	}
	return list, nil
}

// limitArg reads the limit argument, kept between 1 and most.
func limitArg(req mcp.CallToolRequest, def, most int) int {
	return min(max(req.GetInt("limit", def), 1), most)
}

func notAuthResult() *mcp.CallToolResult {
	return errResult("Not logged in to Albert Heijn. Connect the server again in the client's settings, or call ah_login.")
}

func errResult(msg string) *mcp.CallToolResult {
	return mcp.NewToolResultError(msg)
}

// jsonResult returns v as compact JSON, which costs the model fewer tokens than
// indented JSON.
func jsonResult(v any) (*mcp.CallToolResult, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return errResult(fmt.Sprintf("marshal result: %v", err)), nil
	}
	return mcp.NewToolResultText(string(data)), nil
}

// quantityItem is a product and how many of it.
type quantityItem struct {
	ProductID int  `json:"product_id"`
	Quantity  *int `json:"quantity"`
}

func quantityItemSchema(minimum int) map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"product_id": map[string]any{"type": "integer", "minimum": 1},
			"quantity":   map[string]any{"type": "integer", "minimum": minimum, "maximum": maxQuantity},
		},
		"required": []string{"product_id", "quantity"},
	}
}

const maxQuantity = 99

// quantityItems reads the items argument. Every item must be valid, so that nothing
// is left out without the user knowing.
func quantityItems(req mcp.CallToolRequest, minimum int) ([]quantityItem, error) {
	items, err := listArg[quantityItem](req, "items")
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("items must hold at least one product")
	}
	for i, it := range items {
		if it.ProductID < 1 || it.Quantity == nil || *it.Quantity < minimum || *it.Quantity > maxQuantity {
			return nil, fmt.Errorf("item %d needs a product_id and a quantity of %d to %d", i+1, minimum, maxQuantity)
		}
	}
	return items, nil
}

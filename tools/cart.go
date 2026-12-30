package tools

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	appie "github.com/gwillem/appie-go"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// RegisterCartTools registers the tools for the cart, which is AH's active order.
func RegisterCartTools(s *server.MCPServer, deps Deps) {
	registerGetCart(s, deps)
	registerUpdateCartItems(s, deps)
	registerClearCart(s, deps)
}

// --- ah_get_cart ---

func registerGetCart(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_get_cart",
		readTool,
		mcp.WithTitleAnnotation("Albert Heijn: View Cart"),
		mcp.WithDescription(
			"View the current Albert Heijn online shopping cart (active order). "+
				"Returns the order state, all items with names and quantities, "+
				"total price, and total discount. "+
				"Use ah_update_cart_items to change it.",
		),
	)
	addTool(s, deps, tool, func(ctx context.Context, req mcp.CallToolRequest, c *appie.Client) (*mcp.CallToolResult, error) {
		order, err := c.GetOrder(ctx)
		if err != nil {
			return errResult(fmt.Sprintf("Failed to get cart: %v", err)), nil
		}

		type cartItem struct {
			ProductID int     `json:"product_id"`
			Name      string  `json:"name,omitempty"`
			Quantity  int     `json:"quantity"`
			Price     float64 `json:"price,omitempty"`
		}
		type cartResult struct {
			ID            string     `json:"id"`
			State         string     `json:"state"`
			Items         []cartItem `json:"items"`
			TotalPrice    float64    `json:"total_price"`
			TotalDiscount float64    `json:"total_discount,omitempty"`
		}
		items := make([]cartItem, 0, len(order.Items))
		for _, it := range order.Items {
			ci := cartItem{ProductID: it.ProductID, Quantity: it.Quantity}
			if it.Product != nil {
				ci.Name = it.Product.Title
				ci.Price = it.Product.Price.Now
			}
			items = append(items, ci)
		}
		return jsonResult(cartResult{
			ID:            order.ID,
			State:         order.State,
			Items:         items,
			TotalPrice:    order.TotalPrice,
			TotalDiscount: order.TotalDiscount,
		})
	})
}

// --- ah_update_cart_items ---

func registerUpdateCartItems(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_update_cart_items",
		changingTool,
		mcp.WithTitleAnnotation("Albert Heijn: Update Cart Items"),
		mcp.WithDescription(
			"Set the quantity of products in the Albert Heijn cart: add, change, or remove them with quantity 0. "+
				"The quantity replaces the one in the cart. "+
				"After ah_reopen_order, the cart is the reopened order. "+
				"Reads the cart back and returns an error if AH did not apply the change. "+
				"Get product_id from ah_search_products or ah_get_cart.",
		),
		mcp.WithArray("items",
			mcp.Required(),
			mcp.Description(`Products to set, e.g. [{"product_id": 123456, "quantity": 2}]; quantity 0 removes one`),
			mcp.Items(quantityItemSchema(0)),
		),
	)
	addTool(s, deps, tool, func(ctx context.Context, req mcp.CallToolRequest, c *appie.Client) (*mcp.CallToolResult, error) {
		items, err := quantityItems(req, 0)
		if err != nil {
			return errResult(err.Error()), nil
		}
		orderItems := make([]appie.OrderItem, 0, len(items))
		for _, it := range items {
			orderItems = append(orderItems, appie.OrderItem{ProductID: it.ProductID, Quantity: *it.Quantity})
		}

		return setCartResult(ctx, c, orderItems), nil
	})
}

// unverifiedError means that the cart update was sent, but that the cart could not
// be read back.
type unverifiedError struct{ error }

// setCartQuantities sets the quantities in the cart and reads it back. unapplied
// holds the ids of the products that AH did not set. An unverifiedError means that
// the update was sent; other errors mean that it failed.
func setCartQuantities(ctx context.Context, c *appie.Client, items []appie.OrderItem) (order *appie.Order, unapplied []string, err error) {
	// GetOrder must be called first to cache the active order ID for the header.
	if _, err := c.GetOrder(ctx); err != nil {
		return nil, nil, fmt.Errorf("get active order: %w", err)
	}
	if err := c.AddToOrder(ctx, items); err != nil {
		return nil, nil, fmt.Errorf("update the cart: %w", err)
	}
	// AH can report success without changing a reopened order.
	if order, err = c.GetOrder(ctx); err != nil {
		return nil, nil, unverifiedError{err}
	}
	return order, unappliedProducts(items, order.Items), nil
}

// setCartResult sets the quantities in the cart and tells what came of it.
func setCartResult(ctx context.Context, c *appie.Client, items []appie.OrderItem) *mcp.CallToolResult {
	order, unapplied, err := setCartQuantities(ctx, c, items)
	var unverified unverifiedError
	switch {
	case errors.As(err, &unverified):
		return mcp.NewToolResultText(fmt.Sprintf(
			"The update was sent but could not be verified: %v. Check it with ah_get_cart.", unverified.error,
		))
	case err != nil:
		return errResult(fmt.Sprintf("Failed to %v", err))
	case len(unapplied) > 0:
		return errResult(fmt.Sprintf(
			"The change was not applied for product id(s) %s. Please make this change in the AH app.",
			strings.Join(unapplied, ", "),
		))
	}
	products := map[int]bool{}
	for _, it := range items {
		products[it.ProductID] = true
	}
	result := fmt.Sprintf("Cart updated: %d product(s) set. Total: €%.2f.", len(products), order.TotalPrice)
	if order.State == "REOPENED" {
		result += " This is a reopened order: confirm it in the AH app before its closing time to keep the changes. ah_revert_order discards them."
	}
	return mcp.NewToolResultText(result)
}

// unappliedProducts returns the ids of requested products whose quantity in the
// order differs from the requested one.
func unappliedProducts(requested, ordered []appie.OrderItem) []string {
	want, got := map[int]int{}, map[int]int{}
	for _, it := range requested {
		want[it.ProductID] += it.Quantity
	}
	for _, it := range ordered {
		got[it.ProductID] += it.Quantity
	}
	var ids []string
	for _, pid := range slices.Sorted(maps.Keys(want)) {
		if got[pid] != want[pid] {
			ids = append(ids, strconv.Itoa(pid))
		}
	}
	return ids
}

// --- ah_clear_cart ---

func registerClearCart(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_clear_cart",
		changingTool,
		mcp.WithTitleAnnotation("Albert Heijn: Clear Cart"),
		mcp.WithDescription(
			"Remove ALL items from the Albert Heijn shopping cart. "+
				"Irreversible — requires confirm=\"yes\" to prevent accidental use.",
		),
		mcp.WithString("confirm",
			mcp.Enum("yes"),
			mcp.Required(),
			mcp.Description(`Must be "yes" to confirm clearing the entire cart`),
		),
	)
	addTool(s, deps, tool, func(ctx context.Context, req mcp.CallToolRequest, c *appie.Client) (*mcp.CallToolResult, error) {
		if req.GetString("confirm", "") != "yes" {
			return errResult(`confirm must be "yes" to clear the cart`), nil
		}

		if err := c.ClearOrder(ctx); err != nil {
			return errResult(fmt.Sprintf("Failed to clear cart: %v", err)), nil
		}
		return mcp.NewToolResultText("Shopping cart cleared."), nil
	})
}

package tools

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strconv"

	appie "github.com/gwillem/appie-go"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// RegisterOrderTools registers the tools for online orders.
func RegisterOrderTools(s *server.MCPServer, deps Deps) {
	registerGetOrders(s, deps)
	registerGetOrderDetails(s, deps)
	registerReopenOrder(s, deps)
	registerRevertOrder(s, deps)
}

// --- ah_get_orders ---

func registerGetOrders(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_get_orders",
		readTool,
		mcp.WithTitleAnnotation("Albert Heijn: Orders"),
		mcp.WithDescription(
			"List Albert Heijn online orders: the upcoming ones, or with past=true the delivered and cancelled ones. "+
				"Returns id, date, time_window, total_price, status, shopping_type. Upcoming orders also have "+
				"modifiable and closing_time, the deadline for changes, and the delivery method. "+
				"Use the id with ah_get_order_details for the products, or with ah_reopen_order to change an upcoming order.",
		),
		mcp.WithBoolean("past",
			mcp.DefaultBool(false),
			mcp.Description("List past orders instead of upcoming ones (default false)"),
		),
		mcp.WithInteger("limit",
			mcp.Description("Maximum number of orders to return (default 10)"),
		),
	)
	addTool(s, deps, tool, func(ctx context.Context, req mcp.CallToolRequest, c *appie.Client) (*mcp.CallToolResult, error) {
		limit := req.GetInt("limit", 10)
		if limit <= 0 {
			limit = 10
		}
		past := req.GetBool("past", false)

		var fulfillments []appie.Fulfillment
		var err error
		if past {
			fulfillments, err = c.GetOrderHistory(ctx, limit)
		} else {
			fulfillments, err = c.GetFulfillments(ctx)
		}
		if err != nil {
			return errResult(fmt.Sprintf("Failed to get orders: %v", err)), nil
		}

		type orderEntry struct {
			ID             int     `json:"id"`
			Date           string  `json:"date,omitempty"`
			TimeWindow     string  `json:"time_window,omitempty"`
			TotalPrice     float64 `json:"total_price"`
			Status         string  `json:"status"`
			ShoppingType   string  `json:"shopping_type,omitempty"`
			DeliveryMethod string  `json:"delivery_method,omitempty"`
			Modifiable     *bool   `json:"modifiable,omitempty"`
			ClosingTime    string  `json:"closing_time,omitempty"`
		}
		results := make([]orderEntry, 0, len(fulfillments))
		for _, f := range fulfillments[:min(limit, len(fulfillments))] {
			entry := orderEntry{
				ID:           f.OrderID,
				Date:         cmp.Or(f.Delivery.Slot.DateDisplay, f.Delivery.Slot.Date),
				TimeWindow:   f.Delivery.Slot.TimeDisplay,
				TotalPrice:   f.TotalPrice,
				Status:       f.Status,
				ShoppingType: f.ShoppingType,
			}
			if !past {
				// AH's own modifiable flag stays true after the cut-off.
				modifiable := f.Modifiable && !f.IsAfterCutOff
				entry.Modifiable = &modifiable
				entry.ClosingTime = f.ClosingDateTime
				entry.DeliveryMethod = f.Delivery.Method
			}
			results = append(results, entry)
		}
		return jsonResult(results)
	})
}

// --- ah_get_order_details ---

func registerGetOrderDetails(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_get_order_details",
		readTool,
		mcp.WithTitleAnnotation("Albert Heijn: Order Details"),
		mcp.WithDescription(
			"Get the full item list for a specific Albert Heijn delivery order by its ID. "+
				"Returns all products with names, quantities, and prices. "+
				"Delivered orders also have delivered_quantity and invoice_id, and their item "+
				"prices are today's prices, not the price paid. "+
				"Get order_id from ah_get_orders.",
		),
		mcp.WithInteger("order_id",
			mcp.Required(),
			mcp.Description("Numeric order ID from ah_get_orders"),
		),
	)
	addTool(s, deps, tool, func(ctx context.Context, req mcp.CallToolRequest, c *appie.Client) (*mcp.CallToolResult, error) {
		orderID := req.GetInt("order_id", 0)
		if orderID == 0 {
			return errResult("order_id is required"), nil
		}

		type itemEntry struct {
			ProductID         int     `json:"product_id"`
			Name              string  `json:"name,omitempty"`
			Quantity          int     `json:"quantity"`
			DeliveredQuantity *int    `json:"delivered_quantity,omitempty"`
			Price             float64 `json:"price,omitempty"`
		}
		type orderResult struct {
			ID            string      `json:"id"`
			State         string      `json:"state"`
			Items         []itemEntry `json:"items"`
			TotalPrice    float64     `json:"total_price"`
			TotalDiscount float64     `json:"total_discount,omitempty"`
			InvoiceID     string      `json:"invoice_id,omitempty"`
		}

		order, err := c.GetOrderDetails(ctx, orderID)
		if err != nil && !errors.Is(err, appie.ErrOrderNotFound) {
			return errResult(fmt.Sprintf("Failed to get order details for %d: %v", orderID, err)), nil
		}

		// Past orders are only available as a fulfillment.
		if err != nil || len(order.Items) == 0 {
			detail, dErr := c.GetFulfillmentDetail(ctx, orderID)
			switch {
			case dErr == nil:
				items := make([]itemEntry, 0, len(detail.OrderLines))
				for _, line := range detail.OrderLines {
					if line.Product == nil {
						continue
					}
					delivered := line.AllocatedQuantity
					items = append(items, itemEntry{
						ProductID:         line.Product.ID,
						Name:              line.Product.Title,
						Quantity:          line.Quantity,
						DeliveredQuantity: &delivered,
						Price:             line.Product.CurrentPrice,
					})
				}
				return jsonResult(orderResult{
					ID:            strconv.Itoa(detail.OrderID),
					State:         detail.Delivery.Status,
					Items:         items,
					TotalPrice:    detail.TotalPrice,
					TotalDiscount: detail.Discount,
					InvoiceID:     detail.InvoiceID,
				})
			// An empty order that was never submitted has no fulfillment.
			case err != nil || !errors.Is(dErr, appie.ErrOrderNotFound):
				return errResult(fmt.Sprintf("Failed to get order details for %d: %v", orderID, dErr)), nil
			}
		}

		items := make([]itemEntry, 0, len(order.Items))
		for _, it := range order.Items {
			ie := itemEntry{ProductID: it.ProductID, Quantity: it.Quantity}
			if it.Product != nil {
				ie.Name = it.Product.Title
				ie.Price = it.Product.Price.Now
			}
			items = append(items, ie)
		}
		return jsonResult(orderResult{
			ID:            order.ID,
			State:         order.State,
			Items:         items,
			TotalPrice:    order.TotalPrice,
			TotalDiscount: order.TotalDiscount,
		})
	})
}

// --- ah_reopen_order ---

func registerReopenOrder(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_reopen_order",
		changingTool,
		mcp.WithTitleAnnotation("Albert Heijn: Reopen Order for Editing"),
		mcp.WithDescription(
			"Unlock a submitted AH delivery order so its items can be changed. "+
				"The order becomes the active order again (REOPENED state). "+
				"Edits only take effect once the user confirms the order in the AH app before "+
				"its closing time. ah_revert_order does NOT save edits: it discards them and "+
				"restores the previously submitted order — use it only to abandon an edit. "+
				"Only works before the order's closing time; returns an error if too late. "+
				"Get order_id from ah_get_orders (check modifiable=true first).",
		),
		mcp.WithInteger("order_id",
			mcp.Required(),
			mcp.Description("Numeric order ID from ah_get_orders"),
		),
	)
	addTool(s, deps, tool, func(ctx context.Context, req mcp.CallToolRequest, c *appie.Client) (*mcp.CallToolResult, error) {
		orderID := req.GetInt("order_id", 0)
		if orderID == 0 {
			return errResult("order_id is required"), nil
		}

		if err := c.ReopenOrder(ctx, orderID); err != nil {
			return errResult(fmt.Sprintf("Failed to reopen order %d: %v", orderID, err)), nil
		}
		return mcp.NewToolResultText(fmt.Sprintf(
			"Order %d is now unlocked (REOPENED). Use ah_update_cart_items to make changes, then confirm the order in the AH app to keep them (ah_revert_order discards them).",
			orderID,
		)), nil
	})
}

// --- ah_revert_order ---

func registerRevertOrder(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_revert_order",
		changingTool,
		mcp.WithTitleAnnotation("Albert Heijn: Discard Order Edits"),
		mcp.WithDescription(
			"Cancel editing a reopened AH delivery order: DISCARDS all changes made since "+
				"ah_reopen_order and restores the previously submitted order (AH orderRevert). "+
				"It does not save edits — to keep them the user must confirm the order in the AH app. "+
				"Use it to abandon an edit or recover after a failed edit. "+
				"Clears the active order state on the client so the shopping cart works normally again.",
		),
		mcp.WithInteger("order_id",
			mcp.Required(),
			mcp.Description("Numeric order ID — same value passed to ah_reopen_order"),
		),
	)
	addTool(s, deps, tool, func(ctx context.Context, req mcp.CallToolRequest, c *appie.Client) (*mcp.CallToolResult, error) {
		orderID := req.GetInt("order_id", 0)
		if orderID == 0 {
			return errResult("order_id is required"), nil
		}

		if err := c.RevertOrder(ctx, orderID); err != nil {
			return errResult(fmt.Sprintf("Failed to revert order %d: %v", orderID, err)), nil
		}
		return mcp.NewToolResultText(fmt.Sprintf(
			"Order %d restored to its previously submitted state; changes made since reopening were discarded.",
			orderID,
		)), nil
	})
}

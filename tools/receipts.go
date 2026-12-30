package tools

import (
	"context"
	"fmt"
	"time"

	appie "github.com/gwillem/appie-go"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// RegisterReceiptTools registers the tools for in-store receipts.
func RegisterReceiptTools(s *server.MCPServer, deps Deps) {
	registerGetReceipts(s, deps)
	registerGetReceiptDetails(s, deps)
}

// --- ah_get_receipts ---

func registerGetReceipts(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_get_receipts",
		readTool,
		mcp.WithTitleAnnotation("Albert Heijn: Receipts"),
		mcp.WithDescription(
			"List recent Albert Heijn in-store receipts (kassabonnen). "+
				"Returns receipt id, date, and total amount. "+
				"Use ah_get_receipt_details with the id to see individual items.",
		),
		mcp.WithInteger("limit",
			mcp.Description("Maximum number of receipts to return (default 10)"),
		),
	)
	addTool(s, deps, tool, func(ctx context.Context, req mcp.CallToolRequest, c *appie.Client) (*mcp.CallToolResult, error) {
		limit := req.GetInt("limit", 10)

		if limit <= 0 {
			limit = 10
		}

		type entry struct {
			ID          string  `json:"id"`
			Date        string  `json:"date"`
			TotalAmount float64 `json:"total_amount"`
		}
		results := make([]entry, 0)
		for r, err := range c.Receipts(ctx) {
			if err != nil {
				return errResult(fmt.Sprintf("Failed to get receipts: %v", err)), nil
			}
			// Reformat ISO datetime to readable date
			date := r.Date
			if t, err := time.Parse(time.RFC3339, date); err == nil {
				date = t.Format("2006-01-02 15:04")
			}
			results = append(results, entry{
				ID:          r.TransactionID,
				Date:        date,
				TotalAmount: r.TotalAmount,
			})
			if len(results) >= limit {
				break
			}
		}
		return jsonResult(results)
	})
}

// --- ah_get_receipt_details ---

func registerGetReceiptDetails(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_get_receipt_details",
		readTool,
		mcp.WithTitleAnnotation("Albert Heijn: Receipt Details"),
		mcp.WithDescription(
			"Get full details of a single Albert Heijn in-store receipt (kassabon) by its id. "+
				"Returns all purchased items with name, quantity, unit price and line total, "+
				"plus any discounts and payment method. "+
				"Items with a product_id can be used with ah_get_products and the shopping list and cart tools. "+
				"Get the id from ah_get_receipts first.",
		),
		mcp.WithString("id",
			mcp.Required(),
			mcp.Description("Receipt transaction ID from ah_get_receipts"),
		),
	)
	addTool(s, deps, tool, func(ctx context.Context, req mcp.CallToolRequest, c *appie.Client) (*mcp.CallToolResult, error) {
		id := req.GetString("id", "")
		if id == "" {
			return errResult("id is required"), nil
		}

		receipt, err := c.GetReceipt(ctx, id)
		if err != nil {
			return errResult(fmt.Sprintf("Failed to get receipt %s: %v", id, err)), nil
		}

		type itemEntry struct {
			Name      string  `json:"name"`
			Quantity  int     `json:"quantity,omitempty"`
			UnitPrice float64 `json:"unit_price,omitempty"`
			Total     float64 `json:"total"`
			ProductID int     `json:"product_id,omitempty"`
		}
		type discountEntry struct {
			Name   string  `json:"name"`
			Amount float64 `json:"amount"`
		}
		type paymentEntry struct {
			Method string  `json:"method"`
			Amount float64 `json:"amount"`
		}
		type result struct {
			ID        string          `json:"id"`
			Items     []itemEntry     `json:"items"`
			Discounts []discountEntry `json:"discounts,omitempty"`
			Payments  []paymentEntry  `json:"payments,omitempty"`
		}

		items := make([]itemEntry, 0, len(receipt.Items))
		for _, it := range receipt.Items {
			items = append(items, itemEntry{
				Name:      it.Description,
				Quantity:  it.Quantity,
				UnitPrice: it.UnitPrice,
				Total:     it.Amount,
				ProductID: it.WebshopID,
			})
		}
		discounts := make([]discountEntry, 0, len(receipt.Discounts))
		for _, d := range receipt.Discounts {
			discounts = append(discounts, discountEntry{Name: d.Name, Amount: d.Amount})
		}
		payments := make([]paymentEntry, 0, len(receipt.Payments))
		for _, p := range receipt.Payments {
			payments = append(payments, paymentEntry{Method: p.Method, Amount: p.Amount})
		}

		return jsonResult(result{
			ID:        receipt.TransactionID,
			Items:     items,
			Discounts: discounts,
			Payments:  payments,
		})
	})
}

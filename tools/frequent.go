package tools

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	appie "github.com/gwillem/appie-go"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// --- ah_get_frequent_items ---

const (
	maxPastOrders       = 50
	maxFrequentReceipts = 100
	frequentConcurrency = 5
)

type frequentParams struct {
	months   int
	source   string // "all", "online" or "in_store"
	minCount int
	limit    int
}

type frequentProduct struct {
	ProductName    string `json:"product_name"`
	ProductID      int    `json:"product_id,omitempty"`
	Count          int    `json:"count"`
	OnlineCount    int    `json:"online_count"`
	InStoreCount   int    `json:"in_store_count"`
	LastBoughtDate string `json:"last_bought_date"`
}

type frequentResult struct {
	FromDate      string            `json:"from_date"`
	OnlineOrders  int               `json:"online_orders"`
	StoreReceipts int               `json:"store_receipts"`
	Products      []frequentProduct `json:"products"`
	Warnings      []string          `json:"warnings,omitempty"`
}

// purchase is one online order or one in-store receipt.
type purchase struct {
	date    string // YYYY-MM-DD
	inStore bool
	lines   []purchaseLine
}

type purchaseLine struct {
	productID int    // webshop id, 0 if unknown
	name      string // product title online, till text in store
}

func registerGetFrequentItems(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_get_frequent_items",
		mcp.WithTitleAnnotation("Albert Heijn: Frequently Bought Items"),
		mcp.WithReadOnlyHintAnnotation(true),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
		mcp.WithOpenWorldHintAnnotation(true),
		mcp.WithDescription(fmt.Sprintf(
			"Count the purchases of the last months, online and in store, per product. "+
				"Use it for staples and shopping list suggestions. "+
				"Reads open orders, at most the %d most recent past orders and at most %d in-store receipts. "+
				"ah_get_previously_bought lists everything ever bought without counts; "+
				"ah_get_bonus_offers with previously_bought=true shows which of them are on bonus.",
			maxPastOrders, maxFrequentReceipts,
		)),
		mcp.WithNumber("months", mcp.Description("How many months back to look, 1-12 (default 3)")),
		mcp.WithString("source", mcp.Enum("all", "online", "in_store"),
			mcp.Description("Which purchases to count (default all)")),
		mcp.WithNumber("min_count", mcp.Description("Minimum number of orders and receipts a product must appear in (default 3)")),
		mcp.WithNumber("limit", mcp.Description("Maximum number of products, 1-200 (default 50)")),
	)
	s.AddTool(tool, func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if !deps.IsAuthenticated() {
			return notAuthResult(), nil
		}
		p := frequentParams{
			months: min(max(req.GetInt("months", 3), 1), 12),
			source: cmp.Or(req.GetString("source", ""), "all"),
			// min_order_count is the old name of min_count.
			minCount: req.GetInt("min_count", req.GetInt("min_order_count", 3)),
			limit:    min(max(req.GetInt("limit", 50), 1), 200),
		}
		if !slices.Contains([]string{"all", "online", "in_store"}, p.source) {
			return errResult(fmt.Sprintf("Invalid source %q: use all, online or in_store", p.source)), nil
		}
		if err := refreshTokens(ctx, deps); err != nil {
			return errResult(fmt.Sprintf("Token refresh failed: %v", err)), nil
		}
		c, err := deps.GetClient()
		if err != nil {
			return errResult(fmt.Sprintf("Client error: %v", err)), nil
		}

		loc, err := time.LoadLocation("Europe/Amsterdam")
		if err != nil {
			loc = time.UTC
		}
		res, err := collectFrequentItems(ctx, c, p, time.Now().In(loc))
		if err != nil {
			return errResult(fmt.Sprintf("Failed to get purchases: %v", err)), nil
		}
		return jsonResult(res)
	})
}

// collectFrequentItems fetches the purchases of the months before today and
// counts them per product. It fails only if no requested source could be read.
func collectFrequentItems(ctx context.Context, c *appie.Client, p frequentParams, today time.Time) (*frequentResult, error) {
	from := today.AddDate(0, -p.months, 0).Format(time.DateOnly)
	res := &frequentResult{FromDate: from}
	sem := make(chan struct{}, frequentConcurrency)

	var purchases []purchase
	var failures []error
	sources := 0

	read := func(enabled bool, kind string, read *int, list func() ([]func() (purchase, error), error)) {
		if !enabled {
			return
		}
		sources++
		fetches, err := list()
		if err != nil {
			LogWarn("ah_get_frequent_items", "could not list %ss: %v", kind, err)
			res.Warnings = append(res.Warnings, fmt.Sprintf("%ss could not be read: %v", kind, err))
			failures = append(failures, err)
			return
		}
		got, err := fetchPurchases(sem, fetches)
		*read = len(got)
		purchases = append(purchases, got...)
		if failed := len(fetches) - len(got); failed > 0 {
			LogWarn("ah_get_frequent_items", "could not read %d %s(s): %v", failed, kind, err)
			res.Warnings = append(res.Warnings, fmt.Sprintf("%d %s(s) could not be read", failed, kind))
			if len(got) == 0 {
				failures = append(failures, err)
			}
		}
	}
	read(p.source != "in_store", "online order", &res.OnlineOrders, func() ([]func() (purchase, error), error) {
		return onlinePurchases(ctx, c, from)
	})
	read(p.source != "online", "store receipt", &res.StoreReceipts, func() ([]func() (purchase, error), error) {
		return storePurchases(ctx, c, from)
	})
	if len(failures) == sources {
		return nil, errors.Join(failures...)
	}

	res.Products = countPurchases(purchases, p.minCount, p.limit)
	nameStoreProducts(ctx, c, res.Products)
	return res, nil
}

// fetchPurchases runs the fetches, limited by sem. It returns the purchases that
// could be read, in order, and one of the errors of those that could not.
func fetchPurchases(sem chan struct{}, fetches []func() (purchase, error)) ([]purchase, error) {
	results := make([]purchase, len(fetches))
	errs := make([]error, len(fetches))
	var wg sync.WaitGroup
	for i, fetch := range fetches {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results[i], errs[i] = fetch()
		}()
	}
	wg.Wait()

	var got []purchase
	var lastErr error
	for i, err := range errs {
		if err != nil {
			lastErr = err
			continue
		}
		got = append(got, results[i])
	}
	return got, lastErr
}

// onlinePurchases lists the open and past orders delivered on or after from.
func onlinePurchases(ctx context.Context, c *appie.Client, from string) ([]func() (purchase, error), error) {
	open, err := c.GetFulfillments(ctx)
	if err != nil {
		return nil, err
	}
	past, err := c.GetOrderHistory(ctx, maxPastOrders)
	if err != nil {
		return nil, err
	}
	past = past[:min(len(past), maxPastOrders)]

	var fetches []func() (purchase, error)
	for i, f := range append(open, past...) {
		date, isOpen := f.Delivery.Slot.Date, i < len(open)
		if date < from || f.Status == string(appie.FulfillmentCancelled) {
			continue
		}
		fetches = append(fetches, func() (purchase, error) {
			var products map[int]string
			err := withRetry(ctx, "ah_get_frequent_items", func() (err error) {
				products, err = orderProducts(ctx, c, f.OrderID, isOpen)
				return err
			})
			p := purchase{date: date}
			for id, name := range products {
				p.lines = append(p.lines, purchaseLine{id, name})
			}
			return p, err
		})
	}
	return fetches, nil
}

// storePurchases lists the in-store receipts of on or after from.
func storePurchases(ctx context.Context, c *appie.Client, from string) ([]func() (purchase, error), error) {
	var fetches []func() (purchase, error)
	for r, err := range c.Receipts(ctx) { // newest first
		if err != nil {
			return nil, err
		}
		date := r.Date[:min(len(r.Date), len(time.DateOnly))]
		if date < from {
			break
		}
		fetches = append(fetches, func() (purchase, error) {
			var receipt *appie.Receipt
			err := withRetry(ctx, "ah_get_frequent_items", func() (err error) {
				receipt, err = c.GetReceipt(ctx, r.TransactionID)
				return err
			})
			if err != nil {
				return purchase{}, err
			}
			p := purchase{date: date, inStore: true}
			for _, item := range receipt.Items {
				p.lines = append(p.lines, purchaseLine{item.WebshopID, item.Description})
			}
			return p, nil
		})
		// Stop here, or the iterator fetches the next page.
		if len(fetches) == maxFrequentReceipts {
			break
		}
	}
	return fetches, nil
}

// orderProducts returns the names of the products in an order, by product id.
// Open orders and past orders are served by different AH endpoints.
func orderProducts(ctx context.Context, c *appie.Client, orderID int, open bool) (map[int]string, error) {
	products := map[int]string{}
	if open {
		order, err := c.GetOrderDetails(ctx, orderID)
		if err != nil {
			return nil, err
		}
		for _, item := range order.Items {
			name := ""
			if item.Product != nil {
				name = item.Product.Title
			}
			products[item.ProductID] = name
		}
		return products, nil
	}
	detail, err := c.GetFulfillmentDetail(ctx, orderID)
	if err != nil {
		return nil, err
	}
	for _, line := range detail.OrderLines {
		if line.Product != nil {
			products[line.Product.ID] = line.Product.Title
		}
	}
	return products, nil
}

// countPurchases counts in how many purchases each product occurs and returns
// the most frequent ones. Lines without a product id are grouped by name.
func countPurchases(purchases []purchase, minCount, limit int) []frequentProduct {
	type key struct {
		id   int
		text string
	}
	type stats struct {
		frequentProduct
		title, till         string // latest names, online and in store
		titleDate, tillDate string
	}
	products := map[key]*stats{}

	for _, p := range purchases {
		seen := map[key]bool{}
		for _, line := range p.lines {
			k := key{id: line.productID}
			if k.id == 0 {
				k.text = strings.ToLower(line.name)
				if k.text == "" {
					continue
				}
			}
			if seen[k] {
				continue
			}
			seen[k] = true

			s := products[k]
			if s == nil {
				s = &stats{frequentProduct: frequentProduct{ProductID: k.id}}
				products[k] = s
			}
			s.Count++
			s.LastBoughtDate = max(s.LastBoughtDate, p.date)
			name, date := &s.title, &s.titleDate
			if p.inStore {
				s.InStoreCount++
				name, date = &s.till, &s.tillDate
			} else {
				s.OnlineCount++
			}
			if line.name != "" && (*name == "" || p.date > *date) {
				*name, *date = line.name, p.date
			}
		}
	}

	results := []frequentProduct{}
	for _, s := range products {
		if s.Count >= minCount {
			s.ProductName = cmp.Or(s.title, s.till, strconv.Itoa(s.ProductID))
			results = append(results, s.frequentProduct)
		}
	}
	sortFrequent(results)
	return results[:min(len(results), limit)]
}

func sortFrequent(products []frequentProduct) {
	slices.SortFunc(products, func(a, b frequentProduct) int {
		return cmp.Or(
			cmp.Compare(b.Count, a.Count),
			cmp.Compare(b.LastBoughtDate, a.LastBoughtDate),
			cmp.Compare(a.ProductName, b.ProductName),
			cmp.Compare(a.ProductID, b.ProductID),
		)
	})
}

// nameStoreProducts replaces the abbreviated till text of products that were only
// bought in store with their title. The till text stays if that is not possible.
func nameStoreProducts(ctx context.Context, c *appie.Client, products []frequentProduct) {
	var ids []int
	for _, p := range products {
		if p.ProductID != 0 && p.OnlineCount == 0 {
			ids = append(ids, p.ProductID)
		}
	}
	found, err := c.GetProductsByIDs(ctx, ids) // no request if ids is empty
	if err != nil {
		LogWarn("ah_get_frequent_items", "could not look up product names: %v", err)
		return
	}
	titles := map[int]string{}
	for _, p := range found {
		titles[p.ID] = p.Title
	}
	for i, p := range products {
		if p.OnlineCount == 0 && p.ProductID != 0 {
			products[i].ProductName = cmp.Or(titles[p.ProductID], p.ProductName)
		}
	}
	sortFrequent(products)
}

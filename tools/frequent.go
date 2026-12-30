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
	dueOnly  bool
}

type frequentProduct struct {
	ProductName    string `json:"product_name"`
	ProductID      int    `json:"product_id,omitempty"`
	Count          int    `json:"count"`
	OnlineCount    int    `json:"online_count"`
	InStoreCount   int    `json:"in_store_count"`
	LastBoughtDate string `json:"last_bought_date"`
	IntervalDays   int    `json:"interval_days,omitempty"`
	DaysSinceLast  int    `json:"days_since_last"`
	Due            *bool  `json:"due,omitempty"` // nil if the interval is unknown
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
		readTool,
		mcp.WithTitleAnnotation("Albert Heijn: Frequently Bought Items"),
		mcp.WithDescription(fmt.Sprintf(
			"Count the purchases of the last months, online and in store, per product. "+
				"Use it for staples and shopping list suggestions. "+
				"Reads open orders, at most the %d most recent past orders and at most %d in-store receipts. "+
				"ah_get_previously_bought lists everything ever bought without counts; "+
				"ah_get_bonus_offers with previously_bought=true shows which of them are on bonus. "+
				"due=true estimates from purchase dates, not stock, that a product is running out: "+
				"its usual interval has passed, but not more than 3 times (then it is probably no longer wanted).",
			maxPastOrders, maxFrequentReceipts,
		)),
		mcp.WithInteger("months", mcp.Description("How many months back to look, 1-12 (default 3); a longer period gives better interval estimates")),
		mcp.WithString("source", mcp.Enum("all", "online", "in_store"),
			mcp.Description("Which purchases to count (default all)")),
		mcp.WithInteger("min_count", mcp.Description("Minimum number of orders and receipts a product must appear in (default 3)")),
		mcp.WithInteger("limit", mcp.Description("Maximum number of products, 1-200 (default 50)")),
		mcp.WithBoolean("due_only", mcp.DefaultBool(false),
			mcp.Description("Only products with due=true, most overdue first (default false)")),
	)
	addTool(s, deps, tool, func(ctx context.Context, req mcp.CallToolRequest, c *appie.Client) (*mcp.CallToolResult, error) {
		p := frequentParams{
			months: min(max(req.GetInt("months", 3), 1), 12),
			source: cmp.Or(req.GetString("source", ""), "all"),
			// min_order_count is the old name of min_count.
			minCount: req.GetInt("min_count", req.GetInt("min_order_count", 3)),
			limit:    min(max(req.GetInt("limit", 50), 1), 200),
			dueOnly:  req.GetBool("due_only", false),
		}
		if !slices.Contains([]string{"all", "online", "in_store"}, p.source) {
			return errResult(fmt.Sprintf("Invalid source %q: use all, online or in_store", p.source)), nil
		}

		res, err := collectFrequentItems(ctx, c, p, time.Now().In(amsterdam()))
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

	res.Products = countPurchases(purchases, p, dutchDate(today))
	nameStoreProducts(ctx, c, res.Products)
	sortProducts(res.Products, p.dueOnly) // names may have changed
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
				if item.WebshopID == 0 && isNoProduct(item.Description) {
					continue
				}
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

// isNoProduct reports whether a receipt line is a deposit or savings stamps.
func isNoProduct(description string) bool {
	d := strings.ToLower(description)
	return strings.Contains(d, "statiegeld") || strings.Contains(d, "koopzegel")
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
// the most frequent ones, or with p.dueOnly the most overdue ones. Lines without
// a product id are grouped by name.
func countPurchases(purchases []purchase, p frequentParams, today string) []frequentProduct {
	type key struct {
		id   int
		text string
	}
	type stats struct {
		frequentProduct
		title, till         string // latest names, online and in store
		titleDate, tillDate string
		dates               []string
	}
	products := map[key]*stats{}

	for _, bought := range purchases {
		seen := map[key]bool{}
		for _, line := range bought.lines {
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
			s.LastBoughtDate = max(s.LastBoughtDate, bought.date)
			s.dates = append(s.dates, bought.date)
			name, date := &s.title, &s.titleDate
			if bought.inStore {
				s.InStoreCount++
				name, date = &s.till, &s.tillDate
			} else {
				s.OnlineCount++
			}
			if line.name != "" && (*name == "" || bought.date > *date) {
				*name, *date = line.name, bought.date
			}
		}
	}

	results := []frequentProduct{}
	for _, s := range products {
		if s.Count < p.minCount {
			continue
		}
		interval, since, due := cadence(s.dates, today)
		if p.dueOnly && !due {
			continue
		}
		s.ProductName = cmp.Or(s.title, s.till, strconv.Itoa(s.ProductID))
		s.IntervalDays, s.DaysSinceLast = interval, since
		if interval > 0 {
			s.Due = &due
		}
		results = append(results, s.frequentProduct)
	}
	sortProducts(results, p.dueOnly)
	return results[:min(len(results), p.limit)]
}

// cadence derives from the YYYY-MM-DD dates of the purchases of a product the
// median number of days between them (0 if there are fewer than 3 distinct
// dates), the days since the last one, and whether the product is due: the
// interval has passed, but not more than 3 times.
func cadence(dates []string, today string) (interval, since int, due bool) {
	days := slices.Compact(slices.Sorted(slices.Values(dates)))
	if len(days) == 0 {
		return 0, 0, false
	}
	since = max(daysBetween(days[len(days)-1], today), 0)
	if len(days) < 3 {
		return 0, since, false
	}
	gaps := make([]int, len(days)-1)
	for i := range gaps {
		gaps[i] = daysBetween(days[i], days[i+1])
	}
	slices.Sort(gaps)
	// The mean of the two middle gaps, rounded half up.
	interval = (gaps[(len(gaps)-1)/2] + gaps[len(gaps)/2] + 1) / 2
	return interval, since, since >= interval && since <= 3*interval
}

// daysBetween counts the days from one YYYY-MM-DD date to another.
func daysBetween(from, to string) int {
	a, _ := time.Parse(time.DateOnly, from)
	b, _ := time.Parse(time.DateOnly, to)
	return int(b.Sub(a).Hours() / 24)
}

// sortProducts sorts by how often a product was bought, or with dueOnly by how
// overdue it is: days since the last purchase relative to the interval.
func sortProducts(products []frequentProduct, dueOnly bool) {
	if !dueOnly {
		sortFrequent(products)
		return
	}
	slices.SortFunc(products, func(a, b frequentProduct) int {
		return cmp.Or(
			cmp.Compare(b.DaysSinceLast*a.IntervalDays, a.DaysSinceLast*b.IntervalDays),
			cmp.Compare(a.ProductName, b.ProductName),
			cmp.Compare(a.ProductID, b.ProductID),
		)
	})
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
}

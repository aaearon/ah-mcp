package tools

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	appie "github.com/gwillem/appie-go"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// RegisterProductTools registers product-related MCP tools.
func RegisterProductTools(s *server.MCPServer, deps Deps) {
	registerSearchProducts(s, deps)
	registerSearchProductsBulk(s, deps)
	registerSearchProductsFiltered(s, deps)
	registerGetProduct(s, deps)
	registerGetProductsBulk(s, deps)
	registerGetBonusOffers(s, deps)
	registerGetSpotlightBonusProducts(s, deps)
	registerGetBonusBox(s, deps)
	registerActivateBonusBoxOffers(s, deps)
	registerGetBonusGroupProducts(s, deps)
	registerGetLastChanceItems(s, deps)
	registerSearchStores(s, deps)
}

// --- ah_search_products ---

func registerSearchProducts(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_search_products",
		mcp.WithTitleAnnotation("Albert Heijn: Search Products"),
		mcp.WithDescription(
			"Search for Albert Heijn (Dutch supermarket) products by keyword. "+
				"AH is a Dutch supermarket so prefer Dutch search terms for best results: "+
				"e.g. 'melk' (milk), 'kaas' (cheese), 'brood' (bread), 'kip' (chicken), 'appel' (apple). "+
				"English terms also work but may return fewer results. "+
				"Returns id, title, price, bonus_price, unit, is_bonus, image_url.",
		),
		mcp.WithString("query",
			mcp.Required(),
			mcp.Description("Search query in Dutch or English, e.g. 'melk', 'cola', 'pindakaas', 'chicken'"),
		),
		mcp.WithString("limit",
			mcp.Description("Maximum number of results to return (default 10, max 30)"),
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

		query := req.GetString("query", "")
		if query == "" {
			return errResult("query is required"), nil
		}
		limit := req.GetInt("limit", 10)
		start := time.Now()

		cacheKey := SearchCacheKey(query, limit)
		if cached, ok := GlobalCache.Get(cacheKey); ok {
			LogInfo("ah_search_products", "cache_hit query=%q duration=%v", query, time.Since(start))
			return mcp.NewToolResultText(string(cached)), nil
		}

		var products []appie.Product
		if err := withRetry(ctx, "ah_search_products", func() error {
			var e error
			products, e = c.SearchProducts(ctx, query, limit)
			return e
		}); err != nil {
			LogError("ah_search_products", "search failed query=%q err=%v", query, err)
			return errResult(fmt.Sprintf("Search failed: %v", err)), nil
		}

		type item struct {
			ID         int     `json:"id"`
			Title      string  `json:"title"`
			Price      float64 `json:"price"`
			BonusPrice float64 `json:"bonus_price,omitempty"`
			Unit       string  `json:"unit,omitempty"`
			IsBonus    bool    `json:"is_bonus"`
			ImageURL   string  `json:"image_url,omitempty"`
		}
		results := make([]item, 0, len(products))
		for _, p := range products {
			it := item{
				ID:      p.ID,
				Title:   p.Title,
				Price:   p.Price.Was,
				IsBonus: p.IsBonus,
				Unit:    p.UnitSize,
			}
			if p.IsBonus {
				it.BonusPrice = p.Price.Now
				if it.Price == 0 {
					it.Price = p.Price.Now
				}
			} else {
				it.Price = p.Price.Now
			}
			if len(p.Images) > 0 {
				it.ImageURL = p.Images[0].URL
			}
			results = append(results, it)
		}
		data, err := json.MarshalIndent(results, "", "  ")
		if err != nil {
			return errResult(fmt.Sprintf("marshal result: %v", err)), nil
		}
		GlobalCache.Set(cacheKey, data, CacheTTLSearch)
		LogInfo("ah_search_products", "query=%q results=%d duration=%v", query, len(results), time.Since(start))
		return mcp.NewToolResultText(string(data)), nil
	})
}

// --- ah_get_bonus_group_products ---

func registerGetBonusGroupProducts(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_get_bonus_group_products",
		mcp.WithTitleAnnotation("Albert Heijn: Bonus Group Products"),
		mcp.WithDescription(
			"Get all individual products belonging to a specific Albert Heijn bonus promotion group. "+
				"Use this to drill into a deal like '2+1 gratis kaas' or 'Alle yoghurt 25% korting'. "+
				"Get segment_id from the bonus_segment_id field in ah_get_bonus_offers results. "+
				"Returns the same fields as ah_search_products.",
		),
		mcp.WithString("segment_id",
			mcp.Required(),
			mcp.Description("Bonus segment ID from the bonus_segment_id field in ah_get_bonus_offers"),
		),
		mcp.WithString("week",
			mcp.Description("'current' (default) or 'next'. Use the same week as in ah_get_bonus_offers."),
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

		segmentID := req.GetString("segment_id", "")
		if segmentID == "" {
			return errResult("segment_id is required"), nil
		}

		week := strings.ToLower(strings.TrimSpace(req.GetString("week", "current")))
		if week != "current" && week != "next" {
			return errResult(fmt.Sprintf("invalid week %q (expected 'current' or 'next')", week)), nil
		}
		period, err := getBonusPeriod(ctx, c, strings.TrimPrefix(week, "current"))
		if err != nil {
			return errResult(fmt.Sprintf("Failed to get bonus group products for %s: %v", segmentID, err)), nil
		}

		products, err := getBonusGroupProducts(ctx, c, segmentID, period)
		if err != nil {
			return errResult(fmt.Sprintf("Failed to get bonus group products for %s: %v", segmentID, err)), nil
		}

		type item struct {
			ID             int     `json:"id"`
			Title          string  `json:"title"`
			Price          float64 `json:"price"`
			BonusPrice     float64 `json:"bonus_price,omitempty"`
			Unit           string  `json:"unit,omitempty"`
			IsBonus        bool    `json:"is_bonus"`
			BonusMechanism string  `json:"bonus_mechanism,omitempty"`
			ImageURL       string  `json:"image_url,omitempty"`
		}
		results := make([]item, 0, len(products))
		for _, p := range products {
			it := item{
				ID:             p.ID,
				Title:          p.Title,
				IsBonus:        p.IsBonus,
				Unit:           p.UnitSize,
				BonusMechanism: p.BonusMechanism,
			}
			if p.IsBonus {
				it.BonusPrice = p.Price.Now
				it.Price = p.Price.Was
				if it.Price == 0 {
					it.Price = p.Price.Now
				}
			} else {
				it.Price = p.Price.Now
			}
			if len(p.Images) > 0 {
				it.ImageURL = p.Images[0].URL
			}
			results = append(results, it)
		}
		return jsonResult(results)
	})
}

// --- ah_get_bonus_offers ---

// Minimal types for the next-week bonus path. The upstream appie-go library
// hardcodes today's date when fetching bonus sections, so we call the
// /mobile-services/bonuspage endpoints directly via DoRequest with a future
// date. The shapes mirror upstream's unexported productResponse /
// bonusSectionResponse but only carry the fields ah_get_bonus_offers exposes.

type nextWeekBonusProduct struct {
	WebshopID        int     `json:"webshopId"`
	Title            string  `json:"title"`
	Brand            string  `json:"brand"`
	SalesUnitSize    string  `json:"salesUnitSize"`
	CurrentPrice     float64 `json:"currentPrice"`
	PriceBeforeBonus float64 `json:"priceBeforeBonus"`
	IsBonus          bool    `json:"isBonus"`
	BonusMechanism   string  `json:"bonusMechanism"`
	MainCategory     string  `json:"mainCategory"`
}

type nextWeekBonusGroup struct {
	ID                  string                 `json:"id"`
	SegmentDescription  string                 `json:"segmentDescription"`
	DiscountDescription string                 `json:"discountDescription"`
	Category            string                 `json:"category"`
	ExampleFromPrice    float64                `json:"exampleFromPrice"`
	ExampleForPrice     float64                `json:"exampleForPrice"`
	Products            []nextWeekBonusProduct `json:"products"`
}

type nextWeekSection struct {
	BonusGroupOrProducts []struct {
		Product    *nextWeekBonusProduct `json:"product,omitempty"`
		BonusGroup *nextWeekBonusGroup   `json:"bonusGroup,omitempty"`
	} `json:"bonusGroupOrProducts"`
}

type nextWeekMetadata struct {
	Periods []struct {
		BonusStartDate string `json:"bonusStartDate"`
		BonusEndDate   string `json:"bonusEndDate"`
		Tabs           []struct {
			URLMetadataList []struct {
				BonusType   string `json:"bonusType"`
				Description string `json:"description"`
			} `json:"urlMetadataList"`
		} `json:"tabs"`
	} `json:"periods"`
}

func (p *nextWeekBonusProduct) toAppieProduct() appie.Product {
	price := p.CurrentPrice
	if price == 0 {
		price = p.PriceBeforeBonus
	}
	return appie.Product{
		ID:             p.WebshopID,
		Title:          p.Title,
		Brand:          p.Brand,
		Category:       p.MainCategory,
		Price:          appie.Price{Now: price, Was: p.PriceBeforeBonus},
		IsBonus:        p.IsBonus,
		BonusMechanism: p.BonusMechanism,
		UnitSize:       p.SalesUnitSize,
	}
}

// appendSectionProducts appends the offers of a bonus section to products,
// skipping those already in seen. A group without products is an offer itself.
func appendSectionProducts(products []appie.Product, seen map[string]bool, sec nextWeekSection) []appie.Product {
	add := func(key string, p appie.Product) {
		if !seen[key] {
			seen[key] = true
			products = append(products, p)
		}
	}
	addProduct := func(p appie.Product) { add(fmt.Sprintf("%d:%s", p.ID, p.Title), p) }
	for _, item := range sec.BonusGroupOrProducts {
		if item.Product != nil {
			addProduct(item.Product.toAppieProduct())
			continue
		}
		if item.BonusGroup == nil {
			continue
		}
		if len(item.BonusGroup.Products) > 0 {
			for _, gp := range item.BonusGroup.Products {
				addProduct(gp.toAppieProduct())
			}
			continue
		}
		add("0:"+item.BonusGroup.SegmentDescription, appie.Product{
			Title:          item.BonusGroup.SegmentDescription,
			Category:       item.BonusGroup.Category,
			BonusMechanism: item.BonusGroup.DiscountDescription,
			IsBonus:        true,
			BonusSegmentID: item.BonusGroup.ID,
			Price: appie.Price{
				Now: item.BonusGroup.ExampleForPrice,
				Was: item.BonusGroup.ExampleFromPrice,
			},
		})
	}
	return products
}

// getPreviouslyBoughtBonusProducts fetches the offers on products the member
// bought before, for the current or the next period. This is the member's own
// data, so it must not go into GlobalCache.
func getPreviouslyBoughtBonusProducts(ctx context.Context, c *appie.Client, week string) ([]appie.Product, error) {
	period, err := getBonusPeriod(ctx, c, strings.TrimPrefix(week, "current"))
	if err != nil {
		return nil, fmt.Errorf("get bonus period: %w", err)
	}
	params := url.Values{}
	params.Set("application", "AHWEBSHOP")
	params.Set("date", period.StartDate)
	path := "/mobile-services/bonuspage/v2/section/previously-bought?" + params.Encode()
	var sec nextWeekSection
	if err := withRetry(ctx, "ah_get_bonus_offers", func() error {
		return c.DoRequest(ctx, "GET", path, nil, &sec)
	}); err != nil {
		return nil, fmt.Errorf("get previously bought section: %w", err)
	}
	return appendSectionProducts(nil, map[string]bool{}, sec), nil
}

// getNextWeekBonusProducts fetches bonus offers for the upcoming bonus period
// by calling the metadata endpoint to discover next week's NATIONAL categories
// and then aggregating each section with date={periodStart}. Returns the
// products and the resolved period start date. A failing category is skipped and
// reported through partial; it is an error only when every category fails.
func getNextWeekBonusProducts(ctx context.Context, c *appie.Client) (products []appie.Product, periodStart string, partial bool, err error) {
	var meta nextWeekMetadata
	if err := withRetry(ctx, "ah_get_bonus_offers", func() error {
		return c.DoRequest(ctx, "GET", "/mobile-services/bonuspage/v3/metadata", nil, &meta)
	}); err != nil {
		return nil, "", false, fmt.Errorf("get bonus metadata: %w", err)
	}
	// AH publishes bonus periods in Europe/Amsterdam — comparing against the
	// host's local timezone can shift the day boundary on UTC servers and
	// either pick the wrong period or wrongly report "no upcoming period".
	loc, locErr := time.LoadLocation("Europe/Amsterdam")
	if locErr != nil {
		loc = time.UTC
	}
	today := time.Now().In(loc).Format("2006-01-02")
	periodIdx := -1
	for i := range meta.Periods {
		if meta.Periods[i].BonusStartDate > today {
			periodIdx = i
			break
		}
	}
	if periodIdx == -1 {
		return nil, "", false, fmt.Errorf("no upcoming bonus period available (today=%s)", today)
	}
	period := meta.Periods[periodIdx]

	seenCat := make(map[string]bool)
	seen := make(map[string]bool)
	var errs []error
	succeeded := 0
	for _, tab := range period.Tabs {
		for _, m := range tab.URLMetadataList {
			if m.BonusType != "NATIONAL" || seenCat[m.Description] {
				continue
			}
			seenCat[m.Description] = true
			params := url.Values{}
			params.Set("application", "AHWEBSHOP")
			params.Set("date", period.BonusStartDate)
			params.Set("promotionType", "NATIONAL")
			params.Set("category", m.Description)
			path := "/mobile-services/bonuspage/v2/section?" + params.Encode()
			var sec nextWeekSection
			if err := withRetry(ctx, "ah_get_bonus_offers", func() error {
				return c.DoRequest(ctx, "GET", path, nil, &sec)
			}); err != nil {
				LogWarn("ah_get_bonus_offers", "skipping category %q: %v", m.Description, err)
				errs = append(errs, fmt.Errorf("get section %q: %w", m.Description, err))
				continue
			}
			succeeded++
			products = appendSectionProducts(products, seen, sec)
		}
	}
	if succeeded == 0 && len(errs) > 0 {
		return nil, "", false, errors.Join(errs...)
	}
	return products, period.BonusStartDate, len(errs) > 0, nil
}

func registerGetBonusOffers(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_get_bonus_offers",
		mcp.WithTitleAnnotation("Albert Heijn: Bonus Offers"),
		mcp.WithReadOnlyHintAnnotation(true),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
		mcp.WithOpenWorldHintAnnotation(true),
		mcp.WithDescription(
			"Get Albert Heijn bonus/promotional offers. "+
				"Use this (not ah_search_products) when the user asks what is on bonus/sale/discount. "+
				"Defaults to the current week; pass week='next' to preview next week's bonus once AH publishes it (typically a few days before the period starts). "+
				"For 'what that I usually buy is on bonus', set previously_bought=true: only offers on products the member bought before (AH's 'Eerder gekocht'). "+
				"Supports optional keyword filter to find e.g. cheese on bonus: set query='kaas'. "+
				"Group deals (e.g. '2+1 gratis', 'Alle yoghurt 25% korting') have id=0 and a non-empty bonus_segment_id — "+
				"pass that, with the same week, to ah_get_bonus_group_products to see the individual products in the group. "+
				"Returns id, bonus_segment_id, title, original_price, bonus_price, discount_percentage, bonus_mechanism.",
		),
		mcp.WithString("limit",
			mcp.Description("Maximum number of results to return (default 20)"),
		),
		mcp.WithString("query",
			mcp.Description("Optional keyword filter (Dutch or English) applied client-side, e.g. 'kaas', 'vlees', 'bier'"),
		),
		mcp.WithString("week",
			mcp.Description("'current' (default) or 'next' to preview next week's bonus offers"),
		),
		mcp.WithBoolean("previously_bought",
			mcp.DefaultBool(false),
			mcp.Description("Only offers on products the member bought before (default false)"),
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

		limit := req.GetInt("limit", 20)
		query := strings.ToLower(req.GetString("query", ""))
		week := strings.ToLower(strings.TrimSpace(req.GetString("week", "current")))
		if week != "current" && week != "next" {
			return errResult(fmt.Sprintf("invalid week %q (expected 'current' or 'next')", week)), nil
		}

		var products []appie.Product
		if req.GetBool("previously_bought", false) {
			products, err = getPreviouslyBoughtBonusProducts(ctx, c, week)
			if err != nil {
				return errResult(fmt.Sprintf("Failed to get previously bought bonus offers: %v", err)), nil
			}
		} else if week == "next" {
			// Cache by a static "next" key. The cached payload is replaced when
			// the TTL expires; if AH rolls into a new period inside that window
			// the data may briefly point at the just-passed week, which is
			// acceptable for a 30m staleness budget.
			cacheKey := "bonus_offers:next"
			if cached, ok := GlobalCache.Get(cacheKey); ok {
				if uErr := json.Unmarshal(cached, &products); uErr != nil {
					// Drop the bad entry so we don't refetch on every call
					// for the rest of the TTL window.
					GlobalCache.Invalidate(cacheKey)
					products = nil
				}
			}
			if products == nil {
				var periodStart string
				var partial bool
				products, periodStart, partial, err = getNextWeekBonusProducts(ctx, c)
				if err != nil {
					return errResult(fmt.Sprintf("Failed to get next week's bonus offers: %v", err)), nil
				}
				LogInfo("ah_get_bonus_offers", "fetched next-week bonus period_start=%s products=%d", periodStart, len(products))
				if data, mErr := json.Marshal(products); mErr == nil && !partial {
					GlobalCache.Set(cacheKey, data, CacheTTLBonusNext)
				}
			}
		} else {
			// GetBonusProducts returns the categories that worked together with an
			// error naming the failed ones. Fall back to spotlight (featured deals)
			// only when there is nothing, so the tool still returns something useful.
			products, err = c.GetBonusProducts(ctx)
			if err != nil {
				if len(products) > 0 {
					LogWarn("ah_get_bonus_offers", "some bonus categories failed: %v", err)
				} else {
					LogWarn("ah_get_bonus_offers", "GetBonusProducts failed, falling back to spotlight: %v", err)
					products, err = c.GetSpotlightBonusProducts(ctx)
					if err != nil {
						return errResult(fmt.Sprintf("Failed to get bonus products: %v", err)), nil
					}
				}
			}
		}

		type item struct {
			ID                 int     `json:"id,omitempty"`
			BonusSegmentID     string  `json:"bonus_segment_id,omitempty"`
			Title              string  `json:"title"`
			OriginalPrice      float64 `json:"original_price,omitempty"`
			BonusPrice         float64 `json:"bonus_price"`
			DiscountPercentage float64 `json:"discount_percentage,omitempty"`
			BonusMechanism     string  `json:"bonus_mechanism,omitempty"`
		}
		results := make([]item, 0)
		for _, p := range products {
			if len(results) >= limit {
				break
			}
			// Client-side keyword filter when query is set.
			if query != "" && !strings.Contains(strings.ToLower(p.Title), query) {
				continue
			}
			it := item{
				ID:             p.ID,
				BonusSegmentID: p.BonusSegmentID,
				Title:          p.Title,
				OriginalPrice:  p.Price.Was,
				BonusPrice:     p.Price.Now,
				BonusMechanism: p.BonusMechanism,
			}
			if p.Price.Was > 0 && p.Price.Now > 0 {
				it.DiscountPercentage = (1 - p.Price.Now/p.Price.Was) * 100
			}
			results = append(results, it)
		}
		return jsonResult(results)
	})
}

// --- ah_get_last_chance_items ---

func registerGetLastChanceItems(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_get_last_chance_items",
		mcp.WithTitleAnnotation("Albert Heijn: Last-Chance Items"),
		mcp.WithDescription(
			"Get last-chance / vandaag-af / clearance items from an Albert Heijn store. "+
				"Requires a store_id (use ah_search_products to find stores, or provide postal_code to find the nearest store). "+
				"Uses the dedicated bargainItems GraphQL endpoint which returns today-only markdown deals.",
		),
		mcp.WithString("limit",
			mcp.Description("Maximum number of results to return (default 20)"),
		),
		mcp.WithString("store_id",
			mcp.Description("AH store ID (integer). Required to retrieve bargain items."),
		),
		mcp.WithString("postal_code",
			mcp.Description("Dutch postal code (e.g. '1234AB') to find the nearest store when store_id is not known."),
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

// jsonResult marshals v and wraps it in a CallToolResult.
func jsonResult(v any) (*mcp.CallToolResult, error) {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return errResult(fmt.Sprintf("marshal result: %v", err)), nil
	}
	return mcp.NewToolResultText(string(data)), nil
}

// refreshTokens calls RefreshIfNeeded from the auth package via the Deps closure.
func refreshTokens(ctx context.Context, deps Deps) error {
	return deps.RefreshIfNeeded(ctx)
}

// --- ah_search_products_bulk ---

func registerSearchProductsBulk(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_search_products_bulk",
		mcp.WithTitleAnnotation("Albert Heijn: Bulk Product Search"),
		mcp.WithDescription(
			"Search for multiple products in one tool call. "+
				"Pass a JSON array of search queries; results for all are returned together. "+
				"Use this instead of calling ah_search_products repeatedly — saves tool-call quota. "+
				"Max 10 queries per call. Dutch terms give best results.",
		),
		mcp.WithString("queries",
			mcp.Required(),
			mcp.Description(`JSON array of search queries, e.g. ["melk", "kaas", "brood", "kip"]`),
		),
		mcp.WithString("limit",
			mcp.Description("Max results per query (default 5, max 10)"),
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

		var queries []string
		rawQ := req.GetArguments()["queries"]
		switch v := rawQ.(type) {
		case string:
			if err := json.Unmarshal([]byte(v), &queries); err != nil {
				return errResult(fmt.Sprintf("queries must be a JSON array: %v", err)), nil
			}
		case []any:
			for _, q := range v {
				if s, ok := q.(string); ok && s != "" {
					queries = append(queries, s)
				}
			}
		default:
			return errResult("queries is required"), nil
		}
		if len(queries) == 0 {
			return errResult("queries array is empty"), nil
		}
		if len(queries) > 10 {
			queries = queries[:10]
		}

		limit := req.GetInt("limit", 5)
		if limit > 10 {
			limit = 10
		}

		start := time.Now()

		type searchResult struct {
			Query   string `json:"query"`
			Results []struct {
				ID         int     `json:"id"`
				Title      string  `json:"title"`
				Price      float64 `json:"price"`
				BonusPrice float64 `json:"bonus_price,omitempty"`
				Unit       string  `json:"unit,omitempty"`
				IsBonus    bool    `json:"is_bonus"`
			} `json:"results"`
			Error string `json:"error,omitempty"`
		}

		results := make([]searchResult, len(queries))
		for i := range results {
			results[i].Query = queries[i]
		}

		const concurrency = 3
		sem := make(chan struct{}, concurrency)
		var wg sync.WaitGroup

		for i, q := range queries {
			wg.Add(1)
			i, q := i, q
			go func() {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()

				// Check cache first.
				cacheKey := SearchCacheKey(q, limit)
				if cached, ok := GlobalCache.Get(cacheKey); ok {
					var items []struct {
						ID         int     `json:"id"`
						Title      string  `json:"title"`
						Price      float64 `json:"price"`
						BonusPrice float64 `json:"bonus_price,omitempty"`
						Unit       string  `json:"unit,omitempty"`
						IsBonus    bool    `json:"is_bonus"`
					}
					if json.Unmarshal(cached, &items) == nil {
						results[i].Results = items
						return
					}
				}

				var products []appie.Product
				if err := withRetry(ctx, "ah_search_products_bulk", func() error {
					var e error
					products, e = c.SearchProducts(ctx, q, limit)
					return e
				}); err != nil {
					results[i].Error = err.Error()
					return
				}

				items := make([]struct {
					ID         int     `json:"id"`
					Title      string  `json:"title"`
					Price      float64 `json:"price"`
					BonusPrice float64 `json:"bonus_price,omitempty"`
					Unit       string  `json:"unit,omitempty"`
					IsBonus    bool    `json:"is_bonus"`
				}, 0, len(products))
				for _, p := range products {
					it := struct {
						ID         int     `json:"id"`
						Title      string  `json:"title"`
						Price      float64 `json:"price"`
						BonusPrice float64 `json:"bonus_price,omitempty"`
						Unit       string  `json:"unit,omitempty"`
						IsBonus    bool    `json:"is_bonus"`
					}{ID: p.ID, Title: p.Title, IsBonus: p.IsBonus, Unit: p.UnitSize}
					if p.IsBonus {
						it.BonusPrice = p.Price.Now
						it.Price = p.Price.Was
						if it.Price == 0 {
							it.Price = p.Price.Now
						}
					} else {
						it.Price = p.Price.Now
					}
					items = append(items, it)
				}
				results[i].Results = items

				// Store in cache so single-search calls also benefit.
				if data, err := json.Marshal(items); err == nil {
					GlobalCache.Set(cacheKey, data, CacheTTLSearch)
				}
			}()
		}
		wg.Wait()

		LogInfo("ah_search_products_bulk", "queries=%d duration=%v", len(queries), time.Since(start))
		return jsonResult(results)
	})
}

// --- ah_get_products_bulk ---

func registerGetProductsBulk(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_get_products_bulk",
		mcp.WithTitleAnnotation("Albert Heijn: Bulk Product Details"),
		mcp.WithDescription(
			"Get details for multiple products by ID in one tool call. "+
				"Use instead of calling ah_get_product repeatedly — saves tool-call quota. "+
				"Optionally include nutritional info (calories, fat, protein, etc.) for all products. "+
				"Max 20 product IDs per call.",
		),
		mcp.WithString("product_ids",
			mcp.Required(),
			mcp.Description("JSON array of product IDs, e.g. [123456, 789012, 345678]"),
		),
		mcp.WithString("include_nutritional_info",
			mcp.Description("Set to 'true' to include nutritional values for all products (default false)"),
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

		var productIDs []int
		rawIDs := req.GetArguments()["product_ids"]
		switch v := rawIDs.(type) {
		case string:
			if err := json.Unmarshal([]byte(v), &productIDs); err != nil {
				return errResult(fmt.Sprintf("product_ids must be a JSON array: %v", err)), nil
			}
		case []any:
			for _, r := range v {
				if pid := toInt(r); pid > 0 {
					productIDs = append(productIDs, pid)
				}
			}
		default:
			return errResult("product_ids is required"), nil
		}
		if len(productIDs) == 0 {
			return errResult("product_ids array is empty"), nil
		}
		if len(productIDs) > 20 {
			productIDs = productIDs[:20]
		}

		includeNutri := req.GetString("include_nutritional_info", "") == "true"
		start := time.Now()

		type productResult struct {
			ID                   int         `json:"id"`
			Title                string      `json:"title"`
			Brand                string      `json:"brand,omitempty"`
			Category             string      `json:"category,omitempty"`
			Price                float64     `json:"price"`
			BonusPrice           float64     `json:"bonus_price,omitempty"`
			UnitSize             string      `json:"unit_size,omitempty"`
			IsBonus              bool        `json:"is_bonus"`
			NutriScore           string      `json:"nutri_score,omitempty"`
			IsAvailable          bool        `json:"is_available"`
			NutritionalInfo      interface{} `json:"nutritional_info,omitempty"`
			Error                string      `json:"error,omitempty"`
		}

		results := make([]productResult, len(productIDs))
		for i, pid := range productIDs {
			results[i].ID = pid
		}

		const concurrency = 5
		sem := make(chan struct{}, concurrency)
		var wg sync.WaitGroup

		for i, pid := range productIDs {
			wg.Add(1)
			i, pid := i, pid
			go func() {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()

				var cacheKey string
				if includeNutri {
					cacheKey = ProductFullCacheKey(pid)
				} else {
					cacheKey = ProductCacheKey(pid)
				}

				if cached, ok := GlobalCache.Get(cacheKey); ok {
					var pr productResult
					if json.Unmarshal(cached, &pr) == nil {
						results[i] = pr
						return
					}
				}

				var p *appie.Product
				if err := withRetry(ctx, "ah_get_products_bulk", func() error {
					var e error
					if includeNutri {
						p, e = c.GetProductFull(ctx, pid)
					} else {
						p, e = c.GetProduct(ctx, pid)
					}
					return e
				}); err != nil {
					results[i].Error = err.Error()
					return
				}

				pr := productResult{
					ID:          p.ID,
					Title:       p.Title,
					Brand:       p.Brand,
					Category:    p.Category,
					IsBonus:     p.IsBonus,
					NutriScore:  p.NutriScore,
					IsAvailable: p.IsAvailable,
					UnitSize:    p.UnitSize,
				}
				if p.IsBonus {
					pr.BonusPrice = p.Price.Now
					pr.Price = p.Price.Was
					if pr.Price == 0 {
						pr.Price = p.Price.Now
					}
				} else {
					pr.Price = p.Price.Now
				}
				if includeNutri && len(p.NutritionalInfo) > 0 {
					pr.NutritionalInfo = p.NutritionalInfo
				}
				results[i] = pr

				if data, err := json.Marshal(pr); err == nil {
					GlobalCache.Set(cacheKey, data, CacheTTLProduct)
				}
			}()
		}
		wg.Wait()

		LogInfo("ah_get_products_bulk", "ids=%d nutri=%v duration=%v", len(productIDs), includeNutri, time.Since(start))
		return jsonResult(results)
	})
}

// --- ah_search_stores ---

func registerSearchStores(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_search_stores",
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
			ID        int    `json:"id"`
			Name      string `json:"name"`
			Type      string `json:"type,omitempty"`
			Street    string `json:"street,omitempty"`
			City      string `json:"city,omitempty"`
			PostalCode string `json:"postal_code,omitempty"`
		}
		results := make([]storeEntry, 0, len(stores))
		for _, st := range stores {
			results = append(results, storeEntry{
				ID:        st.ID,
				Name:      st.Name,
				Type:      st.StoreType,
				Street:    fmt.Sprintf("%s %s", st.Address.Street, st.Address.HouseNumber),
				City:      st.Address.City,
				PostalCode: st.Address.PostalCode,
			})
		}
		return jsonResult(results)
	})
}


// --- ah_get_product ---

func registerGetProduct(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_get_product",
		mcp.WithTitleAnnotation("Albert Heijn: Product Details"),
		mcp.WithDescription(
			"Get detailed information about a single Albert Heijn product by ID. "+
				"Returns title, brand, category, description, price, unit size, bonus info, NutriScore, property icons. "+
				"Set include_nutritional_info=true to also return calories, fat, protein, etc. "+
				"Get product_id from ah_search_products.",
		),
		mcp.WithString("product_id",
			mcp.Required(),
			mcp.Description("Numeric product ID from ah_search_products"),
		),
		mcp.WithString("include_nutritional_info",
			mcp.Description("Set to 'true' to include nutritional values (default false)"),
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

		productID := req.GetInt("product_id", 0)
		if productID == 0 {
			return errResult("product_id is required"), nil
		}
		includeNutri := req.GetString("include_nutritional_info", "") == "true"
		start := time.Now()

		var cacheKey string
		if includeNutri {
			cacheKey = ProductFullCacheKey(productID)
		} else {
			cacheKey = ProductCacheKey(productID)
		}
		if cached, ok := GlobalCache.Get(cacheKey); ok {
			LogInfo("ah_get_product", "cache_hit id=%d duration=%v", productID, time.Since(start))
			return mcp.NewToolResultText(string(cached)), nil
		}

		var p *appie.Product
		if err := withRetry(ctx, "ah_get_product", func() error {
			var e error
			if includeNutri {
				p, e = c.GetProductFull(ctx, productID)
			} else {
				p, e = c.GetProduct(ctx, productID)
			}
			return e
		}); err != nil {
			LogError("ah_get_product", "failed id=%d err=%v", productID, err)
			return errResult(fmt.Sprintf("Failed to get product %d: %v", productID, err)), nil
		}

		type result struct {
			ID                   int         `json:"id"`
			Title                string      `json:"title"`
			Brand                string      `json:"brand,omitempty"`
			Category             string      `json:"category,omitempty"`
			ShortDescription     string      `json:"short_description,omitempty"`
			Price                float64     `json:"price"`
			BonusPrice           float64     `json:"bonus_price,omitempty"`
			UnitSize             string      `json:"unit_size,omitempty"`
			UnitPriceDescription string      `json:"unit_price_description,omitempty"`
			IsBonus              bool        `json:"is_bonus"`
			BonusMechanism       string      `json:"bonus_mechanism,omitempty"`
			NutriScore           string      `json:"nutri_score,omitempty"`
			IsAvailable          bool        `json:"is_available"`
			PropertyIcons        []string    `json:"property_icons,omitempty"`
			NutritionalInfo      interface{} `json:"nutritional_info,omitempty"`
			ImageURL             string      `json:"image_url,omitempty"`
		}
		r := result{
			ID:                   p.ID,
			Title:                p.Title,
			Brand:                p.Brand,
			Category:             p.Category,
			ShortDescription:     p.ShortDescription,
			IsBonus:              p.IsBonus,
			BonusMechanism:       p.BonusMechanism,
			NutriScore:           p.NutriScore,
			IsAvailable:          p.IsAvailable,
			UnitSize:             p.UnitSize,
			UnitPriceDescription: p.UnitPriceDescription,
			PropertyIcons:        p.PropertyIcons,
		}
		if p.IsBonus {
			r.BonusPrice = p.Price.Now
			r.Price = p.Price.Was
			if r.Price == 0 {
				r.Price = p.Price.Now
			}
		} else {
			r.Price = p.Price.Now
		}
		if len(p.Images) > 0 {
			r.ImageURL = p.Images[0].URL
		}
		if includeNutri && len(p.NutritionalInfo) > 0 {
			r.NutritionalInfo = p.NutritionalInfo
		}
		data, err := json.MarshalIndent(r, "", "  ")
		if err != nil {
			return errResult(fmt.Sprintf("marshal result: %v", err)), nil
		}
		GlobalCache.Set(cacheKey, data, CacheTTLProduct)
		LogInfo("ah_get_product", "id=%d nutri=%v duration=%v", productID, includeNutri, time.Since(start))
		return mcp.NewToolResultText(string(data)), nil
	})
}

// --- ah_get_spotlight_bonus_products ---

func registerGetSpotlightBonusProducts(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_get_spotlight_bonus_products",
		mcp.WithTitleAnnotation("Albert Heijn: Spotlight Bonus Products"),
		mcp.WithDescription(
			"Get the curated 'spotlight' (featured) Albert Heijn bonus products. "+
				"A smaller, hand-picked subset of bonus offers — distinct from ah_get_bonus_offers, which fetches every category. "+
				"Returns id, bonus_segment_id, title, original_price, bonus_price, discount_percentage, bonus_mechanism.",
		),
		mcp.WithString("limit",
			mcp.Description("Maximum number of results to return (default 20)"),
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

		limit := req.GetInt("limit", 20)
		cacheKey := fmt.Sprintf("spotlight_bonus:%d", limit)
		if cached, ok := GlobalCache.Get(cacheKey); ok {
			return mcp.NewToolResultText(string(cached)), nil
		}

		products, err := c.GetSpotlightBonusProducts(ctx)
		if err != nil {
			return errResult(fmt.Sprintf("Failed to get spotlight bonus products: %v", err)), nil
		}

		type item struct {
			ID                 int     `json:"id,omitempty"`
			BonusSegmentID     string  `json:"bonus_segment_id,omitempty"`
			Title              string  `json:"title"`
			OriginalPrice      float64 `json:"original_price,omitempty"`
			BonusPrice         float64 `json:"bonus_price"`
			DiscountPercentage float64 `json:"discount_percentage,omitempty"`
			BonusMechanism     string  `json:"bonus_mechanism,omitempty"`
		}
		results := make([]item, 0)
		for _, p := range products {
			if len(results) >= limit {
				break
			}
			it := item{
				ID:             p.ID,
				BonusSegmentID: p.BonusSegmentID,
				Title:          p.Title,
				OriginalPrice:  p.Price.Was,
				BonusPrice:     p.Price.Now,
				BonusMechanism: p.BonusMechanism,
			}
			if p.Price.Was > 0 && p.Price.Now > 0 {
				it.DiscountPercentage = (1 - p.Price.Now/p.Price.Was) * 100
			}
			results = append(results, it)
		}
		data, err := json.MarshalIndent(results, "", "  ")
		if err != nil {
			return errResult(fmt.Sprintf("marshal result: %v", err)), nil
		}
		GlobalCache.Set(cacheKey, data, CacheTTLBonus)
		return mcp.NewToolResultText(string(data)), nil
	})
}

// --- ah_get_bonus_box ---

// bonusBox is the member's personal offers for one bonus period.
type bonusBox struct {
	PeriodStart        string          `json:"period_start"`
	PeriodEnd          string          `json:"period_end"`
	MaximumActivations int             `json:"maximum_activations"`
	ActivationsUsed    int             `json:"activations_used"`
	ActivationsLeft    int             `json:"activations_left"`
	Offers             []bonusBoxOffer `json:"offers"`
}

// bonusBoxOffer has the field names of AH.
type bonusBoxOffer struct {
	ID                 string          `json:"id"`
	HqID               int             `json:"-"` // AH's id for activating the offer
	Title              string          `json:"title"`
	ActivationStatus   string          `json:"activationStatus"`
	Category           string          `json:"category,omitempty"`
	PeriodStart        string          `json:"periodStart,omitempty"`
	PeriodEnd          string          `json:"periodEnd,omitempty"`
	RawPromotionLabels json.RawMessage `json:"rawPromotionLabels,omitempty"`
	Price              json.RawMessage `json:"price,omitempty"`
}

const (
	offerActivatable = "ACTIVATABLE"
	offerActivated   = "ACTIVATED"
)

const bonusBoxQuery = `query FetchBonusBoxOffers($periodStart: String, $periodEnd: String) {
  bonusPersonalPromotionBundles(validOn: $periodStart) { maximumActivations }
  bonusPromotions(
    filterSet: APP_BONUS_BOX
    input: {
      periodStart: $periodStart
      periodEnd: $periodEnd
      filterUnavailableProducts: false
      forcePromotionVisibility: true
      states: [ACTIVATABLE, ACTIVATED]
    }
  ) {
    id
    hqId
    title
    activationStatus
    category
    periodStart
    periodEnd
    rawPromotionLabels { mechanism price defaultDescription }
    price { now { amount } was { amount } }
  }
}`

// getBonusBox fetches the Bonus Box through GraphQL, like the AH app. The REST
// endpoint for personal offers ignores the requested date.
func getBonusBox(ctx context.Context, c *appie.Client, period appie.BonusPeriod) (bonusBox, error) {
	var resp struct {
		Bundles []struct {
			MaximumActivations int `json:"maximumActivations"`
		} `json:"bonusPersonalPromotionBundles"`
		Offers []struct {
			bonusBoxOffer
			HqID int `json:"hqId"`
		} `json:"bonusPromotions"`
	}
	vars := map[string]any{"periodStart": period.StartDate, "periodEnd": period.EndDate}
	if err := c.DoGraphQL(ctx, bonusBoxQuery, vars, &resp); err != nil {
		return bonusBox{}, err
	}
	box := bonusBox{PeriodStart: period.StartDate, PeriodEnd: period.EndDate, Offers: []bonusBoxOffer{}}
	for _, o := range resp.Offers {
		o.bonusBoxOffer.HqID = o.HqID
		box.Offers = append(box.Offers, o.bonusBoxOffer)
		if o.ActivationStatus == offerActivated {
			box.ActivationsUsed++
		}
	}
	if len(resp.Bundles) > 0 {
		box.MaximumActivations = resp.Bundles[0].MaximumActivations
	}
	box.ActivationsLeft = max(box.MaximumActivations-box.ActivationsUsed, 0)
	return box, nil
}

// getBonusPeriod returns the bonus period that arg means, as in pickBonusPeriod.
func getBonusPeriod(ctx context.Context, c *appie.Client, arg string) (appie.BonusPeriod, error) {
	periods, err := c.GetBonusPeriods(ctx)
	if err != nil {
		return appie.BonusPeriod{}, err
	}
	loc, err := time.LoadLocation("Europe/Amsterdam")
	if err != nil {
		loc = time.UTC
	}
	return pickBonusPeriod(periods, arg, time.Now().In(loc).Format(time.DateOnly))
}

// pickBonusPeriod returns the period that arg means: empty for the current one,
// "next" for the one after it, or a YYYY-MM-DD date in it. Periods shift around
// holidays, so they do not always start on Monday.
func pickBonusPeriod(periods []appie.BonusPeriod, arg, today string) (appie.BonusPeriod, error) {
	arg = strings.ToLower(strings.TrimSpace(arg))
	date := cmp.Or(arg, today)
	if arg == "next" {
		date = today
	} else if _, err := time.Parse(time.DateOnly, date); err != nil {
		return appie.BonusPeriod{}, fmt.Errorf("invalid date %q (expected YYYY-MM-DD, 'next', or empty)", arg)
	}
	var next appie.BonusPeriod
	for _, p := range periods {
		if arg != "next" && p.StartDate <= date && date <= p.EndDate {
			return p, nil
		}
		if arg == "next" && p.StartDate > date && (next.StartDate == "" || p.StartDate < next.StartDate) {
			next = p
		}
	}
	if next.StartDate != "" {
		return next, nil
	}
	return next, fmt.Errorf("AH has not published a bonus period for %q", cmp.Or(arg, date))
}

func registerGetBonusBox(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_get_bonus_box",
		mcp.WithTitleAnnotation("Albert Heijn: Personal Bonus Box"),
		mcp.WithDescription(
			"Get personalized weekly Bonus Box offers for the authenticated member. "+
				"Optional date: empty (default) = the current bonus week, 'next' = the next one "+
				"(once AH has published it), or any 'YYYY-MM-DD' in the week. "+
				"Returns period_start, period_end, activations_left, and offers with id, activationStatus, deal and price. "+
				"An offer only counts once it is activated: see ah_activate_bonus_box_offers.",
		),
		mcp.WithString("date",
			mcp.Description("Optional. Empty for current week, 'next' for next week, or YYYY-MM-DD."),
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

		period, err := getBonusPeriod(ctx, c, req.GetString("date", ""))
		if err != nil {
			return errResult(fmt.Sprintf("Failed to get personal bonus box: %v", err)), nil
		}

		// Intentionally not cached: GlobalCache is process-wide and not scoped to
		// the active member, so caching personalized Bonus Box data could leak
		// one member's offers to another after a logout/login or token swap.
		box, err := getBonusBox(ctx, c, period)
		if err != nil {
			return errResult(fmt.Sprintf("Failed to get personal bonus box: %v", err)), nil
		}
		return jsonResult(box)
	})
}

// --- ah_search_products_filtered ---

func registerSearchProductsFiltered(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_search_products_filtered",
		mcp.WithTitleAnnotation("Albert Heijn: Search Products (Filtered)"),
		mcp.WithDescription(
			"Search Albert Heijn products with optional bonus filter. "+
				"Set bonus=true to return only products currently on promotion/sale. "+
				"Dutch search terms give best results: 'melk', 'kaas', 'vlees', etc.",
		),
		mcp.WithString("query",
			mcp.Required(),
			mcp.Description("Search query in Dutch or English"),
		),
		mcp.WithString("limit",
			mcp.Description("Maximum number of results (default 10, max 30)"),
		),
		mcp.WithString("bonus",
			mcp.Description("Set to 'true' to return only products currently on bonus/promotion"),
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

		query := req.GetString("query", "")
		if query == "" {
			return errResult("query is required"), nil
		}
		limit := req.GetInt("limit", 10)
		bonus := req.GetString("bonus", "") == "true"

		products, err := c.SearchProductsFiltered(ctx, appie.SearchOptions{
			Query: query,
			Limit: limit,
			Bonus: bonus,
		})
		if err != nil {
			return errResult(fmt.Sprintf("Search failed: %v", err)), nil
		}

		type item struct {
			ID         int     `json:"id"`
			Title      string  `json:"title"`
			Price      float64 `json:"price"`
			BonusPrice float64 `json:"bonus_price,omitempty"`
			Unit       string  `json:"unit,omitempty"`
			IsBonus    bool    `json:"is_bonus"`
			ImageURL   string  `json:"image_url,omitempty"`
		}
		results := make([]item, 0, len(products))
		for _, p := range products {
			it := item{ID: p.ID, Title: p.Title, IsBonus: p.IsBonus, Unit: p.UnitSize}
			if p.IsBonus {
				it.BonusPrice = p.Price.Now
				it.Price = p.Price.Was
				if it.Price == 0 {
					it.Price = p.Price.Now
				}
			} else {
				it.Price = p.Price.Now
			}
			if len(p.Images) > 0 {
				it.ImageURL = p.Images[0].URL
			}
			results = append(results, it)
		}
		return jsonResult(results)
	})
}

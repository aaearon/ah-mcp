package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"strings"
	"time"

	appie "github.com/gwillem/appie-go"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// RegisterBonusTools registers the tools for bonus offers.
func RegisterBonusTools(s *server.MCPServer, deps Deps) {
	registerGetBonusOffers(s, deps)
	registerGetBonusGroupProducts(s, deps)
	registerGetBonusBox(s, deps)
	registerActivateBonusBoxOffers(s, deps)
}

// --- ah_get_bonus_offers ---

type offerItem struct {
	ID                 int     `json:"id,omitempty"`
	BonusSegmentID     string  `json:"bonus_segment_id,omitempty"`
	Title              string  `json:"title"`
	OriginalPrice      float64 `json:"original_price,omitempty"`
	BonusPrice         float64 `json:"bonus_price"`
	DiscountPercentage float64 `json:"discount_percentage,omitempty"`
	BonusMechanism     string  `json:"bonus_mechanism,omitempty"`
}

func offerSummary(p appie.Product) offerItem {
	it := offerItem{
		ID:             p.ID,
		BonusSegmentID: p.BonusSegmentID,
		Title:          p.Title,
		OriginalPrice:  p.Price.Was,
		BonusPrice:     p.Price.Now,
		BonusMechanism: p.BonusMechanism,
	}
	if p.Price.Was > 0 && p.Price.Now > 0 {
		it.DiscountPercentage = math.Round((1 - p.Price.Now/p.Price.Was) * 100)
	}
	return it
}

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
		readTool,
		mcp.WithTitleAnnotation("Albert Heijn: Bonus Offers"),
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
		mcp.WithInteger("limit",
			mcp.Description("Maximum number of results to return (default 20)"),
		),
		mcp.WithString("query",
			mcp.Description("Optional keyword filter (Dutch or English) applied client-side, e.g. 'kaas', 'vlees', 'bier'"),
		),
		mcp.WithString("week",
			mcp.Enum("current", "next"),
			mcp.Description("'current' (default) or 'next' to preview next week's bonus offers"),
		),
		mcp.WithBoolean("spotlight",
			mcp.DefaultBool(false),
			mcp.Description("Only this week's offers that AH features, a small selection (default false)"),
		),
		mcp.WithBoolean("previously_bought",
			mcp.DefaultBool(false),
			mcp.Description("Only offers on products the member bought before (default false)"),
		),
	)
	addTool(s, deps, tool, func(ctx context.Context, req mcp.CallToolRequest, c *appie.Client) (*mcp.CallToolResult, error) {
		limit := req.GetInt("limit", 20)
		query := strings.ToLower(req.GetString("query", ""))
		week := strings.ToLower(strings.TrimSpace(req.GetString("week", "current")))
		if week != "current" && week != "next" {
			return errResult(fmt.Sprintf("invalid week %q (expected 'current' or 'next')", week)), nil
		}

		var products []appie.Product
		var err error
		if req.GetBool("spotlight", false) {
			if week == "next" {
				return errResult("spotlight offers exist for the current week only"), nil
			}
			products, err = c.GetSpotlightBonusProducts(ctx)
			if err != nil {
				return errResult(fmt.Sprintf("Failed to get spotlight bonus offers: %v", err)), nil
			}
		} else if req.GetBool("previously_bought", false) {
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

		results := make([]offerItem, 0)
		for _, p := range products {
			if len(results) >= limit {
				break
			}
			if query == "" || strings.Contains(strings.ToLower(p.Title), query) {
				results = append(results, offerSummary(p))
			}
		}
		return jsonResult(results)
	})
}

// --- ah_get_bonus_group_products ---

func registerGetBonusGroupProducts(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_get_bonus_group_products",
		readTool,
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
			mcp.Enum("current", "next"),
			mcp.Description("'current' (default) or 'next'. Use the same week as in ah_get_bonus_offers."),
		),
	)
	addTool(s, deps, tool, func(ctx context.Context, req mcp.CallToolRequest, c *appie.Client) (*mcp.CallToolResult, error) {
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

		return jsonResult(summarize(products))
	})
}

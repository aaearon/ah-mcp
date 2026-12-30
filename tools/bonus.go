package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"strings"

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

// The types of a bonus section, with the fields that the tools use. Those of appie-go
// are private, and its functions are for the current week only.

type bonusProduct struct {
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

type bonusGroup struct {
	ID                  string         `json:"id"`
	SegmentDescription  string         `json:"segmentDescription"`
	DiscountDescription string         `json:"discountDescription"`
	Category            string         `json:"category"`
	ExampleFromPrice    float64        `json:"exampleFromPrice"`
	ExampleForPrice     float64        `json:"exampleForPrice"`
	Products            []bonusProduct `json:"products"`
}

type bonusSection struct {
	BonusGroupOrProducts []struct {
		Product    *bonusProduct `json:"product,omitempty"`
		BonusGroup *bonusGroup   `json:"bonusGroup,omitempty"`
	} `json:"bonusGroupOrProducts"`
}

func (p *bonusProduct) toAppieProduct() appie.Product {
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
func appendSectionProducts(products []appie.Product, seen map[string]bool, sec bonusSection) []appie.Product {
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
	params := url.Values{"application": {"AHWEBSHOP"}, "date": {period.StartDate}}
	path := "/mobile-services/bonuspage/v2/section/previously-bought?" + params.Encode()
	var sec bonusSection
	if err := withRetry(ctx, "ah_get_bonus_offers", func() error {
		return c.DoRequest(ctx, "GET", path, nil, &sec)
	}); err != nil {
		return nil, fmt.Errorf("get previously bought section: %w", err)
	}
	return appendSectionProducts(nil, map[string]bool{}, sec), nil
}

// getNextWeekBonusProducts fetches the offers of the next bonus period. partial says
// that some categories failed; it is an error only if all of them did, or if AH has not
// filled the period yet.
func getNextWeekBonusProducts(ctx context.Context, c *appie.Client) (products []appie.Product, period bonusPeriod, partial bool, err error) {
	period, err = getBonusPeriod(ctx, c, "next")
	if err != nil {
		return nil, period, false, err
	}
	seen := make(map[string]bool)
	var errs []error
	categories := period.categories()
	for _, category := range categories {
		sec, err := getBonusSection(ctx, c, category, period.StartDate)
		if err != nil {
			LogWarn("ah_get_bonus_offers", "skipping category %q: %v", category, err)
			errs = append(errs, fmt.Errorf("get section %q: %w", category, err))
			continue
		}
		products = appendSectionProducts(products, seen, sec)
	}
	if len(errs) > 0 && len(errs) == len(categories) {
		return nil, period, false, errors.Join(errs...)
	}
	if len(products) == 0 {
		return nil, period, false, fmt.Errorf("AH shows the week of %s, but its offers are not there yet; try again later today", period.StartDate)
	}
	return products, period, len(errs) > 0, nil
}

func registerGetBonusOffers(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_get_bonus_offers",
		readTool,
		mcp.WithTitleAnnotation("Albert Heijn: Bonus Offers"),
		mcp.WithDescription(
			"Get Albert Heijn bonus/promotional offers. "+
				"Use this (not ah_search_products) when the user asks what is on bonus/sale/discount. "+
				"Defaults to the current week; pass week='next' for next week's bonus, which AH usually shows from Friday and which usually starts on Monday. "+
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
				var period bonusPeriod
				var partial bool
				products, period, partial, err = getNextWeekBonusProducts(ctx, c)
				if err != nil {
					return errResult(fmt.Sprintf("Failed to get next week's bonus offers: %v", err)), nil
				}
				LogInfo("ah_get_bonus_offers", "fetched next-week bonus period_start=%s products=%d", period.StartDate, len(products))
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

package tools

import (
	"context"
	"encoding/json"
	"fmt"

	appie "github.com/gwillem/appie-go"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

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
func getBonusBox(ctx context.Context, c *appie.Client, period bonusPeriod) (bonusBox, error) {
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

func registerGetBonusBox(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_get_bonus_box",
		readTool,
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
	addTool(s, deps, tool, func(ctx context.Context, req mcp.CallToolRequest, c *appie.Client) (*mcp.CallToolResult, error) {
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

package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	appie "github.com/gwillem/appie-go"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// activateOfferMutation is the call of the AH app. Its externalId is an offer's hqId.
const activateOfferMutation = `mutation BonusActivatePersonalPromotion($externalId: Int!, $startDate: String!) {
  bonusActivatePersonalPromotion(externalId: $externalId, startDate: $startDate) { message status }
}`

func activateOffer(ctx context.Context, c *appie.Client, offer bonusBoxOffer, periodStart string) error {
	var resp struct {
		Result struct {
			Status  string `json:"status"`
			Message string `json:"message"`
		} `json:"bonusActivatePersonalPromotion"`
	}
	if err := c.DoGraphQL(ctx, activateOfferMutation, map[string]any{"externalId": offer.HqID, "startDate": periodStart}, &resp); err != nil {
		return err
	}
	if resp.Result.Status != "SUCCESS" {
		return fmt.Errorf("AH answered %s %s", resp.Result.Status, resp.Result.Message)
	}
	return nil
}

// selectOffers returns the offers with the given ids, or an error if they cannot all
// be activated.
func selectOffers(box bonusBox, ids []string) ([]bonusBoxOffer, error) {
	var offers []bonusBoxOffer
	for _, id := range ids {
		i := slices.IndexFunc(box.Offers, func(o bonusBoxOffer) bool { return o.ID == id })
		if i < 0 {
			return nil, fmt.Errorf("offer %s is not in the Bonus Box of %s to %s", id, box.PeriodStart, box.PeriodEnd)
		}
		offer := box.Offers[i]
		if offer.ActivationStatus != offerActivatable || offer.HqID == 0 {
			return nil, fmt.Errorf("offer %s (%s) cannot be activated: its status is %s", id, offer.Title, offer.ActivationStatus)
		}
		offers = append(offers, offer)
	}
	if len(offers) > box.ActivationsLeft {
		return nil, fmt.Errorf("%d offers asked, but only %d of %d activations are left for this period", len(offers), box.ActivationsLeft, box.MaximumActivations)
	}
	return offers, nil
}

// parseOfferIDs reads an array of ids, or a string with a JSON array, without
// duplicates.
func parseOfferIDs(raw any) ([]string, error) {
	if text, ok := raw.(string); ok {
		raw = nil
		dec := json.NewDecoder(strings.NewReader(text))
		dec.UseNumber()
		if err := dec.Decode(&raw); err != nil {
			return nil, fmt.Errorf("offer_ids must be a JSON array: %w", err)
		}
	}
	list, _ := raw.([]any)
	var ids []string
	for _, v := range list {
		id := fmt.Sprint(v)
		if f, ok := v.(float64); ok {
			id = fmt.Sprintf("%.0f", f)
		}
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, fmt.Errorf("offer_ids must hold at least one offer id")
	}
	return ids, nil
}

// --- ah_activate_bonus_box_offers ---

func registerActivateBonusBoxOffers(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_activate_bonus_box_offers",
		mcp.WithTitleAnnotation("Albert Heijn: Activate Bonus Box Offers"),
		mcp.WithReadOnlyHintAnnotation(false),
		mcp.WithDestructiveHintAnnotation(true),
		mcp.WithDescription(
			"Activate offers in the member's personal Bonus Box. "+
				"IRREVERSIBLE: an activation cannot be undone or swapped, and AH allows only a few per week. "+
				"First show the user the titles, deals and activations_left from ah_get_bonus_box, "+
				"and call this only for the offers that the user approved, with confirm=\"yes\". "+
				"Nothing is activated if one of the offers is not available or too many are asked. "+
				"Reads the Bonus Box back and reports what was really activated.",
		),
		mcp.WithString("offer_ids",
			mcp.Required(),
			mcp.Description(`JSON array of offer ids from ah_get_bonus_box, e.g. ["385569", "385570"]`),
		),
		mcp.WithString("date",
			mcp.Description("The bonus week, as in ah_get_bonus_box: empty for the current one, 'next', or YYYY-MM-DD. Use the same value."),
		),
		mcp.WithString("confirm",
			mcp.Required(),
			mcp.Description("Must be \"yes\", after the user approved these offers"),
		),
	)
	s.AddTool(tool, func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if !deps.IsAuthenticated() {
			return notAuthResult(), nil
		}
		if req.GetString("confirm", "") != "yes" {
			return errResult("confirm must be \"yes\", after the user approved these offers"), nil
		}
		ids, err := parseOfferIDs(req.GetArguments()["offer_ids"])
		if err != nil {
			return errResult(err.Error()), nil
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
		box, err := getBonusBox(ctx, c, period)
		if err != nil {
			return errResult(fmt.Sprintf("Failed to get personal bonus box: %v", err)), nil
		}
		offers, err := selectOffers(box, ids)
		if err != nil {
			return errResult("Nothing was activated: " + err.Error()), nil
		}

		var failure error
		for _, offer := range offers {
			if failure = activateOffer(ctx, c, offer, period.StartDate); failure != nil {
				LogError("ah_activate_bonus_box_offers", "offer=%s err=%v", offer.ID, failure)
				break // the reason probably holds for the others too
			}
		}

		after, err := getBonusBox(ctx, c, period)
		if err != nil {
			return errResult(fmt.Sprintf(
				"Activations were sent, but the result could not be read (%v). Check the Bonus Box before trying again.", err,
			)), nil
		}
		result := struct {
			Activated       []string `json:"activated"`
			NotActivated    []string `json:"not_activated,omitempty"`
			Error           string   `json:"error,omitempty"`
			ActivationsLeft int      `json:"activations_left"`
		}{Activated: []string{}, ActivationsLeft: after.ActivationsLeft}
		for _, offer := range offers {
			active := slices.ContainsFunc(after.Offers, func(o bonusBoxOffer) bool {
				return o.ID == offer.ID && o.ActivationStatus == offerActivated
			})
			if active {
				result.Activated = append(result.Activated, offer.Title)
			} else {
				result.NotActivated = append(result.NotActivated, offer.Title)
			}
		}
		if failure != nil {
			result.Error = failure.Error()
		}
		res, err := jsonResult(result)
		if err == nil && len(result.NotActivated) > 0 {
			res.IsError = true
		}
		return res, err
	})
}

package tools

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// fakeBonusBox is a Bonus Box of which at most limit offers can be activated.
type fakeBonusBox struct {
	limit  int
	status map[int]string // by hqId; the offer id is hqId+100
	ignore bool           // answer SUCCESS without activating
	sent   []string
}

func (f *fakeBonusBox) handle(r recordedRequest) (int, string) {
	switch {
	case strings.Contains(r.Path, "/metadata"):
		return 200, `{"periods":[{"bonusStartDate":"2020-01-01","bonusEndDate":"2098-12-31"},{"bonusStartDate":"2099-01-01","bonusEndDate":"2099-01-07"}]}`
	case strings.Contains(r.Body, "bonusActivatePersonalPromotion"):
		f.sent = append(f.sent, r.Body)
		for id := range f.status {
			if !f.ignore && strings.Contains(r.Body, fmt.Sprintf(`"externalId":%d`, id)) {
				f.status[id] = "ACTIVATED"
			}
		}
		return 200, `{"data":{"bonusActivatePersonalPromotion":{"status":"SUCCESS","message":null}}}`
	}
	var offers []string
	for id, status := range f.status {
		offers = append(offers, fmt.Sprintf(`{"id":"%d","hqId":%d,"title":"Offer %d","activationStatus":%q,"periodStart":"2099-01-01"}`, id+100, id, id, status))
	}
	slices.Sort(offers)
	return 200, fmt.Sprintf(`{"data":{"bonusPersonalPromotionBundles":[{"maximumActivations":%d}],"bonusPromotions":[%s]}}`, f.limit, strings.Join(offers, ","))
}

func TestBonusBoxCountsActivations(t *testing.T) {
	f := &fakeBonusBox{limit: 5, status: map[int]string{1: "ACTIVATED", 2: "ACTIVATABLE"}}
	s, _ := fakeAHLists(t, f.handle)
	text, isErr := callTool(t, s, "ah_get_bonus_box", nil)
	if isErr || !strings.Contains(text, `"activations_used": 1`) || !strings.Contains(text, `"activations_left": 4`) {
		t.Errorf("got %s", text)
	}
}

func TestActivateBonusBoxOffers(t *testing.T) {
	f := &fakeBonusBox{limit: 3, status: map[int]string{1: "ACTIVATED", 2: "ACTIVATABLE", 3: "ACTIVATABLE", 4: "ACTIVATABLE"}}
	s, _ := fakeAHLists(t, f.handle)
	text, isErr := callTool(t, s, "ah_activate_bonus_box_offers", map[string]any{"offer_ids": `["102","103","102"]`, "date": "next", "confirm": "yes"})
	if isErr || !strings.Contains(text, "Offer 2") || !strings.Contains(text, "Offer 3") || !strings.Contains(text, `"activations_left": 0`) {
		t.Errorf("got %s", text)
	}
	if len(f.sent) != 2 || !strings.Contains(f.sent[0], `"externalId":2`) || !strings.Contains(f.sent[0], `"startDate":"2099-01-01"`) {
		t.Errorf("sent %v", f.sent)
	}
}

func TestActivateBonusBoxOffersRefuses(t *testing.T) {
	for name, args := range map[string]map[string]any{
		"no confirmation":       {"offer_ids": `["102"]`},
		"no offers":             {"offer_ids": `[]`, "confirm": "yes"},
		"unknown offer":         {"offer_ids": `["102","999"]`, "confirm": "yes"},
		"hqId instead of id":    {"offer_ids": `["2"]`, "confirm": "yes"},
		"already activated":     {"offer_ids": `["102","101"]`, "confirm": "yes"},
		"not available":         {"offer_ids": `["105"]`, "confirm": "yes"},
		"more than what's left": {"offer_ids": `["102","103","104"]`, "confirm": "yes"},
	} {
		f := &fakeBonusBox{limit: 3, status: map[int]string{1: "ACTIVATED", 2: "ACTIVATABLE", 3: "ACTIVATABLE", 4: "ACTIVATABLE", 5: "REDEEMED"}}
		s, _ := fakeAHLists(t, f.handle)
		if text, isErr := callTool(t, s, "ah_activate_bonus_box_offers", args); !isErr || len(f.sent) != 0 {
			t.Errorf("%s: sent %d activations, got %s", name, len(f.sent), text)
		}
	}
}

func TestActivateBonusBoxOffersChecksTheResult(t *testing.T) {
	f := &fakeBonusBox{limit: 3, status: map[int]string{2: "ACTIVATABLE", 3: "ACTIVATABLE"}, ignore: true}
	s, _ := fakeAHLists(t, f.handle)
	text, isErr := callTool(t, s, "ah_activate_bonus_box_offers", map[string]any{"offer_ids": []any{"102", 103.0}, "confirm": "yes"})
	if !isErr || !strings.Contains(text, "Offer 2") || !strings.Contains(text, "Offer 3") {
		t.Errorf("AH ignored the activation, got %s", text)
	}
}

func TestActivateBonusBoxOffersStopsAfterAFailure(t *testing.T) {
	f := &fakeBonusBox{limit: 3, status: map[int]string{2: "ACTIVATABLE", 3: "ACTIVATABLE"}}
	s, _ := fakeAHLists(t, func(r recordedRequest) (int, string) {
		if strings.Contains(r.Body, "bonusActivatePersonalPromotion") {
			f.sent = append(f.sent, r.Body)
			return 200, `{"data":{"bonusActivatePersonalPromotion":{"status":"FAILED","message":"limit reached"}}}`
		}
		return f.handle(r)
	})
	text, isErr := callTool(t, s, "ah_activate_bonus_box_offers", map[string]any{"offer_ids": `["102","103"]`, "confirm": "yes"})
	if !isErr || len(f.sent) != 1 || !strings.Contains(text, "limit reached") {
		t.Errorf("sent %d activations, got %s", len(f.sent), text)
	}
}

package tools

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	appie "github.com/gwillem/appie-go"
)

func TestMakeOverview(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	at := func(hours int) string { return now.Add(time.Duration(hours) * time.Hour).Format(time.RFC3339) }
	order := func(id int, status string, closing int) appie.Fulfillment {
		return appie.Fulfillment{OrderID: id, Status: status, ClosingDateTime: at(closing), Modifiable: true}
	}
	closed := order(5, "SUBMITTED", 2)
	closed.IsAfterCutOff = true
	d := overviewData{
		orders:  []appie.Fulfillment{order(1, "SUBMITTED", 60), order(2, "SUBMITTED", 20), order(3, "REOPENED", 10), order(4, "REOPENED", -1), closed},
		list:    []mainListItem{{}, {StrikedThrough: true}, {}},
		usual:   []appie.Product{{Title: "Kaas", BonusMechanism: "1+1 GRATIS"}, {Title: "Melk"}},
		box:     &bonusBox{ActivationsLeft: 5, Offers: []bonusBoxOffer{{ActivationStatus: offerActivatable}, {ActivationStatus: offerActivated}}},
		periods: []bonusPeriod{{StartDate: "2026-12-28", EndDate: "2027-01-03", NextVisibleFrom: "2027-01-01"}},
	}
	o := makeOverview(d, now)
	want := []string{
		"Order 4 is reopened and its changes are not confirmed. Check it in the AH app.",
		"Order 3 is reopened and its changes are not confirmed. Confirm it in the AH app before Wednesday 30 December 23:00.",
		"Order 2 can be changed until Thursday 31 December 09:00.",
		"1 Bonus Box offer(s) can still be activated until 2027-01-03.",
	}
	if strings.Join(o.Attention, "\n") != strings.Join(want, "\n") {
		t.Errorf("got\n%s", strings.Join(o.Attention, "\n"))
	}
	if len(o.Orders) != 5 || o.List.ToBuy != 2 || o.List.Ticked != 1 || o.Bonus.UsualProducts != 2 || o.Bonus.Examples[0] != "Kaas: 1+1 GRATIS" || o.Bonus.Examples[1] != "Melk" {
		t.Errorf("got %+v %+v %+v", o.Orders, o.List, o.Bonus)
	}
	if o.NextBonus.Published || o.NextBonus.VisibleFrom != "2027-01-01" {
		t.Errorf("got %+v", o.NextBonus)
	}

	d.periods = append(d.periods, bonusPeriod{StartDate: "2027-01-04", EndDate: "2027-01-10", FolderURL: "u"})
	if n := makeOverview(d, now).NextBonus; !n.Published || n.StartDate != "2027-01-04" || n.FolderURL != "u" {
		t.Errorf("got %+v", n)
	}

	quiet := makeOverview(overviewData{list: []mainListItem{}}, now)
	if data, _ := json.Marshal(quiet); string(data) != `{"attention":[],"orders":[],"shopping_list":{"to_buy":0,"ticked_off":0}}` {
		t.Errorf("got %s", data)
	}
}

func TestOverviewSurvivesAFailingPart(t *testing.T) {
	down := false
	s, _ := fakeAHLists(t, func(r recordedRequest) (int, string) {
		switch {
		case down || strings.Contains(r.Path, "shoppinglist"):
			return 500, `{}`
		case strings.Contains(r.Path, "/metadata"):
			return 200, `{"periods":[{"bonusStartDate":"2020-01-01","bonusEndDate":"2098-12-31"}]}`
		case strings.Contains(r.Path, "previously-bought"):
			return 200, `{"bonusGroupOrProducts":[{"product":{"webshopId":1,"title":"Kaas","isBonus":true}}]}`
		case strings.Contains(r.Body, "bonusPersonalPromotionBundles"):
			return 200, `{"data":{"bonusPersonalPromotionBundles":[],"bonusPromotions":[]}}`
		}
		return 200, `{"data":{"orderFulfillments":{"result":[{"orderId":7,"delivery":{"status":"SUBMITTED"}}]}}}`
	})
	text, isErr := callTool(t, s, "ah_get_overview", nil)
	for _, want := range []string{`"id":7`, `"Kaas"`, `"unavailable":["shopping list"]`} {
		if isErr || !strings.Contains(text, want) {
			t.Errorf("no %s in %s", want, text)
		}
	}
	down = true
	if text, isErr := callTool(t, s, "ah_get_overview", nil); !isErr {
		t.Errorf("AH is down, got %s", text)
	}
}

func TestOverviewAsksTheBonusPeriodsOnce(t *testing.T) {
	down := false
	s, reqs := fakeAHLists(t, func(r recordedRequest) (int, string) {
		switch {
		case strings.Contains(r.Path, "/metadata") && down:
			return 500, `{}`
		case strings.Contains(r.Path, "/metadata"):
			return 200, bonusMetadataJSON
		}
		return 200, `{}`
	})
	metadata := func() (n int) {
		for _, r := range *reqs {
			if strings.Contains(r.Path, "/metadata") {
				n++
			}
		}
		return n
	}
	if text, isErr := callTool(t, s, "ah_get_overview", nil); isErr || metadata() != 1 {
		t.Errorf("%d metadata requests: %s", metadata(), text)
	}
	down = true
	text, _ := callTool(t, s, "ah_get_overview", nil)
	if want := `"bonus","offers on usual products","Bonus Box"]`; !strings.Contains(text, want) || metadata() != 2 {
		t.Errorf("%d metadata requests: %s", metadata(), text)
	}
}

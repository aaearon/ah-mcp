package tools

import (
	"strings"
	"testing"
)

func TestBonusGroupUsesTheWeek(t *testing.T) {
	for week, period := range map[string]string{"": "2020-01-01", "current": "2020-01-01", "next": "2099-01-01"} {
		s, reqs := fakeAHLists(t, func(r recordedRequest) (int, string) {
			if strings.Contains(r.Path, "/metadata") {
				return 200, `{"periods":[{"bonusStartDate":"2020-01-01","bonusEndDate":"2098-12-31"},{"bonusStartDate":"2099-01-01","bonusEndDate":"2099-01-07"}]}`
			}
			return 200, `{"data":{"bonusPromotions":[{"products":[{"id":1,"title":"Kaas","salesUnitSize":"200 g",
			 "priceV2":{"now":{"amount":2},"was":{"amount":3},"promotionLabel":{"tiers":[{"description":"2 voor 4"}]}},"imagePack":[{"large":{"url":"u"}}]},
			 {"id":2,"title":"Kaal","priceV2":{"now":null,"was":null,"promotionLabel":null},"imagePack":[{"large":null}]}]}]}}`
		})
		args := map[string]any{"segment_id": "7"}
		if week != "" {
			args["week"] = week
		}
		text, isErr := callTool(t, s, "ah_get_bonus_group_products", args)
		if isErr || !strings.Contains(text, `"bonus_price":2`) || !strings.Contains(text, `"price":3`) || !strings.Contains(text, "2 voor 4") || strings.Contains(text, "image_url") {
			t.Errorf("week %q: %s", week, text)
		}
		if last := (*reqs)[len(*reqs)-1].Body; !strings.Contains(last, `"periodStart":"`+period+`"`) {
			t.Errorf("week %q: asked for another period: %s", week, last)
		}
	}
	s, _ := fakeAHLists(t, func(recordedRequest) (int, string) { return 500, `{}` })
	if _, isErr := callTool(t, s, "ah_get_bonus_group_products", map[string]any{"segment_id": "7", "week": "later"}); !isErr {
		t.Error("an unknown week was accepted")
	}
}

package tools

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/server"
)

const boughtMetadataJSON = `{"periods":[
 {"bonusStartDate":"2020-01-01","bonusEndDate":"2098-12-31"},
 {"bonusStartDate":"2099-01-01","bonusEndDate":"2099-01-07"}]}`

const boughtSectionJSON = `{"sectionType":"PBO","bonusGroupOrProducts":[
 {"product":{"webshopId":11,"title":"Melk","isBonus":true,"currentPrice":1.5,"priceBeforeBonus":2.0}},
 {"product":{"webshopId":11,"title":"Melk","isBonus":true,"currentPrice":1.5}},
 {"bonusGroup":{"id":"G1","segmentDescription":"Alle yoghurt","discountDescription":"25% korting","products":[]}},
 {"bonusGroup":{"id":"G2","segmentDescription":"Kaasgroep","products":[{"webshopId":22,"title":"Kaas","isBonus":true,"currentPrice":3.0}]}}]}`

// boughtServer answers the previously-bought section with whatever *section holds.
func boughtServer(t *testing.T, section *string) (*server.MCPServer, *[]recordedRequest) {
	t.Helper()
	return fakeAHLists(t, func(r recordedRequest) (int, string) {
		if strings.Contains(r.Path, "/metadata") {
			return 200, boughtMetadataJSON
		}
		return 200, *section
	})
}

func TestBonusOffersPreviouslyBought(t *testing.T) {
	for week, date := range map[string]string{"current": "2020-01-01", "next": "2099-01-01"} {
		section := boughtSectionJSON
		s, reqs := boughtServer(t, &section)
		got := bonusTitles(t, s, map[string]any{"week": week, "previously_bought": true})
		if want := []string{"Melk", "Alle yoghurt", "Kaas"}; !slices.Equal(got, want) {
			t.Errorf("week=%s: got %v, want %v", week, got, want)
		}
		want := "/mobile-services/bonuspage/v2/section/previously-bought?application=AHWEBSHOP&date=" + date
		if last := (*reqs)[len(*reqs)-1]; last.Method != "GET" || last.Path != want {
			t.Errorf("week=%s: asked %s %s", week, last.Method, last.Path)
		}
		for _, r := range *reqs {
			if strings.Contains(r.Path, "category=") || strings.Contains(r.Path, "spotlight") {
				t.Errorf("week=%s: unexpected request %s", week, r.Path)
			}
		}
	}
}

func TestBonusOffersPreviouslyBoughtFilters(t *testing.T) {
	section := boughtSectionJSON
	s, _ := boughtServer(t, &section)
	// The string "true" counts too.
	if got := bonusTitles(t, s, map[string]any{"previously_bought": "true", "query": "KAAS"}); !slices.Equal(got, []string{"Kaas"}) {
		t.Errorf("query: got %v", got)
	}
	if got := bonusTitles(t, s, map[string]any{"previously_bought": "true", "limit": 1}); !slices.Equal(got, []string{"Melk"}) {
		t.Errorf("limit: got %v", got)
	}
}

func TestBonusOffersPreviouslyBoughtGroupOffer(t *testing.T) {
	section := boughtSectionJSON
	s, _ := boughtServer(t, &section)
	text, isErr := callTool(t, s, "ah_get_bonus_offers", map[string]any{"previously_bought": true, "query": "yoghurt"})
	var got []map[string]any
	if err := json.Unmarshal([]byte(text), &got); err != nil || isErr {
		t.Fatalf("%v: %s", err, text)
	}
	if len(got) != 1 || got[0]["bonus_segment_id"] != "G1" || got[0]["id"] != nil || got[0]["bonus_mechanism"] != "25% korting" {
		t.Errorf("got %v", got)
	}
}

func TestBonusOffersPreviouslyBoughtIsNotCached(t *testing.T) {
	for _, week := range []string{"current", "next"} {
		section := boughtSectionJSON
		s, _ := boughtServer(t, &section)
		// A cached general list must not be used for the member's own list.
		key := BonusCacheKey(map[string]string{"current": "2020-01-01", "next": "2099-01-01"}[week])
		GlobalCache.Set(key, []byte(`[{"title":"Cached"}]`), CacheTTLBonus)
		args := map[string]any{"week": week, "previously_bought": true}
		if got := bonusTitles(t, s, args); slices.Contains(got, "Cached") {
			t.Errorf("week=%s: read the cache: %v", week, got)
		}
		section = `{"sectionType":"PBO","bonusGroupOrProducts":[]}`
		if text, isErr := callTool(t, s, "ah_get_bonus_offers", args); isErr || text != "[]" {
			t.Errorf("week=%s: got %q", week, text)
		}
		if cached, _ := GlobalCache.Get(key); string(cached) != `[{"title":"Cached"}]` {
			t.Errorf("week=%s: cache changed to %s", week, cached)
		}
	}
}

func TestBonusOffersPreviouslyBoughtErrors(t *testing.T) {
	s, reqs := fakeAHLists(t, func(r recordedRequest) (int, string) {
		return 200, `{"periods":[{"bonusStartDate":"2020-01-01","bonusEndDate":"2098-12-31"}]}`
	})
	text, isErr := callTool(t, s, "ah_get_bonus_offers", map[string]any{"week": "next", "previously_bought": true})
	if !isErr || !strings.Contains(text, "not published") || len(*reqs) != 1 {
		t.Errorf("unpublished week: got %q after %d requests", text, len(*reqs))
	}

	s, _ = fakeAHLists(t, func(r recordedRequest) (int, string) {
		if strings.Contains(r.Path, "/metadata") {
			return 200, boughtMetadataJSON
		}
		return 500, `{}`
	})
	if text, isErr := callTool(t, s, "ah_get_bonus_offers", map[string]any{"previously_bought": true}); !isErr {
		t.Errorf("failing section: want error, got %s", text)
	}
}

func TestBonusOffersAnnotations(t *testing.T) {
	s, _ := fakeAHLists(t, bonusHandler())
	a := s.GetTool("ah_get_bonus_offers").Tool.Annotations
	for name, tc := range map[string]struct {
		got  *bool
		want bool
	}{
		"readOnly":    {a.ReadOnlyHint, true},
		"destructive": {a.DestructiveHint, false},
		"idempotent":  {a.IdempotentHint, true},
		"openWorld":   {a.OpenWorldHint, true},
	} {
		if tc.got == nil || *tc.got != tc.want {
			t.Errorf("%s hint: got %v, want %v", name, tc.got, tc.want)
		}
	}
}

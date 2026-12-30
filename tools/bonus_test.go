package tools

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	appie "github.com/gwillem/appie-go"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

func TestBonusOffersFetchesCategoriesInParallelAndKeepsTheirOrder(t *testing.T) {
	for _, week := range []string{"current", "next"} {
		GlobalCache.Invalidate("")
		vlees := make(chan struct{})
		var once atomic.Bool
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case strings.Contains(r.URL.Path, "/metadata"):
				_, _ = io.WriteString(w, bonusMetadataJSON)
			case r.URL.Query().Get("category") == "Zuivel":
				// The first category answers last, after the second was asked for.
				select {
				case <-vlees:
				case <-time.After(5 * time.Second):
					t.Error("the categories are fetched one after another")
				}
				_, _ = io.WriteString(w, bonusSectionJSON(1, "Melk"))
			default:
				if once.CompareAndSwap(false, true) {
					close(vlees)
				}
				_, _ = io.WriteString(w, bonusSectionJSON(2, "Kip"))
			}
		}))
		client := appie.New(appie.WithBaseURL(ts.URL))
		s := server.NewMCPServer("test", "test")
		Register(s, Deps{
			GetClient:       func() (*appie.Client, error) { return client, nil },
			IsAuthenticated: func() bool { return true },
			RefreshIfNeeded: func(context.Context) error { return nil },
		})
		if got := bonusTitles(t, s, map[string]any{"week": week}); !slices.Equal(got, []string{"Melk", "Kip"}) {
			t.Errorf("week=%s: got %v", week, got)
		}
		ts.Close()
	}
	GlobalCache.Invalidate("")
}

func TestBonusOffersCachePerPeriod(t *testing.T) {
	start, title := "2000-01-03", "Melk"
	s, reqs := fakeAHLists(t, func(r recordedRequest) (int, string) {
		if strings.Contains(r.Path, "/metadata") {
			return 200, `{"periods":[{"bonusStartDate":"` + start + `","bonusEndDate":"2098-12-31","tabs":[{"urlMetadataList":[{"bonusType":"NATIONAL","description":"Zuivel"}]}]}]}`
		}
		return 200, bonusSectionJSON(1, title)
	})
	bonusTitles(t, s, nil)
	title = "Kaas"
	n := len(*reqs)
	if got := bonusTitles(t, s, nil); !slices.Equal(got, []string{"Melk"}) || len(*reqs) != n+1 {
		t.Errorf("want the cache after only the metadata: got %v after %d requests", got, len(*reqs)-n)
	}
	start = "2000-01-10"
	if got := bonusTitles(t, s, nil); !slices.Equal(got, []string{"Kaas"}) {
		t.Errorf("a new week shows the old one: %v", got)
	}
}

func TestBonusOffersDoesNotCacheAPartialCurrentWeek(t *testing.T) {
	s, reqs := fakeAHLists(t, bonusHandler("Vlees"))
	bonusTitles(t, s, nil)
	n := len(*reqs)
	bonusTitles(t, s, nil)
	if len(*reqs) != n+3 {
		t.Errorf("%d new requests, want metadata and both categories", len(*reqs)-n)
	}
}

func TestBonusOffersNoSpotlightWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s, _ := fakeAHLists(t, func(r recordedRequest) (int, string) {
		if strings.Contains(r.Path, "/metadata") {
			return 200, bonusMetadataJSON
		}
		cancel()
		return 500, `{}`
	})
	req := mcp.CallToolRequest{}
	res, err := s.GetTool("ah_get_bonus_offers").Handler(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if text := res.Content[0].(mcp.TextContent).Text; !res.IsError || strings.Contains(text, "spotlight") {
		t.Errorf("got %s", text)
	}
}

func TestBonusOffersArguments(t *testing.T) {
	s, _ := fakeAHLists(t, bonusHandler())
	for _, args := range []map[string]any{{"week": " NEXT "}, {"week": "Current"}} {
		if got := bonusTitles(t, s, args); len(got) != 2 {
			t.Errorf("%v: got %v", args, got)
		}
	}
	for _, name := range []string{"ah_get_bonus_offers", "ah_get_bonus_group_products"} {
		text, isErr := callTool(t, s, name, map[string]any{"week": "later", "segment_id": "1"})
		if !isErr || !strings.Contains(text, `invalid week "later"`) {
			t.Errorf("%s: got %s", name, text)
		}
	}
	for limit, want := range map[int]int{0: 1, 1: 1, 500: 2} {
		if got := bonusTitles(t, s, map[string]any{"limit": limit}); len(got) != want {
			t.Errorf("limit=%d: got %v", limit, got)
		}
	}
}

func TestBonusOffersAtMost200(t *testing.T) {
	var list []string
	for i := range 250 {
		list = append(list, `{"bonusGroup":{"segmentDescription":"x`+strconv.Itoa(i)+`"}}`)
	}
	s, _ := fakeAHLists(t, func(r recordedRequest) (int, string) {
		if strings.Contains(r.Path, "/metadata") {
			return 200, bonusMetadataJSON
		}
		return 200, `{"bonusGroupOrProducts":[` + strings.Join(list, ",") + `]}`
	})
	if got := bonusTitles(t, s, map[string]any{"limit": 500}); len(got) != 200 {
		t.Errorf("got %d offers", len(got))
	}
}

func TestBonusOfferPrices(t *testing.T) {
	s, _ := fakeAHLists(t, func(r recordedRequest) (int, string) {
		if strings.Contains(r.Path, "/metadata") {
			return 200, bonusMetadataJSON
		}
		return 200, `{"bonusGroupOrProducts":[
		 {"product":{"webshopId":1,"title":"Melk","isBonus":true,"currentPrice":1.5,"priceBeforeBonus":2}},
		 {"product":{"webshopId":2,"title":"Kaas","isBonus":true,"currentPrice":3}},
		 {"bonusGroup":{"id":"G","segmentDescription":"Alle yoghurt"}}]}`
	})
	text, _ := callTool(t, s, "ah_get_bonus_offers", nil)
	want := `[{"id":1,"title":"Melk","price":2,"bonus_price":1.5,"discount_percentage":25},` +
		`{"id":2,"title":"Kaas","bonus_price":3},` +
		`{"bonus_segment_id":"G","title":"Alle yoghurt","bonus_price":0}]`
	if text != want {
		t.Errorf("got %s", text)
	}
}

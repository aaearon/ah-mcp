package tools

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	appie "github.com/gwillem/appie-go"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// overviewOffers is how many offers on usual products the overview names.
const overviewOffers = 10

type overview struct {
	// Attention is what needs the user, most urgent first.
	Attention []string        `json:"attention"`
	Orders    []overviewOrder `json:"orders"`
	List      *overviewList   `json:"shopping_list,omitempty"`
	Bonus     *overviewBonus  `json:"bonus,omitempty"`
	NextBonus *overviewNext   `json:"next_bonus_week,omitempty"`
	// Unavailable names the parts that could not be read.
	Unavailable []string `json:"unavailable,omitempty"`
}

type overviewOrder struct {
	ID          int     `json:"id"`
	Status      string  `json:"status"`
	Date        string  `json:"delivery_date,omitempty"`
	TimeWindow  string  `json:"time_window,omitempty"`
	ClosingTime string  `json:"closing_time,omitempty"`
	Modifiable  bool    `json:"modifiable"`
	TotalPrice  float64 `json:"total_price,omitempty"`
}

type overviewList struct {
	ToBuy  int `json:"to_buy"`
	Ticked int `json:"ticked_off"`
}

type overviewBonus struct {
	EndDate         string   `json:"end_date"`
	UsualProducts   int      `json:"offers_on_what_the_user_buys"`
	Examples        []string `json:"examples,omitempty"`
	ActivationsLeft int      `json:"bonus_box_activations_left"`
	BoxOffers       int      `json:"bonus_box_offers_to_choose_from"`
}

type overviewNext struct {
	StartDate   string `json:"start_date,omitempty"`
	Published   bool   `json:"published"`
	VisibleFrom string `json:"visible_from,omitempty"`
	FolderURL   string `json:"folder_url,omitempty"`
}

// overviewData is what the overview is made of; nil parts could not be read.
type overviewData struct {
	orders  []appie.Fulfillment
	list    []mainListItem
	usual   []appie.Product
	box     *bonusBox
	periods []bonusPeriod
}

func makeOverview(d overviewData, now time.Time) overview {
	o := overview{Attention: []string{}, Orders: []overviewOrder{}}
	local := func(t time.Time) string { return t.In(amsterdam()).Format("Monday 2 January 15:04") }

	orders := slices.Clone(d.orders)
	slices.SortStableFunc(orders, func(a, b appie.Fulfillment) int { return cmp.Compare(a.ClosingDateTime, b.ClosingDateTime) })
	for _, f := range orders {
		modifiable := f.Modifiable && !f.IsAfterCutOff
		o.Orders = append(o.Orders, overviewOrder{
			ID: f.OrderID, Status: f.Status, Date: f.Delivery.Slot.Date, TimeWindow: f.Delivery.Slot.TimeDisplay,
			ClosingTime: f.ClosingDateTime, Modifiable: modifiable, TotalPrice: f.TotalPrice,
		})
		closing, err := time.Parse(time.RFC3339, f.ClosingDateTime)
		open := err == nil && now.Before(closing) && !f.IsAfterCutOff
		switch {
		case f.Status == string(appie.FulfillmentReopened) && open:
			o.Attention = append(o.Attention, fmt.Sprintf(
				"Order %d is reopened and its changes are not confirmed. Confirm it in the AH app before %s.", f.OrderID, local(closing)))
		case f.Status == string(appie.FulfillmentReopened):
			o.Attention = append(o.Attention, fmt.Sprintf("Order %d is reopened and its changes are not confirmed. Check it in the AH app.", f.OrderID))
		case modifiable && open && closing.Sub(now) < 24*time.Hour:
			o.Attention = append(o.Attention, fmt.Sprintf("Order %d can be changed until %s.", f.OrderID, local(closing)))
		}
	}

	if d.list != nil {
		o.List = &overviewList{}
		for _, it := range d.list {
			if it.StrikedThrough {
				o.List.Ticked++
			} else {
				o.List.ToBuy++
			}
		}
	}

	today := dutchDate(now)
	if current, err := pickBonusPeriod(d.periods, "", today); err == nil {
		o.Bonus = &overviewBonus{EndDate: current.EndDate, UsualProducts: len(d.usual)}
		for _, p := range d.usual[:min(len(d.usual), overviewOffers)] {
			o.Bonus.Examples = append(o.Bonus.Examples, strings.TrimSuffix(p.Title+": "+p.BonusMechanism, ": "))
		}
		if d.box != nil {
			for _, offer := range d.box.Offers {
				if offer.ActivationStatus == offerActivatable {
					o.Bonus.BoxOffers++
				}
			}
			o.Bonus.ActivationsLeft = min(d.box.ActivationsLeft, o.Bonus.BoxOffers)
			if n := o.Bonus.ActivationsLeft; n > 0 {
				o.Attention = append(o.Attention, fmt.Sprintf("%d Bonus Box offer(s) can still be activated until %s.", n, current.EndDate))
			}
		}
		o.NextBonus = &overviewNext{VisibleFrom: current.NextVisibleFrom}
		if next, err := pickBonusPeriod(d.periods, "next", today); err == nil {
			o.NextBonus = &overviewNext{StartDate: next.StartDate, Published: true, FolderURL: next.FolderURL}
		}
	}
	return o
}

// RegisterOverviewTool registers ah_get_overview.
func RegisterOverviewTool(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_get_overview",
		readTool,
		mcp.WithTitleAnnotation("Albert Heijn: Overview"),
		mcp.WithDescription(
			"See in one call whether anything at Albert Heijn needs the user: open orders and their deadline for changes, "+
				"a reopened order that is not confirmed, unused Bonus Box activations, offers on what the user usually buys, "+
				"the shopping list, and the next bonus week. "+
				"attention lists what needs the user, most urgent first; it is empty if there is nothing. "+
				"Meant for a morning brief, a regular check, or 'how are my groceries?'.",
		),
	)
	addTool(s, deps, tool, func(ctx context.Context, _ mcp.CallToolRequest, c *appie.Client) (*mcp.CallToolResult, error) {
		var d overviewData
		periods := sync.OnceValues(func() ([]bonusPeriod, error) { return getBonusPeriods(ctx, c) })
		currentPeriod := func() (bonusPeriod, error) {
			list, err := periods()
			if err != nil {
				return bonusPeriod{}, err
			}
			return pickBonusPeriod(list, "", dutchDate(time.Now()))
		}
		parts := []struct {
			name string
			read func() error
		}{
			{"orders", func() (err error) { d.orders, err = c.GetFulfillments(ctx); return err }},
			{"shopping list", func() (err error) {
				d.list, err = getMainShoppingList(ctx, c)
				if err == nil && d.list == nil {
					d.list = []mainListItem{}
				}
				return err
			}},
			{"bonus", func() (err error) { d.periods, err = periods(); return err }},
			{"offers on usual products", func() error {
				period, err := currentPeriod()
				if err != nil {
					return err
				}
				d.usual, err = getPreviouslyBoughtBonusProducts(ctx, c, period)
				return err
			}},
			{"Bonus Box", func() error {
				period, err := currentPeriod()
				if err != nil {
					return err
				}
				box, err := getBonusBox(ctx, c, period)
				if err == nil {
					d.box = &box
				}
				return err
			}},
		}
		errs := make([]error, len(parts))
		parallel(len(parts), len(parts), func(i int) { errs[i] = parts[i].read() })

		o := makeOverview(d, time.Now())
		for i, err := range errs {
			if err != nil {
				LogWarn("ah_get_overview", "%s: %v", parts[i].name, err)
				o.Unavailable = append(o.Unavailable, parts[i].name)
			}
		}
		if len(o.Unavailable) == len(parts) {
			return errResult(fmt.Sprintf("Albert Heijn could not be reached: %v", errs[0])), nil
		}
		return jsonResult(o)
	})
}

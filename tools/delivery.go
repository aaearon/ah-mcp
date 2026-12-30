package tools

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	appie "github.com/gwillem/appie-go"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

const deliverySlotsQuery = `query($address: MemberAddressInput!) {
  orderDeliverySlots(address: $address) {
    date isFullyBooked
    slots { startTime endTime isFullyBooked serviceCharge { defaultPrice { amount } price { amount } } nudgeType }
  }
}`

type ahAmount struct {
	Amount float64 `json:"amount"`
}

type ahSlotDay struct {
	Date          time.Time `json:"date"`
	IsFullyBooked bool      `json:"isFullyBooked"`
	Slots         []struct {
		StartTime     time.Time `json:"startTime"`
		EndTime       time.Time `json:"endTime"`
		IsFullyBooked bool      `json:"isFullyBooked"`
		ServiceCharge *struct {
			DefaultPrice *ahAmount `json:"defaultPrice"`
			Price        *ahAmount `json:"price"`
		} `json:"serviceCharge"`
		NudgeType []string `json:"nudgeType"`
	} `json:"slots"`
}

type deliverySlot struct {
	Start        string   `json:"start"`
	End          string   `json:"end"`
	Available    bool     `json:"available"`
	Price        *float64 `json:"price,omitempty"`
	RegularPrice *float64 `json:"regular_price,omitempty"`
	Sustainable  bool     `json:"sustainable,omitempty"`
}

type deliveryDay struct {
	Date        string         `json:"date"`
	Weekday     string         `json:"weekday"`
	FullyBooked bool           `json:"fully_booked"`
	Slots       []deliverySlot `json:"slots"`
}

// formatDeliverySlots converts AH's UTC response to Dutch local dates and times.
// A non-empty date selects that day only; otherwise the first n days are kept.
func formatDeliverySlots(days []ahSlotDay, date string, availableOnly bool, n int) ([]deliveryDay, error) {
	loc, err := time.LoadLocation("Europe/Amsterdam")
	if err != nil {
		loc = time.UTC
	}
	out := make([]deliveryDay, 0, len(days))
	for _, d := range days {
		local := d.Date.In(loc)
		day := deliveryDay{
			Date:    local.Format(time.DateOnly),
			Weekday: local.Weekday().String(),
			Slots:   []deliverySlot{},
		}
		if date != "" && day.Date != date {
			continue
		}
		available := false
		for _, s := range d.Slots {
			slot := deliverySlot{
				Start:       s.StartTime.In(loc).Format("15:04"),
				End:         s.EndTime.In(loc).Format("15:04"),
				Available:   !s.IsFullyBooked,
				Sustainable: slices.Contains(s.NudgeType, "SUSTAINABLE"),
			}
			if c := s.ServiceCharge; c != nil {
				if c.Price != nil {
					slot.Price = &c.Price.Amount
				}
				if c.DefaultPrice != nil && (c.Price == nil || c.DefaultPrice.Amount != c.Price.Amount) {
					slot.RegularPrice = &c.DefaultPrice.Amount
				}
			}
			available = available || slot.Available
			if slot.Available || !availableOnly {
				day.Slots = append(day.Slots, slot)
			}
		}
		day.FullyBooked = d.IsFullyBooked || !available
		out = append(out, day)
	}
	if date != "" {
		if len(out) == 0 && len(days) > 0 {
			return nil, fmt.Errorf("AH offers no delivery slots on %s; available dates run from %s to %s",
				date, days[0].Date.In(loc).Format(time.DateOnly), days[len(days)-1].Date.In(loc).Format(time.DateOnly))
		}
		return out, nil
	}
	return out[:min(n, len(out))], nil
}

var errNoAddress = errors.New("the AH account has no complete address; add it in the AH app to see delivery slots")

// getDeliverySlots fetches the slots for the member's own address.
func getDeliverySlots(ctx context.Context, c *appie.Client) ([]ahSlotDay, error) {
	var member *appie.Member
	if err := withRetry(ctx, "ah_get_delivery_slots", func() (err error) {
		member, err = c.GetMember(ctx)
		return err
	}); err != nil {
		return nil, fmt.Errorf("get member address: %w", err)
	}
	a := member.Address
	if a.PostalCode == "" || a.HouseNumber == 0 || a.Street == "" || a.City == "" {
		return nil, errNoAddress
	}
	address := map[string]any{
		"city":        a.City,
		"countryCode": cmp.Or(a.CountryCode, "NL"),
		"houseNumber": a.HouseNumber,
		"postalCode":  a.PostalCode,
		"street":      a.Street,
	}
	if a.HouseNumberExtra != "" {
		address["houseNumberExtra"] = a.HouseNumberExtra
	}
	var resp struct {
		OrderDeliverySlots []ahSlotDay `json:"orderDeliverySlots"`
	}
	err := withRetry(ctx, "ah_get_delivery_slots", func() error {
		return c.DoGraphQL(ctx, deliverySlotsQuery, map[string]any{"address": address}, &resp)
	})
	return resp.OrderDeliverySlots, err
}

// RegisterDeliveryTools registers delivery-related MCP tools.
func RegisterDeliveryTools(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_get_delivery_slots",
		readTool,
		mcp.WithTitleAnnotation("Albert Heijn: Delivery Slots"),
		mcp.WithDescription(
			"Show when Albert Heijn can deliver to the member's own address, with the delivery cost per time slot. "+
				"Dates and times are Dutch local time. "+
				"This only shows slots; choosing one and placing the order happens in the AH app.",
		),
		mcp.WithString("date",
			mcp.Description("Only show this day (YYYY-MM-DD)"),
		),
		mcp.WithBoolean("available_only",
			mcp.Description("Hide fully booked slots (default true)"),
		),
		mcp.WithInteger("days",
			mcp.Description("Number of days to show (default 7, max 14); ignored when date is set"),
		),
	)
	addTool(s, deps, tool, func(ctx context.Context, req mcp.CallToolRequest, c *appie.Client) (*mcp.CallToolResult, error) {
		date := req.GetString("date", "")
		if date != "" {
			if _, err := time.Parse(time.DateOnly, date); err != nil {
				return errResult(fmt.Sprintf("invalid date %q (expected YYYY-MM-DD)", date)), nil
			}
		}
		availableOnly := req.GetBool("available_only", true)
		days := min(max(req.GetInt("days", 7), 1), 14)

		slots, err := getDeliverySlots(ctx, c)
		if err != nil {
			return errResult(fmt.Sprintf("Failed to get delivery slots: %v", err)), nil
		}
		if len(slots) == 0 {
			return mcp.NewToolResultText("AH offers no delivery slots for the address of your account."), nil
		}

		result, err := formatDeliverySlots(slots, date, availableOnly, days)
		if err != nil {
			return errResult(err.Error()), nil
		}
		return jsonResult(result)
	})
}

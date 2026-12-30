package tools

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	appie "github.com/gwillem/appie-go"
)

// bonusPeriod is a bonus week. AH shows the next one during the current one, usually
// on Friday, and it starts on Monday, but both days shift around holidays. So the days
// come from AH and never from the calendar.
type bonusPeriod struct {
	StartDate string `json:"bonusStartDate"`
	EndDate   string `json:"bonusEndDate"` // inclusive
	// NextVisibleFrom is the day on which AH shows the period after this one. The
	// offers follow at an unknown hour of that day.
	NextVisibleFrom string `json:"nextPeriodVisibleFrom"`
	FolderURL       string `json:"bonusFolderUrl"`
	Tabs            []struct {
		URLMetadataList []struct {
			BonusType   string `json:"bonusType"`
			Description string `json:"description"`
		} `json:"urlMetadataList"`
	} `json:"tabs"`
}

// categories returns the categories of the offers that are the same for everyone.
func (p bonusPeriod) categories() []string {
	var list []string
	for _, tab := range p.Tabs {
		for _, m := range tab.URLMetadataList {
			if m.BonusType == "NATIONAL" && !slices.Contains(list, m.Description) {
				list = append(list, m.Description)
			}
		}
	}
	return list
}

// getBonusPeriods returns the periods that AH shows now, oldest first.
func getBonusPeriods(ctx context.Context, c *appie.Client) ([]bonusPeriod, error) {
	var meta struct {
		Periods []bonusPeriod `json:"periods"`
	}
	if err := withRetry(ctx, "bonus periods", func() error {
		return c.DoRequest(ctx, "GET", "/mobile-services/bonuspage/v3/metadata", nil, &meta)
	}); err != nil {
		return nil, fmt.Errorf("get bonus periods: %w", err)
	}
	slices.SortFunc(meta.Periods, func(a, b bonusPeriod) int { return cmp.Compare(a.StartDate, b.StartDate) })
	return meta.Periods, nil
}

// getBonusSection fetches the offers of one category in the period that starts on date.
func getBonusSection(ctx context.Context, c *appie.Client, category, date string) (bonusSection, error) {
	params := url.Values{"application": {"AHWEBSHOP"}, "date": {date}, "promotionType": {"NATIONAL"}, "category": {category}}
	var sec bonusSection
	err := withRetry(ctx, "bonus section", func() error {
		return c.DoRequest(ctx, "GET", "/mobile-services/bonuspage/v2/section?"+params.Encode(), nil, &sec)
	})
	return sec, err
}

func amsterdam() *time.Location {
	loc, err := time.LoadLocation("Europe/Amsterdam")
	if err != nil {
		return time.UTC
	}
	return loc
}

func dutchDate(t time.Time) string { return t.In(amsterdam()).Format(time.DateOnly) }

// getBonusPeriod returns the bonus period that arg means, as in pickBonusPeriod.
func getBonusPeriod(ctx context.Context, c *appie.Client, arg string) (bonusPeriod, error) {
	periods, err := getBonusPeriods(ctx, c)
	if err != nil {
		return bonusPeriod{}, err
	}
	return pickBonusPeriod(periods, arg, dutchDate(time.Now()))
}

// pickBonusPeriod returns the period that arg means: empty for the current one, "next"
// for the one after it, or a YYYY-MM-DD date in it.
func pickBonusPeriod(periods []bonusPeriod, arg, today string) (bonusPeriod, error) {
	arg = strings.ToLower(strings.TrimSpace(arg))
	date := cmp.Or(arg, today)
	if arg == "next" {
		date = today
	} else if _, err := time.Parse(time.DateOnly, date); err != nil {
		return bonusPeriod{}, fmt.Errorf("invalid date %q (expected YYYY-MM-DD, 'next', or empty)", arg)
	}
	visibleFrom := ""
	for _, p := range periods {
		if arg == "next" && p.StartDate > date || arg != "next" && p.StartDate <= date && date <= p.EndDate {
			return p, nil
		}
		if p.StartDate <= today && today <= p.EndDate {
			visibleFrom = p.NextVisibleFrom
		}
	}
	msg := fmt.Sprintf("AH has not published a bonus week for %q", cmp.Or(arg, date))
	if day, err := time.Parse(time.DateOnly, visibleFrom); err == nil && (arg == "next" || date > today) {
		msg = "AH has not published next week's bonus yet; it appears on " + day.Format("Monday 2 January 2006")
	}
	return bonusPeriod{}, fmt.Errorf("%s", msg)
}

// nextBonusCheck returns how long to wait before looking for a period after latest.
// Before the day that AH announced there is nothing to find.
func nextBonusCheck(periods []bonusPeriod, latest string, now time.Time) time.Duration {
	today := dutchDate(now)
	for _, p := range periods {
		if p.StartDate > today || p.EndDate < today {
			continue
		}
		if latest > today {
			return 12 * time.Hour // next week is known already
		}
		day, err := time.ParseInLocation(time.DateOnly, p.NextVisibleFrom, amsterdam())
		if err == nil && now.Before(day) {
			return day.Sub(now)
		}
	}
	return bonusCheckInterval
}

const bonusCheckInterval = 30 * time.Minute

// untilMorning returns the time until 7:00 in the Netherlands, when a bonus week that
// started at midnight is worth knowing about.
func untilMorning(now time.Time) time.Duration {
	local := now.In(amsterdam())
	morning := time.Date(local.Year(), local.Month(), local.Day(), 7, 0, 0, 0, local.Location())
	if !morning.After(local) {
		morning = morning.AddDate(0, 0, 1)
	}
	return morning.Sub(local)
}

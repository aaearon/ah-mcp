package tools

import "time"

// amsterdam is the time zone of everything that AH and the user see.
func amsterdam() *time.Location {
	loc, err := time.LoadLocation("Europe/Amsterdam")
	if err != nil {
		return time.UTC
	}
	return loc
}

// dutchDate returns the YYYY-MM-DD date of t in the Netherlands.
func dutchDate(t time.Time) string { return t.In(amsterdam()).Format(time.DateOnly) }

package domain

import (
	"encoding/base64"
	"strings"
	"time"
)

// Group is how History rows are grouped (6.7). Week and month groups are in the Space calendar.
type Group string

const (
	GroupWeek  Group = "week"
	GroupMonth Group = "month"
	GroupYear  Group = "year"
)

// ParseGroup reads week, month or year, nothing else.
func ParseGroup(s string) (Group, bool) {
	switch Group(s) {
	case GroupWeek, GroupMonth, GroupYear:
		return Group(s), true
	}
	return "", false
}

// Read limits (6.6, 6.7, R-HIST-5).
const (
	MaxDaysRange     = 62
	MaxHistoryYears  = 3
	HistoryPageSize  = 20
	MaxHistoryCursor = 80
	// EarliestMonth is the first month the schema accepts (expenses_date_sane).
	EarliestMonth = 2000*12 + 0
)

// AddYears moves a day by whole years (time.AddDate rules).
func (d Day) AddYears(n int) Day { return DayOf(d.time().AddDate(n, 0, 0)) }

// BucketStart is the first day of the week (Monday), month or year the day falls in.
func BucketStart(d Day, g Group) Day {
	switch g {
	case GroupWeek:
		return d - Day((int(d.time().Weekday())+6)%7)
	case GroupMonth:
		return d.Month().First()
	default:
		t := d.time()
		return DayOf(time.Date(t.Year(), 1, 1, 0, 0, 0, 0, time.UTC))
	}
}

// BucketEnd is the last day of the bucket that starts at start.
func BucketEnd(start Day, g Group) Day {
	switch g {
	case GroupWeek:
		return start + 6
	case GroupMonth:
		return start.Month().Last()
	default:
		t := start.time()
		return DayOf(time.Date(t.Year()+1, 1, 1, 0, 0, 0, 0, time.UTC)) - 1
	}
}

// BucketKey is the row key: the Monday date, YYYY-MM or YYYY.
func BucketKey(start Day, g Group) string {
	switch g {
	case GroupMonth:
		return start.Month().String()
	case GroupYear:
		return start.String()[:4]
	default:
		return start.String()
	}
}

// Clip cuts a bucket to the chosen range (R-HIST-2), so rows add up to the range total.
func Clip(start, end, from, to Day) (Day, Day) { return max(start, from), min(end, to) }

// EncodeHistoryCursor is the opaque position of the last row of a page: its group and bucket start.
func EncodeHistoryCursor(g Group, start Day) string {
	return base64.RawURLEncoding.EncodeToString([]byte("h1|" + string(g) + "|" + start.String()))
}

// DecodeHistoryCursor refuses anything EncodeHistoryCursor could not have made.
func DecodeHistoryCursor(s string) (Group, Day, bool) {
	if s == "" || len(s) > MaxHistoryCursor {
		return "", 0, false
	}
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return "", 0, false
	}
	parts := strings.Split(string(b), "|")
	if len(parts) != 3 || parts[0] != "h1" {
		return "", 0, false
	}
	g, ok := ParseGroup(parts[1])
	if !ok {
		return "", 0, false
	}
	d, err := ParseDay(parts[2])
	if err != nil {
		return "", 0, false
	}
	return g, d, true
}

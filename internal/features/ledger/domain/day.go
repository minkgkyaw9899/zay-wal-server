// Package domain is the pure ledger engine. It imports only the standard library: no Echo, sqlx,
// Valkey, clock or randomness. Money is int64 whole units, never a float (BUSINESS_LOGIC 7.9, 13).
package domain

import (
	"errors"
	"time"
)

// Day is a calendar day in the Space timezone, counted from 1970-01-01. The caller converts
// instants to days with the Space timezone, so the engine never needs a clock or a zone.
type Day int32

// NoEnd marks an open membership window (the member is still active).
const NoEnd Day = 1<<31 - 1

var errBadDay = errors.New("invalid date")

// ParseDay reads exactly YYYY-MM-DD.
func ParseDay(s string) (Day, error) {
	t, err := time.Parse("2006-01-02", s)
	if err != nil || t.Format("2006-01-02") != s {
		return 0, errBadDay
	}
	return Day(t.Unix() / 86400), nil
}

func (d Day) time() time.Time { return time.Unix(int64(d)*86400, 0).UTC() }

// String is YYYY-MM-DD.
func (d Day) String() string { return d.time().Format("2006-01-02") }

// Month is a calendar month.
type Month int32

// ParseMonth reads exactly YYYY-MM.
func ParseMonth(s string) (Month, error) {
	t, err := time.Parse("2006-01", s)
	if err != nil || t.Format("2006-01") != s {
		return 0, errBadDay
	}
	return Month(int32(t.Year())*12 + int32(t.Month()) - 1), nil
}

// Month is the calendar month the day falls in.
func (d Day) Month() Month {
	t := d.time()
	return Month(int32(t.Year())*12 + int32(t.Month()) - 1)
}

// First is the first day of the month.
func (m Month) First() Day {
	return Day(time.Date(int(m)/12, time.Month(int(m)%12+1), 1, 0, 0, 0, 0, time.UTC).Unix() / 86400)
}

// Last is the last day of the month.
func (m Month) Last() Day { return (m + 1).First() - 1 }

// String is YYYY-MM.
func (m Month) String() string { return m.First().time().Format("2006-01") }

// DayOf is the calendar day of an instant already expressed in the Space timezone (t.In(loc)).
func DayOf(t time.Time) Day {
	y, m, d := t.Date()
	return Day(time.Date(y, m, d, 0, 0, 0, 0, time.UTC).Unix() / 86400)
}

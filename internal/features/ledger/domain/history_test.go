package domain

import "testing"

func day(t *testing.T, s string) Day {
	t.Helper()
	d, err := ParseDay(s)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// R-HIST-1, R-HIST-4: a week key is its Monday, a month key is YYYY-MM, a year key is YYYY.
func TestL29_BucketKeysAndEdges(t *testing.T) {
	cases := []struct {
		date  string
		group Group
		start string
		end   string
		key   string
	}{
		{"2026-12-14", GroupWeek, "2026-12-14", "2026-12-20", "2026-12-14"}, // a Monday
		{"2026-12-20", GroupWeek, "2026-12-14", "2026-12-20", "2026-12-14"}, // a Sunday
		{"2026-12-01", GroupWeek, "2026-11-30", "2026-12-06", "2026-11-30"}, // week spans two months
		{"2026-12-14", GroupMonth, "2026-12-01", "2026-12-31", "2026-12"},
		{"2028-02-29", GroupMonth, "2028-02-01", "2028-02-29", "2028-02"},
		{"2026-12-14", GroupYear, "2026-01-01", "2026-12-31", "2026"},
	}
	for _, c := range cases {
		s := BucketStart(day(t, c.date), c.group)
		if s.String() != c.start || BucketEnd(s, c.group).String() != c.end || BucketKey(s, c.group) != c.key {
			t.Errorf("%s %s: got %s %s %s", c.group, c.date, s, BucketEnd(s, c.group), BucketKey(s, c.group))
		}
	}
}

// R-HIST-2: a bucket only partly inside the range counts only the days inside it.
func TestL29_ClipToRange(t *testing.T) {
	from, to := day(t, "2026-11-01"), day(t, "2026-12-14")
	s := BucketStart(day(t, "2026-11-01"), GroupWeek) // Monday 2026-10-26
	a, b := Clip(s, BucketEnd(s, GroupWeek), from, to)
	if a.String() != "2026-11-01" || b.String() != "2026-11-01" {
		t.Fatalf("%s %s", a, b)
	}
	s = BucketStart(to, GroupMonth)
	a, b = Clip(s, BucketEnd(s, GroupMonth), from, to)
	if a.String() != "2026-12-01" || b.String() != "2026-12-14" {
		t.Fatalf("%s %s", a, b)
	}
}

func TestHistoryCursorRoundTripAndForgery(t *testing.T) {
	c := EncodeHistoryCursor(GroupMonth, day(t, "2026-10-01"))
	g, d, ok := DecodeHistoryCursor(c)
	if !ok || g != GroupMonth || d.String() != "2026-10-01" {
		t.Fatalf("%v %v %v", g, d, ok)
	}
	for _, bad := range []string{"", "!!", "aGVsbG8", EncodeHistoryCursor("decade", 1)} {
		if _, _, ok := DecodeHistoryCursor(bad); ok {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestAddYears(t *testing.T) {
	if got := day(t, "2026-12-14").AddYears(-3).String(); got != "2023-12-14" {
		t.Fatal(got)
	}
	if got := day(t, "2024-02-29").AddYears(1).String(); got != "2025-03-01" { // time.AddDate normalises
		t.Fatal(got)
	}
}

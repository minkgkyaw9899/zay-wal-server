package domain

import (
	"strings"
	"testing"
)

// 6.4 and L28, L30: the edit window is last month and this month, from the reset date if later, never after today.
func TestA14_EditWindow(t *testing.T) {
	today := d("2026-12-14")
	from := EditableFrom(today, nil)
	if from != d("2026-11-01") {
		t.Fatalf("editableFrom %s", from)
	}
	cases := []struct {
		date string
		want Code
	}{
		{"2026-12-14", ""}, {"2026-12-01", ""}, {"2026-11-01", ""}, {"2026-11-30", ""},
		{"2026-10-31", CodePeriodLocked}, {"2026-12-15", CodeDateInFuture}, {"2027-01-01", CodeDateInFuture},
	}
	for _, c := range cases {
		err := CheckEditable(d(c.date), today, from)
		if c.want == "" && err != nil || c.want != "" && (err == nil || err.Code != c.want) {
			t.Fatalf("%s: got %v want %q", c.date, err, c.want)
		}
	}
	// The window starts at the reset date when that is later, so the day before it is locked.
	from = EditableFrom(today, &Reset{Seq: 5, Date: d("2026-12-10")})
	if from != d("2026-12-10") || CheckEditable(d("2026-12-09"), today, from) == nil || CheckEditable(d("2026-12-10"), today, from) != nil {
		t.Fatalf("reset window %s", from)
	}
	// A reset older than last month does not move the window.
	if EditableFrom(today, &Reset{Date: d("2026-08-01")}) != d("2026-11-01") {
		t.Fatal("old reset")
	}
	// January looks back to December of the year before.
	if EditableFrom(d("2027-01-05"), nil) != d("2026-12-01") {
		t.Fatal("year boundary")
	}
}

// L14: per day split among those present, largest remainder, sums exactly to the total.
func TestL14_DaySplit(t *testing.T) {
	l := Ledger{Members: members(3),
		Expenses: []Expense{
			{ID: "a", Seq: 1, Amount: 50000, Funding: FundingFund, PayerID: "m1", Date: d("2026-12-05")},
			{ID: "b", Seq: 2, Amount: 40001, Funding: FundingFund, PayerID: "m1", Date: d("2026-12-05")},
			{ID: "c", Seq: 3, Amount: 9999, Funding: FundingFund, PayerID: "m1", Date: d("2026-12-05"), Deleted: true},
			{ID: "d", Seq: 4, Amount: 7000, Funding: FundingFund, PayerID: "m1", Date: d("2026-12-06")},
		},
		Marks: []Mark{{MemberID: "m3", Day: d("2026-12-05"), Present: false}}}
	v, err := SplitDay(l, d("2026-12-05"))
	if err != nil {
		t.Fatal(err)
	}
	if v.Total != 90001 || v.PresentCount != 2 || len(v.Members) != 3 {
		t.Fatalf("%+v", v)
	}
	var sum int64
	for _, m := range v.Members {
		sum += m.Share
		if m.ID == "m3" && (m.Present || m.Share != 0) {
			t.Fatalf("absent member %+v", m)
		}
	}
	if sum != 90001 || v.PerPerson != 45001 {
		t.Fatalf("sum %d perPerson %d", sum, v.PerPerson)
	}
	// Nobody present: zero shares and no error.
	l.Marks = append(l.Marks, Mark{MemberID: "m1", Day: d("2026-12-05")}, Mark{MemberID: "m2", Day: d("2026-12-05")})
	v, err = SplitDay(l, d("2026-12-05"))
	if err != nil || v.PresentCount != 0 || v.PerPerson != 0 {
		t.Fatalf("%+v %v", v, err)
	}
	// A day with no expense and a person who had not joined yet.
	l2 := Ledger{Members: []Member{{ID: "x", Windows: []Window{{From: d("2026-12-10"), To: NoEnd}}}, members(1)[0]}}
	v, _ = SplitDay(l2, d("2026-12-05"))
	if len(v.Members) != 1 || v.Total != 0 {
		t.Fatalf("%+v", v)
	}
}

func TestInputRules(t *testing.T) {
	if id, ok := ParseClientID("0F8FAD5B-D9CB-469F-A165-70867728950E"); !ok || id != "0f8fad5b-d9cb-469f-a165-70867728950e" {
		t.Fatalf("v4 id: %q %v", id, ok)
	}
	for _, bad := range []string{"", "x", "0f8fad5b-d9cb-169f-a165-70867728950e", "0f8fad5b-d9cb-469f-c165-70867728950e"} {
		if _, ok := ParseClientID(bad); ok {
			t.Fatalf("%q must be refused", bad)
		}
	}
	if n, ok := NormalizeNote("  Rice  "); !ok || n != "Rice" {
		t.Fatalf("%q", n)
	}
	for _, bad := range []string{strings.Repeat("x", 201), "a\nb", "a​b", "a b", "a\x00b", string([]byte{0xff, 0xfe})} {
		if _, ok := NormalizeNote(bad); ok {
			t.Fatalf("%q must be refused", bad)
		}
	}
	if n, ok := NormalizeNote(strings.Repeat("မ", 200)); !ok || len([]rune(n)) != 200 {
		t.Fatal("200 Myanmar characters are allowed")
	}
	if f, ok := ParseFunding("", true); !ok || f != FundingFund {
		t.Fatal("default funding")
	}
	if _, ok := ParseFunding("", false); ok {
		t.Fatal("empty funding is refused on update")
	}
	if _, ok := ParseFunding("BANK", true); ok {
		t.Fatal("unknown funding")
	}
	for amount, want := range map[int64]bool{0: false, -1: false, 1: true, MaxAmount: true, MaxAmount + 1: false} {
		if ValidAmount(amount) != want {
			t.Fatalf("amount %d", amount)
		}
	}
}

package domain

import (
	"strings"
	"testing"
)

func TestNormalizeName(t *testing.T) {
	cases := []struct {
		in   string
		want string
		ok   bool
	}{
		{"Our House", "Our House", true},
		{"  Our House \n", "Our House", true},
		{"အိမ်ထောင်စု", "အိမ်ထောင်စု", true}, // Myanmar, many combining marks
		{"Nhà 🏠", "Nhà 🏠", true},
		{"123", "123", true},
		{"", "", false},
		{"   ", "", false},
		{"!!!", "", false},                                       // no letter, number or mark
		{"a\tb", "", false},                                      // control
		{"a\nb", "", false},                                      // control inside
		{"a" + string(rune(0x200b)) + "b", "", false},            // zero width space (Cf)
		{"a" + string(rune(0x202e)) + "b", "", false},            // right-to-left override (Cf)
		{"a" + string(rune(0x00a0)) + "b", "", false},            // no-break space (Zs but not U+0020)
		{"a" + string(rune(0x2028)) + "b", "", false},            // line separator (Zl)
		{"a" + string(rune(0xfeff)) + "b", "", false},            // BOM (Cf)
		{"a\xffb", "", false},                                    // invalid UTF-8
		{"a" + string(rune(0x3164)) + "b", "", false},            // Hangul filler (letter category, renders blank)
		{string(rune(0x115F)) + string(rune(0x1160)), "", false}, // Hangul choseong and jungseong fillers
		{"a" + string(rune(0xFFA0)) + "b", "", false},            // halfwidth Hangul filler
		{"a" + string(rune(0x2800)) + "b", "", false},            // braille blank
		{"a" + string(rune(0x17B4)) + "b", "", false},            // Khmer inherent vowel (default ignorable)
		{"a" + string(rune(0x034F)) + "b", "", false},            // combining grapheme joiner
		{"A" + string(rune(0xFE00)) + "B", "", false},            // variation selector after a letter
		{string(rune(0xFE0F)), "", false},                        // variation selector alone
		{"Home " + string(rune(0x2764)) + string(rune(0xFE0F)), "Home " + string(rune(0x2764)) + string(rune(0xFE0F)), true}, // emoji with VS16 stays valid
		{strings.Repeat("a", 60), strings.Repeat("a", 60), true},
		{strings.Repeat("a", 61), "", false},
		{strings.Repeat("မ", 60), strings.Repeat("မ", 60), true}, // counted as code points
		{strings.Repeat("မ", 61), "", false},
	}
	for _, c := range cases {
		got, ok := NormalizeName(c.in)
		if ok != c.ok || (ok && got != c.want) {
			t.Errorf("NormalizeName(%q) = %q, %v; want %q, %v", c.in, got, ok, c.want, c.ok)
		}
	}
}

func TestParseClientID(t *testing.T) {
	good := "11111111-1111-4111-8111-111111111111"
	if id, ok := ParseClientID(strings.ToUpper(good)); !ok || id != good {
		t.Fatal("upper case v4 must be accepted and lower-cased")
	}
	for _, bad := range []string{"", "x", "11111111-1111-1111-8111-111111111111", "11111111-1111-4111-c111-111111111111", good + "0"} {
		if _, ok := ParseClientID(bad); ok {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestInviteTokenShape(t *testing.T) {
	if !ValidInviteToken(strings.Repeat("A", 43)) || !ValidInviteToken(strings.Repeat("-_", 21)+"a") {
		t.Fatal("43 base64url characters must be valid")
	}
	for _, bad := range []string{"", strings.Repeat("A", 42), strings.Repeat("A", 44), strings.Repeat("A", 42) + "=", strings.Repeat("A", 42) + "+"} {
		if ValidInviteToken(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestValidTimezone(t *testing.T) {
	for _, ok := range []string{"Asia/Yangon", "Asia/Ho_Chi_Minh", "UTC", "America/Argentina/Buenos_Aires"} {
		if !ValidTimezone(ok) {
			t.Errorf("%q rejected", ok)
		}
	}
	for _, bad := range []string{"", "Local", "Mars/Olympus", "../etc/passwd", "Asia/Yangon\n", strings.Repeat("a", 65), "GMT+6:30"} {
		if ValidTimezone(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestRoleCanInvite(t *testing.T) {
	if !RoleOwner.CanInvite() || !RoleEditor.CanInvite() || RoleViewer.CanInvite() || Role("").CanInvite() {
		t.Fatal("only Owner and Editor may invite")
	}
}

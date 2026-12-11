package domain

import (
	"strings"
	"testing"
)

func TestNormalizeEmail(t *testing.T) {
	good := map[string]string{
		"demo@example.com":               "demo@example.com",
		"  Demo@Example.COM ":            "demo@example.com",
		"first.last+tag@mail.example.co": "first.last+tag@mail.example.co",
		"a_b-c@sub-domain.example.org":   "a_b-c@sub-domain.example.org",
	}
	for in, want := range good {
		if got, ok := NormalizeEmail(in); !ok || got != want {
			t.Errorf("%q: got %q %v, want %q", in, got, ok, want)
		}
	}
	bad := []string{
		"", "no-at", "a@b", "a@.com", "a@com.", "a@-bad.com", "a@bad-.com", "a@exa mple.com",
		"Name <a@example.com>", "a@[127.0.0.1]", "a@[IPv6:::1]", "séc@example.com", "a@exämple.com",
		"a@例え.jp", "a..b@example.com", ".a@example.com", "a.@example.com", "a@example..com",
		`"quoted local"@example.com`, "(c)a@example.com", "a@example.com.", "a@b.c", "a@example.c0m",
		strings.Repeat("a", 65) + "@example.com", "a@" + strings.Repeat("b", 250) + ".com",
		"a@example.com\r\nBcc: x@example.com", "ａ@example.com",
	}
	for _, in := range bad {
		if got, ok := NormalizeEmail(in); ok {
			t.Errorf("accepted %q as %q", in, got)
		}
	}
}

func TestDisplayNameInvisibleAndSpoofing(t *testing.T) {
	bad := []string{
		"\u200B", "\u200B\u200B\u200B", " \u200B ", "\u3164", "\u2800", "\u00AD", "\u061C", "\u180E", "\uFFFF", "\uFDD0",
		"Bob\U000E0049\U000E0067", "\U000E0001", "a\u200B\u200Bb", "\u200Ba", "a\u200B", "a \u200B b", "\u200D", "\u115F", "\u1160",
		"...", "!!!", "   ---   ",
	}
	for _, in := range bad {
		if _, ok := ValidDisplayName(in); ok {
			t.Errorf("accepted %q", in)
		}
	}
	good := []string{
		"မောင်မောင်", "မြန်မာ\u200Bစာ", // Burmese often uses a zero width space between words
		"Nguy\u1EC5n V\u0103n A", "A1", "\u0E01\u0E4D", "Zoë", "名前", "O'Brien-Smith Jr.", "ab\u200Dcd",
	}
	for _, in := range good {
		if _, ok := ValidDisplayName(in); !ok {
			t.Errorf("rejected %q", in)
		}
	}
}

func TestDisplayName(t *testing.T) {
	for _, ok := range []string{"Demo User", "မောင်မောင်", "Nguyễn Văn A", "O'Brien", "A"} {
		if _, valid := ValidDisplayName(ok); !valid {
			t.Errorf("rejected %q", ok)
		}
	}
	bad := []string{"", "   ", strings.Repeat("a", 81), "a\x00b", "evil‮txt.exe", "a⁦b", "a‎b", "a b", "a b", "a\ufeffb", "a⁠b", "ab"}
	for _, in := range bad {
		if _, valid := ValidDisplayName(in); valid {
			t.Errorf("accepted %q", in)
		}
	}
}

// Package domain holds auth entities, rules and errors. It imports nothing
// from outside the standard library.
package domain

import (
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type Language string

const (
	LangMy Language = "my"
	LangEn Language = "en"
	LangVi Language = "vi"
)

func ParseLanguage(s string) (Language, bool) {
	switch Language(s) {
	case LangMy, LangEn, LangVi:
		return Language(s), true
	}
	return "", false
}

// Purpose separates the register and password reset flows in stores.
type Purpose string

const (
	PurposeRegister Purpose = "register"
	PurposeReset    Purpose = "reset"
)

type User struct {
	ID           string
	Email        string
	DisplayName  string
	Language     Language
	PasswordHash string
	CreatedAt    time.Time
}

const (
	MinPasswordRunes = 8
	MaxPasswordBytes = 128
	MaxEmailLen      = 254
	MaxDisplayName   = 80
	OTPLength        = 6
)

// NormalizeEmail trims and lowercases. ok is false when the address is not usable.
// Only plain ASCII addresses are accepted: no domain literals, no quoted local parts,
// no internationalized names (we cannot send SMTPUTF8), so look-alike variants stay distinct
// but can never receive another person's code.
func NormalizeEmail(s string) (string, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" || len(s) > MaxEmailLen || strings.Count(s, "@") != 1 {
		return "", false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] > 0x7e {
			return "", false
		}
	}
	at := strings.IndexByte(s, '@')
	local, host := s[:at], s[at+1:]
	if !validLocal(local) || !validHost(host) {
		return "", false
	}
	return s, true
}

const localChars = "abcdefghijklmnopqrstuvwxyz0123456789!#$%&'*+/=?^_`{|}~.-"

func validLocal(l string) bool {
	if l == "" || len(l) > 64 || l[0] == '.' || l[len(l)-1] == '.' || strings.Contains(l, "..") {
		return false
	}
	for i := 0; i < len(l); i++ {
		if strings.IndexByte(localChars, l[i]) < 0 {
			return false
		}
	}
	return true
}

func validHost(h string) bool {
	labels := strings.Split(h, ".")
	if len(labels) < 2 {
		return false
	}
	for _, lab := range labels {
		if lab == "" || len(lab) > 63 || lab[0] == '-' || lab[len(lab)-1] == '-' {
			return false
		}
		for i := 0; i < len(lab); i++ {
			c := lab[i]
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	tld := labels[len(labels)-1]
	if strings.HasPrefix(tld, "xn--") {
		return len(tld) > 4
	}
	if len(tld) < 2 {
		return false
	}
	for i := 0; i < len(tld); i++ {
		if tld[i] < 'a' || tld[i] > 'z' {
			return false
		}
	}
	return true
}

func ValidatePassword(p string) error {
	if len(p) > MaxPasswordBytes {
		return ErrValidation(map[string]string{"password": "too_long"})
	}
	if utf8.RuneCountInString(p) < MinPasswordRunes {
		return ErrWeakPassword
	}
	return nil
}

// ValidDisplayName trims and checks a name that other household members will see. It rejects control
// characters, separators, private-use and non-characters, every invisible or direction format character
// (Cf: soft hyphen, bidi marks and isolates, word joiner, tag characters and so on) and look-alike blank
// fillers (Hangul filler, braille blank). The three zero width characters that real scripts use
// (U+200B, U+200C, U+200D, for example Burmese word breaks) are allowed only between two visible
// characters, never leading, trailing or doubled. A name needs at least one letter, number or mark.
func ValidDisplayName(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if !utf8.ValidString(s) {
		return "", false
	}
	n := utf8.RuneCountInString(s)
	if n < 1 || n > MaxDisplayName {
		return "", false
	}
	rs := []rune(s)
	visible := false
	for i, r := range rs {
		switch {
		case r >= 0x200B && r <= 0x200D:
			if i == 0 || i == len(rs)-1 || isInvisibleNeighbour(rs[i-1]) || isInvisibleNeighbour(rs[i+1]) {
				return "", false
			}
			continue
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r), unicode.Is(unicode.Zl, r), unicode.Is(unicode.Zp, r),
			unicode.Is(unicode.Co, r), unicode.Is(unicode.Cs, r):
			return "", false
		case r == 0x3164, r == 0x115F, r == 0x1160, r == 0xFFA0, r == 0x2800, r == 0x180E, r == 0x034F:
			return "", false
		case r&0xFFFE == 0xFFFE, r >= 0xFDD0 && r <= 0xFDEF:
			return "", false
		}
		if unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r) {
			visible = true
		}
	}
	if !visible {
		return "", false
	}
	return s, true
}

func isInvisibleNeighbour(r rune) bool {
	return (r >= 0x200B && r <= 0x200D) || unicode.IsSpace(r)
}

// ValidOTPFormat reports whether code is exactly six ASCII digits.
func ValidOTPFormat(code string) bool {
	if len(code) != OTPLength {
		return false
	}
	for i := 0; i < len(code); i++ {
		if code[i] < '0' || code[i] > '9' {
			return false
		}
	}
	return true
}

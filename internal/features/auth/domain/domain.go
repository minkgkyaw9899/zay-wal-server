// Package domain holds auth entities, rules and errors. It imports nothing
// from outside the standard library.
package domain

import (
	"net/mail"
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
func NormalizeEmail(s string) (string, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" || len(s) > MaxEmailLen {
		return "", false
	}
	a, err := mail.ParseAddress(s)
	if err != nil || a.Address != s || a.Name != "" {
		return "", false
	}
	at := strings.LastIndexByte(s, '@')
	domain := s[at+1:]
	if at < 1 || !strings.Contains(domain, ".") || strings.HasPrefix(domain, ".") || strings.HasSuffix(domain, ".") {
		return "", false
	}
	return s, true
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

func ValidDisplayName(s string) (string, bool) {
	s = strings.TrimSpace(s)
	n := utf8.RuneCountInString(s)
	if n < 1 || n > MaxDisplayName {
		return "", false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return "", false
		}
	}
	return s, true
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

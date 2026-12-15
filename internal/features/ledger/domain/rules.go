package domain

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

var uuidShape = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// ParseUUID returns the lower-case form of any UUID, or false.
func ParseUUID(s string) (string, bool) {
	if !uuidShape.MatchString(s) {
		return "", false
	}
	return strings.ToLower(s), true
}

// ParseClientID accepts only a UUID v4 (version nibble 4, variant 8 to b) for idempotent creates.
func ParseClientID(s string) (string, bool) {
	id, ok := ParseUUID(s)
	if !ok || id[14] != '4' || !strings.ContainsRune("89ab", rune(id[19])) {
		return "", false
	}
	return id, true
}

// NormalizeNote trims the note and refuses control, invisible and line characters. Empty means no note.
func NormalizeNote(raw string) (string, bool) {
	note := strings.TrimSpace(raw)
	if !utf8.ValidString(note) || utf8.RuneCountInString(note) > MaxNoteRunes {
		return "", false
	}
	for _, r := range note {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) ||
			unicode.Is(unicode.Zp, r) || unicode.Is(unicode.Co, r) {
			return "", false
		}
	}
	return note, true
}

// ParseFunding reads FUND or PERSONAL. Empty means the default FUND when allowEmpty is set.
func ParseFunding(s string, allowEmpty bool) (Funding, bool) {
	switch Funding(s) {
	case FundingFund, FundingPersonal:
		return Funding(s), true
	case "":
		return FundingFund, allowEmpty
	}
	return "", false
}

// ValidAmount reports a positive amount within the cap.
func ValidAmount(a int64) bool { return a > 0 && a <= MaxAmount }

package domain

import (
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Limits fixed by BUSINESS_LOGIC 5.1.5 and features/spaces/spec.md.
const (
	MaxMembers          = 20
	MaxNameRunes        = 60
	DefaultCurrency     = "MMK"
	InviteDefaultSecs   = 86400
	InviteMinSecs       = 60
	InviteMaxSecs       = 604800
	InviteMaxUsesLimit  = 20
	InviteTokenLen      = 43
	CycleLengthDays     = 7
	CollectionWeekdaySu = 0
)

type Role string

const (
	RoleOwner  Role = "owner"
	RoleEditor Role = "editor"
	RoleViewer Role = "viewer"
)

// CanInvite is the permission matrix row "Create invite link / QR" (BUSINESS_LOGIC 3.3).
func (r Role) CanInvite() bool { return r == RoleOwner || r == RoleEditor }

// Space is what the API returns for one Space as seen by one member.
type Space struct {
	ID          string
	Name        string
	Currency    string
	Timezone    string
	Role        Role
	MemberCount int
	// JoinedAt is when the caller's ACTIVE membership began. A rejoin is a new membership, so a new time.
	JoinedAt  time.Time
	CreatedAt time.Time
}

// Invite is returned once, at creation. Token is never stored in clear.
type Invite struct {
	ID        string
	Token     string
	ExpiresAt time.Time
	MaxUses   *int
}

// Link is the invite link form until Universal Links exist (spec "Link and QR").
func (i Invite) Link() string { return "zaywal://join/" + i.Token }

// NormalizeName trims the name and applies the spec rules: 1 to 60 characters after trimming,
// at least one letter, number or mark, no control or invisible characters.
//
// "Invisible" means control (Cc), format such as zero-width and bidi marks (Cf), line and paragraph
// separators, private use, every space except a plain U+0020, the Unicode default-ignorable code
// points (Hangul fillers, variation selectors, combining grapheme joiner and similar) and the braille
// blank U+2800. One exception keeps emoji working: VS15 or VS16 right after a symbol or a digit.
// Characters are counted as code points, not grapheme clusters, so Myanmar combining marks count.
func NormalizeName(raw string) (string, bool) {
	name := strings.TrimSpace(raw)
	if !utf8.ValidString(name) {
		return "", false
	}
	if n := utf8.RuneCountInString(name); n < 1 || n > MaxNameRunes {
		return "", false
	}
	hasContent := false
	var prev rune
	for _, r := range name {
		switch {
		case r == ' ':
		case (r == 0xFE0E || r == 0xFE0F) && (unicode.Is(unicode.So, prev) || unicode.IsDigit(prev) || prev == '#' || prev == '*'):
			// text or emoji presentation selector after an emoji base
		case invisible(r):
			return "", false
		case unicode.IsLetter(r), unicode.IsNumber(r), unicode.IsMark(r):
			hasContent = true
		}
		prev = r
	}
	return name, hasContent
}

// invisible reports characters that render as nothing or as blank space.
func invisible(r rune) bool {
	return r == utf8.RuneError || r == 0x2800 ||
		unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zs, r) ||
		unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) || unicode.Is(unicode.Co, r) ||
		unicode.Is(unicode.Other_Default_Ignorable_Code_Point, r) || unicode.Is(unicode.Variation_Selector, r)
}

func ValidCurrency(c string) bool { return c == "MMK" || c == "USD" }

var tzShape = regexp.MustCompile(`^[A-Za-z0-9_+\-/]{1,64}$`)

// ValidTimezone reports a known IANA name. "Local" and empty are not accepted.
func ValidTimezone(tz string) bool {
	if !tzShape.MatchString(tz) || tz == "Local" {
		return false
	}
	_, err := time.LoadLocation(tz)
	return err == nil
}

var uuidShape = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// ParseUUID returns the lower-case form of any UUID, or false.
func ParseUUID(s string) (string, bool) {
	if !uuidShape.MatchString(s) {
		return "", false
	}
	return strings.ToLower(s), true
}

// ParseClientID accepts only a UUID v4 (version nibble 4, variant 8 to b) for the idempotent create id.
func ParseClientID(s string) (string, bool) {
	id, ok := ParseUUID(s)
	if !ok || id[14] != '4' || !strings.ContainsRune("89ab", rune(id[19])) {
		return "", false
	}
	return id, true
}

var tokenShape = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

// ValidInviteToken reports the 43 character base64url shape (32 bytes without padding).
func ValidInviteToken(s string) bool { return tokenShape.MatchString(s) }

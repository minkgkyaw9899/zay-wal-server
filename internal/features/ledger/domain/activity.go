package domain

import (
	"encoding/base64"
	"strconv"
	"strings"
	"time"
)

// Activity log limits (owner decision 2026-12-14): one year is kept and shown, pages of at most 50.
const (
	ActivityDefaultLimit = 30
	ActivityMaxLimit     = 50
	ActivityMaxCursor    = 120
)

// ActivityCursor is the position of the last row of a page. It is opaque to clients.
type ActivityCursor struct {
	At time.Time
	ID string
}

func EncodeCursor(c ActivityCursor) string {
	raw := strconv.FormatInt(c.At.UnixNano(), 10) + "|" + c.ID
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

// DecodeCursor refuses anything that EncodeCursor could not have made. The id must be a UUID or a short token
// of letters, digits and dashes, so a forged cursor cannot carry anything else into a query.
func DecodeCursor(s string) (ActivityCursor, bool) {
	if s == "" || len(s) > ActivityMaxCursor {
		return ActivityCursor{}, false
	}
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return ActivityCursor{}, false
	}
	ns, id, ok := strings.Cut(string(b), "|")
	if !ok || id == "" || len(id) > 40 {
		return ActivityCursor{}, false
	}
	for _, r := range id {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r == '-') {
			return ActivityCursor{}, false
		}
	}
	n, err := strconv.ParseInt(ns, 10, 64)
	if err != nil || n <= 0 {
		return ActivityCursor{}, false
	}
	return ActivityCursor{At: time.Unix(0, n).UTC(), ID: id}, true
}

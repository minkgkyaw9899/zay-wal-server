// Package ids creates UUID v4 ids for ledger creates that carry no client id.
package ids

import (
	"crypto/rand"
	"encoding/hex"
)

// Gen implements port.IDs.
type Gen struct{}

// NewID returns a random UUID v4.
func (Gen) NewID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("ledger: crypto/rand failed: " + err.Error())
	}
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

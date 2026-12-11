// Package clock provides an injectable time source.
package clock

import "time"

// Clock returns the current time. Inject it so tests need no sleeping.
type Clock interface {
	Now() time.Time
}

// System is the real clock, always UTC.
type System struct{}

func (System) Now() time.Time { return time.Now().UTC() }

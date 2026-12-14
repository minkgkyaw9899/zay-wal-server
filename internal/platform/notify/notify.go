// Package notify is the notification hook (BUSINESS_LOGIC 12, hooks only). Use cases call a Notifier AFTER
// their transaction has committed. Nothing is sent today: Noop is the only implementation, push and email
// arrive in a later phase and implement the same interface.
//
// An Event carries ids and a kind, never names, notes or amounts, so a future sender looks the details up
// itself and nothing personal passes through this package or its logs.
package notify

import (
	"context"
	"log/slog"
)

// Kind is a closed list of event names.
type Kind string

const (
	RequestCreated       Kind = "request.created"
	RequestDecided       Kind = "request.decided" // approved, rejected, cancelled or expired
	MemberRemoved        Kind = "member.removed"
	SpaceDeleted         Kind = "space.deleted" // an Owner deleted the Space (10.2), or the last approval arrived
	RoleChanged          Kind = "member.role_changed"
	OwnershipTransferred Kind = "space.ownership_transferred"
)

// Event says what happened, where, who did it and who it is about. All values are ids.
type Event struct {
	Kind      Kind
	SpaceID   string
	ActorID   string
	TargetIDs []string
	RequestID string // empty when no request is involved
}

// Notifier delivers an event. Implementations must not block for long and must not panic.
type Notifier interface {
	Notify(ctx context.Context, e Event) error
}

// Noop drops every event.
type Noop struct{}

func (Noop) Notify(context.Context, Event) error { return nil }

// Send calls n after a commit and never lets a failure reach the caller. A nil n is the same as Noop.
// Only the event kind is logged.
func Send(ctx context.Context, n Notifier, e Event) {
	if n == nil {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			slog.Warn("notify panicked", "kind", string(e.Kind))
		}
	}()
	if err := n.Notify(ctx, e); err != nil {
		slog.Warn("notify failed", "kind", string(e.Kind))
	}
}

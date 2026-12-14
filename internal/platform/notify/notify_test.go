package notify

import (
	"context"
	"errors"
	"testing"
)

type rec struct {
	got []Event
	err error
	pan bool
}

func (r *rec) Notify(_ context.Context, e Event) error {
	if r.pan {
		panic("boom")
	}
	r.got = append(r.got, e)
	return r.err
}

func TestSendNeverFailsTheCaller(t *testing.T) {
	Send(context.Background(), nil, Event{Kind: RoleChanged})
	Send(context.Background(), Noop{}, Event{Kind: RoleChanged})
	r := &rec{err: errors.New("smtp down")}
	Send(context.Background(), r, Event{Kind: MemberRemoved, SpaceID: "s"})
	if len(r.got) != 1 || r.got[0].Kind != MemberRemoved {
		t.Fatal("event not delivered")
	}
	Send(context.Background(), &rec{pan: true}, Event{Kind: SpaceDeleted}) // must not panic
}

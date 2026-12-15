package usecase

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/requests/domain"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/requests/port"
	"github.com/minkgkyaw9899/zay-wal-server/internal/platform/notify"
)

type fakeClock struct{ now time.Time }

func (c *fakeClock) Now() time.Time          { return c.now }
func (c *fakeClock) Advance(d time.Duration) { c.now = c.now.Add(d) }

// fakeLimiter is a fixed-window counter driven by the fake clock, like the Valkey script.
type fakeLimiter struct {
	clock *fakeClock
	mu    sync.Mutex
	hits  map[string]int
	start map[string]time.Time
	down  bool
}

func (f *fakeLimiter) Hit(_ context.Context, scope, subject string, max int, window time.Duration) (time.Duration, error) {
	if f.down {
		return 0, fmt.Errorf("valkey down")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	k := scope + "|" + subject
	if st, ok := f.start[k]; !ok || !f.clock.Now().Before(st.Add(window)) {
		f.start[k], f.hits[k] = f.clock.Now(), 0
	}
	f.hits[k]++
	if f.hits[k] > max {
		return f.start[k].Add(window).Sub(f.clock.Now()), nil
	}
	return 0, nil
}

type fakeGuard struct {
	reasons []string
	err     error
	calls   int
}

func (g *fakeGuard) Reasons(context.Context, string) ([]string, error) {
	g.calls++
	return append([]string{}, g.reasons...), g.err
}

type recNotifier struct {
	mu     sync.Mutex
	events []notify.Event
	fail   bool
}

func (r *recNotifier) Notify(_ context.Context, e notify.Event) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, e)
	if r.fail {
		return fmt.Errorf("sender down")
	}
	return nil
}

func (r *recNotifier) kinds() []notify.Kind {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := []notify.Kind{}
	for _, e := range r.events {
		out = append(out, e.Kind)
	}
	return out
}

// ---- in-memory store: one mutex around every transaction models the Space lock ----

type mMember struct {
	space, user string
	role        domain.Role
	joined      time.Time
	active      bool
	left        time.Time
}

type mExpense struct {
	version int
	deleted bool
	date    string
	window  string
}

type state struct {
	spaces   map[string]string // id to name, present while active
	deleted  map[string]bool
	members  []mMember
	requests map[string]domain.Request
	votes    map[string]map[string]domain.Vote
	expenses map[string]mExpense // space|id
	audit    []string            // action|actor|space
	names    map[string]string
}

func (s *state) clone() *state {
	c := &state{spaces: map[string]string{}, deleted: map[string]bool{}, requests: map[string]domain.Request{}, votes: map[string]map[string]domain.Vote{},
		expenses: map[string]mExpense{}, names: s.names, audit: append([]string(nil), s.audit...), members: append([]mMember(nil), s.members...)}
	for k, v := range s.spaces {
		c.spaces[k] = v
	}
	for k, v := range s.deleted {
		c.deleted[k] = v
	}
	for k, v := range s.requests {
		c.requests[k] = v
	}
	for k, v := range s.votes {
		m := map[string]domain.Vote{}
		for a, b := range v {
			m[a] = b
		}
		c.votes[k] = m
	}
	for k, v := range s.expenses {
		c.expenses[k] = v
	}
	return c
}

type memStore struct {
	mu   sync.Mutex
	st   *state
	down bool
	// pause lets a test hold a transaction open to prove two writers serialise.
	locked map[string]bool
	guard  *fakeGuard // the delete rules, reached through the transaction like the real adapter
}

func newMemStore() *memStore {
	return &memStore{st: &state{spaces: map[string]string{}, deleted: map[string]bool{}, requests: map[string]domain.Request{},
		votes: map[string]map[string]domain.Vote{}, expenses: map[string]mExpense{}, names: map[string]string{}}}
}

var errDown = domain.Unavailable(fmt.Errorf("postgres down"))

func (m *memStore) activeMembers(space string) []domain.Member {
	var out []domain.Member
	for _, x := range m.st.members {
		if x.space == space && x.active && !m.st.deleted[space] {
			out = append(out, domain.Member{ID: x.user, Role: x.role, JoinedAt: x.joined})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].JoinedAt.Before(out[j].JoinedAt) })
	return out
}

func (m *memStore) access(space, user string) (port.Access, bool) {
	name, ok := m.st.spaces[space]
	if !ok || m.st.deleted[space] {
		return port.Access{}, false
	}
	for _, x := range m.st.members {
		if x.space == space && x.user == user && x.active {
			return port.Access{SpaceID: space, SpaceName: name, Role: x.role}, true
		}
	}
	return port.Access{}, false
}

func (m *memStore) Access(_ context.Context, space, user string) (port.Access, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down {
		return port.Access{}, false, errDown
	}
	a, ok := m.access(space, user)
	return a, ok, nil
}

func (m *memStore) item(space, id string) (port.Item, bool) {
	r, ok := m.st.requests[id]
	if !ok || r.SpaceID != space {
		return port.Item{}, false
	}
	votes := map[string]domain.Vote{}
	for k, v := range m.st.votes[id] {
		votes[k] = v
	}
	return port.Item{Request: r, Votes: votes, Members: m.activeMembers(space)}, true
}

func (m *memStore) closeIf(pred func(domain.Request) bool, status domain.Status, reason string, now time.Time, limit int) []port.Expired {
	var ids []string
	for id, r := range m.st.requests {
		if r.Open() && pred(r) {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	var out []port.Expired
	for _, id := range ids {
		if limit > 0 && len(out) >= limit {
			break
		}
		r := m.st.requests[id]
		r.Status, r.Reason = status, reason
		t := now
		r.ClosedAt = &t
		m.st.requests[id] = r
		out = append(out, port.Expired{ID: id, SpaceID: r.SpaceID})
	}
	return out
}

func (m *memStore) Expire(_ context.Context, now time.Time, space, user string, limit int) ([]port.Expired, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down {
		return nil, errDown
	}
	return m.closeIf(func(r domain.Request) bool {
		if r.ExpiresAt.After(now) { // not due yet
			return false
		}
		if space != "" && r.SpaceID != space {
			return false
		}
		if user != "" {
			if _, ok := m.access(r.SpaceID, user); !ok {
				return false
			}
		}
		return true
	}, domain.StatusExpired, domain.ReasonExpired, now, limit), nil
}

func (m *memStore) List(_ context.Context, space string, open bool, since time.Time) ([]port.Item, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down {
		return nil, errDown
	}
	var out []port.Item
	for _, r := range m.st.requests {
		if r.SpaceID != space || r.Open() != open || (!open && r.ClosedAt.Before(since)) {
			continue
		}
		it, _ := m.item(space, r.ID)
		out = append(out, it)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Request.CreatedAt.After(out[j].Request.CreatedAt) })
	return out, nil
}

func (m *memStore) OpenFor(_ context.Context, user string) ([]port.Item, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down {
		return nil, errDown
	}
	var out []port.Item
	for _, r := range m.st.requests {
		if !r.Open() {
			continue
		}
		if _, ok := m.access(r.SpaceID, user); !ok {
			continue
		}
		it, _ := m.item(r.SpaceID, r.ID)
		out = append(out, it)
	}
	return out, nil
}

func (m *memStore) Names(_ context.Context, ids []string) (map[string]string, error) {
	out := map[string]string{}
	for _, id := range ids {
		out[id] = m.st.names[id]
	}
	return out, nil
}

func (m *memStore) InTx(_ context.Context, fn func(port.Tx) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down {
		return errDown
	}
	before := m.st.clone()
	if err := fn(memTx{m}); err != nil {
		m.st = before
		return err
	}
	return nil
}

type memTx struct{ m *memStore }

func (memTx) LockSpace(context.Context, string) error { return nil }

func (t memTx) DeleteReasons(ctx context.Context, space string) ([]string, error) {
	return t.m.guard.Reasons(ctx, space)
}

func (t memTx) Access(_ context.Context, space, user string) (port.Access, bool, error) {
	a, ok := t.m.access(space, user)
	return a, ok, nil
}

func (t memTx) Members(_ context.Context, space string) ([]domain.Member, error) {
	return t.m.activeMembers(space), nil
}

func (t memTx) RequestByID(_ context.Context, id string) (domain.Request, bool, error) {
	r, ok := t.m.st.requests[id]
	return r, ok, nil
}

func (t memTx) RequestForUpdate(_ context.Context, space, id string) (domain.Request, bool, error) {
	r, ok := t.m.st.requests[id]
	if !ok || r.SpaceID != space {
		return domain.Request{}, false, nil
	}
	return r, true, nil
}

func (t memTx) InsertRequest(_ context.Context, r domain.Request) (bool, error) {
	if _, ok := t.m.st.requests[r.ID]; ok {
		return false, nil
	}
	for _, o := range t.m.st.requests {
		if !o.Open() || o.SpaceID != r.SpaceID || o.Type != r.Type {
			continue
		}
		switch r.Type {
		case domain.TypeRemoval:
			if o.TargetID == r.TargetID {
				return false, nil
			}
		case domain.TypeExpenseDelete:
			if o.TargetExpenseID == r.TargetExpenseID {
				return false, nil
			}
		default:
			return false, nil
		}
	}
	t.m.st.requests[r.ID] = r
	return true, nil
}

func (t memTx) Votes(_ context.Context, id string) (map[string]domain.Vote, error) {
	out := map[string]domain.Vote{}
	for k, v := range t.m.st.votes[id] {
		out[k] = v
	}
	return out, nil
}

func (t memTx) SetVote(_ context.Context, id, voter string, v domain.Vote, _ time.Time) error {
	if t.m.st.votes[id] == nil {
		t.m.st.votes[id] = map[string]domain.Vote{}
	}
	prev, had := t.m.st.votes[id][voter]
	if had && !(prev == domain.VoteApprove && v == domain.VoteReject) { // the schema trigger
		return fmt.Errorf("a vote can only change from approve to reject")
	}
	t.m.st.votes[id][voter] = v
	return nil
}

func (t memTx) CloseRequest(_ context.Context, id string, st domain.Status, reason string, needed int, now time.Time) (bool, error) {
	r, ok := t.m.st.requests[id]
	if !ok || !r.Open() {
		return false, nil
	}
	r.Status, r.Reason, r.NeededFinal = st, reason, &needed
	at := now
	r.ClosedAt = &at
	t.m.st.requests[id] = r
	return true, nil
}

func (t memTx) RemoveMember(_ context.Context, space, user string, now time.Time) (bool, error) {
	for i := range t.m.st.members {
		x := &t.m.st.members[i]
		if x.space == space && x.user == user && x.active {
			x.active, x.left = false, now
			return true, nil
		}
	}
	return false, nil
}

func (t memTx) SetRole(_ context.Context, space, user string, role domain.Role) (bool, error) {
	if role == domain.RoleOwner { // memberships_one_owner
		for _, x := range t.m.st.members {
			if x.space == space && x.active && x.role == domain.RoleOwner && x.user != user {
				return false, fmt.Errorf("second active owner")
			}
		}
	}
	for i := range t.m.st.members {
		x := &t.m.st.members[i]
		if x.space == space && x.user == user && x.active {
			x.role = role
			return true, nil
		}
	}
	return false, nil
}

func (t memTx) CloseInvolving(_ context.Context, space, user, except, reason string, now time.Time) error {
	t.m.closeIf(func(r domain.Request) bool {
		return r.SpaceID == space && r.ID != except && (r.RequestedBy == user || r.TargetID == user)
	}, domain.StatusCancelled, reason, now, 0)
	return nil
}

func (t memTx) CloseAllOpen(_ context.Context, space, except, reason string, now time.Time) error {
	t.m.closeIf(func(r domain.Request) bool { return r.SpaceID == space && r.ID != except }, domain.StatusCancelled, reason, now, 0)
	return nil
}

func (t memTx) MarkSpaceDeleted(_ context.Context, space string, _ time.Time) (bool, error) {
	if _, ok := t.m.st.spaces[space]; !ok || t.m.st.deleted[space] {
		return false, nil
	}
	t.m.st.deleted[space] = true
	return true, nil
}

func (t memTx) ExpenseState(_ context.Context, space, id string, _ time.Time) (port.ExpenseState, bool, error) {
	e, ok := t.m.st.expenses[space+"|"+id]
	return port.ExpenseState{Version: e.version, Deleted: e.deleted, Date: e.date, Window: e.window}, ok, nil
}

func (t memTx) SoftDeleteExpense(_ context.Context, space, id string, expected int, _ string, _ time.Time) (bool, error) {
	e, ok := t.m.st.expenses[space+"|"+id]
	if !ok || e.version != expected {
		return false, nil
	}
	e.deleted, e.version = true, e.version+1
	t.m.st.expenses[space+"|"+id] = e
	return true, nil
}

func (t memTx) Audit(_ context.Context, a port.AuditEntry) error {
	t.m.st.audit = append(t.m.st.audit, a.Action+"|"+a.ActorID+"|"+a.SpaceID)
	return nil
}

func (t memTx) Item(_ context.Context, space, id string) (port.Item, bool, error) {
	it, ok := t.m.item(space, id)
	return it, ok, nil
}

func (t memTx) Names(ctx context.Context, ids []string) (map[string]string, error) {
	return t.m.Names(ctx, ids)
}

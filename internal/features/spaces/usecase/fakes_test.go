package usecase

import (
	"context"
	"crypto/sha256"
	"fmt"
	"sync"
	"time"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/spaces/domain"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/spaces/port"
	"github.com/minkgkyaw9899/zay-wal-server/internal/platform/notify"
)

type fakeClock struct{ now time.Time }

func (c *fakeClock) Now() time.Time          { return c.now }
func (c *fakeClock) Advance(d time.Duration) { c.now = c.now.Add(d) }

// fakeSecrets gives predictable tokens: 43 digits, unique per call.
type fakeSecrets struct{ n int }

func (f *fakeSecrets) InviteToken() string { f.n++; return fmt.Sprintf("%043d", f.n) }
func (*fakeSecrets) TokenHash(t string) []byte {
	h := sha256.Sum256([]byte(t))
	return h[:]
}

// fakeLimiter is a fixed-window counter driven by the fake clock, like the Valkey script.
type fakeLimiter struct {
	clock *fakeClock
	mu    sync.Mutex
	hits  map[string]int
	start map[string]time.Time
	down  bool
	calls []string
}

func (f *fakeLimiter) Hit(_ context.Context, scope, subject string, max int, window time.Duration) (time.Duration, error) {
	if f.down {
		return 0, fmt.Errorf("valkey down")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	k := scope + "|" + subject
	f.calls = append(f.calls, scope)
	if st, ok := f.start[k]; !ok || !f.clock.Now().Before(st.Add(window)) {
		f.start[k], f.hits[k] = f.clock.Now(), 0
	}
	f.hits[k]++
	if f.hits[k] > max {
		return f.start[k].Add(window).Sub(f.clock.Now()), nil
	}
	return 0, nil
}

// ---- in-memory store. One mutex around every transaction models the database locks. ----

type mSpace struct {
	port.SpaceRow
	createdAt time.Time
}

type mMember struct {
	space, user string
	role        domain.Role
	active      bool
	joined      time.Time
	left        time.Time
}

type mInvite struct {
	port.InviteRow
}

type memStore struct {
	mu      sync.Mutex
	spaces  map[string]mSpace
	members []mMember
	invites map[string]mInvite // by hash
	seq     int
	down    bool
	audit   []string // "action|actor|space" of every audit row, rolled back with the transaction
	names   map[string]string
	cancels []string // "space|user" for each CancelRequestsOf call
	recent  bool     // answer of ActivityWithin
}

func newMemStore() *memStore {
	return &memStore{spaces: map[string]mSpace{}, invites: map[string]mInvite{}, names: map[string]string{}}
}

func (m *memStore) id(prefix int) string {
	m.seq++
	return fmt.Sprintf("00000000-0000-%04d-8000-%012d", prefix, m.seq)
}

var errDown = domain.Unavailable(fmt.Errorf("postgres down"))

func (m *memStore) count(space string) int {
	n := 0
	for _, x := range m.members {
		if x.space == space && x.active {
			n++
		}
	}
	return n
}

func (m *memStore) view(user, space string) (domain.Space, bool) {
	sp, ok := m.spaces[space]
	if !ok {
		return domain.Space{}, false
	}
	for _, x := range m.members {
		if x.space == space && x.user == user && x.active {
			return domain.Space{ID: sp.ID, Name: sp.Name, Currency: sp.Currency, Timezone: sp.Timezone,
				Role: x.role, MemberCount: m.count(space), JoinedAt: x.joined, CreatedAt: sp.createdAt}, true
		}
	}
	return domain.Space{}, false
}

func (m *memStore) ListSpaces(_ context.Context, user string) ([]domain.Space, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down {
		return nil, errDown
	}
	out := []domain.Space{}
	for _, x := range m.members {
		if x.user == user && x.active {
			v, _ := m.view(user, x.space)
			out = append(out, v)
		}
	}
	return out, nil
}

func (m *memStore) Space(_ context.Context, user, space string) (domain.Space, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down {
		return domain.Space{}, false, errDown
	}
	v, ok := m.view(user, space)
	return v, ok, nil
}

func (m *memStore) RoleOf(_ context.Context, user, space string) (domain.Role, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down {
		return "", false, errDown
	}
	v, ok := m.view(user, space)
	return v.Role, ok, nil
}

func (m *memStore) InsertInvite(_ context.Context, in port.NewInvite) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down {
		return "", errDown
	}
	id := m.id(2)
	m.invites[string(in.TokenHash)] = mInvite{port.InviteRow{ID: id, SpaceID: in.SpaceID, TokenHash: in.TokenHash, ExpiresAt: in.ExpiresAt, MaxUses: in.MaxUses}}
	return id, nil
}

func (m *memStore) RevokeInvite(_ context.Context, space, invite string, _ time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, v := range m.invites {
		if v.ID == invite && v.SpaceID == space {
			v.Revoked = true
			m.invites[k] = v
			return true, nil
		}
	}
	return false, nil
}

func (m *memStore) InviteByHash(_ context.Context, hash []byte, user string) (port.InviteInfo, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down {
		return port.InviteInfo{}, false, errDown
	}
	inv, ok := m.invites[string(hash)]
	if !ok {
		return port.InviteInfo{}, false, nil
	}
	_, member := m.view(user, inv.SpaceID)
	return port.InviteInfo{InviteRow: inv.InviteRow, SpaceName: m.spaces[inv.SpaceID].Name, MemberCount: m.count(inv.SpaceID), AlreadyMember: member}, true, nil
}

// InTx runs fn under the store mutex and restores a snapshot when fn fails, like a rollback.
func (m *memStore) InTx(_ context.Context, fn func(port.Tx) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down {
		return errDown
	}
	spaces, members, invites, seq, audit := map[string]mSpace{}, append([]mMember(nil), m.members...), map[string]mInvite{}, m.seq, append([]string(nil), m.audit...)
	for k, v := range m.spaces {
		spaces[k] = v
	}
	for k, v := range m.invites {
		invites[k] = v
	}
	if err := fn(memTx{m}); err != nil {
		m.spaces, m.members, m.invites, m.seq, m.audit = spaces, members, invites, seq, audit
		return err
	}
	return nil
}

type memTx struct{ m *memStore }

func (m *memStore) SpaceTimezone(_ context.Context, space string) (string, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down {
		return "", false, errDown
	}
	sp, ok := m.spaces[space]
	return sp.Timezone, ok, nil
}

func (m *memStore) MemberInfo(_ context.Context, space, user string) (port.MemberInfo, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down {
		return port.MemberInfo{}, false, errDown
	}
	v, ok := m.view(user, space)
	return port.MemberInfo{ID: user, DisplayName: m.names[user], Role: v.Role}, ok, nil
}

func (m *memStore) ActivityWithin(_ context.Context, _ string, _ time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.recent, nil
}

func (memTx) LockUser(context.Context, string) error  { return nil }
func (memTx) LockSpace(context.Context, string) error { return nil }

func (t memTx) SpaceByID(_ context.Context, id string) (port.SpaceRow, bool, error) {
	s, ok := t.m.spaces[id]
	return s.SpaceRow, ok, nil
}

func (t memTx) InsertSpace(_ context.Context, s port.NewSpace) (string, bool, error) {
	id := s.ID
	if id == "" {
		id = t.m.id(1)
	}
	if _, ok := t.m.spaces[id]; ok {
		return "", false, nil
	}
	t.m.spaces[id] = mSpace{port.SpaceRow{ID: id, Name: s.Name, Currency: s.Currency, Timezone: s.Timezone, CreatedBy: s.CreatedBy}, s.Now}
	return id, true, nil
}

func (t memTx) CountUserSpaces(_ context.Context, user string) (int, error) {
	n := 0
	for _, x := range t.m.members {
		if x.user == user && x.active {
			n++
		}
	}
	return n, nil
}

func (t memTx) CountMembers(_ context.Context, space string) (int, error) {
	return t.m.count(space), nil
}

func (t memTx) IsMember(_ context.Context, space, user string) (bool, error) {
	_, ok := t.m.view(user, space)
	return ok, nil
}

func (t memTx) AddMember(_ context.Context, space, user string, role domain.Role, _ bool, now time.Time) (bool, error) {
	if _, ok := t.m.view(user, space); ok {
		return false, nil
	}
	t.m.members = append(t.m.members, mMember{space: space, user: user, role: role, active: true, joined: now})
	return true, nil
}

func (t memTx) Audit(_ context.Context, a port.AuditEntry) error {
	t.m.audit = append(t.m.audit, a.Action+"|"+a.ActorID+"|"+a.SpaceID)
	return nil
}

func (t memTx) Rename(_ context.Context, space, name string) error {
	sp := t.m.spaces[space]
	sp.Name = name
	t.m.spaces[space] = sp
	return nil
}

func (t memTx) ActiveRole(_ context.Context, space, user string) (domain.Role, bool, error) {
	v, ok := t.m.view(user, space)
	return v.Role, ok, nil
}

func (t memTx) SetRole(_ context.Context, space, user string, role domain.Role, _ time.Time) (bool, error) {
	for i := range t.m.members {
		x := &t.m.members[i]
		if x.space == space && x.user == user && x.active {
			x.role = role
			return true, nil
		}
	}
	return false, nil
}

func (t memTx) Leave(_ context.Context, space, user string, now time.Time) (bool, error) {
	for i := range t.m.members {
		x := &t.m.members[i]
		if x.space == space && x.user == user && x.active {
			x.active, x.left = false, now
			return true, nil
		}
	}
	return false, nil
}

func (t memTx) CancelRequestsOf(_ context.Context, space, user string, _ time.Time) error {
	t.m.cancels = append(t.m.cancels, space+"|"+user)
	return nil
}

func (t memTx) InviteForUpdate(_ context.Context, hash []byte) (port.InviteRow, bool, error) {
	inv, ok := t.m.invites[string(hash)]
	return inv.InviteRow, ok, nil
}

func (t memTx) ConsumeInviteUse(_ context.Context, id string, now time.Time) (bool, error) {
	for k, v := range t.m.invites {
		if v.ID == id {
			if v.Revoked || !now.Before(v.ExpiresAt) || (v.MaxUses != nil && v.Uses >= *v.MaxUses) {
				return false, nil
			}
			v.Uses++
			t.m.invites[k] = v
			return true, nil
		}
	}
	return false, nil
}

func (t memTx) SpaceView(_ context.Context, user, space string) (domain.Space, bool, error) {
	v, ok := t.m.view(user, space)
	return v, ok, nil
}

// ---- helpers used by tests to arrange state directly ----

func (m *memStore) addMember(space, user string, role domain.Role) {
	m.members = append(m.members, mMember{space: space, user: user, role: role, active: true, joined: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)})
}

func (m *memStore) removeMember(space, user string) {
	for i := range m.members {
		if m.members[i].space == space && m.members[i].user == user {
			m.members[i].active = false
		}
	}
}

func (m *memStore) spaceCount() int { return len(m.spaces) }

func (m *memStore) usesOf(token string) int {
	if v, ok := m.invites[string((&fakeSecrets{}).TokenHash(token))]; ok {
		return v.Uses
	}
	return -1
}

// fakeLedger returns fixed figures.
type fakeLedger struct {
	facts port.LedgerFacts
	err   error
}

func (f *fakeLedger) Facts(context.Context, string, string, time.Time) (port.LedgerFacts, error) {
	return f.facts, f.err
}

// recNotifier records every event, and can fail or panic to prove the request never depends on it.
type recNotifier struct {
	events []notify.Event
	fail   bool
}

func (r *recNotifier) Notify(_ context.Context, e notify.Event) error {
	r.events = append(r.events, e)
	if r.fail {
		return fmt.Errorf("sender down")
	}
	return nil
}

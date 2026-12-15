package usecase

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/ledger/domain"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/ledger/port"
)

type fakeClock struct{ t time.Time }

func (c *fakeClock) Now() time.Time { return c.t }

type fakeIDs struct{ n int }

func (f *fakeIDs) NewID() string {
	f.n++
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", f.n)
}

type fakeMember struct {
	port.MemberRow
	space string
}

// state is the whole fake database. InTx works on a deep copy and swaps it in on commit, so a failed
// write leaves nothing behind, like a real rollback.
type state struct {
	spaces   map[string]port.Access // keyed by space id, Role unused here
	active   map[string]bool        // space id -> active
	members  map[string]*fakeMember // space|user
	expenses map[string]port.ExpenseRow
	topups   map[string]port.TopUpRow
	marks    map[string]domain.Mark // space|user|day
	reset    map[string]*port.ResetRow
	resetLog map[string][]port.ResetRow
	seq      map[string]int64
	audit    []port.AuditEntry
}

func newState() *state {
	return &state{spaces: map[string]port.Access{}, active: map[string]bool{}, members: map[string]*fakeMember{},
		expenses: map[string]port.ExpenseRow{}, topups: map[string]port.TopUpRow{}, marks: map[string]domain.Mark{},
		reset: map[string]*port.ResetRow{}, resetLog: map[string][]port.ResetRow{}, seq: map[string]int64{}}
}

func (s *state) clone() *state {
	c := newState()
	for k, v := range s.spaces {
		c.spaces[k] = v
	}
	for k, v := range s.active {
		c.active[k] = v
	}
	for k, v := range s.members {
		m := *v
		c.members[k] = &m
	}
	for k, v := range s.expenses {
		c.expenses[k] = v
	}
	for k, v := range s.topups {
		c.topups[k] = v
	}
	for k, v := range s.marks {
		c.marks[k] = v
	}
	for k, v := range s.reset {
		c.reset[k] = v
	}
	for k, v := range s.resetLog {
		c.resetLog[k] = append([]port.ResetRow(nil), v...)
	}
	for k, v := range s.seq {
		c.seq[k] = v
	}
	c.audit = append(c.audit, s.audit...)
	return c
}

type fakeStore struct {
	mu       sync.Mutex
	st       *state
	failNext string // an audit action that should fail once, to test rollback
	down     bool
	locks    int // how many times a Space lock was taken
	reads    int // how many lock free read snapshots were opened
}

func newFakeStore() *fakeStore { return &fakeStore{st: newState()} }

var errBoom = errors.New("boom")

func (f *fakeStore) InTx(ctx context.Context, fn func(port.Tx) error) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return domain.Unavailable(errBoom)
	}
	work := f.st.clone()
	if err := fn(&fakeTx{f: f, st: work}); err != nil {
		return err
	}
	f.st = work
	return nil
}

type fakeTx struct {
	f  *fakeStore
	st *state
}

func (x *fakeTx) LockSpace(context.Context, string) error { x.f.locks++; return nil }

// Access is the lock free read the use case does before it opens a transaction.
func (f *fakeStore) Access(_ context.Context, spaceID, userID string) (port.Access, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return port.Access{}, false, domain.Unavailable(errBoom)
	}
	return (&fakeTx{f: f, st: f.st}).Access(context.Background(), spaceID, userID)
}

func (x *fakeTx) Access(_ context.Context, spaceID, userID string) (port.Access, bool, error) {
	sp, ok := x.st.spaces[spaceID]
	m := x.st.members[spaceID+"|"+userID]
	if !ok || !x.st.active[spaceID] || m == nil || !m.Active {
		return port.Access{}, false, nil
	}
	sp.Role = m.Role
	return sp, true, nil
}

func (x *fakeTx) Member(_ context.Context, spaceID, userID string) (port.MemberRow, bool, error) {
	m := x.st.members[spaceID+"|"+userID]
	if m == nil {
		return port.MemberRow{}, false, nil
	}
	return m.MemberRow, true, nil
}

func (x *fakeTx) LastReset(_ context.Context, spaceID string) (*port.ResetRow, error) {
	return x.st.reset[spaceID], nil
}

func (x *fakeTx) InsertReset(_ context.Context, spaceID string, r port.ResetRow, _ string) (string, bool, error) {
	for _, old := range x.st.resetLog[spaceID] {
		if old.Seq == r.Seq {
			return "", false, nil
		}
	}
	rr := r
	x.st.reset[spaceID] = &rr
	x.st.resetLog[spaceID] = append(x.st.resetLog[spaceID], r)
	return fmt.Sprintf("00000000-0000-4000-9000-%012d", len(x.st.resetLog[spaceID])), true, nil
}

func (x *fakeTx) NextSeq(_ context.Context, spaceID string) (int64, error) {
	x.st.seq[spaceID]++
	return x.st.seq[spaceID], nil
}

func (x *fakeTx) ExpenseByID(_ context.Context, spaceID, id string) (port.ExpenseRow, bool, error) {
	e, ok := x.st.expenses[spaceID+"|"+id]
	return e, ok, nil
}

func (x *fakeTx) InsertExpense(_ context.Context, e port.ExpenseRow) (bool, error) {
	if _, ok := x.st.expenses[e.SpaceID+"|"+e.ID]; ok {
		return false, nil
	}
	x.st.expenses[e.SpaceID+"|"+e.ID] = e
	return true, nil
}

func (x *fakeTx) UpdateExpense(_ context.Context, e port.ExpenseRow) (bool, error) {
	cur, ok := x.st.expenses[e.SpaceID+"|"+e.ID]
	if !ok || cur.Version != e.Version-1 {
		return false, nil
	}
	x.st.expenses[e.SpaceID+"|"+e.ID] = e
	return true, nil
}

func (x *fakeTx) SetExpenseDeleted(_ context.Context, id, spaceID string, version int, deleted bool, by string, at time.Time) (bool, error) {
	cur, ok := x.st.expenses[spaceID+"|"+id]
	if !ok || cur.Version != version {
		return false, nil
	}
	cur.Deleted, cur.Version, cur.UpdatedBy, cur.UpdatedAt = deleted, version+1, by, at
	x.st.expenses[spaceID+"|"+id] = cur
	return true, nil
}

func (x *fakeTx) TopUpByID(_ context.Context, spaceID, id string) (port.TopUpRow, bool, error) {
	t, ok := x.st.topups[spaceID+"|"+id]
	return t, ok, nil
}

func (x *fakeTx) InsertTopUp(_ context.Context, t port.TopUpRow) (bool, error) {
	if _, ok := x.st.topups[t.SpaceID+"|"+t.ID]; ok {
		return false, nil
	}
	x.st.topups[t.SpaceID+"|"+t.ID] = t
	return true, nil
}

func (x *fakeTx) UpsertAttendance(_ context.Context, spaceID, userID string, day domain.Day, present bool, by string, at time.Time) error {
	x.st.marks[fmt.Sprintf("%s|%s|%d", spaceID, userID, day)] = domain.Mark{MemberID: userID, Day: day, Present: present}
	return nil
}

func (x *fakeTx) Snapshot(_ context.Context, spaceID string, _ domain.Month) (port.Snapshot, error) {
	var snap port.Snapshot
	for _, m := range x.st.members {
		if m.space == spaceID {
			snap.Members = append(snap.Members, m.MemberRow)
		}
	}
	sortMembers(snap.Members)
	for _, e := range x.st.expenses {
		if e.SpaceID == spaceID {
			snap.Expenses = append(snap.Expenses, e)
		}
	}
	for _, t := range x.st.topups {
		if t.SpaceID == spaceID {
			snap.TopUps = append(snap.TopUps, t)
		}
	}
	for k, mk := range x.st.marks {
		if len(k) > 36 && k[:36] == spaceID {
			snap.Marks = append(snap.Marks, mk)
		}
	}
	snap.Reset = x.st.reset[spaceID]
	return snap, nil
}

func sortMembers(ms []port.MemberRow) {
	for i := 1; i < len(ms); i++ {
		for j := i; j > 0 && ms[j].ID < ms[j-1].ID; j-- {
			ms[j], ms[j-1] = ms[j-1], ms[j]
		}
	}
}

func (x *fakeTx) InsertAudit(_ context.Context, a port.AuditEntry) error {
	if x.f.failNext != "" && x.f.failNext == a.Action {
		x.f.failNext = ""
		return errBoom
	}
	x.st.audit = append(x.st.audit, a)
	return nil
}

// ActivityPage over the fake audit list. The fake id is the 1 based position, zero padded so it sorts as text.
func (f *fakeStore) ActivityPage(_ context.Context, spaceID, userID string, q port.ActivityQuery) ([]port.ActivityRow, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return nil, false, domain.Unavailable(errBoom)
	}
	m := f.st.members[spaceID+"|"+userID]
	if !f.st.active[spaceID] || m == nil || !m.Active {
		return nil, false, nil
	}
	var out []port.ActivityRow
	for i := len(f.st.audit) - 1; i >= 0; i-- {
		a := f.st.audit[i]
		id := fmt.Sprintf("%06d", i+1)
		if a.SpaceID != spaceID || a.At.Before(q.Since) {
			continue
		}
		if q.BeforeID != "" && !(a.At.Before(q.BeforeAt) || (a.At.Equal(q.BeforeAt) && id < q.BeforeID)) {
			continue
		}
		name := ""
		if am := f.st.members[spaceID+"|"+a.ActorID]; am != nil {
			name = am.DisplayName
		}
		out = append(out, port.ActivityRow{ID: id, ActorID: a.ActorID, ActorName: name, Action: a.Action, At: a.At})
		if len(out) == q.Limit {
			break
		}
	}
	return out, true, nil
}

// ---- reads ----

// Read runs fn on the live state with the store mutex held, like a snapshot transaction. It never counts a Space lock.
func (f *fakeStore) Read(_ context.Context, spaceID, userID string, fn func(port.Access, port.ReadTx) error) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	if f.down {
		return false, domain.Unavailable(errBoom)
	}
	acc, ok, _ := (&fakeTx{f: f, st: f.st}).Access(context.Background(), spaceID, userID)
	if !ok {
		return false, nil
	}
	return true, fn(acc, &fakeRead{st: f.st})
}

type fakeRead struct{ st *state }

func (r *fakeRead) Snapshot(ctx context.Context, spaceID string, month domain.Month) (port.Snapshot, error) {
	return (&fakeTx{st: r.st}).Snapshot(ctx, spaceID, month)
}

func (r *fakeRead) Members(_ context.Context, spaceID string) ([]port.MemberRow, error) {
	var out []port.MemberRow
	for _, m := range r.st.members {
		if m.space == spaceID {
			out = append(out, m.MemberRow)
		}
	}
	sortMembers(out)
	return out, nil
}

func (r *fakeRead) DaySnapshot(ctx context.Context, spaceID string, day domain.Day) (port.Snapshot, error) {
	snap, _ := r.Snapshot(ctx, spaceID, day.Month())
	var keep []port.ExpenseRow
	for _, e := range snap.Expenses {
		if e.Date == day {
			keep = append(keep, e)
		}
	}
	snap.Expenses, snap.TopUps, snap.Reset = keep, nil, nil
	var marks []domain.Mark
	for _, m := range snap.Marks {
		if m.Day == day {
			marks = append(marks, m)
		}
	}
	snap.Marks = marks
	return snap, nil
}

func (r *fakeRead) ExpensesOn(_ context.Context, spaceID string, day domain.Day, limit int) ([]port.ExpenseRow, error) {
	var out []port.ExpenseRow
	for _, e := range r.st.expenses {
		if e.SpaceID == spaceID && e.Date == day && !e.Deleted {
			out = append(out, e)
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Seq < out[b].Seq })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (r *fakeRead) TopUpsSinceReset(_ context.Context, spaceID string, limit int) ([]port.TopUpRow, error) {
	var cut int64
	if rs := r.st.reset[spaceID]; rs != nil {
		cut = rs.Seq
	}
	var out []port.TopUpRow
	for _, t := range r.st.topups {
		if t.SpaceID == spaceID && t.Seq > cut {
			out = append(out, t)
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Seq > out[b].Seq })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (r *fakeRead) DayTotals(_ context.Context, spaceID string, from, to domain.Day, payerID string) ([]port.DayAgg, error) {
	by := map[domain.Day]*port.DayAgg{}
	for _, e := range r.st.expenses {
		if e.SpaceID != spaceID || e.Deleted || e.Date < from || e.Date > to || (payerID != "" && e.PayerID != payerID) {
			continue
		}
		a := by[e.Date]
		if a == nil {
			a = &port.DayAgg{Day: e.Date}
			by[e.Date] = a
		}
		a.Total += e.Amount
		a.Count++
	}
	var out []port.DayAgg
	for _, a := range by {
		out = append(out, *a)
	}
	return out, nil
}

func (r *fakeRead) buckets(spaceID string, from, to domain.Day, g domain.Group) map[domain.Day]*port.HistoryAgg {
	by := map[domain.Day]*port.HistoryAgg{}
	get := func(d domain.Day) *port.HistoryAgg {
		s := domain.BucketStart(d, g)
		if by[s] == nil {
			by[s] = &port.HistoryAgg{Start: s}
		}
		return by[s]
	}
	for _, e := range r.st.expenses {
		if e.SpaceID == spaceID && !e.Deleted && e.Date >= from && e.Date <= to {
			a := get(e.Date)
			a.Spent += e.Amount
			a.Expenses++
		}
	}
	for _, t := range r.st.topups {
		if t.SpaceID == spaceID && t.Date >= from && t.Date <= to {
			get(t.Date).TopUps += t.Amount
		}
	}
	return by
}

func (r *fakeRead) HistoryTotal(_ context.Context, spaceID string, from, to domain.Day) (int64, int64, int, error) {
	var spent, tops int64
	var n int
	for _, a := range r.buckets(spaceID, from, to, domain.GroupYear) {
		spent += a.Spent
		tops += a.TopUps
		n += a.Expenses
	}
	return spent, tops, n, nil
}

func (r *fakeRead) HistoryPage(_ context.Context, q port.HistoryQuery) ([]port.HistoryAgg, error) {
	var out []port.HistoryAgg
	for _, a := range r.buckets(q.SpaceID, q.From, q.To, q.Group) {
		if !q.HasBefore || a.Start < q.Before {
			out = append(out, *a)
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Start > out[b].Start })
	if len(out) > q.Limit {
		out = out[:q.Limit]
	}
	return out, nil
}

func (r *fakeRead) Resets(_ context.Context, spaceID string, from, to domain.Day) ([]port.ResetRow, error) {
	var out []port.ResetRow
	for _, x := range r.st.resetLog[spaceID] {
		if x.Date >= from && x.Date <= to {
			out = append(out, x)
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Seq > out[b].Seq })
	return out, nil
}

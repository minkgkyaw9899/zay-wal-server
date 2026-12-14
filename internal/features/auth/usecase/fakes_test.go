package usecase

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/auth/domain"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/auth/port"
)

// ---- clock ----

type fakeClock struct{ now time.Time }

func (c *fakeClock) Now() time.Time          { return c.now }
func (c *fakeClock) Advance(d time.Duration) { c.now = c.now.Add(d) }

// ---- OTP store (same semantics as the Valkey Lua scripts, driven by the fake clock) ----

type otpEntry struct {
	hash     string
	attempts int
	expires  time.Time
}

type fakeOTP struct {
	clock    *fakeClock
	mu       sync.Mutex
	entries  map[string]*otpEntry
	cooldown map[string]time.Time
	issued   int
	down     bool
}

func newFakeOTP(c *fakeClock) *fakeOTP {
	return &fakeOTP{clock: c, entries: map[string]*otpEntry{}, cooldown: map[string]time.Time{}}
}

func otpKey(p domain.Purpose, email string) string { return string(p) + "|" + email }

func (f *fakeOTP) Issue(_ context.Context, p domain.Purpose, email, hash string, ttl, resend time.Duration) (time.Duration, error) {
	if f.down {
		return 0, domain.Unavailable(fmt.Errorf("valkey down"))
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	k := otpKey(p, email)
	if until, ok := f.cooldown[k]; ok && f.clock.Now().Before(until) {
		return until.Sub(f.clock.Now()), nil
	}
	f.issued++
	f.entries[k] = &otpEntry{hash: hash, expires: f.clock.Now().Add(ttl)}
	f.cooldown[k] = f.clock.Now().Add(resend)
	return 0, nil
}

func (f *fakeOTP) Verify(_ context.Context, p domain.Purpose, email, hash string, max int) (port.VerifyResult, error) {
	if f.down {
		return port.VerifyResult{}, domain.Unavailable(fmt.Errorf("valkey down"))
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	k := otpKey(p, email)
	e, ok := f.entries[k]
	if !ok || !f.clock.Now().Before(e.expires) {
		delete(f.entries, k)
		return port.VerifyResult{Status: port.VerifyExpired}, nil
	}
	if e.attempts >= max {
		return port.VerifyResult{Status: port.VerifyLocked}, nil
	}
	if e.hash == hash {
		delete(f.entries, k)
		return port.VerifyResult{Status: port.VerifyOK}, nil
	}
	e.attempts++
	if e.attempts >= max {
		return port.VerifyResult{Status: port.VerifyLocked}, nil
	}
	return port.VerifyResult{Status: port.VerifyInvalid, AttemptsLeft: max - e.attempts}, nil
}

// ---- verification tokens ----

type tokEntry struct {
	email   string
	expires time.Time
}

type fakeTokens struct {
	clock *fakeClock
	m     map[string]tokEntry
}

func (f *fakeTokens) Put(_ context.Context, p domain.Purpose, h []byte, email string, ttl time.Duration) error {
	f.m[string(p)+string(h)] = tokEntry{email, f.clock.Now().Add(ttl)}
	return nil
}

func (f *fakeTokens) Consume(_ context.Context, p domain.Purpose, h []byte) (string, error) {
	k := string(p) + string(h)
	e, ok := f.m[k]
	delete(f.m, k)
	if !ok || !f.clock.Now().Before(e.expires) {
		return "", domain.ErrVerificationExpired
	}
	return e.email, nil
}

// ---- rate limiter ----

type fakeLimiter struct {
	clock *fakeClock
	hits  map[string]int
	start map[string]time.Time
	down  bool
}

func (f *fakeLimiter) Peek(_ context.Context, scope, subject string, max int, window time.Duration) (time.Duration, error) {
	if f.down {
		return 0, domain.Unavailable(fmt.Errorf("valkey down"))
	}
	k := scope + "|" + subject
	if s, ok := f.start[k]; ok && f.clock.Now().Before(s.Add(window)) && f.hits[k] >= max {
		return f.start[k].Add(window).Sub(f.clock.Now()), nil
	}
	return 0, nil
}

func (f *fakeLimiter) Hit(_ context.Context, scope, subject string, max int, window time.Duration) (time.Duration, error) {
	if f.down {
		return 0, domain.Unavailable(fmt.Errorf("valkey down"))
	}
	k := scope + "|" + subject
	if s, ok := f.start[k]; !ok || !f.clock.Now().Before(s.Add(window)) {
		f.start[k] = f.clock.Now()
		f.hits[k] = 0
	}
	f.hits[k]++
	if f.hits[k] > max {
		return f.start[k].Add(window).Sub(f.clock.Now()), nil
	}
	return 0, nil
}

// ---- users and sessions in one store, like one Postgres ----

type memToken struct {
	session string
	used    bool
	expires time.Time
}

type memStore struct {
	users    map[string]domain.User // by email
	byID     map[string]domain.User
	down     bool
	sessions map[string]*memSession
	tokens   map[string]*memToken
	seq      int
	calls    int
}

type memSession struct {
	user    string
	revoked bool
}

func newMemStore() *memStore {
	return &memStore{users: map[string]domain.User{}, byID: map[string]domain.User{},
		sessions: map[string]*memSession{}, tokens: map[string]*memToken{}}
}

func (m *memStore) FindByEmail(_ context.Context, email string) (domain.User, error) {
	m.calls++
	if u, ok := m.users[email]; ok {
		return u, nil
	}
	return domain.User{}, domain.ErrUserNotFound
}

func (m *memStore) FindByID(_ context.Context, id string) (domain.User, error) {
	if u, ok := m.byID[id]; ok {
		return u, nil
	}
	return domain.User{}, domain.ErrUserNotFound
}

func (m *memStore) Create(_ context.Context, n port.NewUser, now time.Time) (domain.User, error) {
	if _, ok := m.users[n.Email]; ok {
		return domain.User{}, domain.ErrEmailTaken
	}
	m.seq++
	u := domain.User{ID: fmt.Sprintf("user-%d", m.seq), Email: n.Email, DisplayName: n.DisplayName,
		Language: n.Language, PasswordHash: n.PasswordHash, CreatedAt: now}
	m.users[n.Email], m.byID[u.ID] = u, u
	return u, nil
}

func (m *memStore) ResetPassword(_ context.Context, email, hash string, _ time.Time) error {
	u, ok := m.users[email]
	if !ok {
		return domain.ErrUserNotFound
	}
	u.PasswordHash = hash
	m.users[email], m.byID[u.ID] = u, u
	for _, s := range m.sessions {
		if s.user == u.ID {
			s.revoked = true
		}
	}
	return nil
}

func (m *memStore) Create2(userID string, h []byte, exp time.Time) string {
	m.seq++
	sid := fmt.Sprintf("sess-%d", m.seq)
	m.sessions[sid] = &memSession{user: userID}
	m.tokens[string(h)] = &memToken{session: sid, expires: exp}
	return sid
}

func (m *memStore) revokeFamily(sid string) { m.sessions[sid].revoked = true }

type fakeSessions struct{ *memStore }

func (f fakeSessions) Create(_ context.Context, userID string, h []byte, exp, _ time.Time) (string, error) {
	return f.Create2(userID, h, exp), nil
}

func (f fakeSessions) Rotate(_ context.Context, oldH, newH []byte, newExp, now time.Time) (port.RotateResult, error) {
	t, ok := f.tokens[string(oldH)]
	if !ok || f.sessions[t.session].revoked {
		return port.RotateResult{Outcome: port.Invalid}, nil
	}
	if t.used {
		f.revokeFamily(t.session)
		return port.RotateResult{Outcome: port.Reuse}, nil
	}
	if !now.Before(t.expires) {
		return port.RotateResult{Outcome: port.Expired}, nil
	}
	t.used = true
	f.tokens[string(newH)] = &memToken{session: t.session, expires: newExp}
	return port.RotateResult{Outcome: port.Rotated, UserID: f.sessions[t.session].user, SessionID: t.session}, nil
}

func (f fakeSessions) IsActive(_ context.Context, sid, uid string) (bool, error) {
	if f.down {
		return false, domain.Unavailable(fmt.Errorf("postgres down"))
	}
	ss, ok := f.sessions[sid]
	return ok && ss.user == uid && !ss.revoked, nil
}

func (f fakeSessions) RevokeByTokenHash(_ context.Context, h []byte, _ time.Time) error {
	if t, ok := f.tokens[string(h)]; ok {
		f.revokeFamily(t.session)
	}
	return nil
}

// ---- crypto fakes ----

type fakeSecrets struct {
	codes []string
	n     int
}

func (f *fakeSecrets) OTPCode() string {
	if len(f.codes) > 0 {
		c := f.codes[0]
		f.codes = f.codes[1:]
		return c
	}
	return "123456"
}
func (f *fakeSecrets) OTPHash(p domain.Purpose, email, code string) string {
	return "h:" + string(p) + ":" + email + ":" + code
}
func (f *fakeSecrets) DecoyHash() string { return "decoy" }
func (f *fakeSecrets) OpaqueToken() string {
	f.n++
	return fmt.Sprintf("opaque-%d", f.n)
}
func (f *fakeSecrets) TokenHash(t string) []byte { return []byte("th:" + t) }

type fakeHasher struct {
	dummy int
	busy  bool
}

func (f *fakeHasher) Hash(_ context.Context, p string) (string, error) {
	if f.busy {
		return "", port.ErrBusy
	}
	return "hash:" + p, nil
}
func (f *fakeHasher) Compare(_ context.Context, p, h string) (bool, error) {
	if f.busy {
		return false, port.ErrBusy
	}
	return bytes.Equal([]byte("hash:"+p), []byte(h)), nil
}
func (f *fakeHasher) DummyCompare(context.Context, string) error {
	if f.busy {
		return port.ErrBusy
	}
	f.dummy++
	return nil
}

type fakeIssuer struct{}

// Verify understands "access-<uid>-<sid>", "expired" and anything else is invalid.
func (fakeIssuer) Verify(tok string, _ time.Time) (port.AccessClaims, error) {
	if tok == "expired" {
		return port.AccessClaims{}, port.ErrAccessExpired
	}
	rest, ok := strings.CutPrefix(tok, "access-")
	i := strings.LastIndex(rest, "-sess-")
	if !ok || i < 0 {
		return port.AccessClaims{}, port.ErrAccessInvalid
	}
	return port.AccessClaims{UserID: rest[:i], SessionID: rest[i+1:]}, nil
}

func (fakeIssuer) Issue(uid, sid string, _ time.Time) (string, time.Duration, error) {
	return "access-" + uid + "-" + sid, 15 * time.Minute, nil
}

// ---- mailer ----

type sentMail struct{ kind, to, code string }

type fakeMailer struct{ sent []sentMail }

func (f *fakeMailer) SendOTP(to string, _ domain.Language, _ domain.Purpose, code string, _ time.Duration) {
	f.sent = append(f.sent, sentMail{"otp", to, code})
}
func (f *fakeMailer) SendAlreadyRegistered(to string, _ domain.Language) {
	f.sent = append(f.sent, sentMail{"already", to, ""})
}
func (f *fakeMailer) kinds() string {
	var k []string
	for _, s := range f.sent {
		k = append(k, s.kind)
	}
	return strings.Join(k, ",")
}

// ---- harness ----

type harness struct {
	svc     *Service
	clock   *fakeClock
	otp     *fakeOTP
	limiter *fakeLimiter
	store   *memStore
	mail    *fakeMailer
	hasher  *fakeHasher
	secrets *fakeSecrets
}

func newHarness() *harness {
	clock := &fakeClock{now: time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)}
	h := &harness{
		clock:   clock,
		otp:     newFakeOTP(clock),
		limiter: &fakeLimiter{clock: clock, hits: map[string]int{}, start: map[string]time.Time{}},
		store:   newMemStore(),
		mail:    &fakeMailer{},
		hasher:  &fakeHasher{},
		secrets: &fakeSecrets{},
	}
	rule := Rule{Max: 1000, Window: time.Hour}
	h.svc = New(Deps{
		Users: h.store, Sessions: fakeSessions{h.store}, OTP: h.otp,
		Tokens:  &fakeTokens{clock: clock, m: map[string]tokEntry{}},
		Limiter: h.limiter, Issuer: fakeIssuer{}, Hasher: h.hasher, Secrets: h.secrets,
		Mailer: h.mail, Clock: clock,
	}, Config{
		OTPTTL: 120 * time.Second, ResendAfter: 60 * time.Second, MaxAttempts: 5,
		RefreshTTL: 720 * time.Hour, VerificationTTL: 10 * time.Minute,
		Limits: Limits{SendEmail: rule, SendEmailIP: rule, SendIP: rule, VerifyEmail: rule, VerifyEmailIP: rule, VerifyIP: rule,
			LoginEmail: rule, LoginEmailIP: rule, LoginIP: rule, TokenIP: rule},
	})
	return h
}

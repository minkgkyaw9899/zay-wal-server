// Package devseed inserts fake users and spaces for local development.
// It is a dev tool, not a feature: nothing in the API imports it and the prod image does not build it.
// Everything is idempotent (fixed emails and space ids, ON CONFLICT DO NOTHING).
package devseed

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/jmoiron/sqlx"
)

// ErrNotLocal is returned when the environment is anything but local.
var ErrNotLocal = errors.New("devseed: refused, APP_ENV must be local")

// MinPasswordLen mirrors the auth rule so seeded accounts can always log in.
const MinPasswordLen = 8

// Hasher is the one method the seed needs from the auth password hasher.
type Hasher interface {
	Hash(ctx context.Context, password string) (string, error)
}

// User is a fake account. Emails are always example.com.
type User struct {
	Email, DisplayName, Language string
}

// Member is one non-owner membership of a seeded space.
type Member struct {
	Email string
	Role  string // editor or viewer
}

// Space is a fake space with fixed ids so the clients can assert on them.
type Space struct {
	ID, Name, Currency, Timezone string
	JoinedDaysAgo                int // members joined this many days ago, so a ledger can have history (0 means now)
	OwnerEmail                   string
	Members                      []Member
}

// Data is the whole seed set.
type Data struct {
	Users  []User
	Spaces []Space
}

// Plan returns the seed set. Documented for mobile in zaywal-docs/handoff/DEV_SEED_DATA.md.
func Plan() Data {
	return Data{
		Users: []User{
			{"demo@example.com", "Demo Owner", "en"},
			{"aye@example.com", "Aye Aye", "my"},
			{"minh@example.com", "Minh", "vi"},
			{"viewer@example.com", "Viewer Vic", "en"},
			{"empty@example.com", "New User", "en"},
		},
		Spaces: []Space{
			{
				ID: "5eed0001-0000-4000-8000-000000000001", Name: "Our House", Currency: "MMK", Timezone: "Asia/Yangon",
				OwnerEmail: "demo@example.com",
				Members: []Member{
					{"aye@example.com", "editor"},
					{"viewer@example.com", "viewer"},
					{"minh@example.com", "editor"},
				},
			},
			{
				ID: "5eed0002-0000-4000-8000-000000000002", Name: "Trip to Hanoi", Currency: "USD", Timezone: "Asia/Ho_Chi_Minh",
				OwnerEmail: "minh@example.com",
				Members:    []Member{{"demo@example.com", "editor"}},
			},
			{
				ID: "5eed0003-0000-4000-8000-000000000003", Name: "Solo", Currency: "MMK", Timezone: "Asia/Yangon",
				OwnerEmail: "aye@example.com",
			},
			{
				// Six weeks of ledger history: top-ups, personal advances, absences and a reset. Status is green.
				ID: "5eed0004-0000-4000-8000-000000000004", Name: "Ledger Demo", Currency: "MMK", Timezone: "Asia/Yangon",
				OwnerEmail: "demo@example.com", JoinedDaysAgo: 50,
				Members: []Member{
					{"aye@example.com", "editor"},
					{"minh@example.com", "editor"},
					{"viewer@example.com", "viewer"},
				},
			},
		},
	}
}

// Result counts rows newly inserted by this run (0 everywhere on a second run).
type Result struct{ Users, Spaces, Memberships, Entries int }

// Run seeds in one transaction. env must be "local". The password is dev only and never logged.
func Run(ctx context.Context, db *sqlx.DB, h Hasher, env, password string, now time.Time) (Result, error) {
	var res Result
	if env != "local" {
		return res, ErrNotLocal
	}
	if len(password) < MinPasswordLen {
		return res, fmt.Errorf("devseed: SEED_PASSWORD must be at least %d characters", MinPasswordLen)
	}
	hash, err := h.Hash(ctx, password)
	if err != nil {
		return res, errors.New("devseed: cannot hash the seed password")
	}
	data := Plan()

	tx, err := db.BeginTxx(ctx, nil)
	if err != nil {
		return res, errors.New("devseed: cannot start a transaction")
	}
	defer func() { _ = tx.Rollback() }()

	for _, u := range data.Users {
		r, err := tx.ExecContext(ctx,
			`INSERT INTO users (email, display_name, language, password_hash, password_changed_at, created_at, updated_at)
			 VALUES ($1, $2, $3, $4, $5, $5, $5)
			 ON CONFLICT (email) DO NOTHING`,
			u.Email, u.DisplayName, u.Language, hash, now)
		if err != nil {
			return res, errors.New("devseed: inserting users failed")
		}
		n, _ := r.RowsAffected()
		res.Users += int(n)
	}

	for _, s := range data.Spaces {
		r, err := tx.ExecContext(ctx,
			`INSERT INTO spaces (id, name, currency, timezone, created_by, created_at)
			 SELECT $1, $2, $3, $4, u.id, $5 FROM users u WHERE u.email = $6
			 ON CONFLICT (id) DO NOTHING`,
			s.ID, s.Name, s.Currency, s.Timezone, now, s.OwnerEmail)
		if err != nil {
			return res, errors.New("devseed: inserting spaces failed")
		}
		n, _ := r.RowsAffected()
		res.Spaces += int(n)
		joined := now.AddDate(0, 0, -s.JoinedDaysAgo)
		if n == 1 { // activity log: a new Space shows who created it
			if _, err := tx.ExecContext(ctx, `INSERT INTO audit_log (space_id, actor_id, action, entity, entity_id, meta, at)
				SELECT $1, u.id, 'space.create', 'space', $1, '{}'::jsonb, $2 FROM users u WHERE u.email = $3`, s.ID, joined, s.OwnerEmail); err != nil {
				return res, errors.New("devseed: audit insert failed")
			}
		}

		// The owner is the first collector (BUSINESS_LOGIC 5.1.3). Partial unique indexes make a rerun a no-op.
		if err := addMember(ctx, tx, &res, s.ID, s.OwnerEmail, "owner", true, joined); err != nil {
			return res, err
		}
		for _, m := range s.Members {
			if err := addMember(ctx, tx, &res, s.ID, m.Email, m.Role, false, joined); err != nil {
				return res, err
			}
		}
	}
	if err := seedLedger(ctx, tx, &res, data, now); err != nil {
		return res, err
	}
	if err := tx.Commit(); err != nil {
		return res, errors.New("devseed: commit failed")
	}
	return res, nil
}

func addMember(ctx context.Context, tx *sqlx.Tx, res *Result, spaceID, email, role string, collector bool, now time.Time) error {
	r, err := tx.ExecContext(ctx,
		`INSERT INTO memberships (space_id, user_id, role, is_collector, status, joined_at)
		 SELECT $1, u.id, $2, $3, 'active', $4 FROM users u WHERE u.email = $5
		 ON CONFLICT DO NOTHING`,
		spaceID, role, collector, now, email)
	if err != nil {
		return errors.New("devseed: inserting memberships failed")
	}
	n, _ := r.RowsAffected()
	res.Memberships += int(n)
	if n == 1 && role != "owner" { // activity log: who joined
		if _, err := tx.ExecContext(ctx, `INSERT INTO audit_log (space_id, actor_id, action, entity, entity_id, meta, at)
			SELECT $1, u.id, 'member.join', 'member', u.id, '{}'::jsonb, $2 FROM users u WHERE u.email = $3`, spaceID, now, email); err != nil {
			return errors.New("devseed: audit insert failed")
		}
	}
	return nil
}

// ErrNotLocalTarget is returned when the database host is not a local or compose-internal one.
var ErrNotLocalTarget = errors.New("devseed: refused, DATABASE_URL host must be postgres, localhost, 127.0.0.1 or ::1")

// CheckTarget is a mistake guard (APP_ENV is only a self-declared flag): it refuses a database that is not the dev one.
func CheckTarget(databaseURL string) error {
	u, err := url.Parse(databaseURL)
	if err != nil {
		return ErrNotLocalTarget
	}
	// pgx lets these query keys override the host above, so a dev looking URL could still reach another database.
	for key := range u.Query() {
		switch strings.ToLower(key) {
		case "host", "hostaddr", "service", "passfile":
			return ErrNotLocalTarget
		}
	}
	switch u.Hostname() {
	case "postgres", "localhost", "127.0.0.1", "::1":
		return nil
	}
	return ErrNotLocalTarget
}

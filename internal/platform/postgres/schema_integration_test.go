//go:build integration

package postgres_test

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/jmoiron/sqlx"

	pg "github.com/minkgkyaw9899/zay-wal-server/internal/platform/postgres"
)

var ctx = context.Background()

func uuid4() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// fixture opens the app role (no DDL) and creates a fake user and Space.
func fixture(t *testing.T) (db *sqlx.DB, user, space string) {
	t.Helper()
	db, err := pg.Open(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	// Probes below run destructive looking SQL: refuse to run as anything but the least-privilege app role.
	var who string
	if err := db.GetContext(ctx, &who, `SELECT current_user`); err != nil || who != "zaywal_app" {
		t.Fatalf("schema tests must run as zaywal_app, got %q (%v)", who, err)
	}
	if err := db.GetContext(ctx, &user, `INSERT INTO users (email, display_name, language, password_hash, password_changed_at, created_at, updated_at)
		VALUES ($1, 'It', 'en', 'x', now(), now(), now()) RETURNING id::text`, "ledger-"+uuid4()+"@example.com"); err != nil {
		t.Fatal(err)
	}
	if err := db.GetContext(ctx, &space, `INSERT INTO spaces (id, name, currency, timezone, created_by, created_at)
		VALUES ($1, 'Test', 'MMK', 'Asia/Yangon', $2, now()) RETURNING id::text`, uuid4(), user); err != nil {
		t.Fatal(err)
	}
	return db, user, space
}

func mustFail(t *testing.T, db *sqlx.DB, want, query string, args ...any) {
	t.Helper()
	_, err := db.ExecContext(ctx, query, args...)
	if err == nil {
		t.Fatalf("expected an error containing %q, got none", want)
	}
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("expected %q, got %v", want, err)
	}
}

func insertExpense(db *sqlx.DB, id, space, user string, seq int, amount int64, funding string) error {
	_, err := db.ExecContext(ctx, `INSERT INTO expenses (id, space_id, seq, amount, funding_source, payer_id, expense_date, created_by, created_at, updated_by, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, current_date, $6, now(), $6, now())`, id, space, seq, amount, funding, user)
	return err
}

func TestSchema_ExpenseRules(t *testing.T) {
	db, user, space := fixture(t)
	if err := insertExpense(db, uuid4(), space, user, 1, 15000, "FUND"); err != nil {
		t.Fatal(err)
	}
	if err := insertExpense(db, uuid4(), space, user, 2, 0, "FUND"); err == nil || !strings.Contains(err.Error(), "expenses_amount_positive") {
		t.Fatalf("zero amount must be rejected, got %v", err)
	}
	if err := insertExpense(db, uuid4(), space, user, 3, 100, "BANK"); err == nil || !strings.Contains(err.Error(), "expenses_funding_valid") {
		t.Fatalf("unknown funding source must be rejected, got %v", err)
	}
	if err := insertExpense(db, uuid4(), space, user, 1, 100, "FUND"); err == nil || !strings.Contains(err.Error(), "expenses_seq_unique") {
		t.Fatalf("a repeated seq in one Space must be rejected, got %v", err)
	}
	mustFail(t, db, "expenses_note_len", `INSERT INTO expenses (id, space_id, seq, amount, funding_source, payer_id, expense_date, note, created_by, created_at, updated_by, updated_at)
		VALUES ($1, $2, 9, 1, 'FUND', $3, current_date, $4, $3, now(), $3, now())`, uuid4(), space, user, strings.Repeat("x", 201))
}

func TestSchema_IdempotentInsertUsesOnConflict(t *testing.T) {
	db, user, space := fixture(t)
	id := uuid4()
	for i := 0; i < 3; i++ {
		res, err := db.ExecContext(ctx, `INSERT INTO expenses (id, space_id, seq, amount, funding_source, payer_id, expense_date, created_by, created_at, updated_by, updated_at)
			VALUES ($1, $2, $3, 500, 'FUND', $4, current_date, $4, now(), $4, now()) ON CONFLICT (space_id, id) DO NOTHING`, id, space, i+1, user)
		if err != nil {
			t.Fatal(err)
		}
		n, _ := res.RowsAffected()
		if (i == 0) != (n == 1) {
			t.Fatalf("attempt %d affected %d rows", i, n)
		}
	}
}

// Security review L1: a client id is unique per Space. The same id in another Space is a separate row.
func TestSchema_ClientIdIsScopedToTheSpace(t *testing.T) {
	db, user, space := fixture(t)
	var other string
	if err := db.GetContext(ctx, &other, `INSERT INTO spaces (id, name, currency, timezone, created_by, created_at)
		VALUES ($1, 'Other', 'MMK', 'Asia/Yangon', $2, now()) RETURNING id::text`, uuid4(), user); err != nil {
		t.Fatal(err)
	}
	id := uuid4()
	for _, sp := range []string{space, other} {
		res, err := db.ExecContext(ctx, `INSERT INTO expenses (id, space_id, seq, amount, funding_source, payer_id, expense_date, created_by, created_at, updated_by, updated_at)
			VALUES ($1, $2, 1, 500, 'FUND', $3, current_date, $3, now(), $3, now()) ON CONFLICT (space_id, id) DO NOTHING`, id, sp, user)
		if err != nil {
			t.Fatal(err)
		}
		if n, _ := res.RowsAffected(); n != 1 {
			t.Fatalf("space %s: id must be free in each Space, affected %d", sp, n)
		}
	}
}

func TestSchema_ResetAmounts(t *testing.T) {
	db, user, space := fixture(t)
	ins := `INSERT INTO balance_resets (space_id, seq, reset_date, left_amount, over_amount, created_by, created_at)
		VALUES ($1, $2, current_date, $3, $4, $5, now())`
	if _, err := db.ExecContext(ctx, ins, space, 1, 4000, 0, user); err != nil {
		t.Fatal(err)
	}
	mustFail(t, db, "resets_amounts_valid", ins, space, 2, 10, 10, user)
	mustFail(t, db, "resets_amounts_valid", ins, space, 3, -1, 0, user)
}

func TestSchema_AttendanceUpsert(t *testing.T) {
	db, user, space := fixture(t)
	q := `INSERT INTO attendance (space_id, user_id, day, present, updated_by, updated_at)
		VALUES ($1, $2, current_date, $3, $2, now())
		ON CONFLICT (space_id, day, user_id) DO UPDATE SET present = EXCLUDED.present, updated_by = EXCLUDED.updated_by, updated_at = EXCLUDED.updated_at`
	for _, present := range []bool{false, true} {
		if _, err := db.ExecContext(ctx, q, space, user, present); err != nil {
			t.Fatalf("the app role must be able to upsert attendance: %v", err)
		}
	}
	var n int
	if err := db.GetContext(ctx, &n, `SELECT count(*) FROM attendance WHERE space_id = $1`, space); err != nil || n != 1 {
		t.Fatalf("want one row, got %d (%v)", n, err)
	}
}

func TestSchema_RequestUniqueness(t *testing.T) {
	db, user, space := fixture(t)
	var target string
	if err := db.GetContext(ctx, &target, `INSERT INTO users (email, display_name, language, password_hash, password_changed_at, created_at, updated_at)
		VALUES ($1, 'It', 'en', 'x', now(), now(), now()) RETURNING id::text`, "ledger-"+uuid4()+"@example.com"); err != nil {
		t.Fatal(err)
	}
	removal := `INSERT INTO space_requests (id, space_id, type, requested_by, target_id, created_at, expires_at)
		VALUES ($1, $2, 'removal', $3, $4, now(), now() + interval '48 hours') ON CONFLICT DO NOTHING`
	first, _ := db.ExecContext(ctx, removal, uuid4(), space, user, target)
	second, _ := db.ExecContext(ctx, removal, uuid4(), space, user, target)
	if a, _ := first.RowsAffected(); a != 1 {
		t.Fatal("first removal request must insert")
	}
	if b, _ := second.RowsAffected(); b != 0 {
		t.Fatal("a second open removal for the same target must be refused")
	}
	// delete_space must not carry a target, ownership_transfer must.
	mustFail(t, db, "requests_target_rule", `INSERT INTO space_requests (id, space_id, type, requested_by, target_id, created_at, expires_at)
		VALUES ($1, $2, 'delete_space', $3, $4, now(), now() + interval '7 days')`, uuid4(), space, user, target)
	mustFail(t, db, "requests_target_rule", `INSERT INTO space_requests (id, space_id, type, requested_by, created_at, expires_at)
		VALUES ($1, $2, 'ownership_transfer', $3, now(), now() + interval '7 days')`, uuid4(), space, user)
	// one open delete per Space.
	del := `INSERT INTO space_requests (id, space_id, type, requested_by, created_at, expires_at)
		VALUES ($1, $2, 'delete_space', $3, now(), now() + interval '7 days') ON CONFLICT DO NOTHING`
	a, _ := db.ExecContext(ctx, del, uuid4(), space, user)
	b, _ := db.ExecContext(ctx, del, uuid4(), space, user)
	if n, _ := a.RowsAffected(); n != 1 {
		t.Fatal("first delete request must insert")
	}
	if n, _ := b.RowsAffected(); n != 0 {
		t.Fatal("a second open delete request must be refused")
	}
}

func TestSchema_AppRoleLeastPrivilege(t *testing.T) {
	db, user, space := fixture(t)
	id := uuid4()
	if err := insertExpense(db, id, space, user, 1, 100, "FUND"); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"expenses", "topups", "attendance", "balance_resets", "audit_log", "space_requests", "request_votes"} {
		mustFail(t, db, "permission denied", "DELETE FROM "+table)
	}
	// Column level UPDATE: ids, space, seq and the creator cannot change.
	mustFail(t, db, "permission denied", `UPDATE expenses SET seq = 99 WHERE id = $1`, id)
	mustFail(t, db, "permission denied", `UPDATE expenses SET created_by = payer_id WHERE id = $1`, id)
	if _, err := db.ExecContext(ctx, `UPDATE expenses SET amount = 200, version = version + 1 WHERE id = $1`, id); err != nil {
		t.Fatalf("editable columns must update: %v", err)
	}
	// Audit is append only.
	mustFail(t, db, "permission denied", `UPDATE audit_log SET action = 'x'`)
	mustFail(t, db, "permission denied", `CREATE TABLE evil (id int)`)
}

func TestSchema_ClosedRequestIsFinal(t *testing.T) {
	db, user, space := fixture(t)
	id := uuid4()
	if _, err := db.ExecContext(ctx, `INSERT INTO space_requests (id, space_id, type, requested_by, created_at, expires_at)
		VALUES ($1, $2, 'delete_space', $3, now(), now() + interval '7 days')`, id, space, user); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO request_votes (request_id, voter_id, vote, created_at, updated_at) VALUES ($1, $2, 'approve', now(), now())`, id, user); err != nil {
		t.Fatal(err)
	}
	// While open: approve to reject is allowed, reject back to approve is not.
	if _, err := db.ExecContext(ctx, `UPDATE request_votes SET vote = 'reject', updated_at = now() WHERE request_id = $1`, id); err != nil {
		t.Fatalf("approve to reject must work while open: %v", err)
	}
	mustFail(t, db, "approve to reject", `UPDATE request_votes SET vote = 'approve' WHERE request_id = $1`, id)
	if _, err := db.ExecContext(ctx, `UPDATE space_requests SET status = 'approved', closed_at = now() WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	mustFail(t, db, "request is closed", `UPDATE space_requests SET status = 'open', closed_at = NULL WHERE id = $1`, id)
	mustFail(t, db, "request is closed", `UPDATE request_votes SET vote = 'reject' WHERE request_id = $1`, id)
	mustFail(t, db, "request is closed", `INSERT INTO request_votes (request_id, voter_id, vote, created_at, updated_at)
		SELECT $1, id, 'approve', now(), now() FROM users WHERE id <> $2 LIMIT 1`, id, user)
	mustFail(t, db, "requests_reason_code", `INSERT INTO space_requests (id, space_id, type, requested_by, created_at, expires_at, reason)
		VALUES ($1, $2, 'delete_space', $3, now(), now() + interval '1 day', 'Aye paid rent')`, uuid4(), space, user)
}

func TestSchema_CountersOnlyMoveForward(t *testing.T) {
	db, user, space := fixture(t)
	mustFail(t, db, "next_seq moves forward by one", `UPDATE spaces SET next_seq = 50 WHERE id = $1`, space)
	if _, err := db.ExecContext(ctx, `UPDATE spaces SET next_seq = next_seq + 1 WHERE id = $1`, space); err != nil {
		t.Fatal(err)
	}
	mustFail(t, db, "next_seq moves forward by one", `UPDATE spaces SET next_seq = 0 WHERE id = $1`, space)
	id := uuid4()
	if err := insertExpense(db, id, space, user, 1, 100, "FUND"); err != nil {
		t.Fatal(err)
	}
	mustFail(t, db, "version moves forward by one", `UPDATE expenses SET amount = 5 WHERE id = $1`, id)
	mustFail(t, db, "version moves forward by one", `UPDATE expenses SET version = 1, deleted_at = NULL WHERE id = $1`, id)
}

func TestSchema_AuditIsIdsOnlyAndAppendOnly(t *testing.T) {
	db, user, space := fixture(t)
	ins := `INSERT INTO audit_log (space_id, actor_id, action, entity, meta, at) VALUES ($1, $2, $3, 'expense', $4::jsonb, now())`
	if _, err := db.ExecContext(ctx, ins, space, user, "expense.create", `{"memberId":"`+uuid4()+`","type":"removal"}`); err != nil {
		t.Fatalf("ids and codes must be accepted: %v", err)
	}
	mustFail(t, db, "audit_meta_keys", ins, space, user, "expense.create", `{"name":"Aye","note":"rent","amount":5000}`)
	mustFail(t, db, "audit_action_shape", ins, space, user, "Aye paid rent", `{}`)
	mustFail(t, db, "permission denied", `UPDATE audit_log SET action = 'x'`)
	mustFail(t, db, "permission denied", `TRUNCATE audit_log`)
}

func TestSchema_MoneyAndDateBounds(t *testing.T) {
	db, user, space := fixture(t)
	if err := insertExpense(db, uuid4(), space, user, 1, 9223372036854775807, "FUND"); err == nil || !strings.Contains(err.Error(), "expenses_amount_positive") {
		t.Fatalf("an int64 max amount must be rejected, got %v", err)
	}
	mustFail(t, db, "topups_amount_positive", `INSERT INTO topups (id, space_id, seq, member_id, amount, topup_date, recorded_by, created_at)
		VALUES ($1, $2, 1, $3, 5000000000000, current_date, $3, now())`, uuid4(), space, user)
	mustFail(t, db, "expenses_date_sane", `INSERT INTO expenses (id, space_id, seq, amount, funding_source, payer_id, expense_date, created_by, created_at, updated_by, updated_at)
		VALUES ($1, $2, 2, 1, 'FUND', $3, DATE '5874897-01-01', $3, now(), $3, now())`, uuid4(), space, user)
}

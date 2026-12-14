//go:build integration

package postgres

import (
	"testing"
	"time"
)

// M2: the list reads are capped at 200 rows, newest first.
func TestM2_ListIsCappedAndNewestFirst(t *testing.T) {
	_, db, _ := setup(t, 0, guard{})
	tm := newTeam(t, db, 1)
	if _, err := db.ExecContext(ctx, `INSERT INTO space_requests (id, space_id, type, status, requested_by, target_id, created_at, expires_at, closed_at, reason)
		SELECT gen_random_uuid(), $1::uuid, 'removal', 'expired', $2::uuid, $3::uuid, now() - make_interval(secs => g), now() + interval '1 day', now(), 'expired'
		FROM generate_series(1, 250) g`, tm.space, tm.owner, tm.ed[0]); err != nil {
		t.Fatal(err)
	}
	items, err := New(db, nil).List(ctx, tm.space, false, time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 200 {
		t.Fatalf("got %d rows, want the cap of 200", len(items))
	}
	for i := 1; i < len(items); i++ {
		if items[i].Request.CreatedAt.After(items[i-1].Request.CreatedAt) {
			t.Fatal("not newest first")
		}
	}
}

func TestM2_OpenForIsCapped(t *testing.T) {
	_, db, _ := setup(t, 0, guard{})
	u := newUser(t, db)
	if _, err := db.ExecContext(ctx, `WITH s AS (
			INSERT INTO spaces (id, name, currency, timezone, created_by, created_at)
			SELECT gen_random_uuid(), 'Bulk', 'MMK', 'Asia/Yangon', $1::uuid, now() FROM generate_series(1, 210) RETURNING id),
		m AS (INSERT INTO memberships (space_id, user_id, role, status, joined_at) SELECT id, $1::uuid, 'owner', 'active', now() FROM s)
		INSERT INTO space_requests (id, space_id, type, status, requested_by, created_at, expires_at)
		SELECT gen_random_uuid(), id, 'delete_space', 'open', $1::uuid, now(), now() + interval '7 days' FROM s`, u); err != nil {
		t.Fatal(err)
	}
	items, err := New(db, nil).OpenFor(ctx, u)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 200 {
		t.Fatalf("got %d rows, want the cap of 200", len(items))
	}
}

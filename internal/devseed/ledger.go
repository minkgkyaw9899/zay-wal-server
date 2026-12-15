package devseed

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jmoiron/sqlx"
)

// seedLedger adds fake ledger rows (expenses, top-ups, absences, a reset, activity log rows). Dev only, example.com
// accounts only, amounts are invented. Every row has a fixed id or key and is skipped when it exists, so a rerun adds nothing.
// Rows are written in recording order and take their recording number the same way the API does (next_seq + 1).
//
// Dates are relative to now, so a seed run on a later day still looks recent. Entries are never dated before the
// members joined, because the engine counts person-days from the join date.
func seedLedger(ctx context.Context, tx *sqlx.Tx, res *Result, data Data, now time.Time) error {
	today := dayStart(now)
	for _, s := range data.Spaces {
		var spaceNo int
		switch s.ID {
		case "5eed0001-0000-4000-8000-000000000001", "5eed0002-0000-4000-8000-000000000002", "5eed0004-0000-4000-8000-000000000004":
			spaceNo = int(s.ID[7] - '0')
		default:
			continue // Solo stays empty, it is the empty state
		}
		w := &ledgerWriter{ctx: ctx, tx: tx, res: res, spaceID: s.ID, spaceNo: spaceNo, ids: map[string]string{}}
		if err := w.loadUsers(s); err != nil {
			return err
		}
		// Dates move with the clock, so identity by date would add a second reset and new absences on a later day.
		// The first expense id marks the Space as seeded: the whole ledger of a Space is written in one transaction.
		var seeded bool
		if err := tx.GetContext(ctx, &seeded, `SELECT EXISTS (SELECT 1 FROM expenses WHERE space_id = $1::uuid AND id = $2::uuid)`,
			s.ID, w.id(1)); err != nil {
			return errors.New("devseed: seeded check failed")
		}
		w.n = 0
		if seeded {
			continue
		}
		var err error
		switch spaceNo {
		case 1: // Our House: today only (the seeded members may have joined today). No top-up, so the status is red.
			err = w.houseToday(today, now)
		case 2: // Trip to Hanoi, USD cents: one Advance by the editor.
			err = w.hanoiToday(today, now)
		case 4: // Ledger Demo: six weeks of history
			err = w.history(today, now)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

type ledgerWriter struct {
	ctx     context.Context
	tx      *sqlx.Tx
	res     *Result
	spaceID string
	spaceNo int
	ids     map[string]string // email to user id
	n       int               // counts ids per kind, fixed so a rerun finds the same rows
}

func dayStart(t time.Time) time.Time {
	u := t.UTC()
	return time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
}

func (w *ledgerWriter) loadUsers(s Space) error {
	emails := []string{s.OwnerEmail}
	for _, m := range s.Members {
		emails = append(emails, m.Email)
	}
	for _, e := range emails {
		var id string
		if err := w.tx.GetContext(w.ctx, &id, `SELECT id::text FROM users WHERE email = $1`, e); err != nil {
			return errors.New("devseed: seeded user missing")
		}
		w.ids[e] = id
	}
	return nil
}

// id is a fixed UUID v4: 5eed<space>-<kind>-4000-8000-<counter>.
func (w *ledgerWriter) id(kind int) string {
	w.n++
	return fmt.Sprintf("5eed%04d-%04d-4000-8000-%012d", w.spaceNo, kind, w.n)
}

func (w *ledgerWriter) nextSeq() (int64, error) {
	var seq int64
	if err := w.tx.GetContext(w.ctx, &seq, `UPDATE spaces SET next_seq = next_seq + 1 WHERE id = $1::uuid RETURNING next_seq`, w.spaceID); err != nil {
		return 0, errors.New("devseed: next_seq failed")
	}
	return seq, nil
}

func (w *ledgerWriter) audit(actor, action, entity, entityID, meta string, at time.Time) error {
	_, err := w.tx.ExecContext(w.ctx, `INSERT INTO audit_log (space_id, actor_id, action, entity, entity_id, meta, at)
		VALUES ($1::uuid, $2::uuid, $3, $4, NULLIF($5, '')::uuid, $6::jsonb, $7)`, w.spaceID, actor, action, entity, entityID, meta, at)
	if err != nil {
		return errors.New("devseed: audit insert failed")
	}
	return nil
}

func at9(day time.Time) time.Time { return day.Add(9 * time.Hour) }

func (w *ledgerWriter) expense(day time.Time, amount int64, funding, payerEmail, byEmail, note string) error {
	id := w.id(1)
	var exists bool
	if err := w.tx.GetContext(w.ctx, &exists, `SELECT EXISTS (SELECT 1 FROM expenses WHERE space_id = $1::uuid AND id = $2::uuid)`, w.spaceID, id); err != nil {
		return errors.New("devseed: expense lookup failed")
	}
	if exists {
		return nil
	}
	seq, err := w.nextSeq()
	if err != nil {
		return err
	}
	by, payer, created := w.ids[byEmail], w.ids[payerEmail], at9(day)
	if _, err := w.tx.ExecContext(w.ctx, `INSERT INTO expenses
		(id, space_id, seq, amount, funding_source, payer_id, expense_date, note, version, created_by, created_at, updated_by, updated_at)
		VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6::uuid, $7::date, NULLIF($8, ''), 1, $9::uuid, $10, $9::uuid, $10)
		ON CONFLICT (space_id, id) DO NOTHING`, id, w.spaceID, seq, amount, funding, payer, day.Format("2006-01-02"), note, by, created); err != nil {
		return errors.New("devseed: expense insert failed")
	}
	w.res.Entries++
	return w.audit(by, "expense.create", "expense", id, fmt.Sprintf(`{"memberId":%q,"date":%q,"version":"1"}`, payer, day.Format("2006-01-02")), created)
}

func (w *ledgerWriter) topUp(day time.Time, amount int64, memberEmail, byEmail string) error {
	id := w.id(2)
	var exists bool
	if err := w.tx.GetContext(w.ctx, &exists, `SELECT EXISTS (SELECT 1 FROM topups WHERE space_id = $1::uuid AND id = $2::uuid)`, w.spaceID, id); err != nil {
		return errors.New("devseed: top-up lookup failed")
	}
	if exists {
		return nil
	}
	seq, err := w.nextSeq()
	if err != nil {
		return err
	}
	by, member, created := w.ids[byEmail], w.ids[memberEmail], at9(day).Add(time.Hour)
	if _, err := w.tx.ExecContext(w.ctx, `INSERT INTO topups (id, space_id, seq, member_id, amount, topup_date, recorded_by, created_at)
		VALUES ($1::uuid, $2::uuid, $3, $4::uuid, $5, $6::date, $7::uuid, $8) ON CONFLICT (space_id, id) DO NOTHING`,
		id, w.spaceID, seq, member, amount, day.Format("2006-01-02"), by, created); err != nil {
		return errors.New("devseed: top-up insert failed")
	}
	w.res.Entries++
	return w.audit(by, "topup.create", "topup", id, fmt.Sprintf(`{"memberId":%q,"date":%q}`, member, day.Format("2006-01-02")), created)
}

func (w *ledgerWriter) absent(day time.Time, email, byEmail string) error {
	r, err := w.tx.ExecContext(w.ctx, `INSERT INTO attendance (space_id, user_id, day, present, updated_by, updated_at)
		VALUES ($1::uuid, $2::uuid, $3::date, false, $4::uuid, $5) ON CONFLICT DO NOTHING`,
		w.spaceID, w.ids[email], day.Format("2006-01-02"), w.ids[byEmail], at9(day))
	if err != nil {
		return errors.New("devseed: attendance insert failed")
	}
	if n, _ := r.RowsAffected(); n == 1 {
		w.res.Entries++
		return w.audit(w.ids[byEmail], "attendance.set", "attendance", "", fmt.Sprintf(`{"memberId":%q,"date":%q}`, w.ids[email], day.Format("2006-01-02")), at9(day))
	}
	return nil
}

func (w *ledgerWriter) reset(day time.Time, left, over int64, note, byEmail string) error {
	var exists bool
	if err := w.tx.GetContext(w.ctx, &exists, `SELECT EXISTS (SELECT 1 FROM balance_resets WHERE space_id = $1::uuid AND reset_date = $2::date)`, w.spaceID, day.Format("2006-01-02")); err != nil {
		return errors.New("devseed: reset lookup failed")
	}
	if exists {
		return nil
	}
	seq, err := w.nextSeq()
	if err != nil {
		return err
	}
	created := at9(day).Add(2 * time.Hour)
	if _, err := w.tx.ExecContext(w.ctx, `INSERT INTO balance_resets (space_id, seq, reset_date, left_amount, over_amount, note, created_by, created_at)
		VALUES ($1::uuid, $2, $3::date, $4, $5, $6, $7::uuid, $8)`, w.spaceID, seq, day.Format("2006-01-02"), left, over, note, w.ids[byEmail], created); err != nil {
		return errors.New("devseed: reset insert failed")
	}
	w.res.Entries++
	return w.audit(w.ids[byEmail], "balance.reset", "reset", "", fmt.Sprintf(`{"date":%q}`, day.Format("2006-01-02")), created)
}

func (w *ledgerWriter) houseToday(today, _ time.Time) error {
	if err := w.expense(today, 18000, "FUND", "demo@example.com", "demo@example.com", "Rice and oil"); err != nil {
		return err
	}
	if err := w.expense(today, 7500, "FUND", "demo@example.com", "aye@example.com", "Vegetables"); err != nil {
		return err
	}
	return w.expense(today, 12000, "PERSONAL", "aye@example.com", "aye@example.com", "Chicken (paid by Aye)")
}

func (w *ledgerWriter) hanoiToday(today, _ time.Time) error {
	if err := w.expense(today, 2400, "FUND", "minh@example.com", "minh@example.com", "Pho for everyone"); err != nil {
		return err
	}
	return w.expense(today, 1500, "PERSONAL", "demo@example.com", "demo@example.com", "Coffee")
}

var notes = []string{"Rice and oil", "Vegetables", "Fish", "Chicken", "Gas", "Cleaning", "Fruit", "Eggs and milk", "Noodles", "Snacks"}
var base = []int64{8000, 12500, 6500, 15000, 9000, 22000, 4500, 11000, 7000, 13500}

// history writes 45 days: one or two expenses a day, FUND mostly and PERSONAL every fifth day, top-ups early in each
// stretch, absences for two people, one reset on day 20, a final top-up today. Everything is dated on or after the join date (50 days ago).
func (w *ledgerWriter) history(today, _ time.Time) error {
	const days = 45
	fundPayers := []string{"demo@example.com", "aye@example.com"}
	personal := []string{"aye@example.com", "minh@example.com"}
	creators := []string{"demo@example.com", "aye@example.com", "minh@example.com"}
	for i := 0; i < days; i++ {
		day := today.AddDate(0, 0, -(days - 1 - i))
		by := creators[i%len(creators)]
		funding, payer := "FUND", fundPayers[i%len(fundPayers)]
		if i%5 == 2 {
			funding, payer = "PERSONAL", personal[(i/5)%len(personal)]
		}
		if err := w.expense(day, base[i%len(base)], funding, payer, by, notes[i%len(notes)]); err != nil {
			return err
		}
		if i%6 == 0 {
			if err := w.expense(day, base[(i+3)%len(base)]/2, "FUND", "demo@example.com", "demo@example.com", notes[(i+4)%len(notes)]); err != nil {
				return err
			}
		}
		switch i {
		case 1:
			if err := w.topUp(day, 60000, "aye@example.com", "demo@example.com"); err != nil {
				return err
			}
			if err := w.topUp(day, 60000, "minh@example.com", "demo@example.com"); err != nil {
				return err
			}
		case 3:
			if err := w.topUp(day, 40000, "viewer@example.com", "demo@example.com"); err != nil {
				return err
			}
		case 9, 10, 11:
			if err := w.absent(day, "minh@example.com", "aye@example.com"); err != nil {
				return err
			}
		case 20:
			if err := w.reset(day, 12000, 0, "Settled after the first round", "demo@example.com"); err != nil {
				return err
			}
		case 22:
			if err := w.topUp(day, 100000, "aye@example.com", "demo@example.com"); err != nil {
				return err
			}
			if err := w.topUp(day, 100000, "minh@example.com", "demo@example.com"); err != nil {
				return err
			}
			if err := w.topUp(day, 80000, "viewer@example.com", "demo@example.com"); err != nil {
				return err
			}
		case 33:
			if err := w.absent(day, "viewer@example.com", "demo@example.com"); err != nil {
				return err
			}
		}
	}
	// A last top-up today, appended after everything else so the ids above stay stable on a DB seeded earlier.
	// It repays the personal advances (oldest first) and leaves money in the Fund: the status is green.
	return w.topUp(today, 120000, "aye@example.com", "demo@example.com")
}

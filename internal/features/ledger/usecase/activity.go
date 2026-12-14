package usecase

import (
	"context"
	"time"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/ledger/domain"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/ledger/port"
)

// readTimeout bounds one activity read, a member cannot hold a connection for long.
const readTimeout = 5 * time.Second

// ActivityItem is one line of the Space activity log: who did what kind of action and when, nothing else.
type ActivityItem struct {
	ID     string `json:"id"`
	Actor  Person `json:"actor"`
	Action string `json:"action"`
	At     string `json:"at"`
}

type ActivityResult struct {
	Items      []ActivityItem
	NextCursor string // empty when there is no older page
}

// Activity lists the Space activity log, newest first, for any active member (a Reader too). Only the last year
// is shown. It is a read, so it takes no Space lock. limit 0 means the default.
func (s *Service) Activity(ctx context.Context, userID, spaceID string, limit int, cursor string) (ActivityResult, error) {
	sid, ok := domain.ParseUUID(spaceID)
	if !ok {
		return ActivityResult{}, domain.ErrNotFound
	}
	bad := map[string]string{}
	if limit == 0 {
		limit = domain.ActivityDefaultLimit
	}
	if limit < 1 || limit > domain.ActivityMaxLimit {
		bad["limit"] = "invalid"
	}
	q := port.ActivityQuery{Since: s.d.Clock.Now().UTC().AddDate(-1, 0, 0), Limit: limit + 1}
	if cursor != "" {
		c, ok := domain.DecodeCursor(cursor)
		if !ok {
			bad["cursor"] = "invalid"
		}
		q.BeforeAt, q.BeforeID = c.At, c.ID
	}
	if len(bad) > 0 {
		return ActivityResult{}, domain.Validation(bad)
	}
	rctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	rows, found, err := s.d.Store.ActivityPage(rctx, sid, userID, q)
	if err != nil {
		return ActivityResult{}, err
	}
	if !found {
		return ActivityResult{}, domain.ErrNotFound
	}
	res := ActivityResult{Items: make([]ActivityItem, 0, len(rows))}
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[len(rows)-1]
		res.NextCursor = domain.EncodeCursor(domain.ActivityCursor{At: last.At, ID: last.ID})
	}
	for _, r := range rows {
		res.Items = append(res.Items, ActivityItem{ID: r.ID, Actor: Person{ID: r.ActorID, DisplayName: r.ActorName}, Action: r.Action, At: rfc3339(r.At)})
	}
	return res, nil
}

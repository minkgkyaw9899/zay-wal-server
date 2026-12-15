-- +goose Up
-- Client ids are unique per Space, not global (security review L1): a client id used in another Space no longer
-- answers 409, so nothing about other Spaces leaks and an id cannot be squatted. Routes already carry the Space id.
ALTER TABLE expenses DROP CONSTRAINT expenses_pkey;
ALTER TABLE expenses ADD PRIMARY KEY (space_id, id);
ALTER TABLE topups DROP CONSTRAINT topups_pkey;
ALTER TABLE topups ADD PRIMARY KEY (space_id, id);

-- Activity log: newest first with a stable tie break, one Space at a time (keyset paging on (at, id)).
CREATE INDEX audit_log_activity_idx ON audit_log (space_id, at DESC, id DESC);
DROP INDEX audit_log_space_at_idx;

-- +goose Down
-- Restoring the global primary keys fails if two Spaces now hold the same client id. That is deliberate:
-- the down must never delete or rewrite ledger rows. Resolve such rows by hand first.
CREATE INDEX audit_log_space_at_idx ON audit_log (space_id, at DESC);
DROP INDEX IF EXISTS audit_log_activity_idx;
ALTER TABLE topups DROP CONSTRAINT topups_pkey;
ALTER TABLE topups ADD PRIMARY KEY (id);
ALTER TABLE expenses DROP CONSTRAINT expenses_pkey;
ALTER TABLE expenses ADD PRIMARY KEY (id);

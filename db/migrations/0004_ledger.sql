-- +goose Up
-- Ledger storage (docs/plans/ledger.md step 1). Fund, Advances, status, shares and balances are
-- NOT stored: the server derives them from these rows on every read (BUSINESS_LOGIC 6.2, 7.3, 13).
-- A "member" in these tables is a users.id (stable across leave and rejoin). Money is bigint whole units.

-- Recording order (6.2): one monotonic counter per Space, taken under a row lock on the Space,
-- shared by expenses, top-ups and resets. Edits keep their original seq.
ALTER TABLE spaces
    ADD COLUMN next_seq   bigint      NOT NULL DEFAULT 0,
    ADD COLUMN status     text        NOT NULL DEFAULT 'active',
    ADD COLUMN deleted_at timestamptz,
    ADD CONSTRAINT spaces_status_valid CHECK (status IN ('active', 'pending_deletion')),
    ADD CONSTRAINT spaces_deleted_pair CHECK ((status = 'pending_deletion') = (deleted_at IS NOT NULL)),
    ADD CONSTRAINT spaces_next_seq_valid CHECK (next_seq >= 0);
-- Rename (Owner) and the ledger write path need to change only these columns.
GRANT UPDATE (name, next_seq, status, deleted_at) ON spaces TO zaywal_app;

CREATE TABLE expenses (
    id             uuid PRIMARY KEY,                 -- client id (UUID v4) or server generated: the idempotency key
    space_id       uuid        NOT NULL REFERENCES spaces (id),
    seq            bigint      NOT NULL,
    amount         bigint      NOT NULL,
    funding_source text        NOT NULL,
    allocation     text        NOT NULL DEFAULT 'SHARED',
    payer_id       uuid        NOT NULL REFERENCES users (id),
    expense_date   date        NOT NULL,             -- a calendar day in the Space timezone
    note           text,
    version        int         NOT NULL DEFAULT 1,   -- optimistic concurrency (13)
    deleted_at     timestamptz,                      -- soft delete, restorable
    created_by     uuid        NOT NULL REFERENCES users (id),
    created_at     timestamptz NOT NULL,
    updated_by     uuid        NOT NULL REFERENCES users (id),
    updated_at     timestamptz NOT NULL,
    CONSTRAINT expenses_amount_positive CHECK (amount > 0 AND amount <= 1000000000000),  -- cap keeps sums far from int64 overflow
    CONSTRAINT expenses_date_sane CHECK (expense_date BETWEEN DATE '2000-01-01' AND DATE '2100-01-01'),
    CONSTRAINT expenses_funding_valid CHECK (funding_source IN ('FUND', 'PERSONAL')),
    CONSTRAINT expenses_allocation_valid CHECK (allocation = 'SHARED'),
    CONSTRAINT expenses_note_len CHECK (note IS NULL OR char_length(note) <= 200),
    CONSTRAINT expenses_version_valid CHECK (version >= 1),
    CONSTRAINT expenses_seq_unique UNIQUE (space_id, seq)
);
CREATE INDEX expenses_space_date_idx ON expenses (space_id, expense_date);

CREATE TABLE topups (
    id          uuid PRIMARY KEY,                    -- client id, idempotency key
    space_id    uuid        NOT NULL REFERENCES spaces (id),
    seq         bigint      NOT NULL,
    member_id   uuid        NOT NULL REFERENCES users (id),  -- who paid the cash in
    amount      bigint      NOT NULL,
    topup_date  date        NOT NULL,
    recorded_by uuid        NOT NULL REFERENCES users (id),  -- the collector
    created_at  timestamptz NOT NULL,
    CONSTRAINT topups_amount_positive CHECK (amount > 0 AND amount <= 1000000000000),
    CONSTRAINT topups_date_sane CHECK (topup_date BETWEEN DATE '2000-01-01' AND DATE '2100-01-01'),
    CONSTRAINT topups_seq_unique UNIQUE (space_id, seq)
);
CREATE INDEX topups_space_date_idx ON topups (space_id, topup_date);

-- Attendance (7.1): a missing row means PRESENT. A row records an explicit choice for one day.
CREATE TABLE attendance (
    space_id   uuid        NOT NULL REFERENCES spaces (id),
    user_id    uuid        NOT NULL REFERENCES users (id),
    day        date        NOT NULL,
    present    boolean     NOT NULL,
    updated_by uuid        NOT NULL REFERENCES users (id),
    updated_at timestamptz NOT NULL,
    PRIMARY KEY (space_id, day, user_id)
);

-- Reset (6.3): nothing is deleted, the reset marks where the running balance starts again.
CREATE TABLE balance_resets (
    id          uuid PRIMARY KEY DEFAULT uuidv7(),
    space_id    uuid        NOT NULL REFERENCES spaces (id),
    seq         bigint      NOT NULL,
    reset_date  date        NOT NULL,                -- today in the Space timezone
    left_amount bigint      NOT NULL,                -- the Fund at that moment
    over_amount bigint      NOT NULL,                -- outstanding Advances at that moment
    note        text,
    created_by  uuid        NOT NULL REFERENCES users (id),
    created_at  timestamptz NOT NULL,
    CONSTRAINT resets_amounts_valid CHECK (left_amount BETWEEN 0 AND 1000000000000 AND over_amount BETWEEN 0 AND 1000000000000 AND NOT (left_amount > 0 AND over_amount > 0)),
    CONSTRAINT resets_note_len CHECK (note IS NULL OR char_length(note) <= 200),
    CONSTRAINT resets_seq_unique UNIQUE (space_id, seq)
);
CREATE INDEX balance_resets_space_date_idx ON balance_resets (space_id, reset_date DESC);

-- Audit trail (11): append only. meta holds ids and codes, never names, notes or amounts.
CREATE TABLE audit_log (
    id        uuid PRIMARY KEY DEFAULT uuidv7(),
    space_id  uuid        NOT NULL REFERENCES spaces (id),
    actor_id  uuid        NOT NULL REFERENCES users (id),
    action    text        NOT NULL,
    entity    text        NOT NULL,
    entity_id uuid,
    meta      jsonb       NOT NULL DEFAULT '{}'::jsonb,
    at        timestamptz NOT NULL,
    CONSTRAINT audit_meta_object CHECK (jsonb_typeof(meta) = 'object'),
    -- ids and codes only: a closed list of keys, so a name, note or amount cannot be stored by mistake.
    CONSTRAINT audit_meta_keys CHECK (meta - ARRAY['requestId', 'targetId', 'memberId', 'type', 'role', 'from', 'to', 'reason', 'date', 'version']::text[] = '{}'::jsonb),
    CONSTRAINT audit_meta_len CHECK (length(meta::text) <= 512),
    CONSTRAINT audit_action_shape CHECK (action ~ '^[a-z_.]{1,40}$' AND entity ~ '^[a-z_]{1,40}$')
);
CREATE INDEX audit_log_space_at_idx ON audit_log (space_id, at DESC);

-- Guard rails the app role cannot talk its way around (triggers belong to the migration user).
-- +goose StatementBegin
CREATE FUNCTION guard_space_counters() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.next_seq <> OLD.next_seq AND NEW.next_seq <> OLD.next_seq + 1 THEN
        RAISE EXCEPTION 'next_seq moves forward by one' USING ERRCODE = 'check_violation';
    END IF;
    IF OLD.status = 'pending_deletion' AND NEW.status = 'active' AND OLD.deleted_at < now() - interval '30 days' THEN
        RAISE EXCEPTION 'grace period over' USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER spaces_guard BEFORE UPDATE ON spaces FOR EACH ROW EXECUTE FUNCTION guard_space_counters();

-- +goose StatementBegin
CREATE FUNCTION guard_expense_update() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.version <> OLD.version + 1 THEN
        RAISE EXCEPTION 'version moves forward by one' USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER expenses_guard BEFORE UPDATE ON expenses FOR EACH ROW EXECUTE FUNCTION guard_expense_update();

-- Append only even if a later GRANT is added by mistake.
-- +goose StatementBegin
CREATE FUNCTION audit_append_only() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'audit_log is append only' USING ERRCODE = 'insufficient_privilege';
END $$;
-- +goose StatementEnd
CREATE TRIGGER audit_log_append_only BEFORE UPDATE OR DELETE ON audit_log FOR EACH ROW EXECUTE FUNCTION audit_append_only();
CREATE TRIGGER audit_log_no_truncate BEFORE TRUNCATE ON audit_log FOR EACH STATEMENT EXECUTE FUNCTION audit_append_only();

-- Least privilege: no DELETE anywhere, no DDL. Column level UPDATE only for what the code changes.
GRANT SELECT, INSERT ON expenses TO zaywal_app;
GRANT UPDATE (amount, funding_source, payer_id, expense_date, note, version, deleted_at, updated_by, updated_at)
    ON expenses TO zaywal_app;
GRANT SELECT, INSERT ON topups TO zaywal_app;
GRANT SELECT, INSERT ON attendance TO zaywal_app;
GRANT UPDATE (present, updated_by, updated_at) ON attendance TO zaywal_app;
GRANT SELECT, INSERT ON balance_resets TO zaywal_app;
GRANT SELECT, INSERT ON audit_log TO zaywal_app;

-- +goose Down
DROP TABLE audit_log;
DROP FUNCTION IF EXISTS audit_append_only();
DROP TABLE balance_resets;
DROP TABLE attendance;
DROP TABLE topups;
DROP TABLE expenses;
DROP FUNCTION IF EXISTS guard_expense_update();
DROP TRIGGER IF EXISTS spaces_guard ON spaces;
DROP FUNCTION IF EXISTS guard_space_counters();
REVOKE UPDATE (name, next_seq, status, deleted_at) ON spaces FROM zaywal_app;
ALTER TABLE spaces
    DROP CONSTRAINT spaces_next_seq_valid,
    DROP CONSTRAINT spaces_deleted_pair,
    DROP CONSTRAINT spaces_status_valid,
    DROP COLUMN deleted_at,
    DROP COLUMN status,
    DROP COLUMN next_seq;

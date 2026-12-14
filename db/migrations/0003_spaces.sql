-- +goose Up
CREATE TABLE spaces (
    id                 uuid PRIMARY KEY DEFAULT uuidv7(),
    name               text        NOT NULL,
    currency           text        NOT NULL,
    timezone           text        NOT NULL,
    cycle_length_days  int         NOT NULL DEFAULT 7,
    collection_weekday int         NOT NULL DEFAULT 0, -- 0 = Sunday
    created_by         uuid        NOT NULL REFERENCES users (id),
    created_at         timestamptz NOT NULL,
    CONSTRAINT spaces_name_len CHECK (char_length(name) BETWEEN 1 AND 60),
    CONSTRAINT spaces_currency_valid CHECK (currency IN ('MMK', 'USD')),
    CONSTRAINT spaces_weekday_valid CHECK (collection_weekday BETWEEN 0 AND 6),
    CONSTRAINT spaces_cycle_valid CHECK (cycle_length_days BETWEEN 1 AND 31)
);

-- The primary key on spaces.id plus created_by is the idempotency record for client ids
-- (api/CONVENTIONS.md 0.4): a replay finds the row and compares name, currency, timezone.

CREATE TABLE memberships (
    id           uuid PRIMARY KEY DEFAULT uuidv7(),
    space_id     uuid        NOT NULL REFERENCES spaces (id),
    user_id      uuid        NOT NULL REFERENCES users (id),
    role         text        NOT NULL,
    is_collector boolean     NOT NULL DEFAULT false,
    status       text        NOT NULL,
    joined_at    timestamptz NOT NULL,
    left_at      timestamptz,
    CONSTRAINT memberships_role_valid CHECK (role IN ('owner', 'editor', 'viewer')),
    CONSTRAINT memberships_status_valid CHECK (status IN ('active', 'removed')),
    CONSTRAINT memberships_left_pair CHECK ((status = 'removed') = (left_at IS NOT NULL))
);
-- R-ROLE-1: one active membership per user and space. Removed rows stay as history (8.7).
CREATE UNIQUE INDEX memberships_active_unique ON memberships (space_id, user_id) WHERE status = 'active';
-- R-ROLE-2: exactly one active owner per space.
CREATE UNIQUE INDEX memberships_one_owner ON memberships (space_id) WHERE role = 'owner' AND status = 'active';
-- "my spaces" and per-user limit.
CREATE INDEX memberships_user_active_idx ON memberships (user_id) WHERE status = 'active';
-- member counts.
CREATE INDEX memberships_space_active_idx ON memberships (space_id) WHERE status = 'active';

CREATE TABLE invites (
    id         uuid PRIMARY KEY DEFAULT uuidv7(),
    space_id   uuid        NOT NULL REFERENCES spaces (id),
    token_hash bytea       NOT NULL,
    expires_at timestamptz NOT NULL,
    max_uses   int,
    uses       int         NOT NULL DEFAULT 0,
    revoked_at timestamptz,
    created_by uuid        NOT NULL REFERENCES users (id),
    created_at timestamptz NOT NULL,
    CONSTRAINT invites_hash_unique UNIQUE (token_hash),
    CONSTRAINT invites_hash_len CHECK (octet_length(token_hash) = 32),
    CONSTRAINT invites_max_uses_valid CHECK (max_uses IS NULL OR max_uses BETWEEN 1 AND 20),
    CONSTRAINT invites_uses_valid CHECK (uses >= 0)
);
CREATE INDEX invites_space_idx ON invites (space_id);

GRANT SELECT, INSERT ON spaces TO zaywal_app;
-- Column level UPDATE: the app can change only what the code changes, never ids, owners or token hashes.
GRANT SELECT, INSERT ON memberships TO zaywal_app;
GRANT UPDATE (role, is_collector, status, left_at) ON memberships TO zaywal_app;
GRANT SELECT, INSERT ON invites TO zaywal_app;
GRANT UPDATE (uses, revoked_at) ON invites TO zaywal_app;

-- +goose Down
DROP TABLE invites;
DROP TABLE memberships;
DROP TABLE spaces;

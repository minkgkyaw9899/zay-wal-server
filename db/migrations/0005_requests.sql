-- +goose Up
-- Requests and votes (BUSINESS_LOGIC 9.2, 9.2a, 10.2, 10.3). approvals, needed, canVote and the
-- outcome are computed by the server from these rows. A voter or target is a users.id.

CREATE TABLE space_requests (
    id           uuid PRIMARY KEY,                   -- client id (UUID v4), idempotency key
    space_id     uuid        NOT NULL REFERENCES spaces (id),
    type         text        NOT NULL,
    status       text        NOT NULL DEFAULT 'open',
    requested_by uuid        NOT NULL REFERENCES users (id),
    target_id    uuid        REFERENCES users (id),  -- null for delete_space
    created_at   timestamptz NOT NULL,
    expires_at   timestamptz NOT NULL,
    closed_at    timestamptz,                        -- set when status leaves open (visible 30 days)
    reason       text,                               -- delete_blocked, owner_rejected, expired, ...
    CONSTRAINT requests_type_valid CHECK (type IN ('removal', 'delete_space', 'ownership_transfer')),
    CONSTRAINT requests_status_valid CHECK (status IN ('open', 'approved', 'rejected', 'expired', 'cancelled')),
    CONSTRAINT requests_target_rule CHECK ((type = 'delete_space') = (target_id IS NULL)),
    CONSTRAINT requests_closed_pair CHECK ((status = 'open') = (closed_at IS NULL)),
    CONSTRAINT requests_reason_code CHECK (reason IS NULL OR reason ~ '^[a-z_]{1,40}$'),
    CONSTRAINT requests_expiry_valid CHECK (expires_at > created_at)
);
-- One open removal per target, one open delete and one open transfer per Space (race safe).
CREATE UNIQUE INDEX requests_open_removal_unique ON space_requests (space_id, target_id)
    WHERE type = 'removal' AND status = 'open';
CREATE UNIQUE INDEX requests_open_space_unique ON space_requests (space_id, type)
    WHERE type IN ('delete_space', 'ownership_transfer') AND status = 'open';
-- Lists by Space, expiry sweep, and the 30 day closed window.
CREATE INDEX requests_space_status_idx ON space_requests (space_id, status, created_at DESC);
CREATE INDEX requests_open_expiry_idx ON space_requests (expires_at) WHERE status = 'open';

CREATE TABLE request_votes (
    request_id uuid        NOT NULL REFERENCES space_requests (id),
    voter_id   uuid        NOT NULL REFERENCES users (id),
    vote       text        NOT NULL,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    PRIMARY KEY (request_id, voter_id),
    CONSTRAINT votes_vote_valid CHECK (vote IN ('approve', 'reject'))
);

-- A finished request is final, and a vote may only move approve to reject while the request is open
-- (BUSINESS_LOGIC 9.2). Enforced here so an app bug cannot reopen a request or flip an outcome.
-- +goose StatementBegin
CREATE FUNCTION guard_request_update() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.status <> 'open' THEN
        RAISE EXCEPTION 'request is closed' USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER requests_guard BEFORE UPDATE ON space_requests FOR EACH ROW EXECUTE FUNCTION guard_request_update();

-- +goose StatementBegin
CREATE FUNCTION guard_vote() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE st text;
BEGIN
    SELECT status INTO st FROM space_requests WHERE id = COALESCE(NEW.request_id, OLD.request_id);
    IF st <> 'open' THEN
        RAISE EXCEPTION 'request is closed' USING ERRCODE = 'check_violation';
    END IF;
    IF TG_OP = 'UPDATE' AND NOT (OLD.vote = 'approve' AND NEW.vote = 'reject') THEN
        RAISE EXCEPTION 'a vote can only change from approve to reject' USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER votes_guard BEFORE INSERT OR UPDATE ON request_votes FOR EACH ROW EXECUTE FUNCTION guard_vote();

GRANT SELECT, INSERT ON space_requests TO zaywal_app;
GRANT UPDATE (status, closed_at, reason) ON space_requests TO zaywal_app;
GRANT SELECT, INSERT ON request_votes TO zaywal_app;
GRANT UPDATE (vote, updated_at) ON request_votes TO zaywal_app;

-- +goose Down
DROP TABLE request_votes;
DROP TABLE space_requests;
DROP FUNCTION IF EXISTS guard_vote();
DROP FUNCTION IF EXISTS guard_request_update();

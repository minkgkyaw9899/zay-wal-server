-- +goose Up
-- Owner decision 2026-12-14: an Editor's delete of an expense is a request that another Editor or the Owner approves.
-- Adds the type expense_delete with the expense it targets and the version the requester saw, plus needed_final, the
-- number of approvals that were needed when the request closed (so a finished request keeps its numbers).
ALTER TABLE space_requests DROP CONSTRAINT requests_type_valid;
ALTER TABLE space_requests DROP CONSTRAINT requests_target_rule;
ALTER TABLE space_requests
    ADD COLUMN target_expense_id uuid,
    ADD COLUMN expense_version   int,
    ADD COLUMN needed_final      int,
    ADD CONSTRAINT requests_type_valid CHECK (type IN ('removal', 'delete_space', 'ownership_transfer', 'expense_delete')),
    ADD CONSTRAINT requests_target_rule CHECK (
        (type IN ('removal', 'ownership_transfer') AND target_id IS NOT NULL AND target_expense_id IS NULL AND expense_version IS NULL)
        OR (type = 'delete_space' AND target_id IS NULL AND target_expense_id IS NULL AND expense_version IS NULL)
        OR (type = 'expense_delete' AND target_id IS NULL AND target_expense_id IS NOT NULL AND expense_version >= 1)),
    ADD CONSTRAINT requests_expense_fk FOREIGN KEY (space_id, target_expense_id) REFERENCES expenses (space_id, id),
    ADD CONSTRAINT requests_needed_final_valid CHECK (needed_final IS NULL OR needed_final >= 0);
-- One open delete request per expense (race safe).
CREATE UNIQUE INDEX requests_open_expense_unique ON space_requests (space_id, target_expense_id)
    WHERE type = 'expense_delete' AND status = 'open';
-- The close step writes needed_final together with status, closed_at and reason (the closed-is-final trigger still applies).
GRANT UPDATE (needed_final) ON space_requests TO zaywal_app;

-- +goose Down
-- Refuses to run while expense_delete requests exist: the down never deletes data. Resolve them by hand first.
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM space_requests WHERE type = 'expense_delete') THEN
        RAISE EXCEPTION 'expense_delete requests exist, resolve them by hand before rolling back 0007';
    END IF;
END $$;
-- +goose StatementEnd
DROP INDEX IF EXISTS requests_open_expense_unique;
REVOKE UPDATE (needed_final) ON space_requests FROM zaywal_app;
ALTER TABLE space_requests
    DROP CONSTRAINT requests_needed_final_valid,
    DROP CONSTRAINT requests_expense_fk,
    DROP CONSTRAINT requests_target_rule,
    DROP CONSTRAINT requests_type_valid,
    DROP COLUMN needed_final,
    DROP COLUMN expense_version,
    DROP COLUMN target_expense_id;
ALTER TABLE space_requests
    ADD CONSTRAINT requests_type_valid CHECK (type IN ('removal', 'delete_space', 'ownership_transfer')),
    ADD CONSTRAINT requests_target_rule CHECK ((type = 'delete_space') = (target_id IS NULL));

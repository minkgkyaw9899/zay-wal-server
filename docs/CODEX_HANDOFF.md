# Handoff for Codex agents: ZayWal server, ledger steps 1 to 8

Written 2026-12-15. Server repo only. Read `AGENTS.md` (tool-neutral rules) and `CONSTITUTION.md` first, they bind you. `CLAUDE.md` holds the Claude Code workflow, the same process applies: plan first, failing test first for bugs, no commit or push without being asked, no em dashes anywhere.

## 1. State in one paragraph
Ledger steps 1 to 8 are built, tested and reviewed. Nothing is merged yet except steps 1 (PR #3) and the earlier auth and Spaces work. Mobile (iOS and Android) integrated against the live dev server and found no contract-breaking mismatches. What is left is review and merge by the owner, a few owner decisions (section 6), and later phases that need approval.

## 2. Branches and PRs (merge order matters)
| PR | Branch | Content | Base |
|---|---|---|---|
| server #4 | `feat/ledger-engine` | Step 2, pure ledger engine | develop |
| server #5 | `feat/ledger-writes` | Step 3 and 3b, write endpoints, activity log, roles, write limits | based on #4 |
| server #6 | `feat/ledger-steps-4-8` | Steps 4 to 8: reads, reset, Space management, requests, notify hooks, dev seed, security fixes | based on #5 |
| docs #4 | `docs/spaces-server-handoff` in `../zaywal-docs` | Contract, handoff for mobile, decisions | develop |

Merge #4, then #5, then #6. Branches never go straight to `main`. Last server commit: `89bb2c6`. Last docs commit: `8b750c6`. Three files in `../zaywal-docs` are not ours and stay out of commits: `SDLC.md` (modified), `SERVER_CONSTITUTION.md` and `handoff/DEV_SEED_DATA.md` (untracked).

## 3. What exists (all under `/v1`, auth required, envelope on every reply)
- **Writes (step 3):** `POST spaces/:id/expenses`, `expenses/:id/update|delete|restore`, `topups`, `days/:date/attendance`. Per-Space idempotent ids (replay 200, other body or caller 409).
- **Activity (3b):** `GET spaces/:id/activity?limit&cursor`, 12 month retention on read, ids and action codes only (no names, amounts, notes).
- **Reads (4):** `summary?month`, `members?month`, `expenses?date`, `topups`, `days/:date`, `days?from&to&payerId`, `history?from&to&group&cursor`.
- **Reset (5):** `POST reset`, Owner only, `confirmName` must equal the Space name.
- **Space management (6):** `GET space` and `GET /v1/spaces` (with `joinedAt`, newest first), `rename`, `members/:id/role`, `delete-check`, `leave`.
- **Requests (7):** `POST/GET requests`, `approve|reject|cancel`, `GET /v1/requests/open-count`. Types `removal`, `delete_space`, `ownership_transfer`, `expense_delete`. Lazy expiry plus a `SKIP LOCKED` sweep (`cmd/api/sweep.go`). The `expense_delete` Request also carries `targetExpense { date, amount, note }`.
- **Hooks (8):** `internal/platform/notify`, a no-op `Notifier` called after commit. No push, no email.

Roles: Owner, Editor, Reader (API `viewer`). No collector. Source of truth for the rules: `../zaywal-docs/BUSINESS_LOGIC.md` section 0.11, then `features/ledger/spec.md` (top block "Contract changes of 2026-12-14"), `features/ledger/activity.md`, `features/spaces/spec.md` Slice 4, `api/CONVENTIONS.md`. The mobile-facing contract is `../zaywal-docs/handoff/MOBILE_LEDGER_API_INTEGRATION.md`. The build log is `docs/plans/ledger.md` sections 7 to 13 (what was built and every default chosen).

## 4. Owner decisions already made (do not re-ask)
- Owner can do anything without approval. Other members get a notification later (hook only today). Every action goes to the activity log.
- Only the Owner records top-ups. Editors add and edit expenses, set any member's attendance, pay on behalf. An Editor's expense delete is a request (`expense_delete`), one approval from another Editor or the Owner. The Owner deletes directly.
- Status "over" is red.
- The Owner cannot be removed by a request (`403 owner_role_locked`), closing an Editor takeover found in the security review.
- The Owner may delete a Space at once. The delete-check (quiet 15 days, Fund 0, no advances, no dues) still applies. Restore and the 30 day purge are NOT built.
- Activity log: all members read it, a Reader too, 1 year at most.

## 5. How to run and verify
Dev stack on Podman: `make up`. Containers `zaywal_api_1` (air hot reload, source bind-mounted), `zaywal_postgres_1`, `zaywal_valkey_1`, `zaywal_mailpit_1`. API `https://localhost:8443`, CA `.local/tls/ca.pem` (never `-k`). Postgres is not published to the host.
- Unit: `go test -count=1 ./...` (21 packages ok).
- Integration (must run in the container): `podman exec -e GOPROXY=off zaywal_api_1 go test -tags integration -count=1 ./...` (26 packages ok). `GOPROXY=off` because the container cannot reach the Go proxy.
- Gate before saying done: `go build ./...`, `go vet ./...`, `go vet -tags integration ./...`, `gofmt -l .` all print nothing, then the two test runs. Paste real tails.
- Migrations: `make migrate-up` / `make migrate-down`. DB is at version 7. Down of 0006 refuses on purpose if two Spaces share an id, and down of 0007 refuses if `expense_delete` rows exist.
- Seed: `make seed`. Fake accounts `demo`, `aye`, `minh`, `viewer`, `empty` @example.com, dev password in `docs/run-guide.md` section 7. Spaces: Our House (red), Trip to Hanoi, Solo (empty), Ledger Demo `5eed0004-0000-4000-8000-000000000004` (45 days of history, 7 top-ups, one reset, green).
- Tests cite the acceptance scenario in the name (`TestL26_...`). Standard `testing` only, no testify.

## 6. Open decisions and work that needs owner approval
1. Retention purge for the activity log (deletes rows, so the owner approves the design first, migration-user job keyed off a server clock). Not built.
2. Dropping the unused `memberships.is_collector` and cycle columns (destructive migration). Not built.
3. Space restore and the 30 day purge job for `pending_deletion`. Not built.
4. Real notifications (push or email). Only the hook exists.
5. Merge of the four PRs above, and a review of money and permission code (CONSTITUTION section 9).

## 7. Known risks and limits (accepted or not yet done)
- No read rate limit on ledger reads and requests lists (security review M3). Lists are capped (requests 200, topups 500, expenses per day 200) and run with a 5 s timeout.
- One member can use up the per-Space write budget (M4).
- Per-Space write contention gives `503 unavailable` after the 3 s lock timeout under heavy parallel writes. That is by design (fail closed).
- `summary` and `members` for a past month load every row from that month onward through the engine snapshot. First place to cache if slow.
- Not run: `make vuln`, SAST and secret scans (no pipeline yet), Postgres-down and Valkey-down 503 on the real stack (fakes only), a live curl burst for the pool fix (integration test only).
- A replay of an expense create after it was edited answers 409 (no creation hash stored).

## 8. Dev database state and gotchas
- The dev DB holds leftover fake Spaces from tests and reviews. The app user cannot delete, and `audit_log` is append-only by trigger. Spaces with audit rows stay. Do not disable the audit trigger to clean them without an explicit owner decision. About 650 Spaces remain, the 4 `5eed...` seeded ones are intact.
- Ledger Demo shows a few phantom activity entries (`balance.reset`, `attendance.set`) from a seed bug that was fixed (`TestD9`). "Seed probe" expenses of 100 sit in Our House and Ledger Demo.
- The seeded Space `5eed0001-...` is shared with the iOS simulator user. Do not write test data into the seeded Spaces, create your own Space with `POST /v1/spaces`.
- macOS: `sed -i` needs `-i ''`. zsh treats `?` in an unquoted URL as a glob, quote it. `gh` sometimes fails with a TLS handshake timeout, retry, git over SSH is separate.
- `air` can fail to rebuild while another agent has a half-edited file. Wait and retry, do not restart containers casually. Editing a file with `sed -i` swaps its inode and the bind mount may briefly lose it.
- Never log emails, passwords, OTP codes, names, tokens, amounts or notes. Use `ON CONFLICT DO NOTHING` on user-data inserts so Postgres never logs a row.

## 9. Mobile coordination
Two other sessions work on the mobile repos (iOS `../ZayWalIOS`, Android `../ZayWalAndroid`, read-only for the server). They read `../zaywal-docs/handoff/MOBILE_LEDGER_API_INTEGRATION.md`. If a client needs a field or code that is not written down, change the docs contract first (tell the owner), then the server. iOS is adding `expense_delete` to its request type decoder. Both clients accept the `targetExpense` field.

## 10. Suggested next steps
1. Owner merges #4, #5, #6 and docs #4 in order. Re-run the gate on `develop` after each merge.
2. Resolve the open decisions in section 6, starting with the purge design and Space restore.
3. Add a CI pipeline: SAST, `make vuln`, secret scan, signed artifacts (DevSecOps standard), then run the Valkey-down and Postgres-down checks against the real stack.
4. Add read rate limits (M3) and a per-user share of the Space budget (M4) if load testing shows a need.
5. Real notifications behind the existing `Notifier` port.

Regulated data: amounts, names, balances and locations are personal or financial data. Use fake accounts only, and check with Legal or the Data Protection lead before real data leaves the team.

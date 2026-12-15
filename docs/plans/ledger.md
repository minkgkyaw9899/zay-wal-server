# Plan: Ledger, Space management, requests (server)

Status: APPROVED by the owner on 2026-12-14 (all defaults). Step 1 built, see section 7.
Built from `zaywal-docs` commit `e4e5555` (branch `docs/spaces-server-handoff`, fetched, working tree has uncommitted edits to `SDLC.md` plus untracked `SERVER_CONSTITUTION.md` and `handoff/DEV_SEED_DATA.md`, which I did not read as contract).
Read: `handoff/SERVER_LEDGER_PROMPT.md`, `features/ledger/spec.md` ("Current contract" and Slice 3 win), `features/spaces/spec.md` (Slice 4), `api/CONVENTIONS.md` 0.4, `features/offline/spec.md`, BUSINESS_LOGIC 0.10 sections 3, 5.2, 6, 7.1 to 7.4, 7.9, 9, 10, 13. Reference only: iOS `FakeLedgerRepository`.
Goal: both apps leave their fakes. Acceptance: BUSINESS_LOGIC 17.24 to 17.33 and L1 to L30 (cycle ones rewritten per Slice 3).

## 0. Blockers to settle before step 1 (need your call)
1. **The Spaces PR is not merged.** The handoff assumes it is. Spaces code, `0003_spaces.sql` and `docs/plans/spaces.md` are uncommitted on `feat/auth-phase-1`. CONSTITUTION 9 says branch from `develop`. Recommended: you commit and merge auth plus spaces first, then I branch `feat/ledger-*` from `develop`. Alternative: I stack ledger branches on `feat/auth-phase-1`, which makes every PR carry spaces too.
2. **`0003_spaces.sql` still has `cycle_length_days` and `collection_weekday`.** Slice 3 removed them from the contract. Recommended: since 0003 was never merged, edit it in place (no destructive migration on shared data). If 0003 already ran on a shared database, I add `0004` that drops the two columns, which is destructive and needs your explicit approval (CONSTITUTION 6).
3. **Docs repo is dirty and I did not pull.** I only fetched. Tell me if the three uncommitted files are meant to be part of the contract.

## 1. Libraries
None new. Stdlib `math/rand/v2` with a fixed seed for property tests (`testify` and `rapid` are not approved). Existing: Echo v5, sqlx, pgx, goose, valkey-go, validator.

## 2. Design decisions (defaults, change any)
- **Derived, never stored.** Fund, Advances, status, shares and balances are computed from the ledger on every read by one pure function in `domain`, so they cannot drift and there is nothing to migrate when a rule changes. Cost trap: recompute per request. Mitigation: indexes on `(space_id, date)`, month-bounded queries, a cached summary per `(space, ledger_version)` in Valkey only if measurement shows a need (Valkey loss is safe, it is only a cache).
- **Recording order** is a per-Space monotonic `seq bigint` (taken under a row lock on the Space), not `created_at`, so ties and clock skew cannot reorder the replay. `created_at` is kept for display and audit.
- **Write serialisation:** every ledger write does `SELECT ... FROM spaces WHERE id=$1 FOR UPDATE` first, then assigns `seq`. One writer per Space at a time keeps replay and the `F >= 0`, `AO >= 0` checks race free. Acceptable at 20 members per Space.
- **Reset scope** (matches the iOS fake): entries recorded after the reset (`seq` greater than the reset's) are in the running balance. Dates before the reset date are `period_locked`, so nothing dated before it can arrive later. Shares count person-days from the reset date inside the reset month.
- **Attendance** is stored sparsely as absences (default present). Presence is limited to the membership window `joined_at` through `left_at` inclusive, in the Space timezone (7.1, 9.3).
- **Idempotent creates:** the client `id` is the primary key. Insert with `ON CONFLICT (id) DO NOTHING`, then read the row, compare the normalised body and `created_by`: equal replays `200`, different or another user's is `409 conflict` with an identical body. No constraint error ever reaches the Postgres log. Replay rows live as long as the entry (more than 7 days). Proven by a concurrent test.
- **Requests** live in `space_requests` and `request_votes`. Every vote runs in one transaction that locks the request row (`FOR UPDATE`), so concurrent last votes complete it exactly once. Expiry: lazy on every read and vote, plus a scheduled sweep in `cmd/api` using `FOR UPDATE SKIP LOCKED` so two instances never double process. Sweep needs no Valkey lock.
- **Delete and purge:** `spaces.status` (`active`, `pending_deletion`) and `deleted_at`. Purge after 30 days is a job, listed as the last step and not built until you confirm retention and what "purge" removes (regulated financial data).
- **Audit trail** (11): one append-only `audit_log` table (space, actor, action, entity, entity id, at, no amounts or notes in the payload, ids only). The app role gets INSERT and SELECT only.
- **Logs** carry requestId, route, status, duration only. Notification hooks (phase 12) are a `port.Notifier` with a no-op adapter, called after commit.
- **Roles on every write** are checked in the use case (R-ROLE-3). Non-member and former member always get `404 not_found`.

## 3. Work order (one branch and PR each, tests first, conventional commits)
| Step | Content | Key tests |
|---|---|---|
| 1 | Migrations `0004_ledger.sql` and `0005_requests.sql`: `expenses` (version, soft delete, seq), `topups`, `attendance`, `balance_resets`, `audit_log`, `spaces.next_seq`, requests and votes. Grants without DELETE or DDL. Down works, tested up, down, up. | migration integration test |
| 2 | `internal/features/ledger/domain`: pure engine (replay, Fund, Advances, status, month totals, person-day shares with largest remainder, ties by join date then member id, balances). | property tests for the section 13 invariants over seeded random ledgers, worked examples 7.7 and 7.8, 100,000 over 3 gives 33,334/33,333/33,333 (L4) |
| 3 | Write endpoints: expenses (create, update with version, delete, restore), top-ups (collector only), attendance. Edit window and role checks. Reply with `summary`. | L1, L5 to L15, L30, `collector_required`, `period_locked`, replay and concurrent create |
| 4 | Read endpoints: summary, members, expenses by day, top-ups, day detail, days range (max 62 days, 3 years back), history (group, cursor, total, resets, weeks clipped, 3 year cap). | L16 to L19, L25, L28, L29 (17.24, 17.26, 17.27) |
| 5 | Reset (Owner, exact `confirmName`, note max 200). | L26, L27 (17.28) |
| 6 | Space management: GET space without cycle fields and with `joinedAt` (docs commit `cd9bcf3`: caller's active `memberships.joined_at`, a rejoin is a new time, `GET /v1/spaces` newest `joinedAt` first), rename, role change, delete-check, leave. Edits `spaces` handlers. | R-ROLE-5 table test, L20 to L24 |
| 7 | Requests engine and endpoints, open-count, expiry, completion side effects, owner removal auto-transfer, former member accounting. | 17.29 to 17.33, concurrent last vote, replay |
| 8 | Hooks only for notifications. Purge job only after you confirm retention. | none |

## 4. Contract gaps I found (will not guess, tell me the answer or I use the default)
1. `features/ledger/spec.md` Slice 1.1 says attendance is Owner and Editor only, BUSINESS_LOGIC 7.1 also says members set their own. Default: follow the spec table (Owner and Editor).
2. `summary.days` lists only days with an expense, `GET days` lists zeros. Default: as written.
3. `Request.needed` for `delete_space` with one member, and for `ownership_transfer` (always 1). Default: `needed` = number of voters except removal, which uses `floor(voters/2)+1`.
4. `history` `cursor` encoding is not specified. Default: opaque base64url of the last row key.
5. Removal of an Owner who is the only Editor-less Space (no Editor to inherit). Default: `422` is not in the contract, so I treat the removal as not startable with `409 conflict` and ask for a doc update. Needs your decision.
6. A purge deletes personal financial data. Needs your decision on what is kept as an anonymised tombstone (also replay protection for Space ids).

## 5. Proof of done (per step and at the end)
Paste real tails of `go build ./...`, `go vet ./...`, `gofmt -l .`, `go test ./...`, `make test-integration`, `make vuln`. Run the stack under Podman and curl every endpoint, checking each status before reusing a variable (rate limits return 429). Run the `verifier` and `security-reviewer` agents (2 of the 5 subagents). Then ask you to run the iOS simulator with `ZAYWAL_LIVE_LEDGER=1` and `ZAYWAL_LIVE_MEMBERSHIP=1`. I will not read your inbox or logs for OTP codes. Not run unless the pipeline has them: SAST and secret scans (I will say so).

## 6. Risks and flags
- **Money and permission code needs your human review** (CONSTITUTION 9), steps 2, 3, 5 and 7 especially.
- **Regulated data:** expenses, balances and member data are financial data tied to individuals. Check with Legal or the Data Protection lead before any real household data leaves the team, including into an AI tool. Seeds and tests use fake data only.
- **Single point of failure:** one Postgres and one Valkey. Valkey down gives `503` on rate limited routes, Postgres down gives `503` everywhere. The per-Space row lock is also a throughput ceiling, fine at this scale.
- **Vendor lock-in:** none added. Encryption at rest is a deployment concern (managed disk or database encryption), to be covered by the Terraform in the AWS phase.

## 7. As built: step 1 (schema), departures from this plan
- Two migrations instead of one: `0004_ledger.sql` (expenses, topups, attendance, balance_resets, audit_log, spaces.next_seq, status, deleted_at) and `0005_requests.sql` (space_requests, request_votes). Both tested down, down, up on Postgres 18.
- A "member" in ledger and request tables is a `users.id`, stable across leave and rejoin. Membership windows still come from `memberships.joined_at` and `left_at`.
- Attendance stores an explicit `present` row per (space, day, user) and treats a missing row as present. The app role has no DELETE, so the plan's "absences only" would not allow toggling back.
- Column level UPDATE grants only. `spaces` now allows UPDATE on `name, next_seq, status, deleted_at`. No table grants DELETE. `audit_log` is insert and select only.
- `0003_spaces.sql` was already merged to `develop`, so I did NOT edit it. `cycle_length_days` and `collection_weekday` stay as unused columns with defaults (the API will not expose them). Dropping them is destructive: ask the owner, then a later `0006` drop.
- Schema tests live in `internal/platform/postgres/schema_integration_test.go` because `db/` is not mounted in the dev api container.
- Review outcome (verifier PASS, security-reviewer no blocker). Fixed in the migrations: closed requests and votes are final and a vote only moves approve to reject (triggers), `next_seq` and `version` only move forward by one, `audit_log` keys are a closed id and code list and it is append only by trigger as well as by grant, amount cap 10^12 and a 2000 to 2100 date window, `requests.reason` is a code. Schema tests refuse to run unless connected as `zaywal_app`.
- Left to the app, written into later steps: (a) check in the same transaction that payer, top-up member, attendance user and voter are active members of that Space (no composite FK); (b) on an id conflict, SELECT the row, compare space, creator and normalised body, answer replay or an identical `409 conflict`, never reveal another Space's row; (c) validate amounts, notes and dates before insert so user data never reaches a constraint error; (d) ownership transfer demotes the old Owner before promoting the target (`memberships_one_owner` is not deferrable); (e) every Space read and write filters `status = 'active'`; (f) purge keys off the server clock, not `deleted_at` alone; (g) retention and anonymisation for soft-deleted expense notes needs the owner's answer to section 4 item 6.
- Contract addition from the iOS session (docs `cd9bcf3`, `features/spaces/spec.md` "Space list order"): `Space.joinedAt`. Planned in step 6. Status notices to the iOS session go out when a step is merged and verified on the dev server.

## 8. As built: step 2 (engine), decisions the spec left open
- `internal/features/ledger/domain` is pure (standard library only, checked with `go list -deps`). Days are `Day` ints in the Space calendar, converted by the adapter, so the engine has no clock or timezone.
- `Compute(ledger, today, month)` returns Fund, Advances, `Owed` (outstanding Advances per lender, oldest first, so R-FUND-3 is testable), Status, per-member `Share`, `PaidIn`, `Balance`, `MonthShare`, and month totals. It asserts `F >= 0`, `AO >= 0`, `sum of balances = F - AO`, `sum of shares = spent`, and over and left never both above 0, and returns `ErrInvariant` otherwise.
- Months are read **up to today** for person-days (a member is not charged for days that have not happened), both for the running `Share` and for `MonthShare`. The iOS fake reads `monthShare` to the month end. The server number wins, and this keeps `sum of monthShare = month spent` exact. Tell the iOS session if the difference shows.
- Running share since a reset: pools are the in-scope expenses (recorded after the reset, not deleted) grouped by expense month, person-days from `max(month start, reset date)`. `MonthShare` and month totals use the whole calendar month by date, not cut by the reset (History month rows, R-HIST-3).
- Ties: earliest join date (first window), then member id. Nobody present on any day: equal split among people who were in the Space that month, else everyone.
- Largest remainder uses 128-bit `bits.Mul64` and `bits.Div64`, so no overflow and no floats. Sums are overflow checked, input is validated (positive amounts, known payer and member, unique seq).
- Not exposed by the engine (later steps): per-day `perPerson` (will reuse `Allocate`), daily totals, History grouping.
- Reviewer budget: CLAUDE.md allows 5 subagents in total per job. Steps 1 and 2 used 4. Steps 3 to 7 cannot each get both reviewers. Owner: tell me whether the limit is per step or per job.
- Review outcome for step 2 (verifier PASS, security-reviewer: invariants hold by construction so they cannot catch a wrong charge). Fixed: `validate` now refuses seq <= 0 (money was silently dropped), duplicate member ids, duplicate marks (result depended on row order), inverted windows, dates outside 2000 to 2100, a reset after today, and an in-scope entry dated before the reset or after today (6.4); months are iterated in sorted order; `Allocate` refuses a positive total with no weight; `assert` also checks `sum of monthShare = month spent`; size limits (1000 members, 64 windows each, 200000 marks). Added `TestMonthShareMatchesExactRationals`, an independent `big.Rat` and plain-loop recomputation of every `MonthShare`.
- Not in the engine, on purpose: `SPECIFIC` expenses and payouts (7.2, 7.3, out of scope in the spec). The write endpoints (step 3) must reject any non-`SHARED` expense. The database already refuses it (`expenses_allocation_valid`).
- Adapter duties noted by the reviewers: load former members too (a payer who left must be in `Members`), enforce one mark per (space, member, day) (the primary key does), convert instants to `Day` with the Space timezone, check the edit window before writing.
- Owner decision (2026-12-14): person-days are counted up to `today`, not to the month end. This is a documented deviation from the literal wording of BUSINESS_LOGIC 7.1. Shares of the current month therefore move as days pass. The docs should say so when next edited (tell the owner, do not edit them unasked).

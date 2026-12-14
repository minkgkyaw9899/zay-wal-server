# Plan: Spaces, access-token middleware, invites, idempotent create (server)

Status: approved by the owner with all defaults, implemented, awaiting review. See section 8 for departures from this plan.
Built from `zaywal-docs` commit `837693f8088c21f507cebdf0c8a7056e6aebf43d` (branch `feat/offline-first`, local HEAD: the `git pull` did not finish, so this may not be the newest upstream). Read: `handoff/SERVER_SPACES_PROMPT.md`, `features/spaces/{intent,spec}.md`, `features/offline/spec.md`, `api/CONVENTIONS.md` 0.4, BUSINESS_LOGIC 3, 5.1, 8, 13, 14.
Goal: iOS and Android leave their fakes and use real Spaces. Acceptance: scenarios S1 to S11a, O3, O9.

## 1. Libraries
None new. Stdlib `crypto/sha256`, `crypto/rand`, `crypto/subtle`, `encoding/base64`, `unicode`, `time/tzdata` (embedded zone database, so Alpine needs no `tzdata` package and `time.LoadLocation` never fails at runtime). Existing: Echo v5, sqlx and pgx, goose, valkey-go, validator, jwt.

## 2. Work order (one reviewable step each, tests first)

### Step 1: access-token middleware (auth feature plus platform)
- `port.TokenIssuer` gains `Verify(token, now) (AccessClaims, error)` with sentinels `ErrAccessExpired`, `ErrAccessInvalid`. `crypto.JWT.Verify` distinguishes expired from every other failure (`jwt.ErrTokenExpired`).
- `port.SessionRepo` gains `IsActive(ctx, sessionID, userID) (bool, error)`: one primary-key lookup `... AND revoked_at IS NULL`.
- `usecase.Service.Authenticate(ctx, bearer) (userID, error)`: parse `Bearer`, verify, then check the session. Order: bad or missing header gives `token_invalid`, expired gives `token_expired`, revoked session gives `token_invalid`, Postgres down gives `503 unavailable` (never skip the check).
- `authhttp.RequireAuth()` Echo middleware maps the result with the existing `mapError`, stores the user id with `httpx.SetUserID`. Spaces handlers read `httpx.UserID(c)`.
- No test-only route. The middleware is tested with Echo routes in `_test.go` and then through the real Spaces routes.
- Scenario tests: `TestM1_MissingHeader`, `M2_Malformed`, `M3_Expired`, `M4_RevokedSession`, `M5_ValidSetsUserID`, `M6_PostgresDown503`, `M7_WrongAlgAndWrongIssuer`.

### Step 2: migration `0003_spaces.sql` (goose, Up and working Down)
```
spaces(
  id uuid PRIMARY KEY DEFAULT uuidv7(),           -- client id (UUID v4) or server generated
  name text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 60),
  currency text NOT NULL CHECK (currency IN ('MMK','USD')),
  timezone text NOT NULL,
  cycle_length_days int NOT NULL DEFAULT 7,
  collection_weekday int NOT NULL DEFAULT 0,      -- 0 = Sunday
  created_by uuid NOT NULL REFERENCES users(id),  -- also the idempotency owner
  created_at timestamptz NOT NULL)

memberships(
  id uuid PRIMARY KEY DEFAULT uuidv7(),
  space_id uuid NOT NULL REFERENCES spaces(id),
  user_id uuid NOT NULL REFERENCES users(id),
  role text NOT NULL CHECK (role IN ('owner','editor','viewer')),
  is_collector boolean NOT NULL DEFAULT false,    -- creator is the first collector (5.1.3)
  status text NOT NULL CHECK (status IN ('active','removed')),
  joined_at timestamptz NOT NULL,
  left_at timestamptz)
  UNIQUE (space_id, user_id) WHERE status='active'      -- one active membership (R-ROLE-1)
  UNIQUE (space_id) WHERE role='owner' AND status='active'  -- exactly one owner (R-ROLE-2)
  INDEX (user_id) WHERE status='active'                 -- "my spaces"
  INDEX (space_id) WHERE status='active'                -- member counts

invites(
  id uuid PRIMARY KEY DEFAULT uuidv7(),
  space_id uuid NOT NULL REFERENCES spaces(id),
  token_hash bytea NOT NULL UNIQUE CHECK (octet_length(token_hash) = 32),
  expires_at timestamptz NOT NULL,
  max_uses int CHECK (max_uses BETWEEN 1 AND 20),
  uses int NOT NULL DEFAULT 0,
  revoked_at timestamptz,
  created_by uuid NOT NULL REFERENCES users(id),
  created_at timestamptz NOT NULL)
```
- **Idempotency is folded into `spaces`** (the handoff allows it): `id` is the key, `created_by` is the owner, the stored `name`, `currency`, `timezone` are the normalised body. Replay records therefore live as long as the Space (more than the required 7 days) and there is no cleanup job and no second table. Cost: a future "delete Space" feature must keep a tombstone or a replay after delete would recreate it. Flagged for that phase.
- Removed members keep their row (history, 8.7). A rejoin inserts a new active row.
- Grants to `zaywal_app`: `spaces` SELECT, INSERT. `memberships` SELECT, INSERT, UPDATE. `invites` SELECT, INSERT, UPDATE. No DELETE, no DDL.
- Down drops the three tables (as 0002 does). Tested up, down, up on a fresh Postgres 18.

### Step 3: Spaces read and create
Layout: `internal/features/spaces/{domain,usecase,port,adapter/http,adapter/postgres}`. The Valkey limiter is the existing auth `Store` (it already has `Hit` and `Peek` with scope and subject), re-declared as a spaces `port.RateLimiter` so features do not import each other. No new Valkey adapter.

- `GET /v1/spaces`: active memberships of the caller, with `role` and `memberCount`, ordered by `created_at, id`. Not paged.
- `GET /v1/spaces/{id}`: non-member and missing both give `404 not_found`. A malformed UUID also gives `404 not_found` (not 400), so path probing reveals nothing.
- `POST /v1/spaces` (create, one Postgres transaction):
  1. `pg_advisory_xact_lock` on the caller id (serialises one user's own creates so the 50 limit cannot be raced).
  2. `INSERT ... ON CONFLICT (id) DO NOTHING RETURNING` (never lets Postgres raise a constraint error, so its log never echoes a Space name).
  3. Row returned: insert the Owner membership, count check done before the insert, return `201`.
  4. No row returned: `SELECT` the existing Space. Same `created_by` and same normalised name, currency, timezone gives `200` with the original. Anything else gives `409 conflict`, one identical body for "other user's id" and "different body".
  5. Replay is evaluated before the per-user limit (a user at 50 can still replay).
  Two concurrent identical requests: the second `ON CONFLICT` waits for the first commit, then selects it: one Space, one `201`, one `200`.
- Validation: name trimmed, 1 to 60 runes, at least one letter, number or mark (Unicode L, N, M), reject control, format (zero-width) and any space other than U+0020. Currency `MMK|USD` (default `MMK` when omitted, per 5.1.2). `id`, when present, must be a UUID v4. Unknown fields are rejected (strict binder). Timezone: see open decision 1.
- `memberCount` for a fresh Space is 1. Cycle 7 days and Sunday are server defaults and are not in the response.

### Step 4: invites
- `POST /v1/spaces/{id}/invites` (Owner or Editor): non-member `404`, Viewer `403 forbidden`. Token is 32 bytes from `crypto/rand` through an injected secret generator, base64url without padding (43 chars), stored as SHA-256 only, returned once as `token` and `link` (`zaywal://join/<token>`). Defaults: `expiresIn` 86400 s, range 60 to 604800, `maxUses` 1 to 20 or null. Creating a new invite does not touch older ones.
- `POST /v1/spaces/{id}/invites/{inviteId}/revoke` (Owner only): non-member `404`, member who is not Owner `403`, invite not in that Space `404 not_found`, already revoked answers `200 {}` (safe to retry).

### Step 5: preview and accept
Shared checks, in this order (token format is validated before anything touches the database):
1. Not 43 base64url chars: `400 validation_failed`.
2. Look up by `SHA-256(token)`. Unknown or revoked: the same `404 invite_invalid` body. The stored hash is also compared with `crypto/subtle.ConstantTimeCompare`.
3. Expired or `uses >= max_uses`: `410 invite_expired`.
4. Caller already an active member: preview and accept return `alreadyMember: true`, nothing consumed, nothing changed.
5. (accept only) lock the Space row `FOR UPDATE`, count active members: 20 gives `409 space_full`. Caller at the per-user Space limit gives `409 space_limit_reached`.
6. (accept only) in the same transaction `UPDATE invites SET uses = uses + 1 WHERE id = $1 AND revoked_at IS NULL AND expires_at > $now AND (max_uses IS NULL OR uses < max_uses)`, then insert the Editor membership. Zero rows updated means someone used the last slot first: `410 invite_expired`. A removed member gets a fresh row.
- Preview returns only `{ space: { name, memberCount }, expiresAt, alreadyMember }`. It never writes.
- Expiry is checked before `alreadyMember` (an expired link is dead for everyone). Open decision 2.

### Step 6: rate limits (Valkey, atomic Lua already in the Store)
| Scope | Limit | Subject |
|---|---|---|
| `space_create` | 20 per hour | user |
| `invite_create` | 30 per hour | user |
| `invite_join` (preview and accept share one budget) | 20 per 10 min | user |
| `invite_join_ip` | 60 per 10 min | client IP (existing trusted-proxy extractor) |
All env-configurable (`SPACES_RL_*`), defaults from the spec. Over the limit: `429 rate_limited` with `Retry-After` and `details.retryAfter`. Valkey down: `503 unavailable` on the five writes and previews, never skipped. Plain reads (`GET`) do not use Valkey, so a Valkey outage does not stop reading Spaces.
Config adds `SPACES_MAX_PER_USER=50` and `SPACES_DEFAULT_TIMEZONE=Asia/Yangon` (validated at startup with `time.LoadLocation`, fail fast).
The 20 member cap is a constant (5.1.5), not config.

## 3. Domain errors and mapping
New codes in the spaces domain, mapped to HTTP in one place (`adapter/http/errors.go`): `forbidden 403`, `not_found 404`, `invite_invalid 404`, `invite_expired 410`, `space_full 409`, `space_limit_reached 409`, `conflict 409`, `rate_limited 429`, `unavailable 503`, `validation_failed 400`. All already in the shared spec, no new code string. Messages never contain names, tokens or ids.
Logging: the existing request log line (id, route template, status, duration). Nothing else logs Space names or tokens. Route templates keep `{id}` placeholders, so ids and invite ids are not logged either.

## 4. Tests (standard `testing`, fakes plus injected clock and secret generator)
- Use case tests with in-memory fakes named by scenario: `TestS1_Create...` to `S11`, `TestO3_RetrySafety`, `TestO9_IdCollisionOtherUserAndOtherBody` (same body in both cases, asserted byte for byte).
- Integration tests (`-tags integration`, real Postgres): `TestS11a_ConcurrentIdenticalCreates` (20 goroutines, same id and body: one Space, one 201, nineteen 200, one membership), concurrent creates by one user cannot exceed the limit, concurrent accepts of a `maxUses=1` invite admit exactly one user, concurrent accepts into a Space with 19 members admit exactly one, migration up/down/up.
- Middleware tests M1 to M7 above. Name validation table test (Myanmar text, emoji, zero-width, NBSP, 60 and 61 runes).
- Rate limit tests S11 against the fake, and a Valkey integration test for the new scopes.

## 5. Proof of done
1. Real tails of `go build ./...`, `go vet ./...`, `gofmt -l .`, `go test ./...`, `make test-integration`, `make vuln` (reported as not run if `govulncheck` is missing).
2. Podman stack up, `make migrate-up` on a fresh volume, then curl over HTTPS (`--cacert`) for every endpoint: S1 to S11a, including a replayed create answering `200` with the same Space, `401` variants, `404` hiding, `429` with `Retry-After`, `503` with Valkey stopped and with Postgres stopped.
3. Log scan: no Space names, tokens or invite tokens in the API log.
4. `verifier` and `security-reviewer` agents (report only, 2 of the 5 allowed subagents). Findings fixed by the main session, not by them.
5. Then I ask you to point the iOS simulator at the server (`ZAYWAL_API_BASE_URL`). I will not read your inbox or logs for OTP codes.

## 6. Risks and flags
- **Per-request session lookup:** every protected call costs one indexed Postgres read. Fine at this size. If it becomes hot, cache "session active" in Valkey for 30 s (accepting up to 30 s of delay on revocation). Not now.
- **Single points of failure:** one Postgres and one Valkey, the same as auth. Spaces writes need both, Space reads need only Postgres. Production needs managed multi-AZ Postgres and replicated Valkey.
- **Cost traps:** none new. The per-user and per-IP limits bound abuse of Space creation and token guessing. Space name text counts as personal data: never log it, check Legal or the Data Protection lead before sharing real household data outside the team.
- **Vendor lock-in:** none new. Time, ids, secrets and limiter are ports.
- **Invite hijack:** a custom URL scheme can be claimed by another app. Mitigation is in the contract (a token alone grants nothing, join needs a signed-in user and a tap). Universal Links later.
- **Name length:** 60 is counted in Unicode code points. Myanmar text uses many combining marks, so a client that counts grapheme clusters may accept a name the server refuses. Clients should count code points too. I will note this in the hand-off.
- **Strict empty bodies:** `invites` create and `revoke` need a JSON body (`{}` is enough). An empty body is `400`, in line with "writes stay POST with a JSON body".
- **Branch:** handoff says branch from `develop`, the repo is on `feat/auth-phase-1` with `main` as main. I will not commit or create branches until you say so.

## 7. Open decisions (defaults chosen, tell me to change)
1. **Invalid timezone.** The spec table says `validation_failed`, the handoff says fall back to a server default. DEFAULT: fall back to `Asia/Yangon`. Reason: a queued offline create that is refused for a device timezone string we do not know would sit as Failed forever (offline spec 5), and the user cannot fix it. This needs a one-line doc change in `features/spaces/spec.md`. I will propose it and not edit the docs myself.
2. **Expired invite for an existing member.** CHANGED after review (see section 9): an active member always gets `alreadyMember: true`, even when the invite is expired or used up. Revoked and unknown stay `invite_invalid` for everyone.
3. **Limit counted on active memberships** (created or joined), and applied to both create and accept.
4. **Preview and accept share one rate budget** (stricter than counting them separately).
5. **Unknown id in the path is `404`** even when the id is not a UUID.

## 8. As built: departures from this plan
- **Ports.** The plan did not fix the shape of the storage port. The Store has an `InTx(fn)` with a `Tx` interface, so every rule (check order, limits, replay comparison) lives in the use case and is tested with an in-memory fake, while the adapter only runs SQL.
- **Space lock.** The app DB role has no UPDATE on `spaces` (plan section 2 step 2 grants SELECT and INSERT only), and `SELECT ... FOR UPDATE` needs UPDATE. The member cap is therefore serialised with `pg_advisory_xact_lock` on the Space id, not a row lock. The invite row does use `FOR UPDATE` (the app role has UPDATE on `invites`). Lock order is user, invite, Space.
- **Rate limit first.** Every Spaces write and preview counts against its limit before validation, so malformed requests burn budget too.
- **Revoke order.** Role is checked before the invite id shape, so a non-member never learns anything from a bad id.
- **`createdAt`** is returned with second precision (RFC 3339), so a replay is byte-identical to the first answer.
- **Auth error.** `domain.ErrAccessExpired` was added (code `token_expired`, 401) next to the refresh and verification variants.
- **Config.** `SPACES_*` variables are forwarded in `deploy/compose.yaml` and documented in `.env.example`. `time/tzdata` is imported in `cmd/api` (about 450 KB) so the Alpine image needs no tzdata package.
- **Scenario S4** (link while logged out) is a client behaviour. The server side of it (preview after sign-up) is the same call as S3 and has no separate test.

## 9. Findings to decide (found while building, not changed without you)
1. **Retry after the last use. APPLIED.** `alreadyMember` now wins over time expiry and used-up for active members (`valid`, then member check, then `live` in `AcceptInvite`, same order in `PreviewInvite`). Test: `TestS6_AlreadyMemberWinsOverExpiredAndUsedUp`. Still to do: one line in `features/spaces/spec.md` S6/S7 (proposed, docs not edited).
2. **Go toolchain.** `govulncheck` reports GO-2026-7052 (`net/http`) and GO-2026-7038 (`encoding/json`) in Go 1.27.4, fixed in 1.27.5. Not caused by this change. The dev image tag `golang:1.27-alpine` picks up the patch on the next rebuild, the local toolchain needs updating.
3. **Doc change to propose** (not made): `features/spaces/spec.md` says a bad timezone is `validation_failed`, the server falls back to `Asia/Yangon` (decision 1).

## 10. Review outcome (verifier and security-reviewer, report only)
- No Critical or High findings. Fixed after review: invisible-looking names (Hangul filler, braille blank, variation selectors, other default-ignorable characters; VS15 or VS16 after a symbol stays allowed for emoji), column-level UPDATE grants on `memberships` and `invites`, UUID shape check of `sub` and `sid` in `Verify`, IPv6 join limit keyed on the /64.
- Not fixed, by choice: no rate limit on `GET` routes, revoke and failed bearer auth (one primary-key read each, add before member list and expense endpoints); invites are never purged (spec'd, add a cleanup job later); a name made only of combining marks is allowed because the spec says "letter, number or mark"; emoji ZWJ sequences are refused as invisible (Cf).
- Not verified live: a clean-database migration up, down, up (dev database used), a two-user race for the 20th seat (integration test covers it), `TRUSTED_PROXY_CIDRS` and IPv6 clients, the Viewer role and removal (no API creates them yet).

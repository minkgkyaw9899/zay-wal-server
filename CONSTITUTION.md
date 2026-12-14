# ZayWal Server Constitution

Items marked **DEFAULT** are my recommendation and await the owner's approval. They are listed again in section 11.

## 1. Scope
This repo is the server only. iOS (`../ZayWalIOS`) and Android (`../ZayWalAndroid`) are separate repos and read-only here. Shared rules live in `../zaywal-docs` and win over anything in this file if they conflict. The server is the authority: clients preview, the server decides.

## 2. Product rules
- ZayWal is a ledger, not a wallet. No money moves in the system. Never present a balance as a bank-grade guarantee.
- Business rules come from `../zaywal-docs/BUSINESS_LOGIC.md`. Cite section numbers, do not restate them.

## 3. Stack (decided, do not re-ask)
Go, Echo v5, PostgreSQL 18, sqlx + pgx stdlib (plain SQL, no ORM), goose, Valkey (official `valkey-go`), `log/slog`. Approved extras: `golang.org/x/crypto` (argon2id), `go-playground/validator/v10`, `golang-jwt/jwt/v5`, `air` (dev only). `testify` is not approved: use the standard `testing` package. Any other dependency needs approval first, with a one-line reason.
Dev uses Podman (`podman compose`) and Alpine images.

## 4. Architecture
- One folder per feature: `internal/features/<feature>/{domain,usecase,port,adapter/*}`. Shared infrastructure in `internal/platform/*`. Wiring only in `cmd/api/main.go`.
- `domain` imports nothing from outside the feature. `usecase` depends on `port` interfaces only. Adapters implement ports. Nothing imports Echo, sqlx or Valkey except adapters and `platform`.
- Time, randomness and ids come through injected interfaces (`Clock`, secret generator), so tests are deterministic.
- Domain errors carry a stable code. Mapping to HTTP happens in one place per feature adapter and in `platform/httpx`.

## 5. API rules
- Contract: `../zaywal-docs/api/CONVENTIONS.md`. Every response uses the envelope (`success/data/meta` or `success/error/meta`), including 404, 405, 413, 415, panics and validation errors.
- `error.code` strings and their HTTP status are a stable contract. Never rename or repurpose one. Adding a code needs the docs contract updated first.
- `data` is always an object. Nothing returns 204. Create returns 201.
- Auth endpoints send `Cache-Control: no-store`, reject unknown JSON fields, limit the body to 1 MiB.
- Errors never contain personal data, stack traces, SQL or internal names. Unexpected errors are `500 internal_error`, detail goes to the log only.
- Base path `/v1`. Health endpoints `/healthz` and `/readyz` sit outside `/v1`.

## 6. Data rules
- Schema changes only through goose SQL migrations in `db/migrations`, run by `cmd/migrate`, never on the request path. Every migration has a working `Down`.
- No destructive migration (drop, truncate, type narrowing, data rewrite) without explicit owner approval.
- Primary keys are UUIDv7 from Postgres `uuidv7()`. Timestamps are `timestamptz`, UTC. Days are evaluated in the space timezone (later phases).
- Postgres holds durable state (users, sessions, refresh tokens). Valkey holds only data that may be lost safely, always with a TTL (OTP, attempts, cooldowns, counters, one-time tokens). Losing Valkey must never sign anyone out.
- The app DB user has DML on the tables it needs and nothing else. The migration user owns the schema.

## 7. Security and privacy
- Secure by design: parameterized queries, least privilege, TLS in transit, no hardcoded secrets, fail fast on bad config.
- TLS to Postgres and Valkey is configurable and required outside `APP_ENV=local`. Encryption at rest is a deployment concern (managed disk or database encryption), noted in each plan.
- Never disable TLS verification, bypass auth or hardcode credentials, even for local tests. Use a local CA.
- Passwords: argon2id. Refresh tokens: random, stored hashed, rotate on use, reuse revokes the family. OTP: stored as a keyed hash, single use, atomic attempt counting.
- No account enumeration: same body and similar timing for known and unknown emails where the spec says so.
- If Valkey or Postgres is down, return `503 unavailable`. Never skip a check.
- Logs never contain emails, passwords, codes, names or tokens. Log request id, route template, status, duration.
- Emails, names, attendance, money and locations are personal or regulated data. Use fake data (`demo@example.com`) in dev and tests. Check with Legal or the Data Protection lead before sharing real data outside the team.
- AWS (later): Terraform, multi-account. Every design flags single points of failure, cost traps and vendor lock-in.

## 8. Money rules (later phases, written now)
- Money is an `int64` of whole units. Never a float, never a string in the API.
- The server computes every share, balance and due. Clients only preview.
- Shares use largest-remainder allocation per BUSINESS_LOGIC 7.2: round each share down, give leftover units to the largest fractional remainders, ties by join date then member id. Shares sum exactly to the cost.
- Ledger invariants asserted in tests after every ledger operation: `sum of balances = F - AO`, `F >= 0`, `AO >= 0`.

## 9. How we work
- Process follows `../zaywal-docs/SDLC.md`: intent, spec, plan, diff and tests, review. Plan mode first, plan approved before code.
- Tests use `testing` only. Use cases are tested with in-memory fakes and an injected clock. Each acceptance scenario has a test whose name cites its number. **DEFAULT:** the clients have no tests, the server does because it is the authority.
- Done means: build, vet, fmt, tests pass with real output pasted, plus a manual run against the running stack for anything that touches HTTP.
- Review passes are in `REVIEW.md`. Money and permission code is always human-reviewed.
- Branches: work on a feature branch and open the PR into `develop`, never straight into `main`. `main` only receives PRs from `develop` (release). Base a new branch on the current `develop`, so the PR carries only its own commits. This applies to `zaywal-docs` too.
- Write plainly. No em dashes anywhere.

## 10. Open decisions
See section 11 and the plan's open decisions.

## 11. DEFAULT items to confirm
1. Server tests are required (clients have none).
2. Access token is HS256 with an env secret, not EdDSA.
3. OTP stored as HMAC-SHA256 keyed with a server secret (not argon2id), safe because attempts are capped at 5 and the code lives 120 s.
4. `registrationToken` and `resetToken` are single use, 10 minutes (from the spec).
5. Refresh token lifetime 30 days sliding, strict reuse detection with no grace window.
6. Request ids are random hex, client `X-Request-ID` accepted only if it matches a safe pattern.
7. Extra error codes `method_not_allowed` (405), `payload_too_large` (413), `unsupported_media_type` (415) need adding to CONVENTIONS.
8. Prod image is multi-stage Alpine, non-root.

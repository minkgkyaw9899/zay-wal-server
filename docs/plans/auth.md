# Plan: Auth (server)

Status: approved 2026-12-11, implemented. See section 13 for what changed while building.
Built from `zaywal-docs` commit `7d0166650b19692043a2f5ff066ad74e9b796934` (`features/auth/{intent,spec}.md`, `api/CONVENTIONS.md`, `handoff/SERVER_AUTH_PHASE_1.md`, BUSINESS_LOGIC 4, 13, 14).
Goal: iOS and Android switch from their fake repositories to this server. iOS `LiveAuthRepository` is the contract check: paths `v1/auth/...`, bodies, `user = {id, displayName, language}`, error `code` plus `details.{attemptsLeft,retryAfter}`.

## 1. Libraries (one-line reasons)
| Library | Reason |
|---|---|
| `labstack/echo/v5` v5.4.7 | Decided. Verified with `go doc`: handlers are `func(c *echo.Context) error`, error handler is `func(c *Context, err error)` |
| `jmoiron/sqlx` v1.4.0 + `jackc/pgx/v5` (stdlib) | Decided. pgx is the driver you named, sqlx is plain SQL scanning |
| `pressly/goose/v3` v3.30.2 | Decided. Used as a library from `cmd/migrate` with `embed.FS`, so no goose binary in images |
| `valkey-io/valkey-go` v1.0.80 | Decided. Lua scripts via `NewLuaScript`, TLS via `ClientOption.TLSConfig` |
| `golang.org/x/crypto` | argon2id password hashing |
| `go-playground/validator/v10` | Field validation producing `details.fields` |
| `golang-jwt/jwt/v5` | Access token |
| Stdlib only | `net/smtp` (Mailpit, later any SMTP), `text/template`, `crypto/*`, `log/slog`, `testing` |
No library outside your list is requested. Tools: `air` and `goose` CLI exist on this machine, `govulncheck` does not (see approvals).

## 2. Layout
```
cmd/api/main.go                 wiring, graceful shutdown
cmd/migrate/main.go             goose up|down|status, uses MIGRATE_DATABASE_URL
db/migrations/{embed.go,0001_users.sql,0002_sessions.sql}
internal/platform/
  config/      env parsing and validation, fail fast
  logger/      slog JSON, redaction-safe helpers
  httpx/       envelope, error mapping, middleware (request id, recover, body limit,
               security headers, no-store, request log), JSON binder (strict), validator glue
  postgres/    sqlx open, TLS, ping, error classification (unavailable vs internal)
  valkey/      client open, TLS, ping, Lua helper
  mailer/      Mailer interface, SMTP sender, async queue with retry
  clock/       Clock interface, system clock
  idgen/       request id generator
internal/features/auth/
  domain/      User, Session, Email, Password, Language, AuthError (code, details)
  port/        UserRepo, SessionRepo, OTPStore, VerificationTokenStore, RateLimiter,
               TokenIssuer, PasswordHasher, SecretGenerator, Mailer, Clock
  usecase/     StartRegistration, VerifyRegistration, CompleteRegistration, Login,
               StartPasswordReset, VerifyPasswordReset, ResetPassword, Refresh, Logout
  adapter/http/      handlers, DTOs, routes, domain error to status mapping
  adapter/postgres/  UserRepo, SessionRepo (sqlx, positional args)
  adapter/valkey/    OTPStore, VerificationTokenStore, RateLimiter (Lua)
  adapter/mail/      email templates (en, my, vi), each a styled HTML part plus plain text fallback (multipart/alternative, no remote images), and Mailer wrapper
  adapter/crypto/    argon2id hasher, JWT issuer, HMAC, crypto/rand generator
deploy/{Containerfile.dev,Containerfile,compose.yaml,postgres/init/01-roles.sh}
scripts/dev-tls.sh
.env.example
```
Adjustments to your sketch, with reasons: ports added `VerificationTokenStore` (registration and reset tokens have a different lifecycle than OTP), `PasswordHasher` and `SecretGenerator` (so tests never run real argon2 or random). `adapter/crypto` holds hasher, JWT and random because they share no I/O. `cmd/migrate` is a second binary so the API image and runtime never need DDL credentials.

## 3. Endpoints (all `POST /v1/auth/...`, body strict JSON)
| Path | Success | Notes |
|---|---|---|
| `register/start` | 200 `{expiresIn, resendAfter}` | identical for known and unknown email |
| `register/verify` | 200 `{registrationToken}` | |
| `register/complete` | 201 `{accessToken, refreshToken, expiresIn, user}` | validate body first, then consume token, then create user, `409 conflict` if the email got taken |
| `login` | 200 same session body | unknown email still runs argon2id against a dummy hash |
| `password/forgot` | 200 `{expiresIn, resendAfter}` | identical for known and unknown |
| `password/verify` | 200 `{resetToken}` | |
| `password/reset` | 200 `{}` | one transaction: set hash, revoke all sessions |
| `token/refresh` | 200 session body | rotation, reuse revokes the family |
| `logout` | 200 `{}` | revokes that session family, same reply for unknown token |
| `GET /healthz`, `GET /readyz` | 200 `{status}` | readyz pings Postgres and Valkey, 503 envelope on failure |

Error codes used (all in CONVENTIONS except where marked): `validation_failed`, `weak_password`, `otp_expired`(410), `otp_invalid`(422, `attemptsLeft`), `otp_locked`(422), `rate_limited`(429, `Retry-After` and `retryAfter`), `invalid_credentials`(401), `token_invalid`(401), `token_expired`, `conflict`(409), `not_found`, `unavailable`(503), `internal_error`(500). **New, need CONVENTIONS update:** `method_not_allowed`(405), `payload_too_large`(413), `unsupported_media_type`(415).
`token_expired`: CONVENTIONS lists it under both 401 and 410. DEFAULT: refresh token expired gives 401 `token_expired`. Registration or reset token missing, expired or already used gives 410 `token_expired` (Valkey TTL cannot tell them apart). iOS maps both codes to its signed-out state either way.

## 4. Core flows
**OTP issue (register/start, password/forgot).** Normalize email (trim, lowercase, max 254, validator `email`). Rate limit (per email and per IP). One Lua script `issue`: if the cooldown key exists, return `rate_limited` with remaining seconds, else set the OTP record (HMAC hash, attempts 0, TTL `AUTH_OTP_TTL`) and the cooldown key (`AUTH_OTP_RESEND_AFTER`). A new code overwrites the old one, so the old one stops working. Enumeration safety: the record is **always** stored. If the email should not receive a code (known email at register, unknown email at forgot), a **decoy hash** that can never match is stored, so verify behaves identically (`otp_invalid` with the same `attemptsLeft`) in all cases. Known email at register enqueues the "you already have an account" email. Unknown email at forgot sends nothing. Email send is async, so SMTP latency never shows in timing.
**OTP verify.** One Lua script: missing key gives `expired`; attempts at the max gives `locked`; hash match deletes the key and returns `ok`; mismatch does `HINCRBY attempts` and returns `invalid` with `attemptsLeft` or `locked` at 5. Keys use `HMAC(AUTH_HMAC_SECRET, "otp:purpose:email")`, so Valkey holds no raw emails. On `ok`, mint a 32-byte random token, store its SHA-256 as a Valkey key (TTL 10 min) holding the email.
**Token consume.** `GETDEL` is atomic and single use. A failure after consuming (DB down) burns the token and the user restarts the flow, accepted trade-off.
**Passwords.** Min 8 runes (`weak_password`), max 128 bytes (`validation_failed`), argon2id (m=64 MiB, t=3, p=2, 16-byte salt, DEFAULT, tune to the host). Hash stored in PHC string format.
**Sessions.** Tables below. Refresh token is 32 random bytes (base64url), only SHA-256 stored. Rotation is one transaction: `UPDATE refresh_tokens SET used_at = now() WHERE token_hash = $1 AND used_at IS NULL AND expires_at > now() AND session not revoked RETURNING ...`. Zero rows then classify: used token means **reuse**, so revoke the whole session family and return 401 `token_invalid`; unknown or revoked is `token_invalid`; expired is `token_expired`. Access token is HS256 JWT, 15 min, claims `sub`, `sid`, `iat`, `exp`, `iss`. No route in this phase verifies it, so the verify function exists and is tested, the auth middleware lands with the first protected feature.
**Client IP.** `echo.Context.RealIP` with `IPExtractor` set only from `TRUSTED_PROXY_CIDRS` (empty by default means RemoteAddr). Never trust `X-Forwarded-For` blindly.

### Rate limits (DEFAULT, all configurable, fixed window, Lua `INCR` plus `EXPIRE` on first hit, fail closed)
| Endpoint group | Per email | Per IP |
|---|---|---|
| register/start, password/forgot (codes sent) | 5 per hour (plus the 60 s cooldown) | 20 per hour |
| register/verify, password/verify | 15 per 10 min | 40 per 10 min |
| login | 10 per 15 min | 60 per 15 min |
| register/complete, password/reset, token/refresh, logout | none | 60 per 10 min |
Why per-email hourly cap: without it an attacker can lock, resend every 60 s and get 5 guesses per minute at one email.

## 5. Migrations (goose, SQL, embedded)
`0001_users.sql`: `users(id uuid pk default uuidv7(), email text not null unique check (email = lower(email)), display_name text not null check (char_length between 1 and 80), language text not null check in ('my','en','vi'), password_hash text not null, password_changed_at, created_at, updated_at timestamptz default now())`.
`0002_sessions.sql`: `sessions(id uuid pk default uuidv7(), user_id fk, created_at, revoked_at null, revoke_reason null check in ('logout','reuse_detected','password_reset'))`; `refresh_tokens(id uuid pk default uuidv7(), session_id fk on delete cascade, token_hash bytea not null unique check (octet_length = 32), created_at, expires_at, used_at null)`; index on `sessions(user_id) where revoked_at is null`.
Each migration ends with explicit `GRANT` of only the DML the app needs to `zaywal_app` (users: SELECT, INSERT, UPDATE. sessions and refresh_tokens: SELECT, INSERT, UPDATE). No DELETE yet. Roles come from `deploy/postgres/init/01-roles.sh` (runs once on a fresh volume): `zaywal_migrator` owns the database and schema, `zaywal_app` has no CREATE. All additive, no destructive migration.

## 6. Config (environment only, validated at startup)
`APP_ENV` (local|staging|production), `HTTP_ADDR`, `HTTP_TLS_CERT_FILE`, `HTTP_TLS_KEY_FILE`, `TRUSTED_PROXY_CIDRS`, `DATABASE_URL` (app user), `MIGRATE_DATABASE_URL` (migrator, used only by `cmd/migrate`), `POSTGRES_SSLMODE`, `POSTGRES_SSLROOTCERT`, `VALKEY_ADDR`, `VALKEY_USERNAME`, `VALKEY_PASSWORD`, `VALKEY_TLS`, `VALKEY_CA_FILE`, `SMTP_HOST`, `SMTP_PORT`, `SMTP_USERNAME`, `SMTP_PASSWORD`, `SMTP_TLS_MODE` (none|starttls|tls), `SMTP_FROM`, `AUTH_JWT_SECRET` (min 32 bytes), `AUTH_HMAC_SECRET` (min 32 bytes), `AUTH_OTP_TTL=120s`, `AUTH_OTP_RESEND_AFTER=60s`, `AUTH_ACCESS_TTL=15m`, `AUTH_REFRESH_TTL=720h`, `AUTH_VERIFICATION_TOKEN_TTL=10m`, rate limit knobs.
Startup refuses to run if: a secret is missing, short or equals an `.env.example` placeholder; or outside `APP_ENV=local` any of Postgres sslmode, `VALKEY_TLS`, `SMTP_TLS_MODE`, HTTP TLS is off. Secrets are redacted in any config print (config has no `String()` that prints values).

## 7. Containers and local HTTPS
- `compose.yaml` (works with `podman compose`): `postgres` (postgres:18-alpine), `valkey` (valkey Alpine image, `requirepass`), `mailpit`, `migrate` (one-shot, migrator creds), `api` (air). Postgres and Valkey are **not published** at all. Published ports bind `127.0.0.1` only: API `8443`, Mailpit UI `8025`. Mailpit SMTP stays on the compose network. All images run non-root (`user:` set, dev image creates uid 10001), read-only root fs where air allows.
- `Containerfile.dev`: Alpine Go image, installs `air`, non-root, Go caches on a named volume. `Containerfile`: multi-stage, `CGO_ENABLED=0`, final `alpine` with CA certs, non-root, contains `api` and `migrate` only.
- **Local HTTPS (answer to the handoff question):** the server terminates TLS itself in dev. `make tls-dev` runs `scripts/dev-tls.sh` (openssl, `mkcert` is not installed) to make a local CA and a server cert for `localhost`, `127.0.0.1`, `::1`, `10.0.2.2` under git-ignored `.local/tls`. Base URL for clients: `https://localhost:8443` (iOS simulator), `https://10.0.2.2:8443` (Android emulator). iOS simulator trusts the CA with `xcrun simctl keychain booted add-root-cert .local/tls/ca.pem`. Android debug builds trust it through a debug-only `network-security-config` (client change, not mine to make). Nobody allows cleartext and nothing uses `-k`. Physical devices need a LAN bind and a cert with the LAN IP, out of scope for now.

## 8. Order of work
1. Platform: config, logger, idgen, clock, httpx (envelope, strict binder, middleware). **Prove first** that Echo v5 routes 404, 405 and body-limit errors through the custom error handler and that `Pre` middleware runs for them. Envelope tests.
2. Migrations, `cmd/migrate`, roles init, compose with postgres. Verify up, down, up on a fresh Postgres 18.
3. Auth domain and ports. Use case tests first (fakes plus fake clock), then use cases. Tests named by scenario (A1 to A8).
4. Adapters: crypto, valkey (Lua), postgres, mail. Integration tests (`-tags integration`) for the Lua scripts and refresh rotation against the real stack.
5. HTTP adapter and `cmd/api` wiring. Dev TLS script, Containerfiles, `.env.example`.
6. Full manual run (section 10), log scan, `verifier` and `security-reviewer` agents, fix findings.
7. Hand-off guide for the clients.

## 9. Risks and flags
- **Single points of failure:** Valkey (auth fails closed with 503; production needs a replicated or managed Valkey with failover), SMTP provider (retry with backoff 3 times, failures logged without the address), the in-process mail queue (lost on crash, user can resend; production should use a managed provider with an outbox or queue), one Postgres (managed with multi-AZ in production).
- **Cost traps:** always-on managed Postgres and Valkey (start small), email per OTP (the hourly caps also bound cost), NAT egress to the email provider.
- **Vendor lock-in:** email, clock, cache and hasher are behind ports. Valkey is Redis-protocol compatible. Do not pick a cloud-only email SDK without a `Mailer` adapter.
- **Enumeration:** closed by decoy records and async mail. Residual: argon2id on login timing is equalized with a dummy hash, verified by measurement not proof.
- **Rootless Podman source IP:** published ports may hide the real client IP, which would make per-IP limits behave as one global bucket in dev. I will measure it and report.
- **Strict reuse detection:** a client that retries a refresh after losing the response will sign itself out. DEFAULT is strict (matches A8). A short grace window is the alternative, open decision.
- **Encryption at rest:** deployment concern. Production needs encrypted managed disks or database storage, Terraform, multi-account. Not built now.
- **Translations:** `my` and `vi` email text needs a native-speaker review before real users.
- **Real data:** emails are personal data. Dev and tests use fake emails only. Check with Legal or the Data Protection lead before sharing real data outside the team.

## 10. Proof (what "done" means)
1. `go build ./...`, `go vet ./...`, `gofmt -l .` print nothing. `go test ./...` pass count reported. `govulncheck` if approved and installed, otherwise reported as not run.
2. Unit tests (standard `testing`, fakes, fake clock): A2 expiry at exactly 120 s, single use, A3 five-attempt lock, A4 cooldown, refresh rotation, A8 reuse revokes the family, A6 reset revokes all, A5/A7 enumeration-safe (same responses and same port-call sequence for known and unknown).
3. Podman: stack up, goose up, down, up on fresh Postgres 18.
4. curl against the container over HTTPS (`--cacert`), every endpoint, A1 to A8, a **real 2-minute wait** for expiry and the real 60 s cooldown, OTPs read from the Mailpit API.
5. Envelope proven on success, validation error, 401, 404, 405, 413, 429 and a forced panic (test-only hook compiled under a build tag, not in the release binary).
6. Concurrency check: 20 parallel wrong guesses count at most 5 attempts.
7. Stop Valkey then Postgres: `503 unavailable` envelope, no skipped check.
8. Log scan: no test email, password, OTP or token anywhere in `make logs`.
9. `verifier` and `security-reviewer` agents run and their findings handled (2 of 5 subagents used).

## 11. Approvals needed from you
1. Update `../zaywal-docs/api/CONVENTIONS.md` with `method_not_allowed`, `payload_too_large`, `unsupported_media_type`, and the `token_expired` 401 versus 410 rule above. I will not touch the docs repo until you say yes.
2. Install `govulncheck` (`go install golang.org/x/vuln/cmd/govulncheck@latest`, a Go team dev tool, not a project dependency). Org policy asks for SCA.
3. Start the stopped Podman machine (`podman machine start`) and pull the container images listed in section 7.
4. `git init` (not done, there is no repository).

## 12. Open decisions (all DEFAULT, tell me to change)
HS256 versus EdDSA for the access token. Refresh lifetime 30 days sliding with no absolute session cap. Strict reuse detection with no grace window. Rate limit numbers in section 4. argon2id parameters. Purge job for expired refresh tokens deferred (table grows slowly, app user has no DELETE until it is built). Plain-text emails only. Request ids as random hex.

## 13. As built: departures from this plan
- **Postgres adapter** is two types, `Users` and `Sessions`, because both ports have a `Create` method.
- **Mailer port** returns nothing (best effort, async). Enqueue failures are logged without addresses.
- **Email provider (Resend).** Used through its SMTP endpoint (`smtp.resend.com:465`, implicit TLS, user `resend`, password is a sending-only API key named `zaywal-server-dev`). No new Go library. Dev default stays Mailpit. `SMTP_RECIPIENT_ALLOWLIST` limits recipients while a real provider is configured. Sender is `onboarding@resend.dev` until a domain is verified (a subdomain such as `mail.<domain>` is recommended). The key lives only in `.env` (git-ignored). Not tested against Resend itself (no key yet): the TLS plus AUTH path is tested against a local TLS SMTP server.
- **Duplicate email** uses `INSERT ... ON CONFLICT DO NOTHING`, and Postgres runs with `log_error_verbosity=terse`. Reason: a constraint violation makes Postgres write the email into its own log (found by the log scan).
- **Added** `make env` (random secrets into `.env`), `make migrate-status`, `make migrate-reset`, `cmd/migrate reset-down`, `/healthz`, `/readyz`, dev-only `panichook` build tag (route `/v1/_test/panic`), air polling (file events do not cross the macOS bind mount).
- **Integration tests** (`-tags integration`, run in the stack): Valkey scripts (atomic attempts, cooldown, single-use token, rate window) and Postgres (rotation race, reuse, expiry, logout, reset).
- **Verification tokens** keep the email in Valkey for 10 minutes (needed to create the user). Valkey must be treated as holding personal data briefly.
- **Not built:** purge of expired refresh tokens (app user has no DELETE), auth middleware for access tokens (verify function exists in `adapter/crypto/jwt.go`).
- **Known gap:** `govulncheck` reports GO-2026-7038 (encoding/json) and GO-2026-7052 (net/http http2) in Go 1.27.4. Fixed in Go 1.27.5, not yet in the `golang:1.27-alpine` image. Bump the toolchain and re-run when it ships.

## 14. Review outcomes (verifier and security-reviewer, round 1)
Verifier: no failures, A1 to A8 pass with real waits. Security reviewer: no Critical or High.

Fixed after the review, each with a failing test first and a live check on the running stack:
- **M4** the dev API container could read `.env` and the CA key and held DDL credentials. Compose mounts only source and the server cert and key, and the API has no `MIGRATE_DATABASE_URL`.
- **M1** the hourly send cap counted requests the resend cooldown refused, so anyone could lock an email out. Now: per-IP budget, then the cooldown (refusals cost nothing more), then a tight budget per (email, IP) of 5 per hour, then a per-email ceiling of 30 per hour. Live: 1 real send plus 10 cooldown refusals leaves the (email, IP) counter at 1.
- **M2** 10 wrong passwords locked the real owner out for 15 minutes. Now the tight budget is per (email, IP) (10 per 15 minutes) with a per-email ceiling of 50. Unit tests prove an attacker IP cannot block the owner from another IP and that the ceiling still bounds distributed guessing.
- **M3** unbounded concurrent argon2id. Now a semaphore (`AUTH_ARGON2_CONCURRENCY`, default 4, 64 MiB each) with a 2 s wait, then `503 unavailable` (fail closed, the check is never skipped), plus `mem_limit: 1g`. Live: 40 parallel logins gave 35 normal 401 and 5 fast 503, max 2.3 s (before: all 40 slow, up to 18 s).
- **L2** Echo no longer trusts loopback, link-local or private ranges for `X-Forwarded-For` unless listed in `TRUSTED_PROXY_CIDRS`.
- **L4** duplicate JSON keys are rejected (`400 validation_failed`), case-insensitive, at any depth.
- **L5** emails are strict ASCII: no domain literals, quoted local parts, non-ASCII, dot rules, label rules, 64 character local part.
- **L6** display names reject control, line and paragraph separators, private-use and bidirectional or invisible controls.
- **L7** `AUTH_JWT_SECRET` and `AUTH_HMAC_SECRET` must differ and placeholder text anywhere in a secret is refused. The argon2 verifier refuses stored parameters above twice our own.
- **L9** 405 sends `Allow`. Mailpit pinned to `v1.34.1`. `cap_drop: ALL` and `no-new-privileges` on every container.
- **Found while verifying:** the two new limits were not copied into the use case in `main.go`, so they were silently off. Fixed, and `usecase.New` now panics at startup if any rate rule is unset (test `TestNewRefusesAnUnsetRateLimitRule`).

### Round 2 (security re-review, then fixes)
Found by the second review and fixed, each with a test and a live check:
- **M-A** the per-email verify limit let one IP block an email's verification. Now per (email, IP) 8 per 10 min plus a per-email ceiling of 40. Live: the 9th attempt from one IP is 429, and a unit test proves another IP is unaffected. (Five wrong codes still lock a code by design, A3, and Resend recovers.)
- **M-B** a busy hasher burned the single-use token because it was consumed before hashing. Now hash first, consume second (tests for register and reset).
- **M-C** the cooldown read raced with the budget counters (6 parallel requests drained the hourly budget, `Retry-After` about 3473 s). Now all three send budgets are peeked read-only, `OTP.Issue` claims the cooldown atomically, and counters are charged only after a code was really issued. Live: 6 parallel requests give 1 sent mail, counters 1/1/1, follow-up `Retry-After` 60 s.
- **L-3** duplicate keys now fold like `encoding/json` (simple case folding), so `pa\u017Fsword` and the Kelvin sign are caught.
- **L-4** display names: all Cf characters, fillers, noncharacters and blank-only names are refused, zero width space is allowed only between visible characters (Burmese), at least one letter, number or mark. NFC normalisation is not done (needs `golang.org/x/text`, not approved).
- **L-5** `OPTIONS` answers `405 method_not_allowed` in the envelope with `Allow` (no bare 204).
- **L-6** compose now forwards `AUTH_ARGON2_CONCURRENCY`, `AUTH_RL_*` and `TRUSTED_PROXY_CIDRS`. Concurrency is capped at 8.
- **L-7** stored argon2 parameters have fixed absolute ceilings (256 MiB, t 10, p 8), so lowering the tuning later cannot lock users out.
- **Found while verifying live:** the new `Peek` used a plain `GET`, and `valkey-go` retries read-only commands until the deadline, so with Valkey down `register/start` and `password/forgot` hung 30 s and reset the stream. `Peek` is now a Lua script. Live, timed: every endpoint answers `503 unavailable` in under 50 ms with Valkey down and with Postgres down, and recovers. Keep this as a manual check for every new Valkey call (a Go test cannot stop the server).
- The verifier also fixed 7 imprecise statements in the mobile guide (health envelope, send_ip counting, verify and token limits, the already-registered email, field codes, 503 meaning, token burn).

Open decisions from round 2: IPv6 clients get one bucket per address, so per-IP limits could aggregate on /64 (L-1). A global in-flight login cap and `Retry-After` on the hasher 503 (L-2). `%` in the local part of an email is accepted (L-8). Multi-hop proxies need every hop in `TRUSTED_PROXY_CIDRS` (L-9). Argon2 cost is paid even for unknown tokens at `register/complete` (bounded by the 60 per 10 min per IP limit).

Still open:
- L3 Valkey uses the default user (ACL user for production). L8 strict refresh reuse with no grace (decision, see CONSTITUTION 11 item 5). L10 Lua compare is not constant-time (not exploitable).
- Per-IP limits are one global bucket in rootless Podman dev (every request arrives from the gateway IP). `AUTH_RL_SEND_IP` counts requests the cooldown refuses, so one IP is capped at 20 code requests per hour.
- Access tokens stay valid up to 15 minutes after revocation until the auth middleware exists.
- govulncheck: GO-2026-7038 and GO-2026-7052 in the Go 1.27.4 standard library, fixed in 1.27.5 (not in the image yet).

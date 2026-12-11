# ZayWal Server (agent rules, tool-neutral)

Backend for ZayWal, a shared-household expense ledger. It is not a wallet: no money moves through the system. Server only. Do not copy these files to the iOS or Android repos.

## Stack
Go 1.27, Echo v5 (`github.com/labstack/echo/v5`, handlers take `*echo.Context`), PostgreSQL 18, sqlx + pgx stdlib (plain SQL, no ORM), goose (embedded SQL migrations), Valkey (`valkey-go`), `log/slog`. Dev runs on Podman with Alpine images, `air` hot reload, Mailpit. Clean architecture, one folder per feature.

## Commands (run from repo root)
- `make up` / `make down` / `make logs`: dev stack (api, postgres, valkey, mailpit)
- `make migrate-up` / `make migrate-down`: goose, separate migration DB user
- `make build` / `make vet` / `make fmt` / `make test` / `make vuln`
- `make test-integration`: runs inside the dev stack against real Postgres and Valkey
- Healthy build: `go build ./...` and `go vet ./...` print nothing, `gofmt -l .` prints nothing.

## Layout
- `cmd/api` wiring only. `cmd/migrate` runs goose.
- `internal/platform/*` shared infrastructure (config, logger, httpx, postgres, valkey, mailer, clock, idgen)
- `internal/features/<feature>/{domain,usecase,port,adapter/*}`
- `db/migrations` goose SQL. `deploy/` compose and Containerfiles.
- Dependency rule: `domain` and `usecase` never import Echo, sqlx, Valkey or any adapter.

## Security (non-negotiable)
- Parameterized SQL only. No string-built queries.
- Config from environment only, validated at startup, fail fast. No secrets in code, images or git. `.env` is ignored, `.env.example` has fake values.
- Never disable TLS verification, bypass auth or hardcode credentials, not even for a test. Use a local CA instead.
- Never log emails, passwords, OTP codes, names or tokens. Log request id, route, status, duration.
- OTP attempts and rate limits are atomic in Valkey (Lua). If Valkey or Postgres is down, answer `503 unavailable`. Never skip a check.
- The app DB user cannot run DDL. A separate migration user does.
- Real user data is regulated. Use fake emails (`demo@example.com`). Ask Legal or the Data Protection lead before sharing real data outside the team.

## Things agents get wrong here
- Echo v4 habits: v5 handlers are `func(c *echo.Context) error`, import path ends `/v5`.
- Returning a bare error shape. Every response uses the envelope from `../zaywal-docs/api/CONVENTIONS.md`, including 404, 405, 413, panics.
- Different bodies or timing for known and unknown emails.
- Read-then-write on OTP attempts or counters. Use one Lua script.
- Money as float. It is an `int64` of whole units (later phases).
- Running migrations on the request path.
- Em dashes in any text. Use commas, colons or parentheses.
- Letting Postgres raise a constraint error on user data: its log echoes the row (emails). Use `ON CONFLICT DO NOTHING`.
- Echo v5 `StartTLS` with an absolute cert path fails (fs.FS). Pass the file bytes.
- Per-email and per-IP limits make repeated manual curl tests return 429 and null tokens. Check each status before using a variable from a reply.
- Bind-mounted source on macOS does not deliver file events: air needs `poll = true`.

## Shared docs (read-only here, pull before planning)
`../zaywal-docs/`: `BUSINESS_LOGIC.md`, `SDLC.md`, `api/CONVENTIONS.md`, `features/<slug>/{intent,spec}.md`, `handoff/`. Edit them only when the contract must change, and tell the owner first. Clients (`../ZayWalIOS`, `../ZayWalAndroid`) are read-only for the server.

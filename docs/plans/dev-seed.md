# Plan: dev seed data and agent-readable Mailpit (server)

Status: approved by the owner with all defaults, implemented, awaiting review.
Built from `zaywal-docs` commit `74b38ad96c2e02e07864a57e29c84961cb267713` (local HEAD, not pulled). Read: `handoff/MOBILE_AUTH_API_INTEGRATION.md`, `handoff/MOBILE_SPACES_API_INTEGRATION.md`, `docs/run-guide.md`, `db/migrations/0001..0003`.

Why: the iOS agent was stuck on Welcome because it had no account and could not read the OTP email. Two fixes: (A) fixed fake accounts and spaces so mobile can sign in with a password (login has no OTP), (B) a documented, scripted way for any agent to read the OTP from Mailpit when it must test registration.

## 1. Decision summary (recommended defaults)
1. **Seed command `cmd/seed`**, run by `make seed`. Plain Go, reuses `Argon2id` hasher and the same SQL shapes. Idempotent: fixed emails and fixed space UUIDs, `ON CONFLICT DO NOTHING`, safe to run twice.
   - Alternative: a SQL file. Rejected: cannot produce an argon2id hash, would hardcode a hash in git.
   - Alternative: call the public API to register. Rejected: slow, hits rate limits, needs OTP.
2. **Mailpit helper `scripts/mail-code.sh <email>`** and `make mail-code EMAIL=...`: queries the Mailpit REST API (`http://127.0.0.1:8025/api/v1`) and prints the newest 6 digit code for that recipient. Mailpit stays the default mail sink (already is).
3. **Handoff doc** `../zaywal-docs/handoff/DEV_SEED_DATA.md` for iOS and Android: accounts, password, spaces, invite recipe, how to read an OTP. Needs your OK to edit the shared docs (per AGENTS.md).

## 2. Safety rules (non-negotiable)
- `cmd/seed` refuses to run unless `APP_ENV=local`. Not built into the prod image (Containerfile prod target copies only `api` and `migrate`).
- Fake data only: `*@example.com`. One shared dev password read from env `SEED_PASSWORD` (default in `.env.example` is a fake value such as `Demo-Pass-1234`). It is a dev-only credential, never reused anywhere. The hash is computed at run time, nothing hashed is committed.
- Never logs emails, names, passwords. Prints counts only.
- Uses the app DB user (it has the INSERT it needs). No DDL, no migration user.
- Seed is not on the request path and not run by `make up`.

## 3. Seed content
Users (language, role in seed):
| Email | Display name | Lang |
|---|---|---|
| `demo@example.com` | Demo Owner | en |
| `aye@example.com` | Aye Aye | my |
| `minh@example.com` | Minh | vi |
| `viewer@example.com` | Viewer Vic | en |
| `empty@example.com` | New User | en (no spaces, tests the empty state) |

Spaces (fixed UUID v4 ids so clients can assert on them):
| Space | Owner | Members (role) | Note |
|---|---|---|---|
| Our House (MMK, Asia/Yangon) | demo | aye (editor), viewer (viewer), minh (editor) | main happy path |
| Trip to Hanoi (USD, Asia/Ho_Chi_Minh) | minh | demo (editor) | demo is not owner |
| Solo (MMK) | aye | none | memberCount 1 |

Every membership `is_collector=false` except each owner (5.1.3). Invites are NOT seeded (token shown once, hash only): the handoff gives the curl recipe to mint one as demo.

## 4. Work order (tests first, per CONSTITUTION 9)
1. `internal/devseed` (or `cmd/seed` internal funcs): `Plan()` returns users and spaces as data; `Run(ctx, db, hasher, clock)` inserts. Unit test the data (`TestD1_SeedEmailsAreExampleCom`, `D2_OneOwnerPerSpace`, `D3_FixedIdsAreUUIDv4`). Integration test (build tag `integration`): run twice, row counts equal, login works for `demo@example.com` through the real hasher (`TestD4_SeedTwiceIsIdempotent`, `D5_RefusesOutsideLocal`).
2. `cmd/seed/main.go`: wiring only, loads config, checks `APP_ENV=local`, calls `Run`.
3. `Makefile`: `seed` (runs inside the stack like `migrate`, new compose service `seed` under the `tools` profile) and `mail-code`.
4. `scripts/mail-code.sh`: `curl` + `jq` against Mailpit, argument passed as a URL-encoded query, exits non-zero with a clear message if no mail yet. No secrets involved (Mailpit UI is unauthenticated, bound to 127.0.0.1 only).
5. `docs/run-guide.md`: new section "Seed data and reading codes".
6. `.env.example`: `SEED_PASSWORD` fake value. `compose.yaml`: `seed` service, same env as `migrate` but app DB user.
7. Handoff doc in `../zaywal-docs/handoff/` (written as an untracked file: zaywal-docs has other uncommitted work on another branch, so no branch was switched).

## 5. Risks and flags
- **Security:** a known shared password exists on every dev DB. Mitigated by the `APP_ENV=local` gate, fake emails, and LAN mode warning in the run guide (LAN exposes these accounts to the Wi-Fi). Do not run seed against a shared or staging DB.
- **Privacy:** none of the data is real. If someone points seed at real DB the gate stops it.
- **Rate limits:** per-email and per-IP limits still apply to login. The handoff should say a 429 means wait, not a seed bug.
- **Cost / SPOF / lock-in:** none (local dev only).
- Mailpit stays unauthenticated on 127.0.0.1. Agents on the same Mac can read every dev mail: acceptable because only fake data goes in.

## 6. Not run / out of scope
Not building: seeding expenses or balances (no such feature yet), a reset command (`make migrate-reset` then `make migrate-up` then `make seed` already does it), Android-specific notes beyond the shared handoff.

## 7. Open decisions
1. Shared dev password value (default `Demo-Pass-1234`)? 
2. OK to add `jq` as a host requirement for `mail-code.sh`, or use `python3 -c` instead?
3. OK to edit `../zaywal-docs` (new handoff file on a feature branch off `develop`)?

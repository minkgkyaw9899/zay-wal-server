# Review passes (from SDLC 3.5)

Run all three on every change. "Important" means it breaks behaviour, leaks data or breaches policy. Style is a nit. The agent that wrote the code never approves it.

## 1. Bugs
- Does each endpoint match `../zaywal-docs/features/<feature>/spec.md` (paths, bodies, status, error codes)?
- Races: any read-then-write on OTP attempts, counters, refresh rotation or token consumption?
- Error paths: Postgres or Valkey down gives `503 unavailable`, not a skipped check and not a 500 with detail.
- Every response, including 404, 405, 413 and panics, uses the envelope with `requestId`.
- Context cancellation, timeouts, goroutine leaks (mail queue drains on shutdown).
- Migrations: `Down` works, up then down then up is clean.
- Tests cite scenario numbers and fail without the fix.

## 2. Security
- SQL is parameterized. No string-built queries.
- No secrets, real emails or real data in code, tests, fixtures, logs or images.
- No emails, passwords, OTP codes, names or tokens in logs or error bodies.
- No account enumeration: same body and similar timing for known and unknown emails.
- OTP: hashed, single use, 5 attempts then locked, new code invalidates the old, atomic in Valkey.
- Refresh: hashed, rotates, reuse revokes the family, password reset revokes all sessions.
- Rate limits on every OTP and login endpoint, per email and per IP, fail closed.
- TLS verification never disabled. App DB user has no DDL. Containers run non-root. Postgres and Valkey ports are not published beyond localhost.
- New dependencies were approved and `govulncheck` is clean (or the gap is stated).

## 3. Compliance
- Matches `spec.md`, `docs/plans/<feature>.md` and `../zaywal-docs/BUSINESS_LOGIC.md` (sections 4, 13, 14 for auth).
- Matches `../zaywal-docs/api/CONVENTIONS.md`. Error codes and statuses unchanged unless the contract was updated first.
- Personal data handling follows the constitution (fake data, nothing logged, Legal or Data Protection lead before sharing real data).
- Business-rule changes also changed `BUSINESS_LOGIC.md` and its change log.
- Definition of done in `../zaywal-docs/SDLC.md` section 6 is met, with real output pasted.

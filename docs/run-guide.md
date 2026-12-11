# Run guide (local dev, for server and client developers)

Fake data only. Real emails are personal data: check with Legal or the Data Protection lead before sharing real data outside the team.

## 1. Start
```
make env         # once: creates .env with random secrets (git-ignored)
make tls-dev     # once: local CA and server certificate in .local/tls
podman machine start   # if the Podman VM is stopped
make up          # api, postgres 18, valkey, mailpit
make migrate-up  # goose, separate migration DB user
```
Check: `curl --cacert .local/tls/ca.pem https://localhost:8443/readyz` returns `{"success":true,...}`.
Logs: `make logs`. Stop: `make down`. Mailpit (read OTP emails): http://127.0.0.1:8025

## 2. Base URL for the clients (HTTPS only, no cleartext)
| Client | Base URL | Trust the dev CA |
|---|---|---|
| iOS simulator | `https://localhost:8443` | `xcrun simctl keychain booted add-root-cert .local/tls/ca.pem` |
| Android emulator | `https://10.0.2.2:8443` | debug-only network security config that trusts `.local/tls/ca.pem` (client change) |
Paths are `/v1/auth/...`. Physical devices need a LAN bind and a certificate with the LAN IP (`TLS_EXTRA_SANS=IP:192.168.x.x make tls-dev` with `FORCE=1`), not set up yet. Nobody should enable cleartext or skip certificate checks.
iOS reads `ZAYWAL_API_BASE_URL` from its Info.plist and only accepts `https`.

## 3. Sending real email with Resend (optional)
1. In Resend, create an API key with **sending access only**, named `zaywal-server-dev`. Never use a full-access key in the app.
2. Edit `.env` (never commit it, never paste the key in chat or tickets):
```
SMTP_HOST=smtp.resend.com
SMTP_PORT=465
SMTP_USERNAME=resend
SMTP_PASSWORD=<the key>
SMTP_TLS_MODE=tls
SMTP_FROM=ZayWal <onboarding@resend.dev>
SMTP_RECIPIENT_ALLOWLIST=<your own address>,<another allowed address>
```
3. `make up` again. With `onboarding@resend.dev`, Resend delivers only to the address that owns the Resend account, so use that address first. To mail anyone else, verify a domain in Resend (use a subdomain such as `mail.<your domain>`, add the DNS records it shows, wait for `verified`) and change `SMTP_FROM`.
4. The allowlist makes the server drop mail to any other recipient. Remove it only when you mean to.
5. If the key was ever pasted anywhere, revoke it in Resend and create a new one.
Switch back to Mailpit by restoring the Mailpit values (`SMTP_HOST=mailpit`, port 1025, empty username and password, `SMTP_TLS_MODE=none`).

## 4. Try it
```
CA=.local/tls/ca.pem; B=https://localhost:8443
curl --cacert $CA -X POST $B/v1/auth/register/start -H 'Content-Type: application/json' -d '{"email":"demo@example.com"}'
# read the code in Mailpit, then:
curl --cacert $CA -X POST $B/v1/auth/register/verify -H 'Content-Type: application/json' -d '{"email":"demo@example.com","otp":"123456"}'
```
Every response is the envelope from `../zaywal-docs/api/CONVENTIONS.md`. Clients switch on `error.code`.

## 5. Limits you will meet while testing
Resend cooldown 60 s per email, 5 codes per hour per email, 20 per hour per IP, 5 wrong codes lock a code, 10 login attempts per 15 min per email. A 429 carries `Retry-After`. To reset counters in dev: restart Valkey (`podman restart zaywal_valkey_1`). Losing Valkey never signs anyone out.

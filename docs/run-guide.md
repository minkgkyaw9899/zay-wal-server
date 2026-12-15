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
Paths are `/v1/auth/...`. A physical iPhone needs the opt-in LAN mode in section 6. Nobody should enable cleartext or skip certificate checks.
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

## 6. Physical device (iPhone on the same Wi-Fi, dev only, opt-in)

Plain `make up` publishes the API on `127.0.0.1` only. LAN mode is a separate, explicit step. It never replaces the CA, so the simulator and the Android emulator keep working.

**Security note.** While LAN mode is on, the dev API (`0.0.0.0:8443`) is reachable by everyone on that Wi-Fi. Use a network you trust, not a cafe or office guest network. Postgres, Valkey and the Mailpit SMTP port are never published, and the Mailpit web UI (no auth) stays on `127.0.0.1:8025`. Rate limits still apply, but under rootless Podman every client reaches the API through the same host address, so all devices share one per-IP bucket (per-email limits still separate people). With `SMTP_RECIPIENT_ALLOWLIST` set, the API can only mail the listed test addresses.

**On the Mac**
```
TLS_EXTRA_SANS=Mins-MacBook-Air.local make tls-dev-lan   # reissues ONLY server.pem, signed by the existing CA
make up-lan                                              # prints a warning, recreates the api on 0.0.0.0:8443
curl --cacert .local/tls/ca.pem https://Mins-MacBook-Air.local:8443/readyz
```
- Use the `.local` name, not the Wi-Fi IP, because the IP changes with the network. `TLS_EXTRA_SANS` takes a comma separated list of names or IPs. The existing names (`localhost`, `127.0.0.1`, `::1`, `10.0.2.2`) stay in the certificate.
- To bind one interface only: `make up-lan LAN_IP=192.168.x.x`.
- `ca.key`, `ca.pem` and `server.key` are not changed. The server certificate is valid 397 days (Apple rejects server certificates over 825 days).
- macOS may ask "Do you want the application gvproxy (or the container engine) to accept incoming network connections?" Choose Allow. If you chose Deny by mistake, enable it under System Settings > Network > Firewall > Options.
- Check from the Mac: `lsof -nP -iTCP:8443 -sTCP:LISTEN` shows `*:8443` while LAN mode is on.

**On the iPhone (once)**
1. AirDrop `.local/tls/ca.pem` to the phone. Tap it, then open Settings > General > VPN & Device Management > "ZayWal Dev Local CA" > Install.
2. Settings > General > About > Certificate Trust Settings > switch on full trust for "ZayWal Dev Local CA".
3. Open `https://Mins-MacBook-Air.local:8443/readyz` in Safari. It must show the `ready` envelope with no certificate warning. Then point the Debug build at the same base URL.

Never tap through a certificate warning and never add a certificate exception in the app: if the page warns, the certificate or the trust step is wrong.

**Back to localhost only**
```
make down && make up
lsof -nP -iTCP:8443 -sTCP:LISTEN     # must show 127.0.0.1:8443
```
Remove the profile from the phone (Settings > General > VPN & Device Management) when you stop testing, because that CA is trusted for every site on that phone.


## 7. Seed data and reading codes (dev only)

**Seed.** `make migrate-up && make seed` inserts fake accounts and spaces. It is idempotent (run it again any time), refuses any `APP_ENV` but `local`, and is not in the prod image. Password for every seeded account: `SEED_PASSWORD` (default `Demo-Pass-1234`, dev only). Login is email plus password, no code needed.

| Email | Spaces |
|---|---|
| `demo@example.com` | owner of Our House, editor in Trip to Hanoi |
| `aye@example.com` | editor in Our House, owner of Solo |
| `minh@example.com` | editor in Our House, owner of Trip to Hanoi |
| `viewer@example.com` | viewer in Our House |
| `empty@example.com` | none (empty state) |

Seeded spaces (fixed ids, `GET /v1/spaces` lists them for the signed-in account):

| Space | Id | Ledger data |
|---|---|---|
| Our House (MMK) | `5eed0001-0000-4000-8000-000000000001` | three expenses today, no top-up, so the status is **red** |
| Trip to Hanoi (USD cents) | `5eed0002-0000-4000-8000-000000000002` | two expenses today, one PERSONAL advance |
| Solo (MMK) | `5eed0003-0000-4000-8000-000000000003` | empty, the empty state |
| Ledger Demo (MMK) | `5eed0004-0000-4000-8000-000000000004` | 45 days of expenses (FUND and PERSONAL), 7 top-ups, 4 absences, one reset marker on day 20, status **green**. Owner demo, editors aye and minh, reader viewer. Members joined 50 days ago |

Every seeded entry also has an activity log row, so the activity tab is filled. Amounts are invented. Seeded ledger rows are inserted in recording order with the same `next_seq` the API uses, and a rerun adds nothing. The seed writes ledger rows with `ON CONFLICT DO NOTHING` and skips rows that exist.

Fresh start: `make migrate-reset && make migrate-up && make seed`. Seeded accounts and the LAN mode (section 6) together expose a known password to the Wi-Fi, so do not leave `make up-lan` running on a shared network.

**Reading a code (people and agents).** Mailpit is the dev mail sink. After a register or reset request, run `make mail-code EMAIL=newperson@example.com` (needs `curl` and `jq`), or open http://127.0.0.1:8025. The script prints the newest 6 digit code for that address, exit 1 if none. Per-email limits apply (section 5): a 429 means wait, it is not a seed bug.

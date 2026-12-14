#!/bin/sh
# Print the newest 6 digit code mailed to an address, read from Mailpit (dev only, no auth, 127.0.0.1).
# Usage: scripts/mail-code.sh demo@example.com   (needs curl and jq)
set -eu
email="${1:-}"
[ -n "$email" ] || { echo "usage: mail-code.sh <email>" >&2; exit 2; }
case "$email" in
  *[!A-Za-z0-9._%+@-]*|*@*@*|@*|*@) echo "invalid email address" >&2; exit 2 ;;
  *@*) ;;
  *) echo "invalid email address" >&2; exit 2 ;;
esac
base="${MAILPIT_URL:-http://127.0.0.1:8025}"
q=$(printf 'to:"%s"' "$email" | jq -sRr @uri)
code=$(curl -fsS "$base/api/v1/search?query=$q&limit=1" \
  | jq -r '.messages[0].Snippet // empty' \
  | grep -oE '[0-9]{6}' | head -n 1 || true)
if [ -z "$code" ]; then
  echo "no code mail found for that address yet (is the stack up, was the code requested?)" >&2
  exit 1
fi
echo "$code"

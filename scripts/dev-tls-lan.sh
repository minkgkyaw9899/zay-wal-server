#!/bin/sh
# Reissues ONLY the dev server certificate, signed by the existing dev CA, with extra names so a
# physical phone can reach the dev API over the LAN (dev only, opt-in).
#
#   TLS_EXTRA_SANS=Mins-MacBook-Air.local make tls-dev-lan
#
# TLS_EXTRA_SANS is a comma separated list of host names or IP addresses. The SANs of the base
# certificate stay (localhost, 127.0.0.1, ::1, 10.0.2.2). ca.key, ca.pem and server.key are never
# touched, so simulator and Android trust keeps working. Nothing here disables TLS verification.
set -eu
dir=".local/tls"
for f in ca.pem ca.key server.key; do
  [ -f "$dir/$f" ] || { echo "missing $dir/$f: run 'make tls-dev' first" >&2; exit 1; }
done

sans="DNS:localhost,IP:127.0.0.1,IP:::1,IP:10.0.2.2"
extra="${TLS_EXTRA_SANS:-}"
if [ -n "$extra" ]; then
  old_ifs=$IFS; IFS=','
  for n in $extra; do
    n=$(printf '%s' "$n" | tr -d ' ')
    [ -n "$n" ] || continue
    # Strict allowlist: the value ends up in an openssl config file.
    case "$n" in
      *[!A-Za-z0-9.:-]*) echo "invalid name in TLS_EXTRA_SANS: only letters, digits, dot, dash and colon" >&2; exit 1 ;;
    esac
    case "$n" in
      *[!0-9.]*) case "$n" in *:*) sans="$sans,IP:$n" ;; *) sans="$sans,DNS:$n" ;; esac ;;
      *) sans="$sans,IP:$n" ;;
    esac
  done
  IFS=$old_ifs
else
  echo "TLS_EXTRA_SANS is empty: reissuing with the base names only (example: TLS_EXTRA_SANS=Mins-MacBook-Air.local)"
fi

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cat > "$tmp/server.ext" <<EXT
basicConstraints=critical,CA:FALSE
keyUsage=critical,digitalSignature,keyEncipherment
extendedKeyUsage=serverAuth
subjectAltName=$sans
EXT

openssl req -new -key "$dir/server.key" -out "$tmp/server.csr" -subj "/O=ZayWal Dev/CN=localhost"
# 397 days: well under Apple's 825 day limit for server certificates.
openssl x509 -req -in "$tmp/server.csr" -CA "$dir/ca.pem" -CAkey "$dir/ca.key" -set_serial "0x$(openssl rand -hex 16)" \
  -out "$tmp/server.pem" -days 397 -sha256 -extfile "$tmp/server.ext"
openssl verify -CAfile "$dir/ca.pem" "$tmp/server.pem" >/dev/null
mv "$tmp/server.pem" "$dir/server.pem"
chmod 644 "$dir/server.pem"
echo "reissued $dir/server.pem (CA unchanged). Restart the api to load it: make up-lan"

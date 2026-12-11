#!/bin/sh
# Creates a local CA and a server certificate for the dev stack (dev only).
# Output goes to .local/tls (git-ignored). Clients must trust ca.pem. Nothing
# here disables TLS verification.
set -eu
dir=".local/tls"
mkdir -p "$dir"
chmod 700 .local
if [ -f "$dir/server.pem" ] && [ "${FORCE:-0}" != "1" ]; then
  echo "exists: $dir (FORCE=1 to recreate)"; exit 0
fi

openssl req -x509 -newkey rsa:3072 -nodes -days 825 -sha256 \
  -keyout "$dir/ca.key" -out "$dir/ca.pem" \
  -subj "/O=ZayWal Dev/CN=ZayWal Dev Local CA" \
  -addext "basicConstraints=critical,CA:TRUE,pathlen:0" \
  -addext "keyUsage=critical,keyCertSign,cRLSign"

openssl req -newkey rsa:2048 -nodes -keyout "$dir/server.key" -out "$dir/server.csr" \
  -subj "/O=ZayWal Dev/CN=localhost"

cat > "$dir/server.ext" <<EXT
basicConstraints=CA:FALSE
keyUsage=critical,digitalSignature,keyEncipherment
extendedKeyUsage=serverAuth
subjectAltName=DNS:localhost,IP:127.0.0.1,IP:::1,IP:10.0.2.2${TLS_EXTRA_SANS:+,$TLS_EXTRA_SANS}
EXT

openssl x509 -req -in "$dir/server.csr" -CA "$dir/ca.pem" -CAkey "$dir/ca.key" -CAcreateserial \
  -out "$dir/server.pem" -days 397 -sha256 -extfile "$dir/server.ext"

rm -f "$dir/server.csr" "$dir/server.ext" "$dir/ca.srl"
chmod 600 "$dir/ca.key"
# The dev container runs as uid 10001 and must read the key through a read-only bind mount.
chmod 644 "$dir/server.key" "$dir/server.pem" "$dir/ca.pem"
echo "created $dir/{ca.pem,server.pem,server.key}"
echo "iOS simulator: xcrun simctl keychain booted add-root-cert $dir/ca.pem"
echo "curl:          curl --cacert $dir/ca.pem https://localhost:8443/healthz"

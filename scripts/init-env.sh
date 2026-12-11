#!/bin/sh
# Creates .env from .env.example with random secrets. Refuses to overwrite.
set -eu
[ -f .env ] && { echo ".env exists, not touching it"; exit 0; }
umask 077
while IFS= read -r line; do
  case "$line" in
    *=changeme*) printf '%s=%s\n' "${line%%=*}" "$(openssl rand -hex 24)" ;;
    *) printf '%s\n' "$line" ;;
  esac
done < .env.example > .env
echo "created .env with random secrets (git-ignored)"

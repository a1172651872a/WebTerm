#!/bin/sh
set -eu

# Keep the encryption key in the persistent data volume. This lets a first
# `docker compose up` work without putting a secret in compose files while
# ensuring restarts and image upgrades can still decrypt existing data.
key_file="${WEBTERM_DATA_DIR:-/app/data}/master.key"
if [ -z "${WEBTERM_MASTER_KEY:-}" ]; then
  if [ -s "$key_file" ]; then
    WEBTERM_MASTER_KEY=$(cat "$key_file")
  else
    WEBTERM_MASTER_KEY=$(head -c 32 /dev/urandom | base64 | tr -d '\r\n')
    umask 077
    printf '%s\n' "$WEBTERM_MASTER_KEY" > "$key_file"
  fi
  export WEBTERM_MASTER_KEY
fi

# Publish hashed assets before replacing the entry page. The shared frontend
# volume lets worker image upgrades update the UI without replacing sessions.
web_dir="${WEBTERM_WEB_DIR:-/app/web}"
if [ -d /app/frontend ] && { [ "${WEBTERM_ROLE:-standalone}" != sessions ] || [ ! -s "$web_dir/index.html" ]; }; then
  mkdir -p "$web_dir"
  for asset in /app/frontend/*; do
    [ -e "$asset" ] || continue
    [ "${asset##*/}" = index.html ] && continue
    cp -R "$asset" "$web_dir/"
  done
  cp /app/frontend/index.html "$web_dir/.index-next.html"
  mv "$web_dir/.index-next.html" "$web_dir/index.html"
fi

exec /usr/local/bin/webterm "$@"

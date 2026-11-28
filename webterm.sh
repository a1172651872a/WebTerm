#!/bin/sh
set -eu

# The release build fills these in. A Git checkout can use its GitHub origin.
DEFAULT_REPOSITORY='a1172651872a/WebTerm'
RELEASE_REPOSITORY=''
RELEASE_VERSION=''

fail() { printf '%s\n' "$1" >&2; exit 1; }

download() {
  if command -v curl >/dev/null 2>&1; then
    curl --fail --location --silent --show-error --retry 3 --connect-timeout 20 --output "$2" -- "$1"
  elif command -v wget >/dev/null 2>&1; then
    # BusyBox wget does not implement GNU wget's --tries option.
    tries=0
    until wget -q -O "$2" "$1"; do
      tries=$((tries + 1))
      [ "$tries" -lt 3 ] || return 1
      sleep 1
    done
  else
    fail 'Install curl or wget to download release assets.'
  fi
}

checkout_repository() {
  command -v git >/dev/null 2>&1 || return 1
  script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd) || return 1
  origin=$(git -c safe.directory="$script_dir" -C "$script_dir" remote get-url origin 2>/dev/null) || return 1
  case "$origin" in
    https://github.com/*) origin=${origin#https://github.com/} ;;
    git@github.com:*) origin=${origin#git@github.com:} ;;
    ssh://git@github.com/*) origin=${origin#ssh://git@github.com/} ;;
    *) return 1 ;;
  esac
  origin=${origin%/}
  printf '%s\n' "${origin%.git}"
}

valid_checksum() {
  [ "${#1}" -eq 64 ] || return 1
  case "$1" in *[!a-fA-F0-9]*) return 1 ;; esac
}

usage() {
  printf '%s\n' 'Usage: sudo sh install.sh [--repo OWNER/REPO] [--version TAG] [--url URL | --file PATH] [options]'
  printf '%s\n' 'When run from a terminal, the installer asks for the port and admin password if they are not supplied.'
  printf '%s\n' 'Options:'
  printf '%s\n' '  --repo OWNER/REPO         GitHub release repository (defaults to this release or checkout)'
  printf '%s\n' '  --version TAG             Pin a v-prefixed GitHub release tag'
  printf '%s\n' '  --url URL                 Package direct link (overrides the default URL)'
  printf '%s\n' '  --file PATH               Use a package already downloaded on this server'
  printf '%s\n' '  --port PORT               HTTP port, default 8080'
  printf '%s\n' '  --worker-port PORT        Private application port, default HTTP port + 1'
  printf '%s\n' '  --bind ADDRESS            0.0.0.0 or 127.0.0.1, default 0.0.0.0'
  printf '%s\n' '  --admin-password VALUE    Initial admin password, at least 10 characters'
  printf '%s\n' '  --admin-password-file FILE'
  printf '%s\n' '                            Read the initial admin password from a file'
  printf '%s\n' '  --sha256 HEX              Verify the package SHA-256 checksum'
  printf '%s\n' '  --secure-cookie           Set Secure on login cookies (HTTPS reverse proxy)'
  printf '%s\n' '  -h, --help                Show this help'
}

read_secret() {
  prompt=$1
  value=''
  printf '%s' "$prompt" > /dev/tty
  if command -v stty >/dev/null 2>&1; then
    stty -echo < /dev/tty
    IFS= read -r value < /dev/tty || value=''
    stty echo < /dev/tty || true
    printf '\n' > /dev/tty
  else
    IFS= read -r value < /dev/tty || value=''
  fi
  REPLY=$value
}

url=''
repository=$RELEASE_REPOSITORY
version=$RELEASE_VERSION
release_option='0'
url_explicit='0'
file_explicit='0'
archive_file=''
port='8080'
worker_port=''
worker_port_set='0'
bind='0.0.0.0'
sha256=''
secure_cookie='0'
port_set='0'
bind_set='0'
secure_set='0'
admin_password=''
admin_password_file=''
admin_password_set='0'

while [ "$#" -gt 0 ]; do
  case "$1" in
    --repo|--version)
      [ "$#" -ge 2 ] && [ -n "$2" ] || { usage >&2; exit 2; }
      if [ "$1" = '--repo' ]; then repository=$2; else version=$2; fi
      release_option='1'
      shift 2
      ;;
    --url)
      [ "$#" -ge 2 ] || { usage >&2; exit 2; }
      url=$2
      url_explicit='1'
      shift 2
      ;;
    --file)
      [ "$#" -ge 2 ] || { usage >&2; exit 2; }
      archive_file=$2
      file_explicit='1'
      shift 2
      ;;
    --port)
      [ "$#" -ge 2 ] || { usage >&2; exit 2; }
      port=$2
      port_set='1'
      shift 2
      ;;
    --worker-port)
      [ "$#" -ge 2 ] || { usage >&2; exit 2; }
      worker_port=$2
      worker_port_set='1'
      shift 2
      ;;
    --bind)
      [ "$#" -ge 2 ] || { usage >&2; exit 2; }
      bind=$2
      bind_set='1'
      shift 2
      ;;
    --admin-password)
      [ "$#" -ge 2 ] || { usage >&2; exit 2; }
      admin_password=$2
      admin_password_set='1'
      shift 2
      ;;
    --admin-password-file)
      [ "$#" -ge 2 ] || { usage >&2; exit 2; }
      admin_password_file=$2
      admin_password_set='1'
      shift 2
      ;;
    --sha256)
      [ "$#" -ge 2 ] || { usage >&2; exit 2; }
      sha256=$2
      shift 2
      ;;
    --secure-cookie)
      secure_cookie='1'
      secure_set='1'
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      usage >&2
      exit 2
      ;;
  esac
done

if [ "$(id -u)" -ne 0 ]; then
  printf '%s\n' 'Run this installer as root (sudo).' >&2
  exit 1
fi
interactive='0'
if [ -r /dev/tty ] && [ -t 0 ]; then
  interactive='1'
fi
database_hint='0'
if [ -f /var/lib/webterm/webterm.db ]; then
  database_hint='1'
fi
if [ "$interactive" = '1' ] && [ "$port_set" = '0' ]; then
  prompted_port=''
  printf '%s' 'Access port [8080]: ' > /dev/tty
  IFS= read -r prompted_port < /dev/tty || prompted_port=''
  if [ -n "$prompted_port" ]; then
    port=$prompted_port
    port_set='1'
  fi
fi
if [ "$interactive" = '1' ] && [ "$admin_password_set" = '0' ] && [ "$database_hint" = '0' ]; then
  while :; do
    read_secret 'Initial admin password (leave blank for a random password): '
    if [ -z "$REPLY" ]; then
      break
    fi
    if [ "${#REPLY}" -lt 10 ]; then
      printf '%s\n' 'The admin password must contain at least 10 characters.' > /dev/tty
      continue
    fi
    first_password=$REPLY
    read_secret 'Confirm admin password: '
    if [ "$REPLY" != "$first_password" ]; then
      printf '%s\n' 'Passwords do not match. Please try again.' > /dev/tty
      continue
    fi
    admin_password=$first_password
    admin_password_set='1'
    break
  done
fi
if [ "$url_explicit" = '1' ] && [ "$file_explicit" = '1' ]; then
  printf '%s\n' '--url and --file are mutually exclusive.' >&2
  exit 2
fi
if [ "$file_explicit" = '1' ]; then
  url=''
fi
if [ -n "$admin_password_file" ] && [ "$admin_password_set" = '1' ] && [ -n "$admin_password" ]; then
  printf '%s\n' '--admin-password and --admin-password-file are mutually exclusive.' >&2
  exit 2
fi
if [ -n "$admin_password_file" ]; then
  if [ ! -r "$admin_password_file" ]; then
    printf 'Password file is not readable: %s\n' "$admin_password_file" >&2
    exit 2
  fi
  admin_password=$(cat "$admin_password_file")
fi
if [ "$admin_password_set" = '1' ]; then
  if [ -z "$admin_password" ] || [ "${#admin_password}" -lt 10 ]; then
    printf '%s\n' 'The admin password must contain at least 10 characters.' >&2
    exit 2
  fi
  if printf '%s' "$admin_password" | LC_ALL=C grep -q '[[:cntrl:]]'; then
    printf '%s\n' 'The admin password cannot contain control characters.' >&2
    exit 2
  fi
fi
case "$port" in ''|*[!0-9]*) printf '%s\n' 'Invalid port.' >&2; exit 2 ;; esac
if [ "$port" -lt 1 ] || [ "$port" -gt 65535 ]; then
  printf '%s\n' 'Port must be 1-65535.' >&2
  exit 2
fi
case "$bind" in 0.0.0.0|127.0.0.1) ;; *) printf '%s\n' 'Bind must be 0.0.0.0 or 127.0.0.1.' >&2; exit 2 ;; esac
if [ "$worker_port_set" = '1' ]; then
  case "$worker_port" in ''|*[!0-9]*) printf '%s\n' 'Invalid worker port.' >&2; exit 2 ;; esac
  if [ "$worker_port" -lt 1 ] || [ "$worker_port" -gt 65535 ]; then
    printf '%s\n' 'Worker port must be 1-65535.' >&2
    exit 2
  fi
fi
if [ "$release_option" = '1' ] && { [ "$file_explicit" = '1' ] || [ "$url_explicit" = '1' ]; }; then
  fail '--repo and --version select GitHub Releases. Use them separately from --file or --url.'
fi
if [ "$url_explicit" = '1' ]; then
  case "$url" in http://*|https://*) ;; *) fail '--url requires an HTTP(S) URL.' ;; esac
fi
if [ "$file_explicit" = '1' ] && [ ! -f "$archive_file" ]; then fail 'Package file was not found.'; fi
if ! command -v tar >/dev/null 2>&1 || ! command -v base64 >/dev/null 2>&1; then
  printf '%s\n' 'tar and base64 are required.' >&2
  exit 1
fi

umask 077
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT HUP INT TERM
if [ "$url_explicit" = '0' ] && [ "$file_explicit" = '0' ]; then
  if [ -z "$repository" ]; then repository=$(checkout_repository) || repository=$DEFAULT_REPOSITORY; fi
  case "$repository" in *[!A-Za-z0-9_./-]*|*/*/*|/*|*/|.*|*/.*|*..*) fail 'Invalid GitHub repository.' ;; */*) ;; *) fail 'Expected --repo OWNER/REPO.' ;; esac
  releases="https://github.com/$repository/releases"
  if [ -z "$version" ]; then
    download "$releases/latest/download/release-tag.txt" "$work/tag" || fail 'Unable to download the GitHub release tag.'
    version=$(tr -d '\r' < "$work/tag")
  fi
  case "$version" in *[!A-Za-z0-9_.-]*) fail 'Invalid GitHub release tag.' ;; v[0-9]*) ;; *) fail 'Expected a release tag beginning with v and a digit.' ;; esac
  base="$releases/download/$version"
  url="$base/webterm-linux.tar.gz"
  if [ -z "$sha256" ]; then
    download "$base/SHA256SUMS.txt" "$work/checksums" || fail 'Unable to download the GitHub release checksums.'
    sha256=$(awk 'NF == 2 && $2 == "webterm-linux.tar.gz" { value=$1; count++ } END { if (count != 1) exit 1; print value }' "$work/checksums") || fail 'Release manifest must contain exactly one webterm-linux.tar.gz checksum.'
    valid_checksum "$sha256" || fail 'Invalid SHA-256 in GitHub release manifest.'
  fi
  printf 'GitHub release: %s @ %s\n' "$repository" "$version"
fi
if [ -n "$sha256" ]; then valid_checksum "$sha256" || fail 'Invalid SHA-256 digest.'; fi
if [ -n "$url" ]; then
  archive_file="$work/package"
  download "$url" "$archive_file" || fail 'Unable to download the WebTerm package.'
fi
if [ ! -f "$archive_file" ]; then
  printf '%s\n' 'Package file was not found.' >&2
  exit 1
fi
if [ -n "$sha256" ]; then
  sha256=$(printf '%s' "$sha256" | tr 'A-F' 'a-f')
  if command -v sha256sum >/dev/null 2>&1; then
    actual=$(sha256sum "$archive_file" | awk '{print $1}')
  elif command -v shasum >/dev/null 2>&1; then
    actual=$(shasum -a 256 "$archive_file" | awk '{print $1}')
  else
    printf '%s\n' 'sha256sum or shasum is required when --sha256 is used.' >&2
    exit 1
  fi
  if [ "$actual" != "$sha256" ]; then
    printf '%s\n' 'Package checksum mismatch.' >&2
    exit 1
  fi
fi

mkdir -p "$work/extract"
if tar -tzf "$archive_file" >/dev/null 2>&1; then
  tar -xzf "$archive_file" -C "$work/extract"
elif command -v unzip >/dev/null 2>&1 && unzip -tq "$archive_file" >/dev/null 2>&1; then
  unzip -q "$archive_file" -d "$work/extract"
else
  printf '%s\n' 'Unsupported package. Use the .tar.gz archive or install unzip for .zip.' >&2
  exit 1
fi
package="$work/extract/webterm"
if [ ! -f "$package/web/index.html" ]; then
  printf '%s\n' 'Package is missing web/index.html.' >&2
  exit 1
fi
case "$(uname -m)" in
  x86_64|amd64) binary="$package/bin/webterm-linux-amd64"; agent_binary="$package/bin/webterm-agent-linux-amd64" ;;
  aarch64|arm64) binary="$package/bin/webterm-linux-arm64"; agent_binary="$package/bin/webterm-agent-linux-arm64" ;;
  *) printf 'Unsupported CPU architecture: %s\n' "$(uname -m)" >&2; exit 1 ;;
esac
if [ ! -f "$binary" ]; then
  printf '%s\n' 'Package is missing the binary for this CPU architecture.' >&2
  exit 1
fi
if [ ! -f "$agent_binary" ] || [ ! -f "$package/install-agent.sh" ]; then
  printf '%s\n' 'Package is missing the independent Agent installer or binary.' >&2
  exit 1
fi
for service_file in webterm.service webterm-sessions.service webterm.openrc webterm-sessions.openrc webterm.sysv webterm-sessions.sysv; do
  if [ ! -f "$package/deploy/$service_file" ]; then
    printf 'Package is missing deploy/%s. Use a current release package.\n' "$service_file" >&2
    exit 1
  fi
done

if ! id webterm >/dev/null 2>&1; then
  if command -v useradd >/dev/null 2>&1; then
    useradd --system --home-dir /var/lib/webterm --shell /bin/false webterm
  elif command -v adduser >/dev/null 2>&1; then
    adduser -D -H -s /bin/false webterm
  else
    printf '%s\n' 'Cannot create the webterm service user.' >&2
    exit 1
  fi
fi
install -d -m 0755 /opt/webterm /opt/webterm/web /etc/webterm
install -d -m 0755 /opt/webterm/bin /opt/webterm/deploy
install -d -m 0700 /var/lib/webterm
chown -R webterm:webterm /var/lib/webterm
existing_database='0'
if [ -f /var/lib/webterm/webterm.db ]; then
  existing_database='1'
fi
# Rename new inodes into place without stopping processes using the old binary.
install -m 0755 "$binary" /opt/webterm/webterm.next
mv -f /opt/webterm/webterm.next /opt/webterm/webterm
install -m 0755 "$binary" /opt/webterm/webterm-sessions.next
mv -f /opt/webterm/webterm-sessions.next /opt/webterm/webterm-sessions
cp -R "$package/web/." /opt/webterm/web/
install -m 0755 "$agent_binary" /opt/webterm/bin/webterm-agent
install -m 0755 "$package/install-agent.sh" /opt/webterm/install-agent.sh
for agent_service_file in webterm-agent.service webterm-agent.openrc webterm-agent.sysv; do
  install -m 0644 "$package/deploy/$agent_service_file" "/opt/webterm/deploy/$agent_service_file"
done
chmod -R a+rX /opt/webterm/web

config='/etc/webterm/webterm.env'
master_key=''
configured_run_as_root=''
run_as_root='0'
session_config_changed='0'
if [ -f "$config" ]; then
  # This file is created by the installer and owned by root.
  . "$config"
  master_key=${WEBTERM_MASTER_KEY-}
  configured_run_as_root=${WEBTERM_RUN_AS_ROOT-}
  if [ "$port_set" = '0' ]; then port=${WEBTERM_LISTEN##*:}; fi
  if [ "$bind_set" = '0' ]; then bind=${WEBTERM_LISTEN%:*}; fi
  if [ "$secure_set" = '0' ]; then secure_cookie=${WEBTERM_SECURE_COOKIE-0}; fi
  if [ "$worker_port_set" = '0' ] && [ -n "${WEBTERM_WORKER_LISTEN-}" ]; then worker_port=${WEBTERM_WORKER_LISTEN##*:}; fi
else
  master_key=''
fi
if [ -z "$worker_port" ]; then
  if [ "$port" -eq 65535 ]; then worker_port=65534; else worker_port=$((port + 1)); fi
fi
case "$worker_port" in ''|*[!0-9]*) printf '%s\n' 'Invalid worker port in configuration.' >&2; exit 2 ;; esac
if [ "$worker_port" -lt 1 ] || [ "$worker_port" -gt 65535 ] || [ "$worker_port" -eq "$port" ]; then
  printf '%s\n' 'Worker port must be 1-65535 and different from the HTTP port. Use --worker-port.' >&2
  exit 2
fi
run_as_root='0'
if [ "$port" -lt 1024 ] || [ "$worker_port" -lt 1024 ]; then
  run_as_root='1'
fi
if [ "${WEBTERM_LISTEN-}" != "$bind:$port" ] || [ "${WEBTERM_SECURE_COOKIE-0}" != "$secure_cookie" ] || [ "${WEBTERM_WORKER_UPSTREAM-}" != "http://127.0.0.1:$worker_port" ] || [ "$configured_run_as_root" != "$run_as_root" ]; then
  session_config_changed='1'
fi
if [ -z "$master_key" ]; then
  master_key=$(head -c 32 /dev/urandom | base64 | tr -d '\n')
fi
{
  printf 'WEBTERM_MASTER_KEY=%s\n' "$master_key"
  printf 'WEBTERM_DATA_DIR=/var/lib/webterm\n'
  printf 'WEBTERM_WEB_DIR=/opt/webterm/web\n'
  printf 'WEBTERM_LISTEN=%s:%s\n' "$bind" "$port"
  printf 'WEBTERM_WORKER_LISTEN=127.0.0.1:%s\n' "$worker_port"
  printf 'WEBTERM_WORKER_UPSTREAM=http://127.0.0.1:%s\n' "$worker_port"
  printf 'WEBTERM_SECURE_COOKIE=%s\n' "$secure_cookie"
  printf 'WEBTERM_RUN_AS_ROOT=%s\n' "$run_as_root"
  if [ "$admin_password_set" = '1' ]; then
    # Base64 keeps the temporary environment file valid for all init systems.
    encoded_password=$(printf '%s' "$admin_password" | base64 | tr -d '\r\n')
    printf 'WEBTERM_ADMIN_PASSWORD_B64=%s\n' "$encoded_password"
  fi
} > "$config"
chmod 0600 "$config"
unset WEBTERM_ADMIN_PASSWORD WEBTERM_ADMIN_PASSWORD_B64 2>/dev/null || true

patch_systemd_service() {
  service_file=$1
  service_tmp="$service_file.tmp.$$"
  sed 's/^User=webterm$/User=root/; s/^Group=webterm$/Group=root/' "$service_file" > "$service_tmp"
  chmod 0644 "$service_tmp"
  mv -f "$service_tmp" "$service_file"
}

patch_openrc_service() {
  service_file=$1
  service_tmp="$service_file.tmp.$$"
  sed 's/^command_user="webterm:webterm"$/command_user="root:root"/' "$service_file" > "$service_tmp"
  chmod 0755 "$service_tmp"
  mv -f "$service_tmp" "$service_file"
}

patch_sysv_service() {
  service_file=$1
  service_tmp="$service_file.tmp.$$"
  sed 's/ --chuid webterm//; s|su -p -s /bin/sh webterm -c|sh -c|' "$service_file" > "$service_tmp"
  chmod 0755 "$service_tmp"
  mv -f "$service_tmp" "$service_file"
}

service_manager=''
if command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]; then
  service_manager='systemd'
  if [ ! -f /etc/systemd/system/webterm-sessions.service ]; then systemctl stop webterm 2>/dev/null || true; fi
  install -m 0644 "$package/deploy/webterm.service" /etc/systemd/system/webterm.service
  install -m 0644 "$package/deploy/webterm-sessions.service" /etc/systemd/system/webterm-sessions.service
  if [ "$run_as_root" = '1' ]; then
    patch_systemd_service /etc/systemd/system/webterm.service
    patch_systemd_service /etc/systemd/system/webterm-sessions.service
  fi
  systemctl daemon-reload
  systemctl enable webterm webterm-sessions >/dev/null
  if [ "$session_config_changed" = '1' ]; then
    systemctl restart webterm-sessions
  else
    systemctl start webterm-sessions
  fi
  systemctl restart webterm
elif command -v rc-service >/dev/null 2>&1; then
  service_manager='openrc'
  if [ ! -f /etc/init.d/webterm-sessions ]; then rc-service webterm stop >/dev/null 2>&1 || true; fi
  install -m 0755 "$package/deploy/webterm.openrc" /etc/init.d/webterm
  install -m 0755 "$package/deploy/webterm-sessions.openrc" /etc/init.d/webterm-sessions
  if [ "$run_as_root" = '1' ]; then
    patch_openrc_service /etc/init.d/webterm
    patch_openrc_service /etc/init.d/webterm-sessions
  fi
  rc-update add webterm default >/dev/null 2>&1 || true
  rc-update add webterm-sessions default >/dev/null 2>&1 || true
  if [ "$session_config_changed" = '1' ]; then
    rc-service webterm stop >/dev/null 2>&1 || true
    rc-service webterm-sessions restart >/dev/null 2>&1 || rc-service webterm-sessions start
  else
    rc-service webterm-sessions status >/dev/null 2>&1 || rc-service webterm-sessions start
  fi
  rc-service webterm restart >/dev/null 2>&1 || rc-service webterm start
else
  service_manager='sysv'
  if [ ! -f /etc/init.d/webterm-sessions ] && [ -x /etc/init.d/webterm ]; then /etc/init.d/webterm stop || true; fi
  install -m 0755 "$package/deploy/webterm.sysv" /etc/init.d/webterm
  install -m 0755 "$package/deploy/webterm-sessions.sysv" /etc/init.d/webterm-sessions
  if [ "$run_as_root" = '1' ]; then
    patch_sysv_service /etc/init.d/webterm
    patch_sysv_service /etc/init.d/webterm-sessions
  fi
  if command -v update-rc.d >/dev/null 2>&1; then update-rc.d webterm-sessions defaults >/dev/null; update-rc.d webterm defaults >/dev/null; fi
  if command -v chkconfig >/dev/null 2>&1; then chkconfig --add webterm-sessions >/dev/null; chkconfig --add webterm >/dev/null; fi
  if [ "$session_config_changed" = '1' ]; then
    /etc/init.d/webterm-sessions restart
  else
    /etc/init.d/webterm-sessions start
  fi
  /etc/init.d/webterm restart
fi

restart_service() {
  case "$service_manager" in
    systemd) systemctl restart webterm ;;
    openrc) rc-service webterm restart >/dev/null 2>&1 || rc-service webterm start ;;
    sysv) /etc/init.d/webterm restart ;;
    *) printf '%s\n' 'Unknown service manager.' >&2; return 1 ;;
  esac
}

wait_for_health() {
  ready='0'
  i='0'
  while [ "$i" -lt 30 ]; do
    if command -v curl >/dev/null 2>&1; then
      if curl --fail --silent --max-time 2 "http://127.0.0.1:$port/healthz" >/dev/null && curl --fail --silent --max-time 2 "http://127.0.0.1:$worker_port/healthz" >/dev/null; then ready='1'; break; fi
    elif command -v wget >/dev/null 2>&1; then
      if wget -q -T 2 -O /dev/null "http://127.0.0.1:$port/healthz" && wget -q -T 2 -O /dev/null "http://127.0.0.1:$worker_port/healthz"; then ready='1'; break; fi
    fi
    sleep 1
    i=$((i + 1))
  done
  [ "$ready" = '1' ]
}

if ! wait_for_health; then
  printf '%s\n' 'WebTerm was installed but the health check did not pass. Check service logs.' >&2
  exit 1
fi

# The custom password is needed only while the first process creates the
# administrator. Remove it from disk; application restarts leave SSH untouched.
if [ "$admin_password_set" = '1' ]; then
  sed '/^WEBTERM_ADMIN_PASSWORD_B64=/d' "$config" > "$work/webterm.env.cleaned"
  chmod 0600 "$work/webterm.env.cleaned"
  mv "$work/webterm.env.cleaned" "$config"
  unset WEBTERM_ADMIN_PASSWORD WEBTERM_ADMIN_PASSWORD_B64 2>/dev/null || true
  restart_service
  if ! wait_for_health; then
    printf '%s\n' 'The service did not become healthy after removing the temporary password setting.' >&2
    exit 1
  fi
fi

printf '\n%s\n' '============================================================'
printf '%s\n' 'WebTerm installation completed successfully.'
printf '%s\n' '============================================================'
printf 'CPU architecture : %s\n' "$(uname -m)"
printf 'Install directory: /opt/webterm\n'
printf 'Data directory   : /var/lib/webterm\n'
printf 'Config file      : /etc/webterm/webterm.env (mode 0600)\n'
printf 'Service          : webterm (%s)\n' "$service_manager"
printf 'Session service  : webterm-sessions (%s), kept running during application restarts\n' "$service_manager"
printf 'Private worker   : 127.0.0.1:%s (no firewall rule needed)\n' "$worker_port"
printf 'Listen address   : %s:%s\n' "$bind" "$port"
if [ "$bind" = '127.0.0.1' ]; then
  printf 'Access URL       : http://127.0.0.1:%s (reverse proxy required for remote access)\n' "$port"
else
  printf 'Access URL       : http://SERVER_IP:%s\n' "$port"
fi
printf 'Health endpoint   : http://127.0.0.1:%s/healthz\n' "$port"
if [ "$secure_cookie" = '1' ]; then
  printf 'Secure cookie     : enabled\n'
else
  printf 'Secure cookie     : disabled\n'
fi
printf 'Admin username    : admin\n'
if [ "$admin_password_set" = '1' ]; then
  if [ "$existing_database" = '1' ]; then
    printf '%s\n' 'Admin password    : database already existed; supplied password only applies when no admin exists'
  else
    printf '%s\n' 'Admin password    : configured from the installer (not printed)'
  fi
elif [ -f /var/lib/webterm/initial-password ]; then
  printf 'Admin password    : %s\n' "$(cat /var/lib/webterm/initial-password)"
  printf '%s\n' 'Password file     : /var/lib/webterm/initial-password (remove after recording it)'
else
  printf '%s\n' 'Admin password    : existing database preserved'
fi
printf '\n%s\n' 'Common commands:'
case "$service_manager" in
  systemd)
    printf '%s\n' '  systemctl status webterm'
    printf '%s\n' '  systemctl status webterm-sessions'
    printf '%s\n' '  systemctl restart webterm'
    printf '%s\n' '  journalctl -u webterm -n 100 --no-pager'
    ;;
  openrc)
    printf '%s\n' '  rc-service webterm status'
    printf '%s\n' '  rc-service webterm-sessions status'
    printf '%s\n' '  rc-service webterm restart'
    printf '%s\n' '  tail -n 100 /var/lib/webterm/webterm.log'
    ;;
  sysv)
    printf '%s\n' '  /etc/init.d/webterm status'
    printf '%s\n' '  /etc/init.d/webterm-sessions status'
    printf '%s\n' '  /etc/init.d/webterm restart'
    printf '%s\n' '  tail -n 100 /var/lib/webterm/webterm.log'
    ;;
esac
printf '  curl http://127.0.0.1:%s/healthz\n' "$port"
printf '\n%s\n' 'Open the URL in a browser, then change the admin password in Settings.'
printf '%s\n' 'For public access, put WebTerm behind HTTPS and expose only the proxy port.'

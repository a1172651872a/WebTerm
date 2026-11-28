#!/bin/sh
set -eu

usage() {
  printf '%s\n' 'Usage: sudo sh install-agent.sh --url URL (--token VALUE | --token-file FILE) [--interval 1s]'
  printf '%s\n' '  --url URL          WebTerm Agent 上报地址（/api/v1/agent/v1/hosts/<id>/metrics）'
  printf '%s\n' '  --token VALUE      主机专属 Agent 令牌（不会写入命令历史以外的输出）'
  printf '%s\n' '  --token-file FILE  从文件读取主机专属 Agent 令牌'
  printf '%s\n' '  --interval VALUE   采集间隔，100ms 至 60s，默认 1s'
}

url=''
token=''
token_file=''
interval='1s'
token_set='0'
token_file_set='0'

while [ "$#" -gt 0 ]; do
  case "$1" in
    --url) [ "$#" -ge 2 ] || { usage >&2; exit 2; }; url=$2; shift 2 ;;
    --token) [ "$#" -ge 2 ] || { usage >&2; exit 2; }; token=$2; token_set='1'; shift 2 ;;
    --token-file) [ "$#" -ge 2 ] || { usage >&2; exit 2; }; token_file=$2; token_file_set='1'; shift 2 ;;
    --interval) [ "$#" -ge 2 ] || { usage >&2; exit 2; }; interval=$2; shift 2 ;;
    -h|--help) usage; exit 0 ;;
    *) usage >&2; exit 2 ;;
  esac
done

if [ "$(id -u)" -ne 0 ]; then
  printf '%s\n' 'Run this installer as root (sudo).' >&2
  exit 1
fi
if [ -z "$url" ] || [ "$token_set" = '1' ] && [ "$token_file_set" = '1' ] || [ "$token_set" = '0' ] && [ "$token_file_set" = '0' ]; then
  usage >&2
  exit 2
fi
case "$url" in
  http://*|https://*) ;;
  *) printf '%s\n' 'Agent URL must start with http:// or https://.' >&2; exit 2 ;;
esac
case "$url$interval$token" in *'\n'*|*'\r'*) printf '%s\n' 'URL, interval and token cannot contain newlines.' >&2; exit 2 ;; esac
if [ "$token_file_set" = '1' ]; then
  [ -r "$token_file" ] || { printf 'Token file is not readable: %s\n' "$token_file" >&2; exit 2; }
  token=$(tr -d '\r\n' < "$token_file")
fi
if [ -z "$token" ] || [ "${#token}" -gt 512 ]; then
  printf '%s\n' 'Agent token must be 1-512 characters.' >&2
  exit 2
fi
case "$interval" in
  *[!0-9a-zA-Z.]*|'') printf '%s\n' 'Invalid interval.' >&2; exit 2 ;;
esac

package=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
case "$(uname -m)" in
  x86_64|amd64) binary="$package/bin/webterm-agent-linux-amd64" ;;
  aarch64|arm64) binary="$package/bin/webterm-agent-linux-arm64" ;;
  *) printf 'Unsupported CPU architecture: %s\n' "$(uname -m)" >&2; exit 1 ;;
esac
# The release bundle keeps architecture-specific binaries. The main installer
# also places the selected binary at /opt/webterm/bin/webterm-agent, so keep
# the standalone installer usable when it is run from that installed directory.
if [ ! -f "$binary" ] && [ -f "$package/bin/webterm-agent" ]; then
  binary="$package/bin/webterm-agent"
fi
[ -f "$binary" ] || { printf '%s\n' 'Package is missing the Agent binary for this CPU architecture.' >&2; exit 1; }

install -d -m 0755 /usr/local/bin
install -m 0755 "$binary" /usr/local/bin/webterm-agent
umask 077
printf 'WEBTERM_AGENT_URL=%s\nWEBTERM_AGENT_INTERVAL=%s\n' "$(printf '%s' "$url" | sed "s/'/'\\\\''/g" | sed "s/^/'/;s/$/'/")" "$(printf '%s' "$interval" | sed "s/'/'\\\\''/g" | sed "s/^/'/;s/$/'/")" > /etc/webterm-agent.env
printf '%s' "$token" > /etc/webterm-agent.token
chmod 0600 /etc/webterm-agent.env /etc/webterm-agent.token

service_manager=''
if command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]; then
  service_manager='systemd'
  [ -f "$package/deploy/webterm-agent.service" ] || { printf '%s\n' 'Package is missing deploy/webterm-agent.service.' >&2; exit 1; }
  install -m 0644 "$package/deploy/webterm-agent.service" /etc/systemd/system/webterm-agent.service
  systemctl daemon-reload
  systemctl enable webterm-agent >/dev/null
  systemctl restart webterm-agent 2>/dev/null || systemctl start webterm-agent
elif command -v rc-service >/dev/null 2>&1; then
  service_manager='openrc'
  [ -f "$package/deploy/webterm-agent.openrc" ] || { printf '%s\n' 'Package is missing deploy/webterm-agent.openrc.' >&2; exit 1; }
  install -m 0755 "$package/deploy/webterm-agent.openrc" /etc/init.d/webterm-agent
  rc-update add webterm-agent default >/dev/null 2>&1 || true
  rc-service webterm-agent restart >/dev/null 2>&1 || rc-service webterm-agent start
else
  service_manager='sysv'
  [ -f "$package/deploy/webterm-agent.sysv" ] || { printf '%s\n' 'Package is missing deploy/webterm-agent.sysv.' >&2; exit 1; }
  install -m 0755 "$package/deploy/webterm-agent.sysv" /etc/init.d/webterm-agent
  if command -v update-rc.d >/dev/null 2>&1; then update-rc.d webterm-agent defaults >/dev/null; fi
  if command -v chkconfig >/dev/null 2>&1; then chkconfig --add webterm-agent >/dev/null; fi
  /etc/init.d/webterm-agent restart 2>/dev/null || /etc/init.d/webterm-agent start
fi

printf '%s\n' 'WebTerm Agent installed successfully.'
printf 'Service manager: %s\n' "$service_manager"
printf '%s\n' 'Binary: /usr/local/bin/webterm-agent'
printf '%s\n' 'Configuration: /etc/webterm-agent.env (mode 600)'
printf '%s\n' 'Token: /etc/webterm-agent.token (mode 600)'

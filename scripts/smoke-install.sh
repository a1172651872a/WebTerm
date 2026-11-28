#!/bin/sh
# Destructive only inside the disposable GitHub-hosted runners used for release QA.
set -eu
[ "${GITHUB_ACTIONS-}" = true ] && [ "${RUNNER_ENVIRONMENT-}" = github-hosted ] || { echo 'Run this test on a disposable GitHub-hosted Linux runner.' >&2; exit 2; }
mode=${1:?expected staged or published}
tag=${RELEASE_TAG:?release tag required}
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
umask 077
passfile=$work/password
openssl rand -hex 24 > "$passfile"
http=18991
worker=18992
origin="http://127.0.0.1:$http"

login() {
  jq -n --rawfile pw "$passfile" '{username:"admin", password:($pw | rtrimstr("\n"))}' |
    curl -fsS -H 'Content-Type: application/json' -H 'X-WebTerm-Request: 1' --data-binary @- "$origin/api/v1/auth/login" |
    jq -e '.user.username == "admin"' >/dev/null
}

case "$mode" in
  staged)
    assets=$(cd "${2:?expected release asset directory}" && pwd)
    (cd "$assets" && sha256sum -c SHA256SUMS.txt)
    installer=$assets/webterm.sh
    package=$assets/webterm-linux.tar.gz
    digest=$(sha256sum "$package" | cut -d ' ' -f1)
    tar -xOzf "$package" webterm/install.sh | cmp - "$installer"
    # Exercise the checksum guard before any service or configuration is created.
    if sudo sh "$installer" --file "$package" --sha256 "$(printf '%064d' 0)" --port "$http" > "$work/negative" 2>&1; then
      echo 'Installer accepted an incorrect digest.' >&2; exit 1
    fi
    grep -q 'Package checksum mismatch' "$work/negative"
    test ! -e /etc/webterm/webterm.env
    set -- --file "$package" --sha256 "$digest"
    ;;
  published)
    installer=$work/webterm.sh
    curl --fail --silent --show-error --location --retry 3 \
      "$GITHUB_SERVER_URL/$GITHUB_REPOSITORY/releases/latest/download/webterm.sh" -o "$installer"
    grep -Fxq "RELEASE_VERSION='$tag'" "$installer"
    set --
    ;;
  *) echo 'Unknown test mode.' >&2; exit 2 ;;
esac
sudo sh "$installer" "$@" --bind 127.0.0.1 --port "$http" --worker-port "$worker" --admin-password-file "$passfile"
systemctl is-active --quiet webterm-sessions webterm
curl -fsS "$origin/healthz" >/dev/null
curl -fsS "http://127.0.0.1:$worker/healthz" >/dev/null
curl -fsS "$origin/" | grep -q '<div id="root"'
login
gateway_pid=$(systemctl show -p MainPID --value webterm-sessions)
[ "$gateway_pid" -gt 0 ]
key_digest=$(sudo sha256sum /etc/webterm/webterm.env | cut -d ' ' -f1)
sudo sh "$installer" "$@"
[ "$gateway_pid" = "$(systemctl show -p MainPID --value webterm-sessions)" ]
[ "$key_digest" = "$(sudo sha256sum /etc/webterm/webterm.env | cut -d ' ' -f1)" ]
login
test -x /opt/webterm/bin/webterm-agent
echo "PASS $mode $tag $(uname -m): both services healthy, first login, repeat install, gateway PID and configuration preserved."

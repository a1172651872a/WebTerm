# Deploy and operate WebTerm

[English overview](../README.en.md) · [中文部署指南](../搭建教程.md) · [GitHub Releases](https://github.com/a1172651872a/WebTerm/releases)

## Choose an installation

| Method | When to use it | Requirements |
| --- | --- | --- |
| Native installer | Run WebTerm as a Linux system service | `amd64` or `arm64`, root access, systemd / OpenRC / SysV, connectivity to GitHub |
| Offline archive | Install on a disconnected server | Installer, archive and SHA-256 manifest from the same release |
| Docker Compose | Prefer containers or want RDP/VNC | Docker and Compose, the source checkout, network access to fetch build dependencies and images |

![The installer downloads release assets, checks SHA-256 and starts two services with separate health checks](images/deployment.png)

## One-command install

Run this in a terminal on the target Linux machine. The script runs from a local temporary file so the port and password prompts can read from your terminal.

```sh
(set -e; f=$(mktemp); trap 'rm -f "$f"' EXIT; curl -fsSL --retry 3 https://github.com/a1172651872a/WebTerm/releases/latest/download/webterm.sh -o "$f"; sudo sh "$f" --bind 127.0.0.1)
```

1. Select an external port or press Enter for `8080`. The private application port defaults to the next number, or `65534` when the external port is `65535`. Ports `1024` and above allow the installer to run both services as the dedicated `webterm` user.
2. Enter a password of at least ten characters or leave it blank to generate one. The username is `admin`. This password is used only for the first administrator. The installer starts both services and waits for each `/healthz` endpoint to respond.
3. Connect from your own computer with `ssh -L 18080:127.0.0.1:8080 user@server`, keep SSH running and visit `http://127.0.0.1:18080`. Change the example to `--bind 0.0.0.0` for direct access on a trusted private network. Use an HTTPS proxy for public access.

To review the script or pin a deployment, fetch it from a specific release. This example selects `v0.1.0`. Its installer fetches the package and checksum for the same tag.

```sh
base=https://github.com/a1172651872a/WebTerm/releases/download/v0.1.0
curl -fsSLo webterm.sh "$base/webterm.sh"
less webterm.sh
sudo sh ./webterm.sh --bind 127.0.0.1 --port 8080
```

### Options and unattended installation

| Option | Effect |
| --- | --- |
| `--port N`, `--worker-port N` | External and internal ports. Choose different values. |
| `--bind 127.0.0.1` / `--bind 0.0.0.0` | Loopback or all interfaces. The script defaults to all interfaces. This guide explicitly selects loopback. |
| `--secure-cookie` | Sets the `Secure` cookie flag for HTTPS access. |
| `--admin-password-file PATH` | Reads the initial administrator password from a file. Use mode `0600`. |
| `--version vX.Y.Z`, `--repo OWNER/REPO` | Selects a specific tag or a GitHub fork that provides compatible release assets. |
| `--file PATH`, `--url URL` | Selects an offline archive or an explicit package URL. Use one input at a time. |
| `--sha256 HEX` | Supplies an expected 64-character digest. The normal GitHub path reads the release manifest automatically. |

Provision a root-readable password file using your existing secret-management process before running the following example. Use your configured ports when checking health.

```sh
sudo sh ./webterm.sh --port 8080 --worker-port 8081 --bind 127.0.0.1 \
  --admin-password-file /root/webterm-admin-password
curl -fsS http://127.0.0.1:8080/healthz
curl -fsS http://127.0.0.1:8081/healthz
```

### Offline install

On a connected machine, fetch `webterm.sh`, `webterm-linux.tar.gz` and `SHA256SUMS.txt` from the same release page and copy them to one directory on the target. Check both downloaded files and then install. This example uses `sha256sum`.

```sh
awk '$2 == "webterm.sh" || $2 == "webterm-linux.tar.gz"' SHA256SUMS.txt > install-checksums.txt
[ "$(wc -l < install-checksums.txt)" -eq 2 ] && sha256sum -c install-checksums.txt && \
  sudo sh ./webterm.sh --file ./webterm-linux.tar.gz --bind 127.0.0.1
```

The archive contains the server and agent for both architectures, compiled frontend assets, service definitions for all three init systems, and third-party license notices. ZIP installs via `--file` require `unzip`.

## HTTPS and optional services

Point your DNS record to the proxy and let it terminate HTTPS. With WebTerm installed using `--bind 127.0.0.1 --port 8080 --secure-cookie`, the following Caddy configuration forwards both HTTP and terminal WebSocket traffic to the gateway. Substitute your own domain.

```caddyfile
term.example.com {
    reverse_proxy 127.0.0.1:8080
}
```

After signing in, open **主机管理 → 添加主机** (Hosts → Add host). Compare the SSH fingerprint with one obtained from the host console. To collect metrics through a separate agent, use **运维中心 → Agent 采集** to issue a host-specific token, transfer the extracted release to the monitored machine, and inspect `install-agent.sh --help`. Supply the endpoint shown in the interface and prefer `--token-file` for its token.

From a source checkout, Compose builds the application images and starts a gateway, a worker and a private `guacd` service for RDP/VNC. This example binds the published port to loopback. The first password is written inside the data volume.

```sh
WEBTERM_PORT=127.0.0.1:8080 docker compose -f deploy/docker-compose.yml up -d --build
docker compose -f deploy/docker-compose.yml exec -T sessions cat /app/data/initial-password
```

## Upgrades, backups and recovery

Rerun the one-command installation for a routine upgrade, using the same port, bind and cookie settings. Omitted overrides reuse the installed configuration. The installer replaces the binaries and restarts the worker. When gateway settings match, it keeps the session service running. Changing the listener, ports or cookie mode, or restarting the gateway, requires clients to reconnect.

For a consistent native backup, stop both services in a maintenance window and archive the data with the master key. This example uses systemd. Encrypt backups and restrict access because they contain the key.

```sh
sudo systemctl stop webterm webterm-sessions
sudo sh -c 'umask 077; tar -C / -czf /root/webterm-backup.tar.gz var/lib/webterm etc/webterm'
sudo systemctl start webterm-sessions
sudo systemctl start webterm
```

Restore both directories while services are stopped. Set the data owner to `webterm:webterm` and the environment file mode to `0600`, then start `webterm-sessions` followed by `webterm`. For rollback, use the matching prior binaries and a consistent pre-upgrade backup. Compose deployments use two named volumes, `webterm-data` and `webterm-web`. To rebuild and replace the worker alone, run:

```sh
docker compose -f deploy/docker-compose.yml build webterm
docker compose -f deploy/docker-compose.yml up -d --no-deps webterm
```

## Troubleshooting and release builds

| Symptom | First check |
| --- | --- |
| Release download returns 404 or the checksum fails | Confirm the tag, repository and listed assets. Fetch the manifest and archive again from the same tag. |
| Browser cannot reach the login page | Check both `/healthz` endpoints on the server and the configured bind address, port, SSH forward or proxy. |
| Login cookie does not persist over HTTP | Use the configured HTTPS domain when `--secure-cookie` is enabled. |
| SSH host key changed | Verify the new fingerprint at the target console and confirm why it changed before updating trust. |
| Need service status or logs | On systemd, run `journalctl -u webterm -u webterm-sessions -n 100`. Use `rc-service webterm status` on OpenRC or `/etc/init.d/webterm status` on SysV. |

To build release assets, use Go 1.24, Node.js 22.12+, npm, PowerShell 7 and `tar`. From the source root, the following builds the frontend, audits dependency licenses, cross-compiles the server and agent, and writes archives, installer and checksums in `release/`.

```powershell
./scripts/package.ps1 -Repository a1172651872a/WebTerm -Version v0.1.0
```

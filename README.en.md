# WebTerm

[English](README.en.md) · [简体中文](README.md) · [Deployment guide](docs/deployment.en.md) · [Download a release](https://github.com/a1172651872a/WebTerm/releases/latest)

WebTerm is a self-hosted browser workspace for remote terminals, files and Linux host metrics. Inspect a CPU spike, open a shell to read the logs, then switch to the file panel to review a configuration, all on the same host. Connection credentials and session data stay on infrastructure you manage.

![WebTerm showing resource charts and the file browser for a demonstration host](docs/images/files.png)

| What you can do | How it works |
| --- | --- |
| **Connect to multiple hosts** | Group and search hosts, confirm SSH fingerprints, and authenticate with a password, a key or a keyboard-interactive challenge. Keep separate terminal tabs for different machines. |
| **Work with files** | Browse directories over SFTP, upload and download files, edit text and inspect permissions. Switch between table and grid views. |
| **Watch host activity** | Inspect CPU, memory, disk, network and process data. Collect over SSH or install the separate metrics agent. Available fields depend on the target system and collection method. |
| **Keep a shell open through an app restart** | A dedicated service owns terminal connections. Routine application restarts can leave it running. Recovery after a gateway restart or network loss depends on the remote shell and `tmux`. |
| **Delegate access** | Keep each user’s hosts and credentials separate, manage permissions and two-factor authentication, issue time-limited terminal shares, and inspect audit events. Shares can allow viewing or input. |
| **Add optional integrations** | Connect RDP/VNC desktops through `guacd` or configure personal and shared AI endpoints with model access controls. SSH, SFTP and monitoring work independently. |

## One-command Linux installation

Run the line below on the Linux server. It downloads the release installer from GitHub, prompts for the port and first administrator password, and checks the SHA-256 of the package from the same release. From a Git checkout, you can instead run `sudo sh ./webterm.sh --bind 127.0.0.1`.

```sh
(set -e; f=$(mktemp); trap 'rm -f "$f"' EXIT; curl -fsSL --retry 3 https://github.com/a1172651872a/WebTerm/releases/latest/download/webterm.sh -o "$f"; sudo sh "$f" --bind 127.0.0.1)
```

- **Platform** — Linux `x86_64` or `aarch64` with systemd, OpenRC or SysV init. Bring root access, `tar`, `base64`, `curl` or `wget`, and `sha256sum` or `shasum`.
- **First sign-in** — The default port is `8080` and the administrator is `admin`. Leave the password blank to generate one. The initial install prints it and stores it in `/var/lib/webterm/initial-password`. Read it on the server with `sudo cat`, change it in Settings, then remove the file.
- **Reach the interface** — The example binds to server loopback. Forward that address over SSH as shown below or configure an HTTPS reverse proxy. On an access-controlled private network, `--bind 0.0.0.0` enables direct access.

```sh
# On your own computer, replace user@server with your SSH login.
ssh -L 18080:127.0.0.1:8080 user@server
# Keep SSH open and visit http://127.0.0.1:18080 in your local browser.
```

On the server, `curl -fsS http://127.0.0.1:8080/healthz` checks the gateway. Substitute the port you chose during installation. For HTTPS, offline installs, upgrades and backups, see the [deployment guide](docs/deployment.en.md).

## A tour of the workspace

### 1 · Sign in to your instance

Sign in using the administrator credential from installation. Change the initial password in Settings. Give additional users permissions appropriate to their work. The screenshots show the current Chinese-language interface, with English navigation cues below.

![Sign-in page with the workspace features on the left and account form on the right](docs/images/login.png)

### 2 · Add a host and verify its identity

Open **主机管理** (Hosts) and click **添加主机** (Add host). Enter the address, port, username and authentication method. Compare the displayed `SHA256:` fingerprint with the target server’s public key fingerprint obtained through a trusted channel before accepting it. Groups in the sidebar let you move between environments.

![Grouped host inventory showing the example Atlas, Lab and Lumen environments](docs/images/hosts.png)

### 3 · Open a terminal and inspect files

Select the host and choose **终端 → 打开终端** (Terminal → Open terminal). Tabs let you return to an existing session. Choose **文件** (Files) to browse the SSH host’s SFTP directories or open text in the editor. These images were captured from the running application with fixture hosts, directory entries and telemetry. The terminal below is a loopback demonstration session.

![A connected demonstration terminal displaying a directory listing and release version](docs/images/terminal.png)

## Services and storage

| Component | Default location | Purpose |
| --- | --- | --- |
| `webterm-sessions` | Public-facing port `8080` | Owns terminal sessions and browser HTTP/WebSocket traffic. Point a reverse proxy here. |
| `webterm` | `127.0.0.1:8081` | Handles application requests on loopback. |
| SQLite, sessions and recordings | `/var/lib/webterm/` | Persistent application data to include in backups. |
| Configuration and master key | `/etc/webterm/webterm.env` | Mode `0600`. Restoring encrypted credentials requires the original master key. |
| Program and frontend | `/opt/webterm/` | Binaries for the selected architecture, static files and the optional agent installer. |

## Run from source

Use Go 1.24 or compatible, Node.js 22.12+ and npm. From the repository root, build the frontend and start a local instance.

```sh
(cd web && npm ci && npm run build)
export WEBTERM_MASTER_KEY="$(openssl rand -base64 32)"
go run ./cmd/webterm -listen 127.0.0.1:8080 -data ./data -web ./web/dist
```

Read the first password from `data/initial-password`. Save the master key securely and reuse it whenever you reopen that database. The [deployment guide](docs/deployment.en.md) covers containers and release builds.

## License

WebTerm uses the **Apache License 2.0**, which permits use, modification and redistribution, including commercial use. Redistributors must preserve the license and applicable notices and identify modified files. Dependencies retain their own terms. Release archives contain a license inventory and the corresponding texts. [LICENSE](LICENSE) · [NOTICE](NOTICE)

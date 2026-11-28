## Linux 一键安装 · One-command Linux install

在 Linux 服务器运行下方命令。安装器从本发行版下载程序，校验 SHA-256，并询问端口和初始管理员密码。示例仅监听本机，适合 SSH 转发或 HTTPS 反向代理。

Run the command on the target server. It downloads this release, verifies the package digest and prompts for the port and administrator password. This example binds to loopback for an SSH tunnel or HTTPS reverse proxy.

```sh
(set -e; f=$(mktemp); trap 'rm -f "$f"' EXIT; curl -fsSL --retry 3 @RELEASE_BASE@/webterm.sh -o "$f"; sudo sh "$f" --bind 127.0.0.1)
```

| Asset | 用途 · Purpose |
| --- | --- |
| `webterm.sh` | 安装和升级 · Installer pinned to @RELEASE_TAG@ |
| `webterm-linux.tar.gz` | 推荐的离线包，含两个架构 · Linux server, agent and frontend for amd64 and arm64 |
| `webterm-linux.zip` | ZIP 格式的同内容包 · Same contents in ZIP format |
| `SHA256SUMS.txt` | 下载校验 · SHA-256 checksums for the release assets |
| `release-tag.txt` | 供源码安装器解析最新标签 · Stable version pointer for source checkouts |

[中文介绍与截图](https://github.com/a1172651872a/WebTerm/blob/@RELEASE_TAG@/README.md) · [English overview and screenshots](https://github.com/a1172651872a/WebTerm/blob/@RELEASE_TAG@/README.en.md)

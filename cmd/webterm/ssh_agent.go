package main

import (
	"fmt"
	"net"
	"os"
	"strings"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// forwardSSHAgent installs the x/crypto forwarding handler on a client.  The
// handler is inert until a remote session requests auth-agent forwarding, so a
// host can keep its normal password/key login while still making the local
// service agent available to commands launched inside the terminal.
func (a *App) forwardSSHAgent(client *ssh.Client, h host) error {
	socket := strings.TrimSpace(os.Getenv("WEBTERM_SSH_AGENT_SOCK"))
	if socket == "" {
		socket = strings.TrimSpace(os.Getenv("SSH_AUTH_SOCK"))
	}
	if socket == "" {
		return fmt.Errorf("主机已启用 SSH Agent 转发，但服务端没有设置 WEBTERM_SSH_AGENT_SOCK 或 SSH_AUTH_SOCK")
	}
	probe, err := net.Dial("unix", socket)
	if err != nil {
		return fmt.Errorf("无法连接服务端 SSH Agent: %w", err)
	}
	_ = probe.Close()
	if err := agent.ForwardToRemote(client, socket); err != nil {
		return fmt.Errorf("初始化 SSH Agent 转发失败: %w", err)
	}
	return nil
}

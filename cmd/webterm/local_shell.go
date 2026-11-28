package main

import (
	"context"
	"fmt"
	"os"
	"strings"
)

func localShellEnabled() bool { return os.Getenv("WEBTERM_LOCAL_SHELL_ENABLED") == "1" }

func localShellEnv() []string {
	values := []string{}
	for _, v := range os.Environ() {
		if !strings.HasPrefix(strings.ToUpper(v), "WEBTERM_") {
			values = append(values, v)
		}
	}
	return append(values, "TERM=xterm-256color")
}

func (term *terminalSession) dialLocal(ctx context.Context) (*terminalBackend, error) {
	if !localShellEnabled() {
		return nil, fmt.Errorf("本地 Shell 未启用，请在部署配置中设置 WEBTERM_LOCAL_SHELL_ENABLED=1")
	}
	var role string
	if term.app.db.QueryRow("SELECT role FROM users WHERE id=? AND disabled=0", term.UserID).Scan(&role) != nil || role != "admin" {
		return nil, fmt.Errorf("本地 Shell 仅允许管理员使用")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	stream, err := startLocalShell(term.app.dataDir)
	if err != nil {
		return nil, err
	}
	term.Persistent = false
	return &terminalBackend{stdin: stream, stdout: stream, native: stream, release: func(bool) { _ = stream.Close() }, done: make(chan struct{})}, nil
}

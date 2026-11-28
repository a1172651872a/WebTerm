package main

import (
	"context"
	"net/http"
	"strings"
	"time"
)

// Directory navigation only submits cd to an idle foreground shell. Refuse
// editors, transfers, partial input and input that changed during the probe.
func (a *App) setTerminalCWD(w http.ResponseWriter, r *http.Request, u user) {
	a.mu.Lock()
	term := a.terms[r.PathValue("id")]
	a.mu.Unlock()
	if term == nil || term.UserID != u.ID || !a.currentPermission(u.ID, term.HostID, "terminal.write") || !a.currentPermission(u.ID, term.HostID, "sftp.browse") {
		apiError(w, 403, "CWD_PERMISSION_DENIED", "终端不存在或没有目录联动权限")
		return
	}
	if !term.Persistent {
		apiError(w, 409, "CWD_UNSUPPORTED", "此终端未启用 tmux；可使用终端进入当前目录按钮")
		return
	}
	var input struct {
		Path string `json:"path"`
	}
	if !decodeBody(w, r, &input) {
		return
	}
	path, ok := cleanRemotePath(input.Path)
	if !ok || strings.ContainsAny(path, "\r\n\x00") {
		apiError(w, 400, "PATH_INVALID", "目录路径无效")
		return
	}
	term.writeMu.Lock()
	serial := term.inputSerial
	busy := len(term.guard.line) > 0 || term.guard.pending != "" || term.guard.alternate || time.Now().Before(term.guard.zmodemUntil)
	term.writeMu.Unlock()
	if busy {
		apiError(w, 409, "CWD_BUSY", "终端正在输入、编辑或传输，暂不改变工作目录")
		return
	}
	h, err := a.loadUserHost(term.HostID, u.ID)
	if err != nil || terminalHostIdentity(h) != term.HostIdentity {
		apiError(w, 409, "CWD_HOST_CHANGED", "原终端主机身份已变化")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	foreground, err := a.runHostCommandContext(ctx, h, terminalTmux+"display-message -p -t "+shellQuote(term.remoteName())+" '#{pane_current_command}'")
	if err != nil {
		apiError(w, 502, "CWD_FAILED", err.Error())
		return
	}
	switch strings.TrimSpace(foreground) {
	case "sh", "bash", "zsh", "dash", "ash", "ksh", "fish":
	default:
		apiError(w, 409, "CWD_BUSY", "终端正在运行任务，保留当前工作目录")
		return
	}
	client, done, err := a.uploadClient(ctx, h)
	if err != nil {
		apiError(w, 502, "CWD_FAILED", err.Error())
		return
	}
	defer done()
	info, err := client.Stat(path)
	if err != nil || !info.IsDir() {
		apiError(w, 400, "CWD_NOT_DIRECTORY", "所选路径不是可访问目录")
		return
	}
	command := "cd -- " + shellQuote(path)
	if matchingDanger(a.dangerRules(), command) != nil {
		apiError(w, 409, "CWD_COMMAND_BLOCKED", "安全规则要求确认此目录命令，请在终端中操作")
		return
	}
	term.writeMu.Lock()
	defer term.writeMu.Unlock()
	if serial != term.inputSerial || len(term.guard.line) > 0 || term.guard.pending != "" || term.guard.alternate || ctx.Err() != nil {
		apiError(w, 409, "CWD_BUSY", "终端输入已变化，保留当前工作目录")
		return
	}
	term.mu.Lock()
	backend := term.backend
	closed := term.closed
	term.mu.Unlock()
	if backend == nil || closed || !a.currentPermission(u.ID, term.HostID, "terminal.write") {
		apiError(w, 409, "CWD_UNAVAILABLE", "终端暂不可写")
		return
	}
	accepted, _, danger := term.guard.input([]byte(command + "\r"))
	if danger != nil {
		term.guard.reset()
		apiError(w, 409, "CWD_COMMAND_BLOCKED", "安全规则禁止此目录命令")
		return
	}
	term.inputSerial++
	if _, err := backend.stdin.Write(accepted); err != nil {
		apiError(w, 502, "CWD_FAILED", err.Error())
		return
	}
	term.recorder.append("i", accepted, 0, 0)
	a.auditUser(u, term.HostID, "terminal.cwd", path, true)
	jsonOut(w, 200, map[string]any{"path": path, "submitted": true})
}

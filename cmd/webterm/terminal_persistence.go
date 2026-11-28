package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

var (
	errTerminalEnded    = errors.New("远程终端已结束")
	errTerminalMissing  = errors.New("远端原会话已结束或服务器已重启，请新建终端")
	errTerminalIdentity = errors.New("原会话所属服务器身份已变化，请新建终端")
)

type terminalBackend struct {
	client  *ssh.Client
	session *ssh.Session
	stdin   io.WriteCloser
	stdout  io.Reader
	release func(bool)
	done    chan struct{}
	once    sync.Once
	native  io.ReadWriteCloser
}

func (b *terminalBackend) close() {
	b.once.Do(func() {
		close(b.done)
		b.release(true)
		if b.session != nil {
			_ = b.session.Close()
		}
	})
}

func terminalHostIdentity(h host) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%s\x00%d\x00%s\x00%s\x00%t\x00%v", h.Address, h.Port, h.Username, h.Fingerprint, h.ForwardAgent, h.Serial))))
}

func (term *terminalSession) remoteName() string { return "wt-" + term.ID }

// Use a dedicated tmux socket and ignore user configuration. Only the random,
// WebTerm-owned session is created, attached, or destroyed.
const terminalTmux = "tmux -L webterm -f /dev/null "

func terminalCommand(client *ssh.Client, command string) (string, error) {
	return terminalForwardedCommand(client, command, false)
}

func terminalForwardedCommand(client *ssh.Client, command string, forward bool) (string, error) {
	s, err := client.NewSession()
	if err != nil {
		return "", err
	}
	defer s.Close()
	if forward {
		if err := agent.RequestAgentForwarding(s); err != nil {
			return "", err
		}
	}
	out, err := s.CombinedOutput(command)
	return strings.TrimSpace(string(out)), err
}

// A persistent shell needs one stable socket name. Each attachment updates
// the symlink to its own OpenSSH forwarding socket without injecting input.
func (term *terminalSession) agentDirectory() string {
	return `"$HOME/.webterm-agent-` + term.remoteName() + `"`
}
func (term *terminalSession) prepareAgentSocket() string {
	return `agent_dir=` + term.agentDirectory() + `; if test -L "$agent_dir"; then exit 1; fi; umask 077; mkdir -p "$agent_dir" && chmod 700 "$agent_dir" || exit 1; test -S "$SSH_AUTH_SOCK" || exit 1; ln -sfn "$SSH_AUTH_SOCK" "$agent_dir/socket" || exit 1; `
}

func (term *terminalSession) dialSSH(ctx context.Context, h host, initial bool) (*terminalBackend, error) {
	client, release, err := term.app.sshClientLeaseContext(ctx, h)
	if err != nil {
		return nil, err
	}
	stopWatch := watchSSHContext(ctx, client)
	var watchOnce sync.Once
	stop := func() { watchOnce.Do(stopWatch) }
	ok := false
	defer func() {
		stop()
		if !ok {
			release(true)
		}
	}()
	name := shellQuote(term.remoteName())
	if initial {
		output, probeErr := terminalCommand(client, "if command -v tmux >/dev/null 2>&1; then printf '__WT_TMUX__'; fi")
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		term.Persistent = probeErr == nil && output == "__WT_TMUX__"
		if term.Persistent {
			start := ""
			if term.StartCommand != "" {
				start = " " + shellQuote(term.StartCommand)
			}
			prefix := ""
			if h.ForwardAgent {
				prefix = term.prepareAgentSocket()
				command := `export SSH_AUTH_SOCK=` + term.agentDirectory() + `/socket; exec "${SHELL:-/bin/sh}" -l`
				if term.StartCommand != "" {
					command = `export SSH_AUTH_SOCK=` + term.agentDirectory() + `/socket; exec sh -c ` + shellQuote(term.StartCommand)
				}
				start = " " + shellQuote(command)
			}
			_, err = terminalForwardedCommand(client, prefix+terminalTmux+"new-session -d -s "+name+" -x 100 -y 30"+start+" \\; set-option -t "+name+" status off \\; set-window-option -t "+name+" history-limit 8000 \\; set-option -g escape-time 0", h.ForwardAgent)
			if err != nil {
				return nil, fmt.Errorf("创建远端持久会话失败: %w", err)
			}
		}
	} else {
		// Never create a replacement shell during recovery. A missing session
		// means the original task is gone, not that it ran successfully.
		output, err := terminalCommand(client, "if "+terminalTmux+"has-session -t "+name+" 2>/dev/null; then printf '__WT_PRESENT__'; else printf '__WT_MISSING__'; fi")
		if err != nil {
			return nil, err
		}
		if output == "__WT_MISSING__" {
			return nil, errTerminalMissing
		}
		if output != "__WT_PRESENT__" {
			return nil, errors.New("无法确认远端原会话，正在重试")
		}
	}
	s, err := client.NewSession()
	if err != nil {
		return nil, err
	}
	defer func() {
		if !ok {
			_ = s.Close()
		}
	}()
	if h.ForwardAgent {
		if err := agent.RequestAgentForwarding(s); err != nil {
			return nil, fmt.Errorf("目标服务器拒绝 SSH Agent 转发: %w", err)
		}
	}
	stdin, err := s.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := s.StdoutPipe()
	if err != nil {
		return nil, err
	}
	modes := ssh.TerminalModes{ssh.ECHO: 1, ssh.TTY_OP_ISPEED: 38400, ssh.TTY_OP_OSPEED: 38400}
	if err := s.RequestPty("xterm-256color", 30, 100, modes); err != nil {
		return nil, err
	}
	if term.Persistent {
		prefix := ""
		if h.ForwardAgent {
			prefix = term.prepareAgentSocket()
		}
		err = s.Start(prefix + "exec " + terminalTmux + "attach-session -d -t " + name)
	} else if term.StartCommand != "" {
		err = s.Start(term.StartCommand)
	} else {
		err = s.Shell()
	}
	if err != nil {
		return nil, err
	}
	stop()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	ok = true
	return &terminalBackend{client: client, session: s, stdin: stdin, stdout: stdout, release: release, done: make(chan struct{})}, nil
}

func (term *terminalSession) startBackend(b *terminalBackend) bool {
	term.mu.Lock()
	if term.closed || term.stopped {
		term.mu.Unlock()
		b.close()
		return false
	}
	term.backend = b
	term.streamID = randomToken(12)
	term.output = 0
	term.replay = terminalReplay{}
	term.mu.Unlock()
	go term.read(b)
	if b.session != nil {
		go term.keepAlive(b)
		go func() { _ = b.session.Wait(); term.backendLost(b) }()
	}
	return true
}

func (term *terminalSession) backendLost(b *terminalBackend) {
	term.mu.Lock()
	if term.backend != b {
		term.mu.Unlock()
		return
	}
	term.backend = nil
	for peer := range term.peers {
		peer.cancel()
	}
	stopped, persistent := term.stopped, term.Persistent
	term.mu.Unlock()
	b.close()
	if stopped {
		return
	}
	if !persistent {
		term.finish(errTerminalEnded.Error())
		return
	}
	go term.recoverBackend()
}

func (term *terminalSession) ensureBackend(ctx context.Context) error {
	term.connectMu.Lock()
	defer term.connectMu.Unlock()
	term.mu.Lock()
	closed, stopped, connected := term.closed, term.stopped, term.backend != nil
	term.mu.Unlock()
	if closed || stopped {
		return errTerminalEnded
	}
	if connected {
		return nil
	}
	if !term.Persistent {
		return errTerminalEnded
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	h, err := term.app.loadUserHost(term.HostID, term.UserID)
	if err != nil {
		return err
	}
	if terminalHostIdentity(h) != term.HostIdentity {
		term.finish(errTerminalIdentity.Error())
		return errTerminalIdentity
	}
	b, err := term.dial(ctx, h, false)
	if errors.Is(err, errTerminalMissing) {
		term.finish(err.Error())
	}
	if err != nil {
		return err
	}
	if !term.startBackend(b) {
		return errTerminalEnded
	}
	return nil
}

func (term *terminalSession) recoverBackend() {
	delay := time.Second
	for {
		select {
		case <-term.done:
			return
		case <-time.After(delay):
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		err := term.ensureBackend(ctx)
		cancel()
		if err == nil || errors.Is(err, errTerminalEnded) || errors.Is(err, errTerminalMissing) || errors.Is(err, errTerminalIdentity) {
			return
		}
		delay = min(delay*2, 15*time.Second)
	}
}

func (a *App) restoreTerminals() error {
	// Ordinary shells cannot survive a backend restart. Keep their ended
	// records so an old browser receives an explicit explanation.
	if _, err := a.db.Exec("UPDATE terminal_sessions SET ended=1,end_reason=? WHERE persistent=0 AND ended=0", "原终端未启用远端持久会话，后端重启后已结束，请新建终端"); err != nil {
		return err
	}
	rows, err := a.db.Query("SELECT id,host_id,user_id,persistent,host_identity,created_at,start_command FROM terminal_sessions WHERE ended=0")
	if err != nil {
		return err
	}
	var restored []*terminalSession
	for rows.Next() {
		term := &terminalSession{app: a, done: make(chan struct{}), lastSeen: time.Now()}
		if err := rows.Scan(&term.ID, &term.HostID, &term.UserID, &term.Persistent, &term.HostIdentity, &term.CreatedAt, &term.StartCommand); err != nil {
			rows.Close()
			return err
		}
		restored = append(restored, term)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	a.mu.Lock()
	for _, term := range restored {
		a.terms[term.ID] = term
	}
	a.mu.Unlock()
	if err := a.resumeRecordings(); err != nil {
		return err
	}
	for _, term := range restored {
		go term.recoverBackend()
	}
	return nil
}

func (a *App) listTerminals(w http.ResponseWriter, r *http.Request, u user) {
	rows, err := a.db.Query("SELECT t.id,t.host_id,h.name,t.persistent,t.created_at FROM terminal_sessions t JOIN hosts h ON h.id=t.host_id AND h.owner_id=t.user_id WHERE t.user_id=? AND t.ended=0 ORDER BY t.created_at,t.id", u.ID)
	if err != nil {
		apiError(w, 500, "DB_ERROR", "无法读取终端会话")
		return
	}
	defer rows.Close()
	items := []map[string]any{}
	for rows.Next() {
		var id, hostID, name string
		var persistent bool
		var at int64
		if err := rows.Scan(&id, &hostID, &name, &persistent, &at); err != nil {
			apiError(w, 500, "DB_ERROR", "无法读取终端会话")
			return
		}
		items = append(items, map[string]any{"id": id, "hostID": hostID, "name": name, "persistent": persistent, "created_at": at})
	}
	if rows.Err() != nil {
		apiError(w, 500, "DB_ERROR", "无法读取终端会话")
		return
	}
	jsonOut(w, 200, map[string]any{"items": items})
}

func (a *App) shutdownTerminals() {
	a.mu.Lock()
	terms := make([]*terminalSession, 0, len(a.terms))
	for _, term := range a.terms {
		terms = append(terms, term)
	}
	a.mu.Unlock()
	for _, term := range terms {
		term.mu.Lock()
		term.stopped = true
		b := term.backend
		term.backend = nil
		for peer := range term.peers {
			peer.cancel()
		}
		term.stopOnce.Do(func() { close(term.done) })
		term.mu.Unlock()
		if b != nil {
			b.close()
		}
		if term.Persistent {
			term.writeMu.Lock()
			term.recorder.suspend()
			term.writeMu.Unlock()
		}
		if !term.Persistent {
			term.finish(errTerminalEnded.Error())
		}
	}
}

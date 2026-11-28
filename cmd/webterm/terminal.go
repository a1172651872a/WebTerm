package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
)

type ticket struct {
	LoginHash string
	RequestIP string
	SessionID string
	UserID    string
	Expires   time.Time
	ShareID   string
	Writable  bool
}

type terminalFrame struct {
	Type websocket.MessageType
	Data []byte
}

type terminalPeer struct {
	out    chan terminalFrame
	wake   chan struct{}
	cancel context.CancelFunc
	done   <-chan struct{}
}

const terminalReplayLimit = 1 << 20

// A circular buffer keeps the reconnect history without copying 1 MB for
// every small chunk of terminal output.
type terminalReplay struct {
	data  []byte
	start int
	size  int
}

func (b *terminalReplay) append(chunk []byte) {
	if b.data == nil {
		b.data = make([]byte, terminalReplayLimit)
	}
	capacity := len(b.data)
	if len(chunk) >= capacity {
		copy(b.data, chunk[len(chunk)-capacity:])
		b.start, b.size = 0, capacity
		return
	}
	if overflow := b.size + len(chunk) - capacity; overflow > 0 {
		b.start = (b.start + overflow) % capacity
		b.size -= overflow
	}
	end := (b.start + b.size) % capacity
	first := copy(b.data[end:], chunk)
	copy(b.data, chunk[first:])
	b.size += len(chunk)
}

func (b *terminalReplay) snapshot() []byte {
	result := make([]byte, b.size)
	if b.size == 0 {
		return result
	}
	first := copy(result, b.data[b.start:])
	copy(result[first:], b.data[:b.size-first])
	return result
}

type terminalSession struct {
	ID           string
	HostID       string
	UserID       string
	Persistent   bool
	HostIdentity string
	CreatedAt    int64
	app          *App
	backend      *terminalBackend
	connectMu    sync.Mutex
	mu           sync.Mutex
	writeMu      sync.Mutex
	peers        map[*terminalPeer]struct{}
	replay       terminalReplay
	lastSeen     time.Time
	closed       bool
	stopped      bool
	lastError    string
	streamID     string
	output       uint64
	done         chan struct{}
	stopOnce     sync.Once
	recorder     *sessionRecorder
	guard        terminalLineGuard
	StartCommand string
	inputSerial  uint64 // protected by writeMu; changes on every browser input
}

func (term *terminalSession) touch() {
	term.mu.Lock()
	if !term.closed {
		term.lastSeen = time.Now()
	}
	term.mu.Unlock()
}

// Keep the SSH transport active even when the remote shell is idle. This is
// separate from the browser WebSocket heartbeat: SSH servers and firewalls
// can expire an otherwise quiet TCP connection before the browser notices.
func (term *terminalSession) keepAlive(b *terminalBackend) {
	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-b.done:
			return
		case <-ticker.C:
		}
		result := make(chan error, 1)
		go func() { _, _, err := b.client.SendRequest("keepalive@openssh.com", true, nil); result <- err }()
		timeout := time.NewTimer(10 * time.Second)
		select {
		case <-b.done:
			timeout.Stop()
			return
		case err := <-result:
			timeout.Stop()
			if err != nil {
				term.backendLost(b)
				return
			}
		case <-timeout.C:
			term.backendLost(b)
			return
		}
	}
}

func (a *App) createTerminal(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	var input struct {
		Container   string `json:"container"`
		ChallengeID string `json:"challenge_id"`
		OTP         string `json:"otp"`
	}
	if r.ContentLength != 0 && !decodeBody(w, r, &input) {
		return
	}
	startCommand := ""
	if input.Container != "" {
		if !containerPattern.MatchString(input.Container) || !a.can(u, h.ID, "docker.manage") || !a.can(u, h.ID, "terminal.write") {
			apiError(w, 403, "PERMISSION_DENIED", "没有容器终端权限或容器名称无效")
			return
		}
		startCommand = dockerPrefix + `exec "$engine" exec -it -- ` + shellQuote(input.Container) + " /bin/sh"
	}
	if input.ChallengeID != "" && !a.consumeSSHChallenge(input.ChallengeID, h.ID, u.ID) {
		apiError(w, 409, "SSH_CHALLENGE_INVALID", "验证码挑战已过期、已使用或不属于当前主机")
		return
	}
	a.termCreateMu.Lock()
	defer a.termCreateMu.Unlock()
	a.mu.Lock()
	count := 0
	for _, term := range a.terms {
		term.mu.Lock()
		if term.UserID == u.ID && !term.closed {
			count++
		}
		term.mu.Unlock()
	}
	a.mu.Unlock()
	if count >= 10 {
		apiError(w, 429, "SESSION_LIMIT", "最多同时打开 10 个终端")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if strings.TrimSpace(input.OTP) != "" {
		ctx = withSSHOTP(ctx, input.OTP)
	}
	term := &terminalSession{ID: uuid.NewString(), HostID: h.ID, UserID: u.ID, app: a, StartCommand: startCommand, HostIdentity: terminalHostIdentity(h), CreatedAt: time.Now().UnixNano(), lastSeen: time.Now(), done: make(chan struct{})}
	b, err := term.dial(ctx, h, true)
	if err != nil {
		if term.Persistent {
			term.close()
		}
		a.auditUser(u, h.ID, "terminal.open", err.Error(), false)
		var challengeErr *sshOTPRequiredError
		if errors.As(err, &challengeErr) {
			challengeID := a.issueSSHChallenge(h.ID, u.ID, challengeErr)
			jsonOut(w, http.StatusPreconditionRequired, map[string]any{
				"error":     map[string]string{"code": "SSH_OTP_REQUIRED", "message": "SSH 服务器要求一次性验证码，请输入当前验证码后继续连接"},
				"challenge": map[string]any{"id": challengeID, "questions": challengeErr.Questions, "echoes": challengeErr.Echoes, "expires_in": 120},
			})
			return
		}
		apiError(w, 502, "SSH_CONNECT_FAILED", err.Error())
		return
	}
	if _, err := a.db.Exec("INSERT INTO terminal_sessions(id,host_id,user_id,persistent,host_identity,created_at,start_command) VALUES(?,?,?,?,?,?,?)", term.ID, h.ID, u.ID, term.Persistent, term.HostIdentity, term.CreatedAt, term.StartCommand); err != nil {
		b.close()
		term.close()
		apiError(w, 500, "DB_ERROR", "保存终端会话失败")
		return
	}
	ticketValue := randomToken(24)
	a.mu.Lock()
	a.terms[term.ID] = term
	a.tickets[tokenHash(ticketValue)] = ticket{SessionID: term.ID, UserID: u.ID, LoginHash: u.LoginHash, RequestIP: u.RequestIP, Expires: time.Now().Add(30 * time.Second)}
	a.mu.Unlock()
	term.startBackend(b)
	term.guard.rules = a.dangerRules()
	a.auditUser(u, h.ID, "terminal.open", term.ID, true)
	jsonOut(w, 201, map[string]any{"id": term.ID, "ticket": ticketValue, "persistent": term.Persistent})
}

func (term *terminalSession) read(b *terminalBackend) {
	buffer := make([]byte, 32*1024)
	for {
		n, err := b.Read(buffer)
		if n > 0 {
			chunk := append([]byte(nil), buffer[:n]...)
			term.writeMu.Lock()
			term.guard.observeOutput(chunk)
			term.recorder.append("o", chunk, 0, 0)
			term.writeMu.Unlock()
			term.mu.Lock()
			if term.backend != b {
				term.mu.Unlock()
				return
			}
			term.replay.append(chunk)
			term.output += uint64(n)
			for peer := range term.peers {
				select {
				case peer.wake <- struct{}{}:
				default:
				}
			}
			term.mu.Unlock()
		}
		if err != nil {
			term.backendLost(b)
			return
		}
	}
}

func (term *terminalSession) finish(message string) {
	term.mu.Lock()
	term.closed = true
	term.lastError = message
	b := term.backend
	term.backend = nil
	for peer := range term.peers {
		peer.cancel()
	}
	term.stopOnce.Do(func() { close(term.done) })
	term.mu.Unlock()
	_, _ = term.app.db.Exec("UPDATE terminal_sessions SET ended=1,end_reason=? WHERE id=?", message, term.ID)
	if b != nil {
		b.close()
	}
	term.writeMu.Lock()
	term.recorder.close()
	term.writeMu.Unlock()
}

func (term *terminalSession) close() {
	term.finish(errTerminalEnded.Error())
	// Serialize against an in-flight attachment so it cannot resurrect the
	// owned remote session after an explicit close or logout.
	term.connectMu.Lock()
	defer term.connectMu.Unlock()
	if term.Persistent {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		h, err := term.app.loadUserHost(term.HostID, term.UserID)
		if err == nil && terminalHostIdentity(h) == term.HostIdentity {
			client, release, err := term.app.sshClientLeaseContext(ctx, h)
			if err == nil {
				stop := watchSSHContext(ctx, client)
				_, _ = terminalCommand(client, terminalTmux+"kill-session -t "+shellQuote(term.remoteName()))
				stop()
				release(true)
			}
		}
	}
}

func (a *App) stopTerminals(match func(*terminalSession) bool) {
	a.termCreateMu.Lock()
	defer a.termCreateMu.Unlock()
	a.mu.Lock()
	toClose := []*terminalSession{}
	for id, term := range a.terms {
		if match(term) {
			toClose = append(toClose, term)
			delete(a.terms, id)
		}
	}
	for key, t := range a.tickets {
		for _, term := range toClose {
			if t.SessionID == term.ID {
				delete(a.tickets, key)
				break
			}
		}
	}
	a.mu.Unlock()
	for _, term := range toClose {
		term.close()
		_, _ = a.db.Exec("DELETE FROM terminal_sessions WHERE id=?", term.ID)
	}
}

func (a *App) createTicket(w http.ResponseWriter, r *http.Request, u user) {
	var input struct {
		SessionID string `json:"session_id"`
	}
	if !decodeBody(w, r, &input) {
		return
	}
	a.mu.Lock()
	term := a.terms[input.SessionID]
	a.mu.Unlock()
	if term == nil || term.UserID != u.ID {
		var ended int
		var reason string
		if a.db.QueryRow("SELECT ended,end_reason FROM terminal_sessions WHERE id=? AND user_id=?", input.SessionID, u.ID).Scan(&ended, &reason) == nil && ended != 0 {
			apiError(w, 410, "SESSION_CLOSED", reason)
			return
		}
		apiError(w, 404, "SESSION_NOT_FOUND", "终端会话不存在")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if err := term.ensureBackend(ctx); err != nil {
		if errors.Is(err, errTerminalEnded) || errors.Is(err, errTerminalMissing) || errors.Is(err, errTerminalIdentity) {
			term.mu.Lock()
			message := term.lastError
			term.mu.Unlock()
			if message == "" {
				message = err.Error()
			}
			apiError(w, 410, "SESSION_CLOSED", message)
		} else {
			apiError(w, 503, "SESSION_RECOVERING", "正在恢复原终端: "+err.Error())
		}
		return
	}
	value := randomToken(24)
	a.mu.Lock()
	if a.terms[input.SessionID] != term {
		a.mu.Unlock()
		apiError(w, 404, "SESSION_NOT_FOUND", "终端会话不存在")
		return
	}
	a.tickets[tokenHash(value)] = ticket{SessionID: input.SessionID, UserID: u.ID, LoginHash: u.LoginHash, RequestIP: u.RequestIP, Expires: time.Now().Add(30 * time.Second)}
	a.mu.Unlock()
	jsonOut(w, 200, map[string]string{"ticket": value})
}

func (a *App) deleteTerminal(w http.ResponseWriter, r *http.Request, u user) {
	id := r.PathValue("id")
	a.mu.Lock()
	term := a.terms[id]
	if term != nil && term.UserID == u.ID {
		delete(a.terms, id)
	} else {
		term = nil
	}
	a.mu.Unlock()
	if term == nil {
		apiError(w, 404, "SESSION_NOT_FOUND", "终端会话不存在")
		return
	}
	term.close()
	_, _ = a.db.Exec("DELETE FROM terminal_sessions WHERE id=?", id)
	a.auditUser(u, term.HostID, "terminal.close", id, true)
	w.WriteHeader(204)
}

func (a *App) terminalWS(w http.ResponseWriter, r *http.Request) {
	value := r.URL.Query().Get("ticket")
	a.mu.Lock()
	t, ok := a.tickets[tokenHash(value)]
	delete(a.tickets, tokenHash(value))
	term := a.terms[r.PathValue("id")]
	a.mu.Unlock()
	if !ok || value == "" || t.Expires.Before(time.Now()) || t.SessionID != r.PathValue("id") || term == nil || term.UserID != t.UserID || !a.ticketAccessValid(t) || !ipAllowed(a.loginPolicy().Allow, a.clientIP(r)) {
		apiError(w, 401, "WS_TICKET_INVALID", "终端连接凭证无效")
		return
	}
	var currentUser user
	currentUser.RequestIP = a.clientIP(r)
	if a.db.QueryRow("SELECT id,role FROM users WHERE id=? AND disabled=0", t.UserID).Scan(&currentUser.ID, &currentUser.Role) != nil || !a.can(currentUser, term.HostID, "terminal.open") || t.ShareID != "" && (!a.shareValid(t.ShareID, term.ID) || !a.can(currentUser, term.HostID, "terminal.share")) {
		apiError(w, 403, "PERMISSION_DENIED", "终端权限已撤销")
		return
	}
	term.writeMu.Lock()
	term.guard.rules = a.dangerRules()
	term.writeMu.Unlock()
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer conn.CloseNow()
	conn.SetReadLimit(64 * 1024)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var writable atomic.Bool
	writable.Store(a.can(currentUser, term.HostID, "terminal.write") && (t.ShareID == "" || t.Writable))
	go a.watchTerminalPermission(ctx, cancel, term, &writable, t)
	peer := &terminalPeer{out: make(chan terminalFrame, 32), wake: make(chan struct{}, 1), cancel: cancel, done: ctx.Done()}
	term.mu.Lock()
	if term.closed {
		term.mu.Unlock()
		_ = conn.Close(websocket.StatusNormalClosure, "session ended")
		return
	}
	if term.peers == nil {
		term.peers = make(map[*terminalPeer]struct{})
	}
	term.peers[peer] = struct{}{}
	term.lastSeen = time.Now()
	replay := term.replay.snapshot()
	replayControl := r.URL.Query().Get("replay_control") == "1"
	start := term.output - uint64(len(replay))
	reset := true
	if offset, err := strconv.ParseUint(r.URL.Query().Get("offset"), 10, 64); err == nil && r.URL.Query().Get("stream") == term.streamID && offset >= start && offset <= term.output {
		replay = replay[offset-start:]
		start, reset = offset, false
	}
	stream := writeJSONControl(map[string]any{"type": "stream", "stream": term.streamID, "offset": start, "reset": reset, "persistent": term.Persistent})
	backend := term.backend
	term.mu.Unlock()
	defer func() {
		term.mu.Lock()
		delete(term.peers, peer)
		term.lastSeen = time.Now()
		term.mu.Unlock()
	}()
	flowControl := r.URL.Query().Get("flow_control") == "1"
	const outputWindow = 256 * 1024
	acks := make(chan int, 64)
	go func() {
		ticker := time.NewTicker(20 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			pingCtx, stop := context.WithTimeout(ctx, 10*time.Second)
			err := conn.Ping(pingCtx)
			stop()
			if err != nil {
				cancel()
				return
			}
		}
	}()
	go func() {
		defer cancel()
		outstanding := 0
		write := func(frame terminalFrame) bool {
			if flowControl && frame.Type == websocket.MessageBinary {
				for {
					select {
					case n := <-acks:
						outstanding = max(0, outstanding-n)
					default:
						goto drained
					}
				}
			drained:
				for outstanding+len(frame.Data) > outputWindow {
					select {
					case <-ctx.Done():
						return false
					case n := <-acks:
						outstanding = max(0, outstanding-n)
					}
				}
			}
			writeCtx, stop := context.WithTimeout(ctx, 10*time.Second)
			err := conn.Write(writeCtx, frame.Type, frame.Data)
			stop()
			if err != nil {
				return false
			}
			if flowControl && frame.Type == websocket.MessageBinary {
				outstanding += len(frame.Data)
			}
			return true
		}
		if replayControl && !write(terminalFrame{websocket.MessageText, stream}) {
			return
		}
		for len(replay) > 0 {
			n := min(len(replay), 32*1024)
			if !write(terminalFrame{websocket.MessageBinary, replay[:n]}) {
				return
			}
			replay = replay[n:]
			start += uint64(n)
		}
		if replayControl && !write(terminalFrame{websocket.MessageText, writeJSONControl(map[string]any{"type": "replay_end"})}) {
			return
		}
		for {
			// Pull from the replay ring at the browser's pace. Remote stdout
			// never waits on rendering or browser acknowledgement.
			term.mu.Lock()
			if term.backend != backend {
				term.mu.Unlock()
				return
			}
			oldest := term.output - uint64(term.replay.size)
			var resetControl []byte
			if start < oldest {
				start = oldest
				if replayControl {
					resetControl = writeJSONControl(map[string]any{"type": "stream", "stream": term.streamID, "offset": start, "reset": true})
				}
			}
			available := min(int(term.output-start), 32*1024)
			var data []byte
			if available > 0 {
				data = make([]byte, available)
				pos := (term.replay.start + int(start-oldest)) % len(term.replay.data)
				first := copy(data, term.replay.data[pos:])
				copy(data[first:], term.replay.data[:available-first])
			}
			term.mu.Unlock()
			if resetControl != nil && !write(terminalFrame{websocket.MessageText, resetControl}) {
				return
			}
			if len(data) > 0 {
				if !write(terminalFrame{websocket.MessageBinary, data}) {
					return
				}
				start += uint64(len(data))
				select {
				case frame := <-peer.out:
					if !write(frame) {
						return
					}
				default:
				}
				continue
			}
			select {
			case <-ctx.Done():
				return
			case frame := <-peer.out:
				if !write(frame) {
					return
				}
			case <-peer.wake:
			case n := <-acks:
				outstanding = max(0, outstanding-n)
			}
		}
	}()
	for {
		kind, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		term.touch()
		if kind == websocket.MessageBinary {
			if !writable.Load() {
				continue
			}
			term.mu.Lock()
			b := term.backend
			term.mu.Unlock()
			if b == nil {
				return
			}
			if b != backend {
				return
			}
			term.writeMu.Lock()
			term.inputSerial++
			if time.Now().Before(term.guard.zmodemUntil) {
				permission := "sftp.download"
				if term.guard.zmodemKind == 1 {
					permission = "sftp.upload"
				}
				if !a.currentPermission(term.UserID, term.HostID, permission) {
					term.guard.zmodemUntil = time.Time{}
					term.guard.reset()
					_, _ = b.stdin.Write([]byte{24, 24, 24, 24, 24})
					term.writeMu.Unlock()
					continue
				}
			}
			accepted, command, danger := term.guard.input(data)
			if len(accepted) > 0 {
				_, err = b.stdin.Write(accepted)
				term.recorder.append("i", accepted, 0, 0)
			}
			if danger != nil {
				control := writeJSONControl(map[string]any{"type": "danger", "command": command, "rule": danger, "token": term.guard.pending})
				select {
				case peer.out <- terminalFrame{websocket.MessageText, control}:
				default:
				}
				a.auditUser(currentUser, term.HostID, "terminal.danger", danger.Description, false)
			} else if command != "" {
				a.rememberCommand(term.UserID, term.HostID, command, 0)
			}
			term.writeMu.Unlock()
			if err != nil {
				return
			}
		} else if kind == websocket.MessageText {
			var control struct {
				Type   string `json:"type"`
				Rows   int    `json:"rows"`
				Cols   int    `json:"cols"`
				Bytes  int    `json:"bytes"`
				Token  string `json:"token"`
				Accept bool   `json:"accept"`
			}
			if json.Unmarshal(data, &control) != nil {
				continue
			}
			if control.Type == "confirm" {
				if !writable.Load() {
					return
				}
				term.writeMu.Lock()
				if term.guard.pending != "" && control.Token == term.guard.pending {
					term.mu.Lock()
					b := term.backend
					term.mu.Unlock()
					command := string(term.guard.line)
					previousRule := term.guard.rule
					accepted, nextCommand, nextDanger := term.guard.resolve(control.Accept)
					if b != nil {
						_, _ = b.stdin.Write(accepted)
						term.recorder.append("i", accepted, 0, 0)
						if control.Accept {
							a.rememberCommand(term.UserID, term.HostID, command, 0)
						}
					}
					a.auditUser(currentUser, term.HostID, "terminal.confirm", previousRule.Description, control.Accept)
					if nextDanger != nil {
						select {
						case peer.out <- terminalFrame{websocket.MessageText, writeJSONControl(map[string]any{"type": "danger", "command": nextCommand, "rule": nextDanger, "token": term.guard.pending})}:
						case <-ctx.Done():
						}
					}
				}
				term.writeMu.Unlock()
			} else if control.Type == "zmodem-end" {
				term.writeMu.Lock()
				term.guard.zmodemUntil = time.Time{}
				term.guard.reset()
				term.writeMu.Unlock()
			} else if control.Type == "keepalive" {
				select {
				case peer.out <- terminalFrame{websocket.MessageText, []byte(`{"type":"pong"}`)}:
				case <-ctx.Done():
					return
				}
			} else if control.Type == "ack" && flowControl && control.Bytes > 0 && control.Bytes <= outputWindow {
				select {
				case acks <- control.Bytes:
				case <-ctx.Done():
					return
				}
			} else if control.Type == "resize" && control.Rows > 0 && control.Rows <= 500 && control.Cols > 0 && control.Cols <= 1000 {
				if t.ShareID != "" && !writable.Load() {
					continue
				}
				term.mu.Lock()
				b := term.backend
				term.mu.Unlock()
				if b != nil {
					_ = b.Resize(ctx, control.Rows, control.Cols)
					term.writeMu.Lock()
					term.recorder.append("r", nil, control.Rows, control.Cols)
					term.writeMu.Unlock()
				}
			}
		}
	}
}

func (a *App) janitor(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		a.mu.Lock()
		for key, t := range a.tickets {
			if t.Expires.Before(time.Now()) {
				delete(a.tickets, key)
			}
		}
		for id, term := range a.terms {
			term.mu.Lock()
			stale := term.closed
			term.mu.Unlock()
			if stale {
				delete(a.terms, id)
			}
		}
		a.mu.Unlock()
		_, _ = a.db.ExecContext(ctx, "DELETE FROM sessions WHERE expires_at<?", time.Now().Unix())
		_, _ = a.db.ExecContext(ctx, "DELETE FROM ai_task_checkpoints WHERE expires_at<?", time.Now().Unix())
		_, _ = a.db.ExecContext(ctx, "DELETE FROM cluster_events WHERE at<?", time.Now().Add(-48*time.Hour).Unix())
		a.pruneIdleSFTP()
		a.pruneIdleSSH()
		a.pruneUploads()
		a.pruneRecordings()
		a.pruneSSHChallenges(time.Now())
	}
}

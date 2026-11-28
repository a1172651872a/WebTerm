package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/crypto/ssh"
)

type tmuxFixture struct {
	mu       sync.Mutex
	sessions map[string]string
	created  int
}

// The remote shell state outlives each SSH connection, like a tmux server.
func persistentSSH(t *testing.T) (string, string, *tmuxFixture) {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	config := &ssh.ServerConfig{PasswordCallback: func(_ ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
		if string(password) != "test-password" {
			return nil, fmt.Errorf("bad password")
		}
		return nil, nil
	}}
	config.AddHostKey(signer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	fixture := &tmuxFixture{sessions: map[string]string{}}
	namePattern := regexp.MustCompile(`wt-[a-f0-9-]+`)
	go func() {
		for {
			tcp, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer tcp.Close()
				_, channels, requests, err := ssh.NewServerConn(tcp, config)
				if err != nil {
					return
				}
				go func() {
					for r := range requests {
						_ = r.Reply(true, nil)
					}
				}()
				for incoming := range channels {
					if incoming.ChannelType() != "session" {
						_ = incoming.Reject(ssh.UnknownChannelType, "unsupported")
						continue
					}
					channel, requests, err := incoming.Accept()
					if err != nil {
						continue
					}
					go func() {
						defer channel.Close()
						for r := range requests {
							if r.Type == "pty-req" || r.Type == "window-change" {
								_ = r.Reply(true, nil)
								continue
							}
							if r.Type != "exec" {
								_ = r.Reply(false, nil)
								continue
							}
							var payload struct{ Command string }
							if ssh.Unmarshal(r.Payload, &payload) != nil {
								_ = r.Reply(false, nil)
								continue
							}
							_ = r.Reply(true, nil)
							name := namePattern.FindString(payload.Command)
							fixture.mu.Lock()
							marker, exists := fixture.sessions[name]
							output := ""
							switch {
							case strings.Contains(payload.Command, "command -v tmux"):
								output = "__WT_TMUX__"
							case strings.Contains(payload.Command, "new-session"):
								fixture.sessions[name] = ""
								fixture.created++
							case strings.Contains(payload.Command, "has-session"):
								if exists {
									output = "__WT_PRESENT__"
								} else {
									output = "__WT_MISSING__"
								}
							case strings.Contains(payload.Command, "kill-session"):
								delete(fixture.sessions, name)
							}
							fixture.mu.Unlock()
							if strings.Contains(payload.Command, "attach-session") && exists {
								_, _ = fmt.Fprintf(channel, "READY:%s\n", marker)
								go func() {
									scanner := bufio.NewScanner(channel)
									for scanner.Scan() {
										line := scanner.Text()
										fixture.mu.Lock()
										if strings.HasPrefix(line, "marker=") {
											fixture.sessions[name] = strings.TrimPrefix(line, "marker=")
										}
										fixture.mu.Unlock()
										_, _ = fmt.Fprintln(channel, line)
									}
								}()
								continue
							}
							_, _ = channel.Write([]byte(output))
							_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
							return
						}
					}()
				}
			}()
		}
	}()
	return listener.Addr().String(), ssh.FingerprintSHA256(signer.PublicKey()), fixture
}

func openTestTerminal(t *testing.T, a *App, server *httptest.Server, cookie *http.Cookie, hostID string) map[string]any {
	t.Helper()
	response := requestJSON(t, server.Client(), "POST", server.URL+"/api/v1/hosts/"+hostID+"/terminal", nil, cookie)
	data := decodeResponse(t, response)
	if response.StatusCode != 201 {
		t.Fatalf("open: %s %+v", response.Status, data)
	}
	return data
}

func attachTestTerminal(t *testing.T, server *httptest.Server, cookie *http.Cookie, id, options string) *websocket.Conn {
	t.Helper()
	response := requestJSON(t, server.Client(), "POST", server.URL+"/api/v1/auth/ws-ticket", map[string]string{"session_id": id}, cookie)
	data := decodeResponse(t, response)
	if response.StatusCode != 200 {
		t.Fatalf("ticket: %s %+v", response.Status, data)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	url := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/terminal/" + id + "?ticket=" + data["ticket"].(string) + options
	conn, _, err := websocket.Dial(ctx, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	return conn
}

func readTestTerminal(t *testing.T, conn *websocket.Conn) (websocket.MessageType, []byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	kind, data, err := conn.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return kind, data
}

func TestTerminalRestoresOriginalRemoteShell(t *testing.T) {
	a, password := testApp(t)
	address, fingerprint, fixture := persistentSSH(t)
	hostID := operationHost(t, a, address, fingerprint)
	server := testServer(t, a)
	cookie := testLogin(t, server, "admin", password)
	data := openTestTerminal(t, a, server, cookie, hostID)
	id := data["id"].(string)
	if data["persistent"] != true {
		t.Fatal("tmux was not enabled")
	}
	conn := attachTestTerminal(t, server, cookie, id, "")
	_, ready := readTestTerminal(t, conn)
	if string(ready) != "READY:\n" {
		t.Fatalf("initial shell: %q", ready)
	}
	if err := conn.Write(context.Background(), websocket.MessageBinary, []byte("marker=original-shell\n")); err != nil {
		t.Fatal(err)
	}
	_, echo := readTestTerminal(t, conn)
	if !bytes.Contains(echo, []byte("original-shell")) {
		t.Fatal("marker missing")
	}
	a.mu.Lock()
	originalTerm := a.terms[id]
	a.mu.Unlock()
	originalTerm.mu.Lock()
	originalBackend := originalTerm.backend
	originalTerm.mu.Unlock()
	_ = originalBackend.client.Close()
	deadline := time.Now().Add(5 * time.Second)
	for {
		originalTerm.mu.Lock()
		recovered := originalTerm.backend != nil && originalTerm.backend != originalBackend
		originalTerm.mu.Unlock()
		if recovered {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("SSH transport loss did not recover automatically")
		}
		time.Sleep(10 * time.Millisecond)
	}
	conn = attachTestTerminal(t, server, cookie, id, "")
	_, ready = readTestTerminal(t, conn)
	if string(ready) != "READY:original-shell\n" {
		t.Fatalf("SSH reconnect lost original shell: %q", ready)
	}

	a.shutdownTerminals()
	resumed := &App{db: a.db, key: a.key, tickets: map[string]ticket{}, terms: map[string]*terminalSession{}}
	if err := resumed.restoreTerminals(); err != nil {
		t.Fatal(err)
	}
	resumedServer := testServer(t, resumed)
	t.Cleanup(func() { resumed.stopTerminals(func(term *terminalSession) bool { return true }) })
	list := requestJSON(t, resumedServer.Client(), "GET", resumedServer.URL+"/api/v1/terminals", nil, cookie)
	items := decodeResponse(t, list)["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["id"] != id {
		t.Fatalf("restored list: %+v", items)
	}
	conn = attachTestTerminal(t, resumedServer, cookie, id, "")
	_, ready = readTestTerminal(t, conn)
	if string(ready) != "READY:original-shell\n" {
		t.Fatalf("shell state lost: %q", ready)
	}
	fixture.mu.Lock()
	created := fixture.created
	fixture.mu.Unlock()
	if created != 1 {
		t.Fatalf("recovery created %d remote shells", created)
	}
	closed := requestJSON(t, resumedServer.Client(), "DELETE", resumedServer.URL+"/api/v1/terminals/"+id, nil, cookie)
	_ = decodeResponse(t, closed)
	if closed.StatusCode != 204 {
		t.Fatal(closed.Status)
	}
	fixture.mu.Lock()
	remaining := len(fixture.sessions)
	fixture.mu.Unlock()
	if remaining != 0 {
		t.Fatal("explicit close left remote shell alive")
	}
}

func TestTerminalRecoveryDoesNotReplaceMissingShell(t *testing.T) {
	a, password := testApp(t)
	address, fingerprint, fixture := persistentSSH(t)
	hostID := operationHost(t, a, address, fingerprint)
	server := testServer(t, a)
	cookie := testLogin(t, server, "admin", password)
	id := openTestTerminal(t, a, server, cookie, hostID)["id"].(string)
	t.Cleanup(func() { a.stopTerminals(func(term *terminalSession) bool { return true }) })
	fixture.mu.Lock()
	fixture.sessions = map[string]string{}
	fixture.mu.Unlock()
	a.mu.Lock()
	term := a.terms[id]
	a.mu.Unlock()
	term.mu.Lock()
	b := term.backend
	term.mu.Unlock()
	term.backendLost(b)
	response := requestJSON(t, server.Client(), "POST", server.URL+"/api/v1/auth/ws-ticket", map[string]string{"session_id": id}, cookie)
	data := decodeResponse(t, response)
	if response.StatusCode != 410 || data["error"].(map[string]any)["code"] != "SESSION_CLOSED" {
		t.Fatalf("missing session: %s %+v", response.Status, data)
	}
	fixture.mu.Lock()
	created := fixture.created
	fixture.mu.Unlock()
	if created != 1 {
		t.Fatal("missing shell was silently recreated")
	}
}

func TestTerminalBackgroundOutputDoesNotBlockSSH(t *testing.T) {
	a, password := testApp(t)
	address, fingerprint := mockSSH(t)
	hostID := operationHost(t, a, address, fingerprint)
	server := testServer(t, a)
	cookie := testLogin(t, server, "admin", password)
	id := openTestTerminal(t, a, server, cookie, hostID)["id"].(string)
	t.Cleanup(func() { a.stopTerminals(func(term *terminalSession) bool { return true }) })
	conn := attachTestTerminal(t, server, cookie, id, "&flow_control=1&replay_control=1")
	_, _ = readTestTerminal(t, conn)
	_, _ = readTestTerminal(t, conn)
	a.mu.Lock()
	term := a.terms[id]
	a.mu.Unlock()
	term.mu.Lock()
	b := term.backend
	term.mu.Unlock()
	payload := append(bytes.Repeat([]byte("flood\n"), 400000), []byte("FLOOD_DONE\n")...)
	written := make(chan error, 1)
	go func() { _, err := b.stdin.Write(payload); written <- err }()
	select {
	case err := <-written:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("remote output blocked on a sleeping browser")
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		term.mu.Lock()
		complete := bytes.Contains(term.replay.snapshot(), []byte("FLOOD_DONE"))
		attached := len(term.peers) > 0
		term.mu.Unlock()
		if complete {
			if !attached {
				t.Fatal("output flood disconnected browser")
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("SSH stdout stopped draining")
		}
		time.Sleep(10 * time.Millisecond)
	}
	for {
		kind, data := readTestTerminal(t, conn)
		if kind == websocket.MessageBinary {
			if err := conn.Write(context.Background(), websocket.MessageText, writeJSONControl(map[string]any{"type": "ack", "bytes": len(data)})); err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(data, []byte("FLOOD_DONE")) {
				break
			}
		}
	}
	if err := conn.Write(context.Background(), websocket.MessageBinary, []byte("AFTER_FLOOD\n")); err != nil {
		t.Fatal(err)
	}
	_, echo := readTestTerminal(t, conn)
	if !bytes.Contains(echo, []byte("AFTER_FLOOD")) {
		t.Fatalf("terminal unusable after flood: %q", echo)
	}
}

func TestTerminalListAndTicketsAreUserScoped(t *testing.T) {
	a, password := testApp(t)
	address, fingerprint := mockSSH(t)
	hostID := operationHost(t, a, address, fingerprint)
	server := testServer(t, a)
	cookie := testLogin(t, server, "admin", password)
	id := openTestTerminal(t, a, server, cookie, hostID)["id"].(string)
	t.Cleanup(func() { a.stopTerminals(func(term *terminalSession) bool { return true }) })
	other := testRegister(t, server, "other-user", "other-password-123")
	list := requestJSON(t, server.Client(), "GET", server.URL+"/api/v1/terminals", nil, other)
	if items := decodeResponse(t, list)["items"].([]any); len(items) != 0 {
		t.Fatal("other user can enumerate terminals")
	}
	ticket := requestJSON(t, server.Client(), "POST", server.URL+"/api/v1/auth/ws-ticket", map[string]string{"session_id": id}, other)
	_ = decodeResponse(t, ticket)
	if ticket.StatusCode != 404 {
		t.Fatal("other user can attach terminal")
	}
}

func TestTerminalTwoBrowsersAndCursorResume(t *testing.T) {
	a, password := testApp(t)
	address, fingerprint := mockSSH(t)
	hostID := operationHost(t, a, address, fingerprint)
	server := testServer(t, a)
	cookie := testLogin(t, server, "admin", password)
	id := openTestTerminal(t, a, server, cookie, hostID)["id"].(string)
	t.Cleanup(func() { a.stopTerminals(func(term *terminalSession) bool { return true }) })
	first := attachTestTerminal(t, server, cookie, id, "&replay_control=1")
	_, data := readTestTerminal(t, first)
	var control struct {
		Stream string
		Offset uint64
		Reset  bool
	}
	if json.Unmarshal(data, &control) != nil || !control.Reset {
		t.Fatalf("missing replay control: %s", data)
	}
	// Replay completion is an explicit control frame. Depending on whether the
	// first shell output raced the WS attach, the initial READY bytes can arrive
	// before or after replay_end; consume both without counting JSON controls as
	// terminal bytes.
	sawReady, sawReplayEnd := false, false
	for !sawReady || !sawReplayEnd {
		kind, ready := readTestTerminal(t, first)
		if kind == websocket.MessageBinary {
			control.Offset += uint64(len(ready))
			if bytes.Contains(ready, []byte("READY")) {
				sawReady = true
			}
			continue
		}
		var frame struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(ready, &frame) == nil && frame.Type == "replay_end" {
			sawReplayEnd = true
		}
	}
	second := attachTestTerminal(t, server, cookie, id, "")
	_, _ = readTestTerminal(t, second)
	if err := first.Write(context.Background(), websocket.MessageBinary, []byte("two-browsers\n")); err != nil {
		t.Fatal(err)
	}
	_, echoed := readTestTerminal(t, first)
	control.Offset += uint64(len(echoed))
	_, echoedSecond := readTestTerminal(t, second)
	if !bytes.Equal(echoed, echoedSecond) {
		t.Fatalf("browsers did not share original shell: first=%q second=%q", echoed, echoedSecond)
	}
	_ = first.CloseNow()
	first = attachTestTerminal(t, server, cookie, id, fmt.Sprintf("&replay_control=1&stream=%s&offset=%d", control.Stream, control.Offset))
	_, data = readTestTerminal(t, first)
	if json.Unmarshal(data, &control) != nil || control.Reset {
		t.Fatalf("cursor replay reset terminal: %s", data)
	}
	// The replay_end frame may follow the stream control even when the replay
	// is empty. It must be consumed before asserting the next live echo.
	for {
		kind, frame := readTestTerminal(t, first)
		if kind == websocket.MessageBinary {
			break
		}
		var marker struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(frame, &marker) == nil && marker.Type == "replay_end" {
			break
		}
	}
	if err := first.Write(context.Background(), websocket.MessageBinary, []byte("after-resume\n")); err != nil {
		t.Fatal(err)
	}
	_, echoed = readTestTerminal(t, first)
	if string(echoed) != "after-resume\n" {
		t.Fatalf("repeated old output on reconnect: %q", echoed)
	}
}

func TestTerminalPersistentHostDeleteAndLogoutCleanup(t *testing.T) {
	for _, action := range []string{"logout", "delete-host"} {
		t.Run(action, func(t *testing.T) {
			a, password := testApp(t)
			address, fingerprint, fixture := persistentSSH(t)
			hostID := operationHost(t, a, address, fingerprint)
			server := testServer(t, a)
			cookie := testLogin(t, server, "admin", password)
			id := openTestTerminal(t, a, server, cookie, hostID)["id"].(string)
			method, path := "POST", "/api/v1/auth/logout"
			if action == "delete-host" {
				method, path = "DELETE", "/api/v1/hosts/"+hostID
			}
			response := requestJSON(t, server.Client(), method, server.URL+path, nil, cookie)
			_ = decodeResponse(t, response)
			if response.StatusCode != 204 {
				t.Fatal(response.Status)
			}
			fixture.mu.Lock()
			remaining := len(fixture.sessions)
			fixture.mu.Unlock()
			if remaining != 0 {
				t.Fatal("remote persistent shell was not closed")
			}
			var count int
			if err := a.db.QueryRow("SELECT count(*) FROM terminal_sessions WHERE id=?", id).Scan(&count); err != nil || count != 0 {
				t.Fatalf("session metadata remained: %d %v", count, err)
			}
		})
	}
}

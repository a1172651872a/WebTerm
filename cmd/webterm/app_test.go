package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
)

func testApp(t *testing.T) (*App, string) {
	t.Helper()
	dir := t.TempDir()
	db := fixtureDatabase(t, dir)
	t.Cleanup(func() { _ = db.Close() })
	a := &App{db: db, key: bytes.Repeat([]byte{0x42}, 32), dataDir: dir, tickets: map[string]ticket{}, terms: map[string]*terminalSession{}, previous: map[string]cpuSample{}}
	if err := a.migrate(); err != nil {
		t.Fatal(err)
	}
	if err := a.initAdmin(dir); err != nil {
		t.Fatal(err)
	}
	password, err := os.ReadFile(filepath.Join(dir, "initial-password"))
	if err != nil {
		t.Fatal(err)
	}
	return a, strings.TrimSpace(string(password))
}

func TestInitAdminCustomPassword(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	a := &App{db: db, key: bytes.Repeat([]byte{0x42}, 32), dataDir: dir}
	if err := a.migrate(); err != nil {
		t.Fatal(err)
	}
	password := "custom'password!123"
	t.Setenv("WEBTERM_ADMIN_PASSWORD_B64", base64.StdEncoding.EncodeToString([]byte(password)))
	if err := a.initAdmin(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "initial-password")); !os.IsNotExist(err) {
		t.Fatalf("custom password created an initial password file: %v", err)
	}
	var encoded string
	if err := db.QueryRow("SELECT password_hash FROM users WHERE username=?", "admin").Scan(&encoded); err != nil {
		t.Fatal(err)
	}
	if !verifyPassword(password, encoded) {
		t.Fatal("custom password was not stored correctly")
	}
}

func requestJSON(t *testing.T, client *http.Client, method, url string, body any, cookie *http.Cookie) *http.Response {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(method, url, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-WebTerm-Request", "1")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func decodeResponse(t *testing.T, resp *http.Response) map[string]any {
	t.Helper()
	defer resp.Body.Close()
	var value map[string]any
	if resp.StatusCode != 204 && json.NewDecoder(resp.Body).Decode(&value) != nil {
		t.Fatalf("invalid JSON response: %s", resp.Status)
	}
	return value
}

func TestAppAuthHostAndAI(t *testing.T) {
	a, initialPassword := testApp(t)
	mux := http.NewServeMux()
	a.routes(mux)
	server := httptest.NewServer(a.securityHeaders(mux))
	defer server.Close()
	client := server.Client()

	login := requestJSON(t, client, "POST", server.URL+"/api/v1/auth/login", map[string]string{"username": "admin", "password": initialPassword}, nil)
	if login.StatusCode != 200 || len(login.Cookies()) == 0 {
		t.Fatalf("login failed: %s", login.Status)
	}
	cookie := login.Cookies()[0]
	_ = decodeResponse(t, login)

	hostPassword := "connection-secret-123"
	created := requestJSON(t, client, "POST", server.URL+"/api/v1/hosts", map[string]any{"name": "Test", "address": "example.com", "port": 22, "username": "root", "auth_type": "password", "password": hostPassword}, cookie)
	if created.StatusCode != 201 {
		t.Fatalf("host create failed: %s %+v", created.Status, decodeResponse(t, created))
	}
	hostData := decodeResponse(t, created)
	if _, exists := hostData["password"]; exists {
		t.Fatal("host response exposed password")
	}
	id := hostData["id"].(string)
	var encrypted []byte
	if err := a.db.QueryRow("SELECT secret FROM hosts WHERE id=?", id).Scan(&encrypted); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(encrypted, []byte(hostPassword)) {
		t.Fatal("host secret was stored in plaintext")
	}
	var wrong hostSecret
	if err := a.open("host:another-id", encrypted, &wrong); err == nil {
		t.Fatal("encrypted secret was not bound to its host")
	}

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer api-key-secret" {
			t.Errorf("AI request missing configured key")
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"OK"}}]}`))
	}))
	defer upstream.Close()
	configured := requestJSON(t, client, "PUT", server.URL+"/api/v1/ai/config", map[string]string{"url": upstream.URL, "model": "test-model", "api_key": "api-key-secret"}, cookie)
	if configured.StatusCode != 200 {
		t.Fatalf("AI configure failed: %s %+v", configured.Status, decodeResponse(t, configured))
	}
	configData := decodeResponse(t, configured)
	if _, exists := configData["api_key"]; exists || configData["has_key"] != true {
		t.Fatal("AI response leaked key or lost key state")
	}
	chat := requestJSON(t, client, "POST", server.URL+"/api/v1/ai/chat", map[string]string{"prompt": "test"}, cookie)
	if chat.StatusCode != 200 || decodeResponse(t, chat)["answer"] != "OK" {
		t.Fatal("AI chat failed")
	}

	changed := requestJSON(t, client, "PUT", server.URL+"/api/v1/auth/password", map[string]string{"old_password": initialPassword, "new_password": "a-stronger-password-123"}, cookie)
	if changed.StatusCode != 204 {
		t.Fatalf("password change failed: %s %+v", changed.Status, decodeResponse(t, changed))
	}
	_ = decodeResponse(t, changed)
	if _, err := os.Stat(filepath.Join(a.dataDir, "initial-password")); !os.IsNotExist(err) {
		t.Fatal("initial password file was not removed")
	}
	me := requestJSON(t, client, "GET", server.URL+"/api/v1/auth/me", nil, cookie)
	if me.StatusCode != 401 {
		t.Fatal("old session remained valid after password change")
	}
	_ = decodeResponse(t, me)
}

func TestParseMetrics(t *testing.T) {
	raw := "__CPU__\ncpu  10 0 5 70 5 0 0 0\n__MEM__\nMemTotal: 1000 kB\nMemAvailable: 250 kB\nSwapTotal: 100 kB\nSwapFree: 90 kB\n__LOAD__\n1.00 0.50 0.25 1/10 123\n__DISK__\n/dev/sda 1000 400 600 40% /\n__NET__\neth0: 100 0 0 0 0 0 0 0 200 0 0 0 0 0 0 0\n__UPTIME__\n86400.00 0.00\n__SYS__\nnode1\nLinux 6.0 x86_64\nDebian GNU/Linux\n"
	result, sample := parseMetrics(raw)
	if result["memory_percent"] != 75.0 || result["disk_percent"] != 40.0 || result["disk_total"] != uint64(1000*1024) || sample.RX != 100 || sample.TX != 200 || sample.Total != 90 || sample.Idle != 75 {
		t.Fatalf("unexpected metrics: %+v %+v", result, sample)
	}
}

func TestMetricsCompleteRejectsPartialResponse(t *testing.T) {
	complete, _ := parseMetrics("__SYS__\nnode1\nLinux 6.0 x86_64\nDebian\n__MEM__\nMemTotal: 1000 kB\nMemAvailable: 250 kB\n__DISK__\n/dev/sda 1000 400 600 40% /\n")
	if !metricsComplete(complete) {
		t.Fatal("complete metrics were rejected")
	}
	partial, _ := parseMetrics("__CPU__\ncpu 1 0 1 1 0 0\n")
	if metricsComplete(partial) {
		t.Fatal("partial metrics were accepted")
	}
	missingAvailable, _ := parseMetrics("__SYS__\nnode1\nLinux 6.0 x86_64\nDebian\n__MEM__\nMemTotal: 1000 kB\n__DISK__\n/dev/sda 1000 400 600 40% /\n")
	if metricsComplete(missingAvailable) {
		t.Fatal("metrics without MemAvailable were accepted")
	}
}

func TestMetricsCompleteAllowsMissingSysInfo(t *testing.T) {
	// A snapshot that lost the __SYS__ section (truncated read) must still be
	// accepted: hostname/kernel/os are backfilled from the per-host cache.
	result, _ := parseMetrics("__MEM__\nMemTotal: 1000 kB\nMemAvailable: 250 kB\n__DISK__\n/dev/sda 1000 400 600 40% /\n")
	if !metricsComplete(result) {
		t.Fatal("metrics without sys info were rejected")
	}
}

func TestParseMetricsSwap(t *testing.T) {
	result, _ := parseMetrics("__MEM__\nMemTotal: 1000 kB\nMemAvailable: 250 kB\nSwapTotal: 2048 kB\nSwapFree: 1024 kB\n")
	if result["swap_total"] != uint64(2048*1024) {
		t.Fatalf("unexpected swap_total: %+v", result["swap_total"])
	}
	if result["swap_used"] != uint64(1024*1024) {
		t.Fatalf("unexpected swap_used: %+v", result["swap_used"])
	}
}

func TestValidSnippet(t *testing.T) {
	if !validSnippet("磁盘占用", "df -h") {
		t.Fatal("valid snippet was rejected")
	}
	for _, bad := range [][2]string{
		{"", "df -h"},
		{"name", ""},
		{"name", "bad\x00command"},
		{strings.Repeat("x", 121), "df -h"},
	} {
		if validSnippet(bad[0], bad[1]) {
			t.Fatalf("invalid snippet accepted: %q %q", bad[0], bad[1])
		}
	}
}

func mockSSH(t *testing.T) (string, string) {
	t.Helper()
	_, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(privateKey)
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
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_, channels, requests, err := ssh.NewServerConn(conn, config)
				if err != nil {
					return
				}
				go ssh.DiscardRequests(requests)
				for channel := range channels {
					if channel.ChannelType() != "session" {
						_ = channel.Reject(ssh.UnknownChannelType, "unsupported")
						continue
					}
					stream, requests, err := channel.Accept()
					if err != nil {
						continue
					}
					go func() {
						defer stream.Close()
						for request := range requests {
							switch request.Type {
							case "pty-req", "window-change":
								_ = request.Reply(true, nil)
							case "shell":
								_ = request.Reply(true, nil)
								_, _ = stream.Write([]byte("READY\n"))
								go func() { _, _ = io.Copy(stream, stream) }()
							default:
								_ = request.Reply(false, nil)
							}
						}
					}()
				}
			}()
		}
	}()
	return listener.Addr().String(), ssh.FingerprintSHA256(signer.PublicKey())
}

func TestTerminalWebSocket(t *testing.T) {
	a, password := testApp(t)
	address, expectedFingerprint := mockSSH(t)
	hostname, portText, err := net.SplitHostPort(address)
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(portText)
	id := uuid.NewString()
	secret, err := a.seal("host:"+id, hostSecret{Password: "test-password"})
	if err != nil {
		t.Fatal(err)
	}
	var adminID string
	if err := a.db.QueryRow("SELECT id FROM users WHERE username='admin'").Scan(&adminID); err != nil {
		t.Fatal(err)
	}
	_, err = a.db.Exec("INSERT INTO hosts(id,name,address,port,username,auth_type,secret,created_at,owner_id) VALUES(?,?,?,?,?,?,?,?,?)", id, "mock", hostname, port, "tester", "password", secret, time.Now().Unix(), adminID)
	if err != nil {
		t.Fatal(err)
	}
	h, err := a.loadHost(id)
	if err != nil {
		t.Fatal(err)
	}
	observed, err := observedFingerprint(h)
	if err != nil || observed != expectedFingerprint {
		t.Fatalf("fingerprint mismatch: %q %v", observed, err)
	}
	mux := http.NewServeMux()
	a.routes(mux)
	server := httptest.NewServer(a.securityHeaders(mux))
	defer server.Close()
	client := server.Client()
	login := requestJSON(t, client, "POST", server.URL+"/api/v1/auth/login", map[string]string{"username": "admin", "password": password}, nil)
	if login.StatusCode != 200 {
		t.Fatal(login.Status)
	}
	cookie := login.Cookies()[0]
	_ = decodeResponse(t, login)
	probed := requestJSON(t, client, "POST", server.URL+"/api/v1/hosts/"+id+"/probe", nil, cookie)
	if probed.StatusCode != 200 || decodeResponse(t, probed)["trusted"] != false {
		t.Fatal("new host should require fingerprint confirmation")
	}
	trusted := requestJSON(t, client, "POST", server.URL+"/api/v1/hosts/"+id+"/trust", map[string]string{"fingerprint": observed}, cookie)
	if trusted.StatusCode != 200 {
		t.Fatalf("fingerprint trust failed: %s", trusted.Status)
	}
	_ = decodeResponse(t, trusted)
	created := requestJSON(t, client, "POST", server.URL+"/api/v1/hosts/"+id+"/terminal", nil, cookie)
	if created.StatusCode != 201 {
		t.Fatalf("terminal create: %s %+v", created.Status, decodeResponse(t, created))
	}
	sessionID := decodeResponse(t, created)["id"].(string)
	defer a.stopTerminals(func(term *terminalSession) bool { return term.ID == sessionID })
	issued := requestJSON(t, client, "POST", server.URL+"/api/v1/auth/ws-ticket", map[string]string{"session_id": sessionID}, cookie)
	if issued.StatusCode != 200 {
		t.Fatal(issued.Status)
	}
	value := decodeResponse(t, issued)["ticket"].(string)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/terminal/" + sessionID + "?ticket=" + value
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	_, ready, err := conn.Read(ctx)
	if err != nil || !bytes.Contains(ready, []byte("READY")) {
		t.Fatalf("missing terminal output: %q %v", ready, err)
	}
	if err := conn.Write(ctx, websocket.MessageBinary, []byte("hello\n")); err != nil {
		t.Fatal(err)
	}
	_, echoed, err := conn.Read(ctx)
	if err != nil || !bytes.Contains(echoed, []byte("hello")) {
		t.Fatalf("terminal echo failed: %q %v", echoed, err)
	}
	closed := requestJSON(t, client, "DELETE", server.URL+"/api/v1/terminals/"+sessionID, nil, cookie)
	if closed.StatusCode != 204 {
		t.Fatal(closed.Status)
	}
	_ = decodeResponse(t, closed)
	second := requestJSON(t, client, "POST", server.URL+"/api/v1/auth/ws-ticket", map[string]string{"session_id": sessionID}, cookie)
	if second.StatusCode != 404 {
		t.Fatal("closed terminal still accepted tickets")
	}
	_ = decodeResponse(t, second)
}

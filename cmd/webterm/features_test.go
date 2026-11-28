package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"encoding/pem"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"sync"
	"testing"

	"golang.org/x/crypto/ssh"
)

func testServer(t *testing.T, a *App) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	a.routes(mux)
	server := httptest.NewServer(a.securityHeaders(mux))
	t.Cleanup(server.Close)
	return server
}

func testLogin(t *testing.T, server *httptest.Server, username, password string) *http.Cookie {
	t.Helper()
	response := requestJSON(t, server.Client(), "POST", server.URL+"/api/v1/auth/login", map[string]string{"username": username, "password": password}, nil)
	if response.StatusCode != http.StatusOK || len(response.Cookies()) == 0 {
		t.Fatalf("login %s: %s %+v", username, response.Status, decodeResponse(t, response))
	}
	cookie := response.Cookies()[0]
	_ = decodeResponse(t, response)
	return cookie
}

func testRegister(t *testing.T, server *httptest.Server, username, password string) *http.Cookie {
	t.Helper()
	response := requestJSON(t, server.Client(), "POST", server.URL+"/api/v1/auth/register", map[string]string{"username": username, "password": password}, nil)
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("register %s: %s %+v", username, response.Status, decodeResponse(t, response))
	}
	_ = decodeResponse(t, response)
	return testLogin(t, server, username, password)
}

func TestRegistrationIsolationAndCredentialEdits(t *testing.T) {
	a, password := testApp(t)
	server := testServer(t, a)
	admin := testLogin(t, server, "admin", password)
	bob := testRegister(t, server, "bob", "bob-password-123")

	created := requestJSON(t, server.Client(), "POST", server.URL+"/api/v1/hosts", map[string]any{
		"name": "admin host", "address": "example.com", "port": 22, "username": "root", "auth_type": "password", "password": "old-secret",
	}, admin)
	if created.StatusCode != http.StatusCreated {
		t.Fatalf("create host: %s %+v", created.Status, decodeResponse(t, created))
	}
	id := decodeResponse(t, created)["id"].(string)
	listed := requestJSON(t, server.Client(), "GET", server.URL+"/api/v1/hosts", nil, bob)
	if listed.StatusCode != http.StatusOK || len(decodeResponse(t, listed)["items"].([]any)) != 0 {
		t.Fatal("another user could see admin hosts")
	}
	url := server.URL + "/api/v1/hosts/" + id
	update := func(cookie *http.Cookie, authType, pass, key, passphrase string, clearPassword, clearPassphrase bool) *http.Response {
		return requestJSON(t, server.Client(), "PUT", url, map[string]any{
			"name": "updated", "address": "example.com", "port": 22, "username": "root", "auth_type": authType,
			"password": pass, "private_key": key, "passphrase": passphrase,
			"clear_password": clearPassword, "clear_passphrase": clearPassphrase,
		}, cookie)
	}
	for _, response := range []*http.Response{
		update(bob, "password", "bad", "", "", false, false),
		requestJSON(t, server.Client(), "DELETE", url, nil, bob),
		requestJSON(t, server.Client(), "POST", url+"/probe", nil, bob),
	} {
		if response.StatusCode != http.StatusNotFound {
			t.Fatalf("host isolation: %s %+v", response.Status, decodeResponse(t, response))
		}
		_ = decodeResponse(t, response)
	}

	response := update(admin, "password", "", "", "", false, false)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("metadata edit: %s %+v", response.Status, decodeResponse(t, response))
	}
	_ = decodeResponse(t, response)
	assertSecret := func(want hostSecret) {
		t.Helper()
		h, err := a.loadHost(id)
		if err != nil {
			t.Fatal(err)
		}
		var secret hostSecret
		if err := a.open("host:"+id, h.Secret, &secret); err != nil {
			t.Fatal(err)
		}
		if secret != want {
			t.Fatalf("credentials: got %+v, want %+v", secret, want)
		}
	}
	assertSecret(hostSecret{Password: "old-secret"})
	response = update(admin, "key", "", "", "", false, false)
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("auth switch accepted missing key: %s", response.Status)
	}
	_ = decodeResponse(t, response)
	response = update(admin, "key", "second-factor", "private-key", "old-passphrase", false, false)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("switch to key: %s %+v", response.Status, decodeResponse(t, response))
	}
	_ = decodeResponse(t, response)
	response = update(admin, "key", "", "", "new-passphrase", false, false)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("passphrase edit: %s %+v", response.Status, decodeResponse(t, response))
	}
	_ = decodeResponse(t, response)
	assertSecret(hostSecret{Password: "second-factor", PrivateKey: "private-key", Passphrase: "new-passphrase"})
	response = update(admin, "key", "", "", "", true, true)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("clear optional credentials: %s %+v", response.Status, decodeResponse(t, response))
	}
	_ = decodeResponse(t, response)
	assertSecret(hostSecret{PrivateKey: "private-key"})
	response = update(admin, "password", "", "", "", false, false)
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("auth switch accepted missing password: %s", response.Status)
	}
	_ = decodeResponse(t, response)
	response = update(admin, "password", "new-secret", "", "", false, false)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("switch to password: %s %+v", response.Status, decodeResponse(t, response))
	}
	_ = decodeResponse(t, response)
	assertSecret(hostSecret{Password: "new-secret"})
}

func TestGlobalQuotaAndPersonalAI(t *testing.T) {
	a, password := testApp(t)
	var mu sync.Mutex
	var keys []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		keys = append(keys, r.Header.Get("Authorization"))
		mu.Unlock()
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"model-b"},{"id":"model-a"}]}`))
		case "/v1/chat/completions":
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"answer"}}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	server := testServer(t, a)
	admin := testLogin(t, server, "admin", password)
	bob := testRegister(t, server, "bob", "bob-password-123")
	apiURL := server.URL + "/api/v1"
	global := requestJSON(t, server.Client(), "PUT", apiURL+"/ai/global", map[string]string{"url": upstream.URL + "/v1", "model": "model-a", "api_key": "shared-key"}, admin)
	if global.StatusCode != http.StatusOK {
		t.Fatalf("global config: %s %+v", global.Status, decodeResponse(t, global))
	}
	_ = decodeResponse(t, global)
	denied := requestJSON(t, server.Client(), "GET", apiURL+"/ai/global", nil, bob)
	if denied.StatusCode != http.StatusForbidden {
		t.Fatalf("non-admin read global config: %s", denied.Status)
	}
	_ = decodeResponse(t, denied)
	plan := requestJSON(t, server.Client(), "PUT", apiURL+"/admin/ai/plans/free", map[string]any{"name": "试用", "quota": 1}, admin)
	if plan.StatusCode != http.StatusOK {
		t.Fatalf("set quota: %s %+v", plan.Status, decodeResponse(t, plan))
	}
	_ = decodeResponse(t, plan)
	config := requestJSON(t, server.Client(), "GET", apiURL+"/ai/config", nil, bob)
	if config.StatusCode != http.StatusOK {
		t.Fatalf("read AI config: %s", config.Status)
	}
	initial := decodeResponse(t, config)
	if initial["global_available"] != true || initial["source"] != "global" {
		t.Fatalf("registered user cannot use global AI: %+v", initial)
	}
	if initial["url"] != "" || initial["has_key"] != false {
		t.Fatalf("global credentials were exposed to a regular user: %+v", initial)
	}
	for _, item := range initial["global_profiles"].([]any) {
		profile := item.(map[string]any)
		if _, exposed := profile["url"]; exposed {
			t.Fatalf("global profile URL was exposed: %+v", profile)
		}
		if _, exposed := profile["has_key"]; exposed {
			t.Fatalf("global profile key state was exposed: %+v", profile)
		}
	}
	models := requestJSON(t, server.Client(), "POST", apiURL+"/ai/models", map[string]string{"scope": "personal", "url": upstream.URL + "/v1/chat/completions", "api_key": "personal-key"}, bob)
	if models.StatusCode != http.StatusOK {
		t.Fatalf("discover models: %s %+v", models.Status, decodeResponse(t, models))
	}
	items := decodeResponse(t, models)["models"].([]any)
	if len(items) != 2 || items[0] != "model-a" || items[1] != "model-b" {
		t.Fatalf("unexpected models: %+v", items)
	}
	for i, status := range []int{http.StatusOK, http.StatusTooManyRequests} {
		chat := requestJSON(t, server.Client(), "POST", apiURL+"/ai/chat", map[string]string{"prompt": "hello"}, bob)
		if chat.StatusCode != status {
			t.Fatalf("global chat %d: %s %+v", i, chat.Status, decodeResponse(t, chat))
		}
		_ = decodeResponse(t, chat)
	}
	personal := requestJSON(t, server.Client(), "PUT", apiURL+"/ai/config", map[string]string{"source": "personal", "url": upstream.URL + "/v1/chat/completions", "model": "model-b", "api_key": "personal-key"}, bob)
	if personal.StatusCode != http.StatusOK {
		t.Fatalf("personal config: %s %+v", personal.Status, decodeResponse(t, personal))
	}
	_ = decodeResponse(t, personal)
	chat := requestJSON(t, server.Client(), "POST", apiURL+"/ai/chat", map[string]string{"prompt": "own key"}, bob)
	if chat.StatusCode != http.StatusOK {
		t.Fatalf("personal chat after quota: %s %+v", chat.Status, decodeResponse(t, chat))
	}
	result := decodeResponse(t, chat)
	if result["source"] != "personal" || result["usage"].(map[string]any)["used"] != float64(1) {
		t.Fatalf("personal chat consumed global quota: %+v", result)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(keys) != 3 || keys[0] != "Bearer personal-key" || keys[1] != "Bearer shared-key" || keys[2] != "Bearer personal-key" {
		t.Fatalf("wrong AI credentials used: %+v", keys)
	}
}

func TestAIEndpointForms(t *testing.T) {
	for _, tc := range []struct{ raw, chat, models string }{
		{"https://example.com", "https://example.com/v1/chat/completions", "https://example.com/v1/models"},
		{"https://example.com/api/v1/", "https://example.com/api/v1/chat/completions", "https://example.com/api/v1/models"},
		{"https://example.com/v1/chat/completions", "https://example.com/v1/chat/completions", "https://example.com/v1/models"},
	} {
		chat, models, err := aiEndpoint(tc.raw)
		if err != nil || chat != tc.chat || models != tc.models {
			t.Fatalf("endpoint %q: %q %q %v", tc.raw, chat, models, err)
		}
	}
}

func TestKeyboardInteractivePassword(t *testing.T) {
	a, _ := testApp(t)
	_, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(privateKey)
	if err != nil {
		t.Fatal(err)
	}
	config := &ssh.ServerConfig{KeyboardInteractiveCallback: func(conn ssh.ConnMetadata, challenge ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error) {
		answers, err := challenge(conn.User(), "", []string{"Password: "}, []bool{false})
		if err != nil || len(answers) != 1 || answers[0] != "interactive-password" {
			return nil, fmt.Errorf("invalid interactive answer: %v", err)
		}
		return nil, nil
	}}
	config.AddHostKey(signer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_, channels, requests, err := ssh.NewServerConn(conn, config)
				if err == nil {
					go ssh.DiscardRequests(requests)
					for channel := range channels {
						_ = channel.Reject(ssh.UnknownChannelType, "unsupported")
					}
				}
			}()
		}
	}()
	hostname, portText, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(portText)
	secret, err := a.seal("host:test", hostSecret{Password: "interactive-password"})
	if err != nil {
		t.Fatal(err)
	}
	client, err := a.sshClient(host{ID: "test", Address: hostname, Port: port, Username: "tester", AuthType: "password", Fingerprint: ssh.FingerprintSHA256(signer.PublicKey()), Secret: secret})
	if err != nil {
		t.Fatalf("keyboard-interactive auth: %v", err)
	}
	_ = client.Close()
}

func TestKeyboardInteractivePasswordAndOTP(t *testing.T) {
	a, _ := testApp(t)
	_, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(privateKey)
	if err != nil {
		t.Fatal(err)
	}
	config := &ssh.ServerConfig{KeyboardInteractiveCallback: func(conn ssh.ConnMetadata, challenge ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error) {
		answers, err := challenge(conn.User(), "", []string{"Password: ", "Verification code: "}, []bool{false, false})
		if err != nil || len(answers) != 2 || answers[0] != "interactive-password" || answers[1] != "123456" {
			return nil, fmt.Errorf("invalid password/otp answers: %v", err)
		}
		return nil, nil
	}}
	config.AddHostKey(signer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_, channels, requests, err := ssh.NewServerConn(conn, config)
				if err == nil {
					go ssh.DiscardRequests(requests)
					for channel := range channels {
						_ = channel.Reject(ssh.UnknownChannelType, "unsupported")
					}
				}
			}()
		}
	}()
	hostname, portText, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(portText)
	secret, err := a.seal("host:test", hostSecret{Password: "interactive-password", OTP: "123456"})
	if err != nil {
		t.Fatal(err)
	}
	client, err := a.sshClient(host{ID: "test", Address: hostname, Port: port, Username: "tester", AuthType: "password", Fingerprint: ssh.FingerprintSHA256(signer.PublicKey()), Secret: secret})
	if err != nil {
		t.Fatalf("keyboard-interactive password plus OTP: %v", err)
	}
	_ = client.Close()
}

func TestEncryptedKeyWithSecondFactor(t *testing.T) {
	a, _ := testApp(t)
	_, hostKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hostSigner, err := ssh.NewSignerFromKey(hostKey)
	if err != nil {
		t.Fatal(err)
	}
	_, userKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	userSigner, err := ssh.NewSignerFromKey(userKey)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKeyWithPassphrase(userKey, "test", []byte("key-passphrase"))
	if err != nil {
		t.Fatal(err)
	}
	config := &ssh.ServerConfig{PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
		if !bytes.Equal(key.Marshal(), userSigner.PublicKey().Marshal()) {
			return nil, fmt.Errorf("wrong public key")
		}
		return nil, &ssh.PartialSuccessError{Next: ssh.ServerAuthCallbacks{PasswordCallback: func(_ ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
			if string(password) != "second-factor" {
				return nil, fmt.Errorf("wrong second factor")
			}
			return nil, nil
		}}}
	}}
	config.AddHostKey(hostSigner)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_, channels, requests, err := ssh.NewServerConn(conn, config)
				if err == nil {
					go ssh.DiscardRequests(requests)
					for channel := range channels {
						_ = channel.Reject(ssh.UnknownChannelType, "unsupported")
					}
				}
			}()
		}
	}()
	hostname, portText, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(portText)
	secret, err := a.seal("host:test", hostSecret{Password: "second-factor", PrivateKey: string(pem.EncodeToMemory(block)), Passphrase: "key-passphrase"})
	if err != nil {
		t.Fatal(err)
	}
	client, err := a.sshClient(host{ID: "test", Address: hostname, Port: port, Username: "tester", AuthType: "key", Fingerprint: ssh.FingerprintSHA256(hostSigner.PublicKey()), Secret: secret})
	if err != nil {
		t.Fatalf("encrypted key with second factor: %v", err)
	}
	_ = client.Close()
}

func TestLegacyDatabaseMigration(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "legacy.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`CREATE TABLE users (id TEXT PRIMARY KEY, username TEXT NOT NULL UNIQUE, password_hash TEXT NOT NULL, failed_attempts INTEGER NOT NULL DEFAULT 0, locked_until INTEGER NOT NULL DEFAULT 0);
		CREATE TABLE hosts (id TEXT PRIMARY KEY, name TEXT NOT NULL, address TEXT NOT NULL, port INTEGER NOT NULL, username TEXT NOT NULL, auth_type TEXT NOT NULL, secret BLOB NOT NULL, fingerprint TEXT NOT NULL DEFAULT '', group_name TEXT NOT NULL DEFAULT '', notes TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL);
		INSERT INTO users(id,username,password_hash) VALUES('admin-id','admin','hash');
		INSERT INTO hosts(id,name,address,port,username,auth_type,secret,created_at) VALUES('host-id','old','example.com',22,'root','password',x'01',1);`)
	if err != nil {
		t.Fatal(err)
	}
	a := &App{db: db, key: bytes.Repeat([]byte{0x42}, 32)}
	if err := a.migrate(); err != nil {
		t.Fatal(err)
	}
	var role, plan, owner string
	if err := db.QueryRow("SELECT role,plan_id FROM users WHERE id='admin-id'").Scan(&role, &plan); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT owner_id FROM hosts WHERE id='host-id'").Scan(&owner); err != nil {
		t.Fatal(err)
	}
	if role != "admin" || plan != "" || owner != "admin-id" {
		t.Fatalf("legacy values: role=%q plan=%q owner=%q", role, plan, owner)
	}
}

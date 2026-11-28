package main

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/coder/websocket"
)

func TestSessionGatewayWorkerRestartKeepsSSHAndWebSocket(t *testing.T) {
	owner, password := testApp(t)
	owner.role = "sessions"
	owner.webDir = t.TempDir()
	if err := os.WriteFile(filepath.Join(owner.webDir, "index.html"), []byte("session-service-static"), 0600); err != nil {
		t.Fatal(err)
	}
	address, fingerprint := mockSSH(t)
	hostID := operationHost(t, owner, address, fingerprint)
	worker := &App{db: owner.db, key: owner.key, role: "web", dataDir: owner.dataDir, tickets: map[string]ticket{}, terms: map[string]*terminalSession{}}
	mux := http.NewServeMux()
	worker.routes(mux)
	workerServer := httptest.NewServer(worker.securityHeaders(mux))
	workerURL, err := localUpstream(workerServer.URL)
	if err != nil {
		t.Fatal(err)
	}
	workerAddress := strings.TrimPrefix(workerServer.URL, "http://")
	gateway := httptest.NewServer(owner.sessionRouting("sessions", workerURL))
	t.Cleanup(gateway.Close)
	cookie := testLogin(t, gateway, "admin", password)
	id := openTestTerminal(t, owner, gateway, cookie, hostID)["id"].(string)
	t.Cleanup(func() { owner.stopTerminals(func(term *terminalSession) bool { return true }) })
	conn := attachTestTerminal(t, gateway, cookie, id, "")
	_, _ = readTestTerminal(t, conn)
	owner.mu.Lock()
	term := owner.terms[id]
	owner.mu.Unlock()
	term.mu.Lock()
	originalBackend := term.backend
	term.mu.Unlock()

	for i := 0; i < 3; i++ {
		workerServer.Close()
		response := requestJSON(t, gateway.Client(), "GET", gateway.URL+"/api/v1/snippets", nil, cookie)
		data := decodeResponse(t, response)
		if response.StatusCode != 503 || data["error"].(map[string]any)["code"] != "SERVICE_RESTARTING" {
			t.Fatalf("offline worker: %s %+v", response.Status, data)
		}
		for _, path := range []string{"/api/v1/auth/me", "/api/v1/hosts", "/api/v1/terminals"} {
			response := requestJSON(t, gateway.Client(), "GET", gateway.URL+path, nil, cookie)
			_ = decodeResponse(t, response)
			if response.StatusCode != 200 {
				t.Fatalf("offline session bootstrap %s: %s", path, response.Status)
			}
		}
		_ = testLogin(t, gateway, "admin", password)
		// Keep the exact browser WebSocket and SSH objects throughout the
		// outage. No reconnect ticket or remote tmux is needed in this test.
		command := []byte("while-worker-offline\n")
		if err := conn.Write(context.Background(), websocket.MessageBinary, command); err != nil {
			t.Fatal(err)
		}
		_, output := readTestTerminal(t, conn)
		if string(output) != string(command) {
			t.Fatalf("terminal stopped with worker: %q", output)
		}
		term.mu.Lock()
		sameSSH, peers := term.backend == originalBackend, len(term.peers)
		term.mu.Unlock()
		if !sameSSH || peers != 1 {
			t.Fatal("worker shutdown changed SSH transport or browser attachment")
		}
		page, err := gateway.Client().Get(gateway.URL + "/")
		if err != nil {
			t.Fatal(err)
		}
		page.Body.Close()
		if page.StatusCode != 200 {
			t.Fatal("static UI stopped with worker")
		}
		listener, err := net.Listen("tcp", workerAddress)
		if err != nil {
			t.Fatal(err)
		}
		gatewayURL, _ := localUpstream(gateway.URL)
		workerServer = httptest.NewUnstartedServer(worker.sessionRouting("web", gatewayURL))
		workerServer.Listener.Close()
		workerServer.Listener = listener
		workerServer.Start()
		response = requestJSON(t, gateway.Client(), "GET", gateway.URL+"/api/v1/snippets", nil, cookie)
		_ = decodeResponse(t, response)
		if response.StatusCode != 200 {
			t.Fatalf("worker recovery: %s", response.Status)
		}
	}
	t.Cleanup(workerServer.Close)
	// Even requests sent to the worker's private port must close the
	// actual owner session on logout; an empty worker map is not sufficient.
	logout := requestJSON(t, workerServer.Client(), "POST", workerServer.URL+"/api/v1/auth/logout", nil, cookie)
	_ = decodeResponse(t, logout)
	if logout.StatusCode != 204 {
		t.Fatal(logout.Status)
	}
	term.mu.Lock()
	closed := term.closed
	term.mu.Unlock()
	if !closed {
		t.Fatal("worker logout did not revoke session owner")
	}
}

func TestSessionGatewayUpstreamValidation(t *testing.T) {
	for _, value := range []string{"http://127.0.0.1:8081", "http://[::1]:8081"} {
		if _, err := localUpstream(value); err != nil {
			t.Fatalf("valid %s: %v", value, err)
		}
	}
	for _, value := range []string{"http://example.com", "https://127.0.0.1", "http://localhost", "http://127.0.0.1/admin", "http://user@127.0.0.1", "http://127.0.0.1?key=x"} {
		if _, err := localUpstream(value); err == nil {
			t.Fatalf("accepted upstream %s", value)
		}
	}
}

func TestSessionGatewayConfiguredPorts(t *testing.T) {
	for _, test := range []struct{ listen, sessionURL, workerListen string }{
		{"127.0.0.1:8099", "http://127.0.0.1:8099", "127.0.0.1:8100"},
		{"0.0.0.0:8899", "http://127.0.0.1:8899", "127.0.0.1:8900"},
		{"0.0.0.0:65535", "http://127.0.0.1:65535", "127.0.0.1:65534"},
	} {
		if got := sessionServiceURL(test.listen); got != test.sessionURL {
			t.Errorf("%s session URL: got %s", test.listen, got)
		}
		if got := workerServiceListen(test.listen); got != test.workerListen {
			t.Errorf("%s worker listener: got %s", test.listen, got)
		}
	}
}

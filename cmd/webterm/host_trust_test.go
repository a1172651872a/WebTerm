package main

import (
	"context"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestReacceptChangedHostFingerprint(t *testing.T) {
	a, password := testApp(t)
	address, newFingerprint := operationSSH(t)
	oldFingerprint := "SHA256:old-host-before-reinstall"
	id := operationHost(t, a, address, oldFingerprint)
	server := testServer(t, a)
	cookie := testLogin(t, server, "admin", password)
	base := server.URL + "/api/v1/hosts/" + id
	h, _ := a.loadHost(id)
	if client, err := a.sshClient(h); err == nil {
		client.Close()
		t.Fatal("changed host key accepted without confirmation")
	}
	response := requestJSON(t, server.Client(), "POST", base+"/probe", nil, cookie)
	if response.StatusCode != http.StatusOK {
		t.Fatal(response.Status)
	}
	result := decodeResponse(t, response)
	if result["changed"] != true || result["trusted"] != false || result["fingerprint"] != newFingerprint || result["previous_fingerprint"] != oldFingerprint {
		t.Fatalf("probe: %+v", result)
	}
	h, _ = a.loadHost(id)
	if h.Fingerprint != oldFingerprint {
		t.Fatal("probing automatically replaced trust")
	}
	for _, input := range []map[string]string{
		{"fingerprint": newFingerprint},
		{"fingerprint": newFingerprint, "previous_fingerprint": "stale-trust"},
		{"fingerprint": "another-new-key", "previous_fingerprint": oldFingerprint},
	} {
		response = requestJSON(t, server.Client(), "POST", base+"/trust", input, cookie)
		if response.StatusCode != http.StatusConflict {
			t.Fatalf("unconfirmed/stale replacement accepted: %s", response.Status)
		}
		_ = decodeResponse(t, response)
	}
	a.sysInfo = map[string]map[string]string{id: {"os": "old system"}}
	a.metrics = map[string]metricSnapshot{id: {}}
	response = requestJSON(t, server.Client(), "POST", base+"/trust", map[string]string{"fingerprint": newFingerprint, "previous_fingerprint": oldFingerprint}, cookie)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("replacement: %s %+v", response.Status, decodeResponse(t, response))
	}
	_ = decodeResponse(t, response)
	h, _ = a.loadHost(id)
	if h.Fingerprint != newFingerprint {
		t.Fatal("new trust not saved")
	}
	if _, ok := a.sysInfo[id]; ok {
		t.Fatal("old system info retained")
	}
	if _, ok := a.metrics[id]; ok {
		t.Fatal("old metrics retained")
	}
	client, err := a.sshClient(h)
	if err != nil {
		t.Fatalf("SSH connection after replacement: %v", err)
	}
	client.Close()
	response = requestJSON(t, server.Client(), "POST", base+"/probe", nil, cookie)
	result = decodeResponse(t, response)
	if result["changed"] != false || result["trusted"] != true {
		t.Fatalf("recheck: %+v", result)
	}
	other := testRegister(t, server, "other-user", "other-password-123")
	response = requestJSON(t, server.Client(), "POST", base+"/trust", map[string]string{"fingerprint": newFingerprint}, other)
	if response.StatusCode != http.StatusNotFound {
		t.Fatal("another user can replace host trust")
	}
	_ = decodeResponse(t, response)
}

func TestFingerprintProbeHonorsCancellation(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		conn, err := listener.Accept()
		if err == nil {
			defer conn.Close()
			buffer := make([]byte, 128)
			for {
				if _, err := conn.Read(buffer); err != nil {
					return
				}
			}
		}
	}()
	port := listener.Addr().(*net.TCPAddr).Port
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	started := time.Now()
	_, err = observedFingerprintContext(ctx, host{Address: "127.0.0.1", Port: port, Username: "root"})
	if err == nil || !strings.Contains(err.Error(), "ssh") {
		t.Fatalf("unexpected cancellation: %v", err)
	}
	if time.Since(started) > time.Second {
		t.Fatal("fingerprint handshake ignored cancellation")
	}
}

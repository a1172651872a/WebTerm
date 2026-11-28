package main

import (
	"context"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestLoginRevocationDetachesBrowserWithoutClosingShell(t *testing.T) {
	a, u, h := operationsFixture(t)
	hash := tokenHash("isolated-device-token")
	_, err := a.db.Exec("INSERT INTO sessions(token_hash,user_id,expires_at) VALUES(?,?,?)", hash, u.ID, time.Now().Add(time.Hour).Unix())
	if err != nil {
		t.Fatal(err)
	}
	ticket := ticket{UserID: u.ID, LoginHash: hash, RequestIP: "127.0.0.1"}
	term := &terminalSession{ID: "running-task", UserID: u.ID, HostID: h.ID}
	if !a.ticketAccessValid(ticket) {
		t.Fatal("valid device was rejected")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var writable atomic.Bool
	go a.watchTerminalPermission(ctx, cancel, term, &writable, ticket)
	_, _ = a.db.Exec("DELETE FROM sessions WHERE token_hash=?", hash)
	select {
	case <-ctx.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("revoked device still attached")
	}
	if term.closed || term.stopped {
		t.Fatal("device revoke terminated remote task")
	}
	if a.ticketAccessValid(ticket) {
		t.Fatal("revoked ticket can be reused")
	}
}

func TestStreamPermissionAndTrustedProxyRevalidation(t *testing.T) {
	a, u, h := operationsFixture(t)
	hash := tokenHash("stream-device")
	_, _ = a.db.Exec("INSERT INTO sessions(token_hash,user_id,expires_at) VALUES(?,?,?)", hash, u.ID, time.Now().Add(time.Hour).Unix())
	u.LoginHash, u.RequestIP = hash, "127.0.0.1"
	r := httptest.NewRequest("GET", "/api/v1/hosts/"+h.ID+"/metrics/stream", nil)
	r.SetPathValue("id", h.ID)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go a.watchRequestAccess(ctx, cancel, r, u)
	_, _ = a.db.Exec("UPDATE users SET disabled=1 WHERE id=?", u.ID)
	select {
	case <-ctx.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("disabled account kept streaming")
	}
	r.RemoteAddr = "203.0.113.2:12345"
	r.Header.Set("X-Forwarded-For", "192.0.2.10")
	if a.clientIP(r) != "203.0.113.2" {
		t.Fatal("untrusted forwarding header accepted")
	}
	t.Setenv("WEBTERM_TRUSTED_PROXIES", "203.0.113.0/24")
	r.Header.Set("X-Forwarded-For", "198.51.100.7, 192.0.2.10")
	if a.clientIP(r) != "192.0.2.10" {
		t.Fatal("forwarded chain did not stop at nearest untrusted proxy")
	}
}

func TestRecoveryCodeIsSingleUseAndRotationRevokesOldCodes(t *testing.T) {
	a, u, _ := operationsFixture(t)
	_, _ = a.db.Exec("UPDATE users SET totp_enabled=1 WHERE id=?", u.ID)
	codes, err := a.newRecoveryCodes(u.ID)
	if err != nil || len(codes) != 10 {
		t.Fatalf("recovery setup: %v", err)
	}
	var stored string
	_ = a.db.QueryRow("SELECT code_hash FROM totp_recovery WHERE user_id=? LIMIT 1", u.ID).Scan(&stored)
	for _, code := range codes {
		if stored == code {
			t.Fatal("recovery stored in plaintext")
		}
	}
	if !a.consumeRecovery(u.ID, codes[0]) || a.consumeRecovery(u.ID, codes[0]) {
		t.Fatal("recovery reuse was allowed")
	}
	if _, err := a.newRecoveryCodes(u.ID); err != nil {
		t.Fatal(err)
	}
	if a.consumeRecovery(u.ID, codes[1]) {
		t.Fatal("rotation did not revoke old code")
	}
	_, _ = a.db.Exec("UPDATE users SET totp_enabled=0 WHERE id=?", u.ID)
	if a.consumeRecovery(u.ID, codes[2]) {
		t.Fatal("disabled TOTP accepted recovery")
	}
}

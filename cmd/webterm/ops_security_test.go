package main

import (
	"bytes"
	"context"
	"encoding/base32"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

func operationsFixture(t *testing.T) (*App, user, host) {
	t.Helper()
	a, _ := testApp(t)
	var u user
	if err := a.db.QueryRow("SELECT id,role FROM users WHERE username='admin'").Scan(&u.ID, &u.Role); err != nil {
		t.Fatal(err)
	}
	h := host{ID: uuid.NewString(), OwnerID: u.ID, Name: "test", Protocol: "ssh"}
	if _, err := a.db.Exec("INSERT INTO hosts(id,name,address,port,username,auth_type,secret,created_at,owner_id) VALUES(?,?,?,22,'root','password',?,0,?)", h.ID, h.Name, "localhost", []byte{}, u.ID); err != nil {
		t.Fatal(err)
	}
	return a, u, h
}

func TestOperationalRBACIsolationAndRevocation(t *testing.T) {
	a, owner, h := operationsFixture(t)
	u := user{ID: uuid.NewString(), Role: "ops"}
	_, err := a.db.Exec("INSERT INTO users(id,username,password_hash,role) VALUES(?,'operator','unused','ops')", u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !a.can(owner, h.ID, "terminal.open") || a.can(u, h.ID, "terminal.open") {
		t.Fatal("host isolation failed")
	}
	_, err = a.db.Exec("INSERT INTO host_acl(host_id,user_id,permissions,created_at) VALUES(?,?,?,0)", h.ID, u.ID, `["host.view","terminal.open","terminal.write"]`)
	if err != nil {
		t.Fatal(err)
	}
	if !a.currentPermission(u.ID, h.ID, "terminal.write") || a.can(u, h.ID, "sftp.edit") {
		t.Fatal("ACL action boundary failed")
	}
	_, _ = a.db.Exec("UPDATE users SET role='readonly' WHERE id=?", u.ID)
	if a.currentPermission(u.ID, h.ID, "terminal.write") || !a.currentPermission(u.ID, h.ID, "host.view") {
		t.Fatal("live role revocation failed")
	}
	_, _ = a.db.Exec("UPDATE users SET disabled=1 WHERE id=?", u.ID)
	if a.currentPermission(u.ID, h.ID, "host.view") {
		t.Fatal("disabled user retains access")
	}
	r := httptest.NewRequest("POST", "/api/v1/hosts/x/commands/check", nil)
	if routePermission(r) != "terminal.write" {
		t.Fatal("command check requires wrong action")
	}
	call := agentToolCall{}
	call.Function.Name = "write_file"
	call.Function.Arguments = `{"path":"/test","content":"test"}`
	if _, err := a.agentTool(context.Background(), h, u, call); err == nil {
		t.Fatal("AI bypassed revoked file permission")
	}
}

func TestDangerousConfirmBindingAndSingleUse(t *testing.T) {
	a, u, h := operationsFixture(t)
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/", strings.NewReader(`{"command":"reboot"}`))
	r.SetPathValue("id", h.ID)
	a.checkCommand(w, r, u)
	var data map[string]any
	if json.Unmarshal(w.Body.Bytes(), &data) != nil || w.Code != 200 || data["token"] == nil {
		t.Fatal(w.Body.String())
	}
	token := data["token"].(string)
	if a.commandAllowed(httptest.NewRecorder(), u, h, "reboot now", token) {
		t.Fatal("confirmation bound to wrong command")
	}
	if !a.commandAllowed(httptest.NewRecorder(), u, h, "reboot", token) {
		t.Fatal("valid confirmation rejected")
	}
	if a.commandAllowed(httptest.NewRecorder(), u, h, "reboot", token) {
		t.Fatal("confirmation reused")
	}
}

func TestTerminalGuardEditsAndMultipleDangerLines(t *testing.T) {
	g := terminalLineGuard{rules: defaultDangerRules}
	out, _, hit := g.input([]byte("rebot\x1b[Do\rshutdown now\recho done\r"))
	if hit == nil || string(g.line) != "reboot" || bytes.HasSuffix(out, []byte{'\r'}) {
		t.Fatalf("edited danger missed: %q %+v", g.line, hit)
	}
	out, command, hit := g.resolve(true)
	if hit == nil || command != "shutdown now" || !bytes.HasPrefix(out, []byte{'\r'}) {
		t.Fatalf("second danger skipped: %q %+v", out, hit)
	}
	out, _, _ = g.resolve(false)
	if !bytes.Equal(out, []byte{21, 3}) || g.pending != "" || len(g.remainder) != 0 {
		t.Fatal("cancel leaked remaining paste")
	}
	g.input([]byte("reboot\r"))
	g.input([]byte{3})
	if g.pending != "" {
		t.Fatal("interrupt left confirmation pending")
	}
	_, _, hit = g.input([]byte(strings.Repeat("a", 5000) + "\r"))
	if hit == nil {
		t.Fatal("long input silently skipped validation")
	}
}

func TestTOTPReferenceAndReplay(t *testing.T) {
	a, u, _ := operationsFixture(t)
	secret := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString([]byte("12345678901234567890"))
	if code := totpCode(secret, 1); code != "287082" {
		t.Fatal(code)
	}
	encrypted, err := a.seal("totp:"+u.ID, secret)
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.db.Exec("UPDATE users SET totp_enabled=1,totp_secret=? WHERE id=?", encrypted, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	code := totpCode(secret, time.Now().Unix()/30)
	if !a.consumeTOTP(u.ID, code) || a.consumeTOTP(u.ID, code) {
		t.Fatal("TOTP replay boundary failed")
	}
}

func TestAuditConcurrentChainAndTamper(t *testing.T) {
	a, u, h := operationsFixture(t)
	var wg sync.WaitGroup
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if err := a.appendAudit(u.ID, h.ID, "test", fmt.Sprint(i), "127.0.0.1", true); err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	check := func() bool {
		w := httptest.NewRecorder()
		a.verifyAudit(w, httptest.NewRequest("GET", "/", nil), u)
		var data map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &data)
		return data["valid"] == true
	}
	if !check() {
		t.Fatal("parallel audit append broke chain")
	}
	_, _ = a.db.Exec("UPDATE audit_chain SET detail='tampered' WHERE seq=(SELECT MIN(seq) FROM audit_chain)")
	if check() {
		t.Fatal("tamper went undetected")
	}
}

func TestRecordingPaginationAndByteFidelity(t *testing.T) {
	a, u, h := operationsFixture(t)
	term := &terminalSession{ID: uuid.NewString(), UserID: u.ID, HostID: h.ID}
	rec, err := a.startRecorder(term)
	if err != nil {
		t.Fatal(err)
	}
	payload := []byte{0, 255, 195, 169, 27, '['}
	for i := 0; i < 300; i++ {
		rec.append("o", payload, 0, 0)
	}
	rec.close()
	<-rec.done
	var cursor int64
	count := 0
	for {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", fmt.Sprintf("/?cursor=%d", cursor), nil)
		r.SetPathValue("id", rec.id)
		a.recordingEvents(w, r, u)
		var page struct {
			Items  []recordingEvent `json:"items"`
			Cursor int64            `json:"cursor"`
			EOF    bool             `json:"eof"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &page) != nil {
			t.Fatal(w.Body.String())
		}
		if len(page.Items) > 250 {
			t.Fatal("unbounded recording page")
		}
		for _, e := range page.Items {
			b, err := base64.StdEncoding.DecodeString(e.Data)
			if err != nil || !bytes.Equal(b, payload) {
				t.Fatal("recording changed terminal bytes")
			}
			count++
		}
		cursor = page.Cursor
		if page.EOF {
			break
		}
	}
	if count != 300 {
		t.Fatal(count)
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/?cursor=5", nil)
	r.SetPathValue("id", rec.id)
	a.recordingEvents(w, r, u)
	if w.Code != http.StatusBadRequest {
		t.Fatal("accepted mid-event cursor")
	}
	if _, err := os.Stat(filepath.Join(a.dataDir, "recordings", rec.id+".jsonl")); err != nil {
		t.Fatal(err)
	}
}

func TestHistoryDeduplicatesAndAggregates(t *testing.T) {
	a, _, h := operationsFixture(t)
	at := time.Unix(2000000000, 0)
	a.persistMetric(h.ID, map[string]any{"cpu": float64(10)}, at)
	a.persistMetric(h.ID, map[string]any{"cpu": float64(10)}, at)
	a.persistMetric(h.ID, map[string]any{"cpu": float64(30)}, at.Add(time.Second))
	var count int
	var sum, minCPU, maxCPU float64
	if err := a.db.QueryRow("SELECT count,cpu_sum,cpu_min,cpu_max FROM metric_history WHERE host_id=? AND step=10", h.ID).Scan(&count, &sum, &minCPU, &maxCPU); err != nil {
		t.Fatal(err)
	}
	if count != 2 || sum != 40 || minCPU != 10 || maxCPU != 30 {
		t.Fatalf("aggregate %d %g %g %g", count, sum, minCPU, maxCPU)
	}
}

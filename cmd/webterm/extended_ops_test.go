package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestAgentScopedIngestRotationAndIncompleteSample(t *testing.T) {
	a, u, h := operationsFixture(t)
	issue := func() string {
		r := httptest.NewRequest("POST", "/", nil)
		r.SetPathValue("id", h.ID)
		w := httptest.NewRecorder()
		a.agentKey(w, r, u)
		if w.Code != 201 {
			t.Fatal(w.Body.String())
		}
		var v map[string]string
		_ = json.Unmarshal(w.Body.Bytes(), &v)
		return v["token"]
	}
	sample := map[string]any{"memory_total": 100, "memory_used": 50, "memory_percent": 50.0, "disk_total": 100, "disk_used": 20, "disk_percent": 20.0}
	ingest := func(id, token string, m map[string]any) int {
		b, _ := json.Marshal(map[string]any{"at": time.Now().Unix(), "metrics": m})
		r := httptest.NewRequest("POST", "/api/v1/agent/v1/hosts/"+id+"/metrics", bytes.NewReader(b))
		r.SetPathValue("id", id)
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		a.agentMetrics(w, r)
		return w.Code
	}
	first := issue()
	if ingest(h.ID, first, sample) != 202 || ingest(uuid.NewString(), first, sample) != 401 || ingest(h.ID, first, map[string]any{"cpu": 90}) != 400 {
		t.Fatal("agent scope or incomplete validation failed")
	}
	second := issue()
	if ingest(h.ID, first, sample) != 401 || ingest(h.ID, second, sample) != 202 {
		t.Fatal("key rotation did not revoke old token")
	}
	_, _ = a.db.Exec("UPDATE users SET disabled=1 WHERE id=?", u.ID)
	if ingest(h.ID, second, sample) != 401 {
		t.Fatal("disabled owner retained agent access")
	}
}

func TestAlertsDurationCooldownRecoveryAndChannelEncryption(t *testing.T) {
	a, u, h := operationsFixture(t)
	x := alertRule{ID: uuid.NewString(), UserID: u.ID, Name: "CPU", Metric: "cpu", Threshold: 80, Duration: 15, Cooldown: 60}
	events := func() int { var n int; _ = a.db.QueryRow("SELECT COUNT(*) FROM alert_events").Scan(&n); return n }
	a.evaluateAlert(x, h.ID, map[string]any{"cpu": 90.0}, true, 1000)
	a.evaluateAlert(x, h.ID, map[string]any{"cpu": 90.0}, true, 1010)
	if events() != 0 {
		t.Fatal("duration ignored")
	}
	a.evaluateAlert(x, h.ID, map[string]any{"cpu": 90.0}, true, 1015)
	a.evaluateAlert(x, h.ID, map[string]any{"cpu": 95.0}, true, 1030)
	if events() != 1 {
		t.Fatal("cooldown ignored")
	}
	a.evaluateAlert(x, h.ID, map[string]any{"cpu": 20.0}, true, 1040)
	if events() != 2 {
		t.Fatal("recovery event missing")
	}
	c := alertChannel{Name: "test", Kind: "webhook", URL: "https://example.invalid/private-token"}
	b, _ := json.Marshal(c)
	r := httptest.NewRequest("POST", "/", bytes.NewReader(b))
	w := httptest.NewRecorder()
	a.alertChannels(w, r, u)
	if w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	var reply map[string]string
	_ = json.Unmarshal(w.Body.Bytes(), &reply)
	var raw []byte
	_ = a.db.QueryRow("SELECT config FROM alert_channels WHERE id=?", reply["id"]).Scan(&raw)
	if bytes.Contains(raw, []byte("private-token")) {
		t.Fatal("notification secret stored as plaintext")
	}
	loaded, err := a.loadAlertChannel(reply["id"], u.ID)
	if err != nil || loaded.URL != c.URL {
		t.Fatal("encrypted channel not usable", err)
	}
	if routePermission(httptest.NewRequest("POST", "/api/v1/alerts/channels", nil)) != "alert.manage" {
		t.Fatal("channel not permission protected")
	}
}

func TestWebhookDeliveryChecksHTTPAndWeComStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bad" {
			w.WriteHeader(500)
			return
		}
		_, _ = io.WriteString(w, `{"errcode":40001,"errmsg":"invalid token"}`)
	}))
	defer server.Close()
	if sendAlert(alertChannel{Kind: "webhook", URL: server.URL + "/bad"}, "test", "id") == nil {
		t.Fatal("HTTP failure accepted")
	}
	if sendAlert(alertChannel{Kind: "wecom", URL: server.URL}, "test", "id") == nil {
		t.Fatal("WeCom failure accepted")
	}
	if err := sendAlert(alertChannel{Kind: "webhook", URL: server.URL}, "test", "id"); err != nil {
		t.Fatal(err)
	}
}

func TestShareReadOnlyRevocationAndOwnerSessionSurvives(t *testing.T) {
	a, u, h := operationsFixture(t)
	term := &terminalSession{ID: uuid.NewString(), UserID: u.ID, HostID: h.ID, done: make(chan struct{})}
	a.terms[term.ID] = term
	r := httptest.NewRequest("POST", "/", strings.NewReader(`{"writable":false,"expires_in":3600}`))
	r.SetPathValue("id", term.ID)
	w := httptest.NewRecorder()
	a.createShare(w, r, u)
	if w.Code != 201 {
		t.Fatal(w.Body.String())
	}
	var share map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &share)
	id := share["id"].(string)
	join := httptest.NewRequest("POST", "/", strings.NewReader(`{"token":"`+share["token"].(string)+`"}`))
	join.SetPathValue("id", id)
	out := httptest.NewRecorder()
	a.joinShare(out, join)
	if out.Code != 200 {
		t.Fatal(out.Body.String())
	}
	var joined map[string]any
	_ = json.Unmarshal(out.Body.Bytes(), &joined)
	ticket := a.tickets[tokenHash(joined["ticket"].(string))]
	if ticket.Writable || ticket.ShareID != id {
		t.Fatal("readonly share ticket granted write")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var writable atomic.Bool
	go a.watchTerminalPermission(ctx, cancel, term, &writable, ticket)
	rr := httptest.NewRequest("DELETE", "/", nil)
	rr.SetPathValue("id", id)
	a.revokeShare(httptest.NewRecorder(), rr, u)
	select {
	case <-ctx.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("revocation not enforced on active connection")
	}
	if term.closed || a.terms[term.ID] != term {
		t.Fatal("share revoke closed owner session")
	}
}

func TestResumableUploadOffsetsRetryAndCompletion(t *testing.T) {
	a, password := testApp(t)
	address, fingerprint := operationSSH(t)
	id := operationHost(t, a, address, fingerprint)
	server := testServer(t, a)
	cookie := testLogin(t, server, "admin", password)
	t.Cleanup(a.closeIdleSFTP)
	base := server.URL + "/api/v1/hosts/" + id + "/files"
	created := requestJSON(t, server.Client(), "POST", base+"/uploads", map[string]any{"path": "/resume.txt", "size": 11}, cookie)
	if created.StatusCode != 201 {
		t.Fatal(decodeResponse(t, created))
	}
	value := decodeResponse(t, created)
	endpoint := base + "/uploads/" + value["id"].(string)
	chunk := func(offset, data string) int {
		req, _ := http.NewRequest("PUT", endpoint, strings.NewReader(data))
		req.AddCookie(cookie)
		req.Header.Set("X-WebTerm-Request", "1")
		req.Header.Set("Upload-Offset", offset)
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		return resp.StatusCode
	}
	if chunk("0", "hello ") != 200 || chunk("0", "hello ") != 409 {
		t.Fatal("retry offset not protected")
	}
	early := requestJSON(t, server.Client(), "POST", endpoint+"/complete", nil, cookie)
	if early.StatusCode != 409 {
		t.Fatal("partial upload completed")
	}
	early.Body.Close()
	if chunk("6", "world") != 200 {
		t.Fatal("resume failed")
	}
	for n := 0; n < 2; n++ {
		completed := requestJSON(t, server.Client(), "POST", endpoint+"/complete", nil, cookie)
		if completed.StatusCode != 200 {
			t.Fatal(decodeResponse(t, completed))
		}
		completed.Body.Close()
	}
	download := requestJSON(t, server.Client(), "GET", base+"/download?path=%2Fresume.txt", nil, cookie)
	b, _ := io.ReadAll(download.Body)
	download.Body.Close()
	if string(b) != "hello world" {
		t.Fatalf("upload corrupted: %q", b)
	}
	req, _ := http.NewRequest("GET", base+"/download?path=%2Fresume.txt", nil)
	req.AddCookie(cookie)
	req.Header.Set("Range", "bytes=6-10")
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ = io.ReadAll(resp.Body)
	if resp.StatusCode != 206 || string(b) != "world" {
		t.Fatal("range download failed", resp.Status, string(b))
	}
}

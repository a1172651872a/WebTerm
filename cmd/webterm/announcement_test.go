package main

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestAnnouncementVisibilityAndDailyPreference(t *testing.T) {
	a, password := testApp(t)
	server := testServer(t, a)
	admin := testLogin(t, server, "admin", password)
	alice := testRegister(t, server, "notice-alice", "alice-password-123")
	bob := testRegister(t, server, "notice-bob", "bob-password-123")
	request := func(method, path string, body any, cookie *http.Cookie, status int) map[string]any {
		t.Helper()
		response := requestJSON(t, server.Client(), method, server.URL+"/api/v1"+path, body, cookie)
		out := decodeResponse(t, response)
		if response.StatusCode != status {
			t.Fatalf("%s %s: %s want %d: %+v", method, path, response.Status, status, out)
		}
		if status == 200 && response.Header.Get("Cache-Control") != "no-store" {
			t.Fatal("announcement response can be cached")
		}
		return out
	}
	request("GET", "/announcement", nil, nil, 401)
	request("POST", "/announcement/dismiss-today", nil, nil, 401)
	request("GET", "/admin/announcement", nil, alice, 403)
	request("PUT", "/admin/announcement", map[string]any{}, alice, 403)
	if out := request("GET", "/announcement", nil, alice, 200); out["announcement"] != nil {
		t.Fatal("unpublished announcement visible", out)
	}
	input := map[string]any{"enabled": true, "title": "登录公告", "content": "系统维护通知\n<script>alert('text only')</script>"}
	saved := request("PUT", "/admin/announcement", input, admin, 200)
	if saved["content"] != input["content"] || saved["updated_at"].(float64) == 0 {
		t.Fatal("announcement content was lost", saved)
	}
	for i := 0; i < 2; i++ {
		if request("GET", "/announcement", nil, alice, 200)["announcement"] == nil {
			t.Fatal("refresh without daily dismissal stopped showing announcement")
		}
	}
	dismissed := request("POST", "/announcement/dismiss-today", nil, alice, 200)
	if dismissed["dismissed_on"] != announcementDay(time.Now()) {
		t.Fatal("dismissed under wrong calendar day", dismissed)
	}
	alice = testLogin(t, server, "notice-alice", "alice-password-123")
	if request("GET", "/announcement", nil, alice, 200)["announcement"] != nil {
		t.Fatal("new login ignored daily preference")
	}
	if request("GET", "/announcement", nil, bob, 200)["announcement"] == nil {
		t.Fatal("one user's daily preference affected another user")
	}
	input["content"] = "修改后的公告"
	request("PUT", "/admin/announcement", input, admin, 200)
	if request("GET", "/announcement", nil, alice, 200)["announcement"] != nil {
		t.Fatal("editing announcement overrode today's preference")
	}
	if _, err := a.db.Exec("UPDATE announcement_dismissals SET dismissed_on=?", announcementDay(time.Now().Add(-24*time.Hour))); err != nil {
		t.Fatal(err)
	}
	if request("GET", "/announcement", nil, alice, 200)["announcement"] == nil {
		t.Fatal("yesterday's dismissal suppressed today's announcement")
	}
	input["enabled"] = false
	request("PUT", "/admin/announcement", input, admin, 200)
	if request("GET", "/announcement", nil, bob, 200)["announcement"] != nil {
		t.Fatal("disabled announcement remained visible")
	}
	for _, invalid := range []map[string]any{
		{"enabled": true, "title": " ", "content": "content"},
		{"enabled": true, "title": "title", "content": " "},
		{"enabled": true, "title": strings.Repeat("字", 101), "content": "content"},
		{"enabled": true, "title": "title", "content": strings.Repeat("字", 10001)},
	} {
		request("PUT", "/admin/announcement", invalid, admin, 400)
	}
}

func TestAnnouncementDayUsesBeijingMidnight(t *testing.T) {
	before := time.Date(2026, 11, 12, 15, 59, 59, 0, time.UTC)
	if announcementDay(before) != "2026-11-12" || announcementDay(before.Add(time.Second)) != "2026-11-13" {
		t.Fatal("daily preference did not reset at Beijing midnight")
	}
}

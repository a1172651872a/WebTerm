package main

import (
	"net/http"
	"sync"
	"testing"
	"time"
)

func TestUserBanRevokesSessionsAndUnbanPreservesAccount(t *testing.T) {
	a, password := testApp(t)
	server := testServer(t, a)
	admin := testLogin(t, server, "admin", password)
	alice := testRegister(t, server, "ban-alice", "alice-password-123")
	otherSession := testLogin(t, server, "ban-alice", "alice-password-123")
	request := func(method, path string, body any, cookie *http.Cookie, status int) map[string]any {
		t.Helper()
		response := requestJSON(t, server.Client(), method, server.URL+"/api/v1"+path, body, cookie)
		out := decodeResponse(t, response)
		if response.StatusCode != status {
			t.Fatalf("%s %s: %s want %d: %+v", method, path, response.Status, status, out)
		}
		return out
	}
	aliceID := request("GET", "/auth/me", nil, alice, 200)["user"].(map[string]any)["id"].(string)
	adminID := request("GET", "/auth/me", nil, admin, 200)["user"].(map[string]any)["id"].(string)
	statusPath := "/admin/users/" + aliceID + "/status"
	request("PUT", statusPath, map[string]bool{"disabled": true}, alice, 403)
	request("PUT", statusPath, map[string]any{}, admin, 400)
	request("PUT", "/admin/users/missing/status", map[string]bool{"disabled": true}, admin, 404)
	request("PUT", "/admin/users/"+adminID+"/status", map[string]bool{"disabled": true}, admin, 409)
	request("PUT", "/admin/users/"+aliceID+"/plan", map[string]string{"plan_id": "svip"}, admin, 204)
	_, code := insertAIUsageCode(t, a, 12, 0)
	grant, _, err := a.redeemAIUsageCode(aliceID, code, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	period := time.Now().UTC().Format("2006-01")
	if _, err = a.db.Exec("INSERT INTO ai_usage(user_id,period,used,bonus_used) VALUES(?,?,3,1)", aliceID, period); err != nil {
		t.Fatal(err)
	}
	request("PUT", statusPath, map[string]bool{"disabled": true}, admin, 200)
	request("GET", "/auth/me", nil, alice, 401)
	request("GET", "/auth/me", nil, otherSession, 401)
	login := request("POST", "/auth/login", map[string]string{"username": "ban-alice", "password": "alice-password-123"}, nil, 403)
	if login["error"].(map[string]any)["code"] != "ACCOUNT_BANNED" {
		t.Fatal("banned user got no clear login error", login)
	}
	listed := request("GET", "/admin/users?status=banned&search=ban-alice", nil, admin, 200)
	if listed["total"] != float64(1) || listed["items"].([]any)[0].(map[string]any)["disabled"] != true {
		t.Fatal("banned user filter failed", listed)
	}
	request("PUT", statusPath, map[string]bool{"disabled": false}, admin, 200)
	request("GET", "/auth/me", nil, alice, 401)
	newSession := testLogin(t, server, "ban-alice", "alice-password-123")
	request("GET", "/auth/me", nil, newSession, 200)
	listed = request("GET", "/admin/users?status=active&search=ban-alice", nil, admin, 200)
	item := listed["items"].([]any)[0].(map[string]any)
	if item["plan_id"] != "svip" || item["used"] != float64(3) || item["bonus_permanent_remaining"] != float64(12) {
		t.Fatal("ban changed the user's membership or usage", item)
	}
	var remaining, sessions, audits int
	if err = a.db.QueryRow("SELECT remaining FROM ai_usage_grants WHERE id=?", grant.ID).Scan(&remaining); err != nil || remaining != 12 {
		t.Fatal("ban changed redeemed balance", remaining, err)
	}
	_ = a.db.QueryRow("SELECT COUNT(*) FROM sessions WHERE user_id=?", aliceID).Scan(&sessions)
	_ = a.db.QueryRow("SELECT COUNT(*) FROM audit WHERE action IN ('user.ban','user.unban') AND detail=?", aliceID).Scan(&audits)
	if sessions != 1 || audits != 2 {
		t.Fatal("sessions or audit did not record ban/unban correctly", sessions, audits)
	}
	request("GET", "/admin/users?status=invalid", nil, admin, 400)
}

func TestUserBanConcurrentAdministratorsKeepAnActiveAdmin(t *testing.T) {
	a, password := testApp(t)
	server := testServer(t, a)
	admin := testLogin(t, server, "admin", password)
	second := routingUser(t, a, "second-ban-admin")
	if _, err := a.db.Exec("UPDATE users SET role='admin' WHERE id=?", second.ID); err != nil {
		t.Fatal(err)
	}
	var firstID string
	_ = a.db.QueryRow("SELECT id FROM users WHERE username='admin'").Scan(&firstID)
	token := randomToken(32)
	if _, err := a.db.Exec("INSERT INTO sessions(token_hash,user_id,expires_at) VALUES(?,?,?)", tokenHash(token), second.ID, time.Now().Add(time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	other := secondRedemptionApp(t, a)
	otherServer := testServer(t, other)
	var wg sync.WaitGroup
	for _, item := range []struct {
		url    string
		cookie *http.Cookie
	}{{server.URL + "/api/v1/admin/users/" + second.ID + "/status", admin},
		{otherServer.URL + "/api/v1/admin/users/" + firstID + "/status", &http.Cookie{Name: "webterm_session", Value: token}}} {
		wg.Add(1)
		go func(url string, cookie *http.Cookie) {
			defer wg.Done()
			response := requestJSON(t, server.Client(), "PUT", url, map[string]bool{"disabled": true}, cookie)
			defer response.Body.Close()
			if response.StatusCode != 200 && response.StatusCode != 401 && response.StatusCode != 403 {
				t.Errorf("concurrent ban: %s", response.Status)
			}
		}(item.url, item.cookie)
	}
	wg.Wait()
	var active int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM users WHERE role='admin' AND disabled=0").Scan(&active); err != nil || active != 1 {
		t.Fatal("mutual bans removed the final active admin", active, err)
	}
}

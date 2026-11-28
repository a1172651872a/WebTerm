package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func insertAIUsageCode(t *testing.T, a *App, uses, days int) (string, string) {
	t.Helper()
	code, err := newAIRedemptionCode()
	if err != nil {
		t.Fatal(err)
	}
	normalized, ok := normalizedAIRedemptionCode(code)
	if !ok {
		t.Fatal("generated code was not valid")
	}
	id := "usage-code-" + randomToken(12)
	_, err = a.db.Exec(`INSERT INTO ai_usage_redemption_codes(id,code_hash,code_hint,uses,validity_days,created_at,created_by)
 VALUES(?,?,?,?,?,?,?)`, id, tokenHash(normalized), "••••"+code[len(code)-4:], uses, days, time.Now().Unix(), "test")
	if err != nil {
		t.Fatal(err)
	}
	return id, code
}

func TestAIUsageRedemptionPrioritizesExpiryAndRejectsAdmin(t *testing.T) {
	a, password := testApp(t)
	server := testServer(t, a)
	admin := testLogin(t, server, "admin", password)
	alice := testRegister(t, server, "usage-alice", "alice-password-123")
	_, first := insertAIUsageCode(t, a, 2, 3)
	_, second := insertAIUsageCode(t, a, 4, 0)
	request := func(cookie *http.Cookie, code string, status int) map[string]any {
		t.Helper()
		response := requestJSON(t, server.Client(), "POST", server.URL+"/api/v1/ai/redeem-usage", map[string]string{"code": code}, cookie)
		out := decodeResponse(t, response)
		if response.StatusCode != status {
			t.Fatalf("redeem got %s want %d: %+v", response.Status, status, out)
		}
		return out
	}
	request(admin, first, 409)
	result := request(alice, strings.ToLower(first), 200)
	if result["bonus_remaining"] != float64(2) {
		t.Fatalf("first grant balance: %+v", result)
	}
	result = request(alice, second, 200)
	if result["bonus_remaining"] != float64(6) {
		t.Fatalf("stacked grant balance: %+v", result)
	}
	profile := routingProfile(t, a, "usage-profile", "http://127.0.0.1/v1", "usage-model")
	routingGrant(t, a, 0, profile, "usage-model")
	var aliceID string
	if err := a.db.QueryRow("SELECT id FROM users WHERE username=?", "usage-alice").Scan(&aliceID); err != nil {
		t.Fatal(err)
	}
	firstGrant := ""
	period := time.Now().UTC().Format("2006-01")
	for i := 0; i < 6; i++ {
		p, err := quotaPolicy(a.db, user{ID: aliceID, Role: "user"}, aiProfile{}, aiModelConfig{})
		if err != nil {
			t.Fatal(err)
		}
		if p.BonusRemaining != 6-i {
			t.Fatalf("grant %d before reservation: %+v", i, p)
		}
		reservation, err := a.reserveAIModel(user{ID: aliceID, Role: "user"}, "global", profile, profile.Models[0])
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			firstGrant = reservation.BonusGrantID
		} else if i < 2 && reservation.BonusGrantID != firstGrant {
			t.Fatalf("earliest expiring grant changed before it was empty: %q vs %q", reservation.BonusGrantID, firstGrant)
		}
	}
	var used, bonusUsed int
	if err := a.db.QueryRow("SELECT used,COALESCE(bonus_used,0) FROM ai_usage WHERE user_id=? AND period=?", aliceID, period).Scan(&used, &bonusUsed); err != nil {
		t.Fatal(err)
	}
	if used != 6 || bonusUsed != 6 {
		t.Fatalf("usage counters did not record bonus requests: used=%d bonus=%d", used, bonusUsed)
	}
	u := user{ID: aliceID, Role: "user"}
	if _, err := a.reserveAIModel(u, "global", profile, profile.Models[0]); err == nil {
		t.Fatal("empty bonus plus zero monthly quota allowed a request")
	}
	routingGrant(t, a, 2, profile, "usage-model")
	monthly, err := a.reserveAIModel(u, "global", profile, profile.Models[0])
	if err != nil || monthly.BonusGrantID != "" {
		t.Fatal("monthly reservation failed after bonus was spent", monthly, err)
	}
	p, err := quotaPolicy(a.db, u, profile, profile.Models[0])
	if err != nil || p.MonthlyUsed != 1 || p.BonusUsed != 6 || p.view()["remaining"] != 1 {
		t.Fatal("bonus spending reduced monthly allowance", p, err)
	}
	a.refundAIModel(monthly)
	p, err = quotaPolicy(a.db, u, profile, profile.Models[0])
	if err != nil || p.MonthlyUsed != 0 || p.BonusRemaining != 0 {
		t.Fatal("monthly failure did not refund correct source", p, err)
	}
	_, refundCode := insertAIUsageCode(t, a, 1, 10)
	if _, _, err := a.redeemAIUsageCode(u.ID, refundCode, time.Now()); err != nil {
		t.Fatal(err)
	}
	bonus, err := a.reserveAIModel(u, "global", profile, profile.Models[0])
	if err != nil || bonus.BonusGrantID == "" {
		t.Fatal(bonus, err)
	}
	a.refundAIModel(bonus)
	p, err = quotaPolicy(a.db, u, profile, profile.Models[0])
	if err != nil || p.MonthlyUsed != 0 || p.BonusRemaining != 1 || p.BonusUsed != 6 {
		t.Fatal("bonus failure did not restore the source balance", p, err)
	}
}

func TestAIUsageCodeGenerationPrivacyRevocationAndIsolation(t *testing.T) {
	a, password := testApp(t)
	server := testServer(t, a)
	admin := testLogin(t, server, "admin", password)
	alice := testRegister(t, server, "usage-privacy", "alice-password-123")
	request := func(method, path string, body any, cookie *http.Cookie, status int) map[string]any {
		t.Helper()
		response := requestJSON(t, server.Client(), method, server.URL+"/api/v1"+path, body, cookie)
		out := decodeResponse(t, response)
		if response.StatusCode != status {
			t.Fatalf("%s %s: %s want %d: %+v", method, path, response.Status, status, out)
		}
		return out
	}
	input := map[string]any{"uses": 27, "validity_days": 17, "count": 2}
	items := request("POST", "/admin/ai/usage-codes", input, admin, 201)["items"].([]any)
	first := items[0].(map[string]any)
	code, id := first["code"].(string), first["id"].(string)
	var stored string
	if err := a.db.QueryRow("SELECT code_hash FROM ai_usage_redemption_codes WHERE id=?", id).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	normalized, _ := normalizedAIRedemptionCode(code)
	if stored != tokenHash(normalized) || stored == code {
		t.Fatal("code was stored without hashing")
	}
	listed := request("GET", "/admin/ai/usage-codes", nil, admin, 200)
	raw, _ := json.Marshal(listed)
	if strings.Contains(string(raw), code) || strings.Contains(string(raw), stored) || strings.Contains(string(raw), `"code":`) {
		t.Fatal("list exposed secret", string(raw))
	}
	request("POST", "/admin/ai/usage-codes", input, alice, 403)
	request("GET", "/admin/ai/usage-codes", nil, alice, 403)
	request("DELETE", "/admin/ai/usage-codes/"+id, nil, alice, 403)
	for _, invalid := range []map[string]any{
		{"uses": 0, "validity_days": 1, "count": 1}, {"uses": 1000001, "count": 1},
		{"uses": 1, "validity_days": -1, "count": 1}, {"uses": 1, "validity_days": 3651, "count": 1}, {"uses": 1, "count": 101},
	} {
		request("POST", "/admin/ai/usage-codes", invalid, admin, 400)
	}
	request("POST", "/ai/redeem-usage", map[string]string{"code": code}, alice, 200)
	request("DELETE", "/admin/ai/usage-codes/"+id, nil, admin, 409)
	request("POST", "/ai/redeem-usage", map[string]string{"code": code}, alice, 400)
	second := items[1].(map[string]any)
	request("DELETE", "/admin/ai/usage-codes/"+second["id"].(string), nil, admin, 204)
	request("POST", "/ai/redeem-usage", map[string]string{"code": second["code"].(string)}, alice, 400)
	aliceGrants := request("GET", "/ai/usage-grants", nil, alice, 200)
	adminGrants := request("GET", "/ai/usage-grants", nil, admin, 200)
	if aliceGrants["bonus_remaining"] != float64(27) || len(adminGrants["items"].([]any)) != 0 {
		t.Fatal("grant balance crossed accounts", aliceGrants, adminGrants)
	}
	grant := aliceGrants["items"].([]any)[0].(map[string]any)
	seconds := int64(grant["expires_at"].(float64) - grant["created_at"].(float64))
	if seconds != 17*86400 {
		t.Fatal("validity did not start at redemption", grant)
	}
}

func TestAIUsageExpiryAndCrossConnectionConcurrency(t *testing.T) {
	a, _ := testApp(t)
	other := secondRedemptionApp(t, a)
	users := []user{routingUser(t, a, "usage-race-a"), routingUser(t, a, "usage-race-b")}
	_, expiredCode := insertAIUsageCode(t, a, 20, 1)
	if _, _, err := a.redeemAIUsageCode(users[0].ID, expiredCode, time.Now().Add(-48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	remaining, _, err := aiUsageGrantSummary(a.db, users[0].ID, time.Now().Unix())
	if err != nil || remaining != 0 {
		t.Fatal("expired grant stayed usable", remaining, err)
	}
	_, code := insertAIUsageCode(t, a, 1, 0)
	var wg sync.WaitGroup
	var claimed atomic.Int32
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			app := a
			if i%2 == 1 {
				app = other
			}
			_, _, err := app.redeemAIUsageCode(users[i%2].ID, code, time.Now())
			if err == nil {
				claimed.Add(1)
			} else {
				var failure *aiRedemptionError
				if !errors.As(err, &failure) || failure.Status != 400 {
					t.Error(err)
				}
			}
		}(i)
	}
	wg.Wait()
	if claimed.Load() != 1 {
		t.Fatal("usage code claimed more than once", claimed.Load())
	}
	var winner string
	if err := a.db.QueryRow("SELECT user_id FROM ai_usage_grants WHERE remaining=1").Scan(&winner); err != nil {
		t.Fatal(err)
	}
	profile := routingProfile(t, a, "usage-concurrency", "http://127.0.0.1/v1", "usage-concurrent-model")
	routingGrant(t, a, 2, profile, "usage-concurrent-model")
	var reserved atomic.Int32
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			app := a
			if i%2 == 1 {
				app = other
			}
			_, err := app.reserveAIModel(user{ID: winner, Role: "user"}, "global", profile, profile.Models[0])
			if err == nil {
				reserved.Add(1)
			} else if !strings.Contains(err.Error(), "已达上限") {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	if reserved.Load() != 3 {
		t.Fatal("concurrent requests overspent combined allowance", reserved.Load())
	}
	policy, err := quotaPolicy(a.db, user{ID: winner}, profile, profile.Models[0])
	if err != nil || policy.BonusUsed != 1 || policy.MonthlyUsed != 2 || policy.BonusRemaining != 0 {
		t.Fatal(policy, err)
	}
}

func TestAIUserListPaginationSearchAndFilters(t *testing.T) {
	a, password := testApp(t)
	server := testServer(t, a)
	admin := testLogin(t, server, "admin", password)
	for i := 0; i < 7; i++ {
		name := "paged-user-" + string(rune('a'+i))
		_ = testRegister(t, server, name, "paged-password-123")
	}
	response := requestJSON(t, server.Client(), "GET", server.URL+"/api/v1/admin/users?page=2&page_size=3&search=paged-user&role=user", nil, admin)
	result := decodeResponse(t, response)
	if response.StatusCode != 200 || result["total"] != float64(7) || result["page"] != float64(2) || len(result["items"].([]any)) != 3 || result["has_next"] != true {
		t.Fatalf("unexpected paged users: %s %+v", response.Status, result)
	}
	response = requestJSON(t, server.Client(), "GET", server.URL+"/api/v1/admin/users?search=paged-user-b&plan_id=vip", nil, admin)
	result = decodeResponse(t, response)
	if response.StatusCode != 200 || result["total"] != float64(0) {
		t.Fatalf("unexpected filtered users: %s %+v", response.Status, result)
	}
	tx, err := a.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2000; i++ {
		id := fmt.Sprintf("large-directory-%04d", i)
		if _, err := tx.Exec("INSERT INTO users(id,username,password_hash,role,plan_id) VALUES(?,?,'unused','user','free')", id, id); err != nil {
			tx.Rollback()
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	response = requestJSON(t, server.Client(), "GET", server.URL+"/api/v1/admin/users?search=large-directory&page=40&page_size=50", nil, admin)
	result = decodeResponse(t, response)
	if response.StatusCode != 200 || result["total"] != float64(2000) || len(result["items"].([]any)) != 50 || result["has_next"] != false || result["has_prev"] != true {
		t.Fatal("large user directory not paginated", result)
	}
	_ = routingUser(t, a, "literal%_user")
	response = requestJSON(t, server.Client(), "GET", server.URL+"/api/v1/admin/users?search=literal%25_user", nil, admin)
	result = decodeResponse(t, response)
	if result["total"] != float64(1) {
		t.Fatal("literal search matched wildcard usernames", result)
	}
}

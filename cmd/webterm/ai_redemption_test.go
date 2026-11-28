package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func testRedemptionCode(t *testing.T, a *App, plan, duration string) (string, string) {
	t.Helper()
	code, err := newAIRedemptionCode()
	if err != nil {
		t.Fatal(err)
	}
	normalized, valid := normalizedAIRedemptionCode(code)
	if !valid {
		t.Fatal(code)
	}
	id := "code-" + randomToken(12)
	if _, err = a.db.Exec("INSERT INTO ai_redemption_codes(id,code_hash,code_hint,plan_id,duration,created_at,created_by) VALUES(?,?,?,?,?,?,?)", id, tokenHash(normalized), code[len(code)-4:], plan, duration, time.Now().Unix(), "test"); err != nil {
		t.Fatal(err)
	}
	return id, code
}

func TestAIRedemptionGenerationAuthorizationAndPrivacy(t *testing.T) {
	a, password := testApp(t)
	server := testServer(t, a)
	admin := testLogin(t, server, "admin", password)
	alice := testRegister(t, server, "redeemalice", "alice-password-123")
	base := server.URL + "/api/v1"
	request := func(method, path string, body any, cookie *http.Cookie, status int) map[string]any {
		t.Helper()
		r := requestJSON(t, server.Client(), method, base+path, body, cookie)
		out := decodeResponse(t, r)
		if r.StatusCode != status {
			t.Fatalf("%s %s got %s want %d: %+v", method, path, r.Status, status, out)
		}
		return out
	}
	generated := request("POST", "/admin/ai/redemption-codes", map[string]any{"plan_id": "vip", "duration": "permanent", "count": 2}, admin, 201)["items"].([]any)
	first := generated[0].(map[string]any)
	id, code := first["id"].(string), first["code"].(string)
	if first["status"] != "unused" || first["plan_name"] != "VIP用户" || first["duration"] != "permanent" || first["code_hint"] == code || code == generated[1].(map[string]any)["code"] {
		t.Fatal(generated)
	}
	var stored string
	if err := a.db.QueryRow("SELECT code_hash FROM ai_redemption_codes WHERE id=?", id).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	normalized, _ := normalizedAIRedemptionCode(code)
	if stored != tokenHash(normalized) || stored == code {
		t.Fatal("code was not hashed")
	}
	listed := request("GET", "/admin/ai/redemption-codes", nil, admin, 200)
	raw, _ := json.Marshal(listed)
	if strings.Contains(string(raw), code) || strings.Contains(string(raw), stored) || strings.Contains(string(raw), `"code":`) {
		t.Fatal("list leaked code or hash", string(raw))
	}
	request("GET", "/admin/ai/redemption-codes", nil, alice, 403)
	request("POST", "/admin/ai/redemption-codes", map[string]any{"plan_id": "vip", "duration": "year", "count": 1}, alice, 403)
	request("DELETE", "/admin/ai/redemption-codes/"+id, nil, alice, 403)
	request("POST", "/ai/redeem", map[string]any{"code": code}, admin, 409)
	var used int
	if err := a.db.QueryRow("SELECT redeemed_at FROM ai_redemption_codes WHERE id=?", id).Scan(&used); err != nil || used != 0 {
		t.Fatal("admin consumed code", used, err)
	}
	// The app-wide CSRF gate protects redemption as it does other writes.
	req, err := http.NewRequest("POST", base+"/ai/redeem", strings.NewReader(`{"code":"`+code+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(alice)
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 403 {
		t.Fatal("redemption bypassed CSRF", resp.Status)
	}
	resp.Body.Close()
	result := request("POST", "/ai/redeem", map[string]any{"code": strings.ToLower(code)}, alice, 200)
	m := result["membership"].(map[string]any)
	if m["plan_id"] != "vip" || m["permanent"] != true || m["plan_expires_at"] != float64(0) || result["user"].(map[string]any)["plan_id"] != "vip" {
		t.Fatal(result)
	}
	request("POST", "/ai/redeem", map[string]any{"code": code}, alice, 400)
	request("DELETE", "/admin/ai/redemption-codes/"+id, nil, admin, 409)
	second := generated[1].(map[string]any)
	request("DELETE", "/admin/ai/redemption-codes/"+second["id"].(string), nil, admin, 204)
	request("POST", "/ai/redeem", map[string]any{"code": second["code"]}, alice, 400)
	listed = request("GET", "/admin/ai/redemption-codes", nil, admin, 200)
	for _, entry := range listed["items"].([]any) {
		item := entry.(map[string]any)
		if item["id"] == id && (item["status"] != "used" || item["redeemed_by_name"] != "redeemalice") {
			t.Fatal(item)
		}
		if item["id"] == second["id"] && item["status"] != "revoked" {
			t.Fatal(item)
		}
	}
	var audit string
	rows, err := a.db.Query("SELECT detail FROM audit WHERE action LIKE 'ai.%'")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		if err := rows.Scan(&audit); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(audit, code) || strings.Contains(audit, stored) {
			t.Fatal("audit leaked redemption secret")
		}
	}
}

func TestAIRedemptionAnnualRenewalPermanentBaseAndNoDowngrade(t *testing.T) {
	a, _ := testApp(t)
	u := routingUser(t, a, "redeem-lifecycle")
	other := routingUser(t, a, "redeem-other")
	now := time.Date(2024, 2, 29, 12, 34, 56, 0, time.UTC)
	period := time.Now().UTC().Format("2006-01")
	if _, err := a.db.Exec("INSERT INTO ai_usage(user_id,period,used) VALUES(?,?,5)", u.ID, period); err != nil {
		t.Fatal(err)
	}
	_, vip := testRedemptionCode(t, a, "vip", "permanent")
	m, _, err := a.redeemAICode(u.ID, vip, now)
	if err != nil || m.PlanID != "vip" || !m.Permanent {
		t.Fatal(m, err)
	}
	_, svip := testRedemptionCode(t, a, "svip", "year")
	m, _, err = a.redeemAICode(u.ID, svip, now)
	want := time.Date(2025, 2, 28, 12, 34, 56, 0, time.UTC).Unix()
	if err != nil || m.PlanID != "svip" || m.PermanentPlanID != "vip" || m.ExpiresAt != want {
		t.Fatal(m, err)
	}
	_, renew := testRedemptionCode(t, a, "svip", "year")
	m, _, err = a.redeemAICode(u.ID, renew, now.Add(2*time.Hour))
	if err != nil || m.ExpiresAt != time.Date(2026, 2, 28, 12, 34, 56, 0, time.UTC).Unix() {
		t.Fatal("renewal did not add a year to existing expiry", m, err)
	}
	lowID, low := testRedemptionCode(t, a, "vip", "year")
	if _, _, err = a.redeemAICode(u.ID, low, now); err == nil {
		t.Fatal("lower tier code downgraded user")
	}
	var redeemed int64
	if err = a.db.QueryRow("SELECT redeemed_at FROM ai_redemption_codes WHERE id=?", lowID).Scan(&redeemed); err != nil || redeemed != 0 {
		t.Fatal("failed downgrade consumed code", redeemed, err)
	}
	if m, _, err = a.redeemAICode(other.ID, low, now); err != nil || m.PlanID != "vip" || m.PermanentPlanID != "free" {
		t.Fatal("unused rejected code could not be redeemed by another user", m, err)
	}
	m, err = currentAIMembership(a.db, u.ID, time.Date(2026, 2, 28, 12, 34, 56, 0, time.UTC))
	if err != nil || m.PlanID != "vip" || m.ExpiresAt != 0 || !m.Permanent {
		t.Fatal("expiry boundary did not restore permanent base", m, err)
	}
	// A higher annual code starts its own year at redemption, keeping the base.
	_, higher := testRedemptionCode(t, a, "starlight", "year")
	m, _, err = a.redeemAICode(u.ID, higher, now.AddDate(0, 1, 0))
	if err != nil || m.ExpiresAt != aiYearLater(now.AddDate(0, 1, 0)).Unix() || m.PermanentPlanID != "vip" {
		t.Fatal(m, err)
	}
	_, forever := testRedemptionCode(t, a, "starlight", "permanent")
	m, _, err = a.redeemAICode(u.ID, forever, now.AddDate(0, 1, 0))
	if err != nil || m.PlanID != "starlight" || !m.Permanent || m.PermanentPlanID != "starlight" {
		t.Fatal(m, err)
	}
	sameID, same := testRedemptionCode(t, a, "starlight", "year")
	if _, _, err = a.redeemAICode(u.ID, same, now); err == nil {
		t.Fatal("annual code replaced permanent entitlement")
	}
	if err = a.db.QueryRow("SELECT redeemed_at FROM ai_redemption_codes WHERE id=?", sameID).Scan(&redeemed); err != nil || redeemed != 0 {
		t.Fatal(redeemed, err)
	}
	var used int
	if err = a.db.QueryRow("SELECT used FROM ai_usage WHERE user_id=? AND period=?", u.ID, period).Scan(&used); err != nil || used != 5 {
		t.Fatal("upgrade reset monthly allowance", used, err)
	}
}

func secondRedemptionApp(t *testing.T, a *App) *App {
	t.Helper()
	var db *sql.DB
	var err error
	if address := os.Getenv("WEBTERM_TEST_POSTGRES"); address != "" {
		var schema string
		if err = a.db.QueryRow("SELECT current_schema()").Scan(&schema); err != nil {
			t.Fatal(err)
		}
		u, e := url.Parse(address)
		if e != nil {
			t.Fatal(e)
		}
		query := u.Query()
		query.Set("search_path", schema)
		u.RawQuery = query.Encode()
		db, err = sql.Open("webterm-postgres", u.String())
	} else {
		db, err = sql.Open("sqlite", filepath.Join(a.dataDir, "test.db"))
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	db.SetMaxOpenConns(1)
	if !isPostgres(db) {
		for _, conn := range []*sql.DB{a.db, db} {
			if _, err = conn.Exec("PRAGMA journal_mode=WAL; PRAGMA busy_timeout=5000"); err != nil {
				t.Fatal(err)
			}
		}
	}
	return &App{db: db, key: a.key}
}
func TestAIRedemptionConcurrentClaimsAndRenewalsAcrossConnections(t *testing.T) {
	a, _ := testApp(t)
	otherApp := secondRedemptionApp(t, a)
	users := []user{routingUser(t, a, "redeem-concurrent-a"), routingUser(t, a, "redeem-concurrent-b")}
	now := time.Now().UTC().Truncate(time.Second)
	_, code := testRedemptionCode(t, a, "vip", "year")
	var won atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			app := a
			if i%2 == 1 {
				app = otherApp
			}
			_, _, err := app.redeemAICode(users[i%2].ID, code, now)
			if err == nil {
				won.Add(1)
			} else {
				var failure *aiRedemptionError
				if !errors.As(err, &failure) || failure.Status != 400 {
					t.Error(err)
				}
			}
		}(i)
	}
	wg.Wait()
	if won.Load() != 1 {
		t.Fatal("code had multiple winners", won.Load())
	}
	u := routingUser(t, a, "redeem-concurrent-renew")
	_, first := testRedemptionCode(t, a, "svip", "year")
	_, second := testRedemptionCode(t, a, "svip", "year")
	for i, code := range []string{first, second} {
		wg.Add(1)
		go func(i int, code string) {
			defer wg.Done()
			app := a
			if i == 1 {
				app = otherApp
			}
			if _, _, err := app.redeemAICode(u.ID, code, now); err != nil {
				t.Error(err)
			}
		}(i, code)
	}
	wg.Wait()
	membership, err := currentAIMembership(a.db, u.ID, now)
	if err != nil || membership.ExpiresAt != aiYearLater(aiYearLater(now)).Unix() {
		t.Fatal("concurrent renewal lost a year", membership, err)
	}
}

func TestAIExpiredMembershipAppliesToEveryReaderAndManualAssignment(t *testing.T) {
	a, password := testApp(t)
	server := testServer(t, a)
	admin := testLogin(t, server, "admin", password)
	cookie := testRegister(t, server, "expireuser", "expire-password-123")
	var id string
	if err := a.db.QueryRow("SELECT id FROM users WHERE username='expireuser'").Scan(&id); err != nil {
		t.Fatal(err)
	}
	p := routingProfile(t, a, "Expiry models", "https://example.com/v1", "free-model", "vip-model", "svip-model")
	for i, plan := range []string{"free", "vip", "svip"} {
		if err := a.storeAIPlan(aiPlan{ID: plan, Quota: quotaNumber((i + 1) * 10), RestrictModels: true, Models: []aiModelRef{{p.ID, p.Models[i].ID}}}, false); err != nil {
			t.Fatal(err)
		}
	}
	stale := user{ID: id, Role: "user", PlanID: "svip"}
	baseURL := server.URL + "/api/v1"
	for _, permanent := range []string{"free", "vip"} {
		if _, err := a.db.Exec("UPDATE users SET plan_id='svip',permanent_plan_id=?,plan_expires_at=? WHERE id=?", permanent, time.Now().Unix()-1, id); err != nil {
			t.Fatal(err)
		}
		if allowed, err := a.modelAllowed(stale, p.ID, "svip-model"); err != nil || allowed {
			t.Fatal("expired membership still authorized model", allowed, err)
		}
		wantModel := permanent + "-model"
		if allowed, err := a.modelAllowed(stale, p.ID, wantModel); err != nil || !allowed {
			t.Fatal("permanent model missing", allowed, err)
		}
		policy, err := quotaPolicy(a.db, stale, p, p.Models[2])
		if err != nil || policy.PlanID != permanent || policy.Quota != 10*(aiPlanRank(permanent)+1) {
			t.Fatal(policy, err)
		}
		me := decodeResponse(t, requestJSON(t, server.Client(), "GET", baseURL+"/auth/me", nil, cookie))["user"].(map[string]any)
		if me["plan_id"] != permanent || me["plan_expires_at"] != float64(0) {
			t.Fatal("auth/me retained expired type", me)
		}
		config := decodeResponse(t, requestJSON(t, server.Client(), "GET", baseURL+"/ai/config", nil, cookie))
		if config["membership"].(map[string]any)["plan_id"] != permanent {
			t.Fatal(config)
		}
		models := config["global_profiles"].([]any)[0].(map[string]any)["models"].([]any)
		if len(models) != 1 || models[0].(map[string]any)["id"] != wantModel {
			t.Fatal("config exposed expired models", models)
		}
		items := decodeResponse(t, requestJSON(t, server.Client(), "GET", baseURL+"/admin/users", nil, admin))["items"].([]any)
		for _, entry := range items {
			item := entry.(map[string]any)
			if item["id"] == id && (item["plan_id"] != permanent || item["plan_expires_at"] != float64(0)) {
				t.Fatal("admin users retained expired membership", item)
			}
		}
	}
	if _, err := a.db.Exec("UPDATE users SET plan_id='starlight',permanent_plan_id='vip',plan_expires_at=? WHERE id=?", time.Now().Add(time.Hour).Unix(), id); err != nil {
		t.Fatal(err)
	}
	response := requestJSON(t, server.Client(), "PUT", baseURL+"/admin/users/"+id+"/plan", map[string]any{"plan_id": "svip"}, admin)
	if response.StatusCode != 204 {
		t.Fatal(response.Status, decodeResponse(t, response))
	}
	response.Body.Close()
	m, err := currentAIMembership(a.db, id, time.Now())
	if err != nil || m.PlanID != "svip" || m.PermanentPlanID != "svip" || m.ExpiresAt != 0 {
		t.Fatal("manual assignment did not clear annual state", m, err)
	}
	if err = a.migrate(); err != nil {
		t.Fatal(err)
	}
	after, err := currentAIMembership(a.db, id, time.Now())
	if err != nil || after != m {
		t.Fatal("restart reset user membership", after, m, err)
	}
}

func TestAIRedemptionRateLimitsAndValidatesInput(t *testing.T) {
	a, _ := testApp(t)
	u := routingUser(t, a, "rate-limit-user")
	now := time.Now().UTC().Truncate(time.Minute)
	for i := 1; i <= 12; i++ {
		allowed, err := a.allowAIRedemptionAttempt(u.ID, now)
		if err != nil || allowed != (i <= 10) {
			t.Fatal(i, allowed, err)
		}
	}
	if allowed, err := a.allowAIRedemptionAttempt(u.ID, now.Add(time.Minute)); err != nil || !allowed {
		t.Fatal("limit did not reset", allowed, err)
	}
	for _, code := range []string{"", strings.Repeat("X", 201), "WT-not-a-code"} {
		if _, _, err := a.redeemAICode(u.ID, code, now); err == nil {
			t.Fatal("invalid code accepted", code)
		}
	}
	for _, input := range []struct{ plan, duration string }{{"free", "year"}, {"member", "year"}, {"vip", "monthly"}} {
		if _, err := redeemedMembership(effectiveAIMembership("user", "free", "free", 0, now.Unix()), input.plan, input.duration, now); err == nil {
			t.Fatal(input)
		}
	}
}

func TestAIMemberToVIPMigrationPreservesUsageModelsAndAnnualRestart(t *testing.T) {
	a, _ := testApp(t)
	u := routingUser(t, a, "old-member")
	p := routingProfile(t, a, "Migrated API", "https://example.com/v1", "legacy-vip")
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := a.db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("DELETE FROM ai_plans WHERE id='vip'")
	exec("UPDATE ai_plans SET quota=777,enabled=1,restrict_models=1 WHERE id='member'")
	exec("INSERT INTO ai_plan_model_ids(plan_id,model_id) VALUES('member','legacy-vip')")
	exec("INSERT INTO ai_plan_models(plan_id,profile_id,model_id) VALUES('member',?,'legacy-vip')", p.ID)
	exec("UPDATE users SET plan_id='member' WHERE id=?", u.ID)
	period := time.Now().UTC().Format("2006-01")
	exec("INSERT INTO ai_usage(user_id,period,used) VALUES(?,?,6)", u.ID, period)
	exec("INSERT INTO ai_tier_usage(user_id,plan_id,period,used) VALUES(?,'member',?,6)", u.ID, period)
	exec("DELETE FROM settings WHERE key='ai_membership_levels_migrated'")
	if err := a.migrate(); err != nil {
		t.Fatal(err)
	}
	m, err := currentAIMembership(a.db, u.ID, time.Now())
	if err != nil || m.PlanID != "vip" || m.PermanentPlanID != "vip" || !m.Permanent {
		t.Fatal(m, err)
	}
	policy, err := quotaPolicy(a.db, u, p, p.Models[0])
	if err != nil || policy.Quota != 777 || policy.Used != 6 || policy.PlanUsed != 6 {
		t.Fatal("VIP migration lost policy or usage", policy, err)
	}
	if allowed, err := a.modelAllowed(u, p.ID, "legacy-vip"); err != nil || !allowed {
		t.Fatal("VIP migration lost model grant", allowed, err)
	}
	_, code := testRedemptionCode(t, a, "svip", "year")
	now := time.Now()
	before, _, err := a.redeemAICode(u.ID, code, now)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err = a.migrate(); err != nil {
			t.Fatal(err)
		}
	}
	after, err := currentAIMembership(a.db, u.ID, now)
	if err != nil || before != after {
		t.Fatal("restart cleared annual membership", before, after, err)
	}
	var count int
	if err = a.db.QueryRow("SELECT COUNT(*) FROM ai_plans WHERE id IN ('free','vip','svip','starlight') AND enabled=1").Scan(&count); err != nil || count != 4 {
		t.Fatal(fmt.Sprintf("expected four configured types, got %d", count), err)
	}
}

func TestAIMembershipLevelMigrationReplacesHistoricalIDCollisions(t *testing.T) {
	a, password := testApp(t)
	u := routingUser(t, a, "colliding-member")
	profile := routingProfile(t, a, "Collision fixture", "https://example.com/v1", "free-current", "member-current", "historical-only")
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := a.db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	// Simulate the actual state left by the older two-type migration: current
	// free/member settings coexist with disabled tiers that used future IDs.
	exec("UPDATE ai_plans SET name='旧免费',quota=17,enabled=1,inherit_quota=0,restrict_models=1 WHERE id='free'")
	exec("UPDATE ai_plans SET name='当前会员',quota=321,enabled=1,inherit_quota=0,restrict_models=1 WHERE id='member'")
	exec("INSERT INTO ai_plan_model_ids(plan_id,model_id) VALUES('free','free-current')")
	exec("INSERT INTO ai_plan_model_ids(plan_id,model_id) VALUES('member','member-current')")
	exec("INSERT INTO ai_plan_models(plan_id,profile_id,model_id) VALUES('free',?,'free-current')", profile.ID)
	exec("INSERT INTO ai_plan_models(plan_id,profile_id,model_id) VALUES('member',?,'member-current')", profile.ID)
	for _, id := range []string{"vip", "svip", "starlight"} {
		exec("UPDATE ai_plans SET name='历史自定义档位',quota=-1,enabled=0,inherit_quota=1,restrict_models=0 WHERE id=?", id)
		exec("INSERT INTO ai_plan_model_ids(plan_id,model_id) VALUES(?,'historical-only')", id)
		exec("INSERT INTO ai_plan_models(plan_id,profile_id,model_id) VALUES(?,?,'historical-only')", id, profile.ID)
	}
	exec("UPDATE users SET plan_id='member',permanent_plan_id='free' WHERE id=?", u.ID)
	period := time.Now().UTC().Format("2006-01")
	exec("INSERT INTO ai_usage(user_id,period,used) VALUES(?,?,7)", u.ID, period)
	exec("INSERT INTO ai_tier_usage(user_id,plan_id,period,used) VALUES(?,'member',?,7)", u.ID, period)
	exec("DELETE FROM settings WHERE key='ai_membership_levels_migrated'")
	if err := a.migrate(); err != nil {
		t.Fatal(err)
	}
	for _, plan := range []struct {
		id    string
		quota int
	}{{"free", 17}, {"vip", 321}, {"svip", 3000}, {"starlight", 10000}} {
		var name string
		var quota, enabled, inherit, restrict int
		err := a.db.QueryRow("SELECT name,quota,enabled,inherit_quota,restrict_models FROM ai_plans WHERE id=?", plan.id).Scan(&name, &quota, &enabled, &inherit, &restrict)
		if err != nil || name != aiPlanName(plan.id) || quota != plan.quota || enabled != 1 || inherit != 0 || restrict != 1 {
			t.Fatalf("invalid canonical %s: %q quota=%d enabled=%d inherit=%d restrict=%d err=%v", plan.id, name, quota, enabled, inherit, restrict, err)
		}
		refs, err := a.aiPlanModelRefs(plan.id)
		if err != nil {
			t.Fatal(err)
		}
		want := ""
		if plan.id == "free" {
			want = "free-current"
		}
		if plan.id == "vip" {
			want = "member-current"
		}
		if want == "" && len(refs) != 0 || want != "" && (len(refs) != 1 || refs[0].ModelID != want) {
			t.Fatal("historical grant leaked or current grant lost", plan.id, refs)
		}
		var stale int
		err = a.db.QueryRow("SELECT COUNT(*) FROM ai_plan_models WHERE plan_id=? AND model_id='historical-only'", plan.id).Scan(&stale)
		if err != nil || stale != 0 {
			t.Fatal("legacy refs survived canonical initialization", plan.id, stale, err)
		}
	}
	membership, err := currentAIMembership(a.db, u.ID, time.Now())
	if err != nil || membership.PlanID != "vip" || membership.PermanentPlanID != "vip" {
		t.Fatal(membership, err)
	}
	policy, err := quotaPolicy(a.db, u, profile, profile.Models[1])
	if err != nil || policy.Quota != 321 || policy.Used != 7 || policy.PlanUsed != 7 {
		t.Fatal("member became unusable or lost its allowance", policy, err)
	}
	if allowed, err := a.modelAllowed(u, profile.ID, "member-current"); err != nil || !allowed {
		t.Fatal("VIP member model unavailable", allowed, err)
	}
	if allowed, err := a.modelAllowed(u, profile.ID, "historical-only"); err != nil || allowed {
		t.Fatal("historical VIP model leaked", allowed, err)
	}
	server := testServer(t, a)
	admin := testLogin(t, server, "admin", password)
	response := requestJSON(t, server.Client(), "GET", server.URL+"/api/v1/admin/users", nil, admin)
	result := decodeResponse(t, response)
	if response.StatusCode != 200 {
		t.Fatal("admin users failed after migration", response.Status, result)
	}
	found := false
	for _, entry := range result["items"].([]any) {
		item := entry.(map[string]any)
		if item["id"] == u.ID {
			found = true
			if item["plan_id"] != "vip" || item["quota"] != float64(321) || item["used"] != float64(7) {
				t.Fatal(item)
			}
		}
	}
	if !found {
		t.Fatal("migrated user missing")
	}
	// The reset is only for first migration. Later administration survives a
	// restart, including custom allowances and model assignments on new tiers.
	if err := a.storeAIPlan(aiPlan{ID: "svip", Quota: quotaNumber(456), RestrictModels: true, Models: []aiModelRef{{profile.ID, "member-current"}}}, false); err != nil {
		t.Fatal(err)
	}
	if err := a.migrate(); err != nil {
		t.Fatal(err)
	}
	var quota int
	if err := a.db.QueryRow("SELECT quota FROM ai_plans WHERE id='svip'").Scan(&quota); err != nil || quota != 456 {
		t.Fatal("restart replaced new settings", quota, err)
	}
	refs, err := a.aiPlanModelRefs("svip")
	if err != nil || len(refs) != 1 || refs[0].ModelID != "member-current" {
		t.Fatal("restart cleared new grants", refs, err)
	}
}

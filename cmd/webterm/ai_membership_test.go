package main

import (
	"testing"
	"time"
)

func TestAIMembershipMigrationPreservesPolicyUsageAndAssignments(t *testing.T) {
	a, _ := testApp(t)
	profile, err := a.saveAIProfile("global", "", aiProfileInput{Name: "Legacy models", URL: "https://example.com/v1", Models: []aiModelConfig{{ID: "allowed"}, {ID: "denied"}}})
	if err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := a.db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().Unix()
	period := time.Now().UTC().Format("2006-01")
	exec("INSERT INTO ai_plans(id,name,quota,enabled,created_at,updated_at,inherit_quota,restrict_models) VALUES('old-premium','Legacy premium',0,1,?,?,1,1)", now, now)
	exec("INSERT INTO ai_plan_models(plan_id,profile_id,model_id) VALUES('old-premium',?,'allowed')", profile.ID)
	exec("DELETE FROM ai_plans WHERE id IN ('member','vip')")
	exec("INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", aiGlobalPlanSetting, "old-premium")
	exec("INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", aiGlobalQuotaSetting, "9")
	exec("INSERT INTO users(id,username,password_hash,role,plan_id) VALUES('legacy-member','legacy-member','unused','user','old-premium')")
	exec("INSERT INTO users(id,username,password_hash,role,plan_id) VALUES('legacy-free','legacy-free','unused','user','free')")
	exec("UPDATE users SET plan_id='old-premium' WHERE role='admin'")
	exec("INSERT INTO ai_usage(user_id,period,used) VALUES('legacy-member',?,7)", period)
	exec("DELETE FROM settings WHERE key IN ('ai_membership_migrated','ai_model_ids_migrated','ai_membership_levels_migrated')")
	for i := 0; i < 2; i++ {
		if err := a.migrate(); err != nil {
			t.Fatal(err)
		}
	}
	var planID string
	if err := a.db.QueryRow("SELECT plan_id FROM users WHERE id='legacy-member'").Scan(&planID); err != nil || planID != "vip" {
		t.Fatal(planID, err)
	}
	if err := a.db.QueryRow("SELECT plan_id FROM users WHERE id='legacy-free'").Scan(&planID); err != nil || planID != "free" {
		t.Fatal(planID, err)
	}
	if err := a.db.QueryRow("SELECT plan_id FROM users WHERE role='admin'").Scan(&planID); err != nil || planID != "" {
		t.Fatal(planID, err)
	}
	var enabled int
	if err := a.db.QueryRow("SELECT enabled FROM ai_plans WHERE id='old-premium'").Scan(&enabled); err != nil || enabled != 0 {
		t.Fatal(enabled, err)
	}
	u := user{ID: "legacy-member", Role: "user", PlanID: "old-premium"}
	p, err := quotaPolicy(a.db, u, profile, profile.Models[0])
	if err != nil || p.PlanID != "vip" || p.PlanName != "VIP用户" || p.Quota != 9 || p.Used != 7 || p.PlanUsed != 7 {
		t.Fatal(p, err)
	}
	for model, want := range map[string]bool{"allowed": true, "denied": false} {
		got, err := a.modelAllowed(u, profile.ID, model)
		if err != nil || got != want {
			t.Fatal(model, got, err)
		}
	}
	// The obsolete global setting must not overwrite a later individual change.
	exec("UPDATE users SET plan_id='free' WHERE id='legacy-member'")
	if err := a.migrate(); err != nil {
		t.Fatal(err)
	}
	if err := a.db.QueryRow("SELECT plan_id FROM users WHERE id='legacy-member'").Scan(&planID); err != nil || planID != "free" {
		t.Fatal("restart overwrote type", planID, err)
	}
	p, err = quotaPolicy(a.db, u, profile, profile.Models[0])
	if err != nil || p.Used != 7 {
		t.Fatal("switching type reset allowance", p, err)
	}
}

func TestAIMembershipUsesCurrentDatabaseRoleAndPersonalRemainsIndependent(t *testing.T) {
	a, _ := testApp(t)
	var adminID string
	if err := a.db.QueryRow("SELECT id FROM users WHERE role='admin'").Scan(&adminID); err != nil {
		t.Fatal(err)
	}
	profile, err := a.saveAIProfile("global", "", aiProfileInput{Name: "Admin model", URL: "https://example.com/v1", Models: []aiModelConfig{{ID: "admin-only", Quota: quotaNumber(0)}}})
	if err != nil {
		t.Fatal(err)
	}
	if err = a.storeAIPlan(aiPlan{ID: "free", Quota: quotaNumber(0), RestrictModels: true}, false); err != nil {
		t.Fatal(err)
	}
	u := user{ID: adminID, Role: "user", PlanID: "free"}
	if allowed, err := a.modelAllowed(u, profile.ID, "admin-only"); err != nil || !allowed {
		t.Fatal("admin did not bypass model grants", allowed, err)
	}
	if usage, err := a.modelUsage(u, "global", profile, profile.Models[0]); err != nil || usage["source"] != "admin" || usage["unlimited"] != true {
		t.Fatal(usage, err)
	}
	if _, err = a.db.Exec("UPDATE users SET role='user',plan_id='free' WHERE id=?", adminID); err != nil {
		t.Fatal(err)
	}
	u.Role = "admin" // A stale role snapshot must not bypass current restrictions.
	if allowed, err := a.modelAllowed(u, profile.ID, "admin-only"); err != nil || allowed {
		t.Fatal("stale admin role bypassed grants", allowed, err)
	}
	if _, err = a.reserveAIModel(u, "global", profile, profile.Models[0]); err == nil {
		t.Fatal("stale administrator was allowed to reserve")
	}
	if usage, err := a.modelUsage(u, "personal", profile, profile.Models[0]); err != nil || usage["source"] != "personal" || usage["unlimited"] != true {
		t.Fatal(usage, err)
	}
}

func TestAIMembershipMigrationPreservesExistingMemberConfiguration(t *testing.T) {
	a, _ := testApp(t)
	profile, err := a.saveAIProfile("global", "", aiProfileInput{Name: "Existing membership", URL: "https://example.com/v1", Models: []aiModelConfig{{ID: "member-model"}, {ID: "legacy-model"}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = a.db.Exec("UPDATE ai_plans SET quota=11,enabled=1,restrict_models=1 WHERE id='member'"); err != nil {
		t.Fatal(err)
	}
	if _, err = a.db.Exec("INSERT INTO ai_plan_models(plan_id,profile_id,model_id) VALUES('member',?,'member-model')", profile.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = a.db.Exec("DELETE FROM ai_plans WHERE id='vip'"); err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := a.db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().Unix()
	exec("INSERT INTO ai_plans(id,name,quota,enabled,created_at,updated_at,restrict_models) VALUES('old-custom','Legacy',5,1,?,?,1)", now, now)
	exec("INSERT INTO ai_plan_models(plan_id,profile_id,model_id) VALUES('old-custom',?,'legacy-model')", profile.ID)
	exec("INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", aiGlobalPlanSetting, "old-custom")
	exec("INSERT INTO users(id,username,password_hash,role,plan_id) VALUES('existing-member','existing-member','unused','user','member')")
	exec("DELETE FROM settings WHERE key IN ('ai_membership_migrated','ai_model_ids_migrated','ai_membership_levels_migrated')")
	if err = a.migrate(); err != nil {
		t.Fatal(err)
	}
	u := user{ID: "existing-member", Role: "user"}
	policy, err := quotaPolicy(a.db, u, profile, profile.Models[0])
	if err != nil || policy.Quota != 11 {
		t.Fatal("existing member allowance was overwritten", policy, err)
	}
	for model, want := range map[string]bool{"member-model": true, "legacy-model": false} {
		got, err := a.modelAllowed(u, profile.ID, model)
		if err != nil || got != want {
			t.Fatal("existing member model grants changed", model, got, err)
		}
	}
}

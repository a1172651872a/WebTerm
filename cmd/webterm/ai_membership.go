package main

import (
	"database/sql"
	"fmt"
	"time"
)

func validAIPlanID(id string) bool { return aiPlanRank(id) >= 0 }
func aiPlanRank(id string) int {
	switch id {
	case "free":
		return 0
	case "vip":
		return 1
	case "svip":
		return 2
	case "starlight":
		return 3
	}
	return -1
}
func aiPlanName(id string) string {
	switch id {
	case "vip":
		return "VIP用户"
	case "svip":
		return "SVIP用户"
	case "starlight":
		return "星耀用户"
	case "":
		return "管理员"
	}
	return "免费用户"
}

type aiMembership struct {
	Role              string `json:"-"`
	PlanID            string `json:"plan_id"`
	PlanName          string `json:"plan_name"`
	PermanentPlanID   string `json:"permanent_plan_id"`
	PermanentPlanName string `json:"permanent_plan_name"`
	ExpiresAt         int64  `json:"plan_expires_at"`
	Permanent         bool   `json:"permanent"`
}

func effectiveAIMembership(role, plan, permanent string, expires, now int64) aiMembership {
	if role == "admin" {
		return aiMembership{Role: role, PlanName: "管理员", PermanentPlanName: "管理员", Permanent: true}
	}
	if !validAIPlanID(permanent) {
		permanent = "free"
	}
	if expires > 0 && expires <= now {
		plan, expires = permanent, 0
	}
	if !validAIPlanID(plan) {
		plan = "free"
	}
	if expires == 0 {
		permanent = plan
	}
	return aiMembership{Role: role, PlanID: plan, PlanName: aiPlanName(plan), PermanentPlanID: permanent, PermanentPlanName: aiPlanName(permanent), ExpiresAt: expires, Permanent: expires == 0}
}
func currentAIMembership(q aiUsageQuerier, id string, now time.Time) (aiMembership, error) {
	var role, plan, permanent string
	var expires int64
	err := q.QueryRow("SELECT role,plan_id,permanent_plan_id,plan_expires_at FROM users WHERE id=?", id).Scan(&role, &plan, &permanent, &expires)
	if err != nil {
		return aiMembership{}, err
	}
	return effectiveAIMembership(role, plan, permanent, expires, now.Unix()), nil
}
func (a *App) populateUserMembership(u *user) error {
	m, err := currentAIMembership(a.db, u.ID, time.Now())
	if err != nil {
		return err
	}
	u.PlanID, u.PlanName, u.PermanentPlanID, u.PlanExpiresAt = m.PlanID, m.PlanName, m.PermanentPlanID, m.ExpiresAt
	return nil
}

// Keep the date and time in UTC. A Feb 29 anniversary clamps to Feb 28 in a
// non-leap year instead of silently adding a day by normalizing to March 1.
func aiYearLater(from time.Time) time.Time {
	from = from.UTC()
	year, month, day := from.Date()
	year++
	last := time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
	if day > last {
		day = last
	}
	return time.Date(year, month, day, from.Hour(), from.Minute(), from.Second(), from.Nanosecond(), time.UTC)
}
func redeemedMembership(current aiMembership, plan, duration string, now time.Time) (aiMembership, error) {
	if current.Role == "admin" {
		return current, fmt.Errorf("管理员独立于用户等级，无需兑换")
	}
	if aiPlanRank(plan) < 1 || (duration != "permanent" && duration != "year") {
		return current, fmt.Errorf("兑换码等级或期限无效")
	}
	if aiPlanRank(plan) < aiPlanRank(current.PlanID) {
		return current, fmt.Errorf("兑换码等级低于当前等级，不能降级兑换")
	}
	if duration == "permanent" {
		if current.Permanent && plan == current.PlanID {
			return current, fmt.Errorf("已拥有该等级的永久权益，无需重复兑换")
		}
		return effectiveAIMembership(current.Role, plan, plan, 0, now.Unix()), nil
	}
	if current.Permanent && plan == current.PlanID {
		return current, fmt.Errorf("已拥有该等级的永久权益，不能兑换为年度权益")
	}
	start := now
	if plan == current.PlanID && current.ExpiresAt > now.Unix() {
		start = time.Unix(current.ExpiresAt, 0)
	}
	return effectiveAIMembership(current.Role, plan, current.PermanentPlanID, aiYearLater(start).Unix(), now.Unix()), nil
}

func (a *App) migrateAIMembershipLevels() error {
	for _, column := range []struct{ name, definition string }{{"permanent_plan_id", "TEXT NOT NULL DEFAULT 'free'"}, {"plan_expires_at", "INTEGER NOT NULL DEFAULT 0"}} {
		var count int
		if err := a.db.QueryRow("SELECT COUNT(*) FROM pragma_table_info('users') WHERE name=?", column.name).Scan(&count); err != nil {
			return err
		}
		if count == 0 {
			if _, err := a.db.Exec("ALTER TABLE users ADD COLUMN " + column.name + " " + column.definition); err != nil {
				return err
			}
		}
	}
	var done int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM settings WHERE key='ai_membership_levels_migrated'").Scan(&done); err != nil {
		return err
	}
	if done != 0 {
		return nil
	}
	tx, err := a.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	// The pre-upgrade membership is the authoritative VIP definition. Older
	// custom tiers may already have reused vip/svip/starlight IDs and were
	// disabled by the two-type migration; never treat those as new definitions.
	vipQuota := 1000
	err = tx.QueryRow("SELECT quota FROM ai_plans WHERE id='member'").Scan(&vipQuota)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	for _, plan := range []struct {
		id    string
		quota int
	}{{"free", 100}, {"vip", vipQuota}, {"svip", 3000}, {"starlight", 10000}} {
		if _, err = tx.Exec("INSERT OR IGNORE INTO ai_plans(id,name,quota,enabled,created_at,updated_at,inherit_quota,restrict_models) VALUES(?,?,?,1,?,?,0,1)", plan.id, aiPlanName(plan.id), plan.quota, now, now); err != nil {
			return err
		}
		if plan.id == "free" {
			// Existing free users keep their allowance and model grants.
			if _, err = tx.Exec("UPDATE ai_plans SET name=?,enabled=1,updated_at=? WHERE id=?", aiPlanName(plan.id), now, plan.id); err != nil {
				return err
			}
			continue
		}
		if _, err = tx.Exec("UPDATE ai_plans SET name=?,quota=?,enabled=1,inherit_quota=0,restrict_models=1,updated_at=? WHERE id=?", aiPlanName(plan.id), plan.quota, now, plan.id); err != nil {
			return err
		}
		if _, err = tx.Exec("DELETE FROM ai_plan_model_ids WHERE plan_id=?", plan.id); err != nil {
			return err
		}
		if _, err = tx.Exec("DELETE FROM ai_plan_models WHERE plan_id=?", plan.id); err != nil {
			return err
		}
	}
	// Copy only current membership grants to VIP. SVIP and starlight start
	// unassigned even when an unrelated historical tier used the same ID.
	if _, err = tx.Exec("INSERT OR IGNORE INTO ai_plan_model_ids(plan_id,model_id) SELECT 'vip',model_id FROM ai_plan_model_ids WHERE plan_id='member'"); err != nil {
		return err
	}
	if _, err = tx.Exec("INSERT OR IGNORE INTO ai_plan_models(plan_id,profile_id,model_id) SELECT 'vip',profile_id,model_id FROM ai_plan_models WHERE plan_id='member'"); err != nil {
		return err
	}
	if _, err = tx.Exec("UPDATE users SET plan_id=CASE WHEN role='admin' THEN '' WHEN plan_id='member' THEN 'vip' WHEN plan_id IN ('free','vip','svip','starlight') THEN plan_id ELSE 'free' END"); err != nil {
		return err
	}
	if _, err = tx.Exec("UPDATE users SET permanent_plan_id=plan_id,plan_expires_at=0"); err != nil {
		return err
	}
	if _, err = tx.Exec("INSERT INTO ai_tier_usage(user_id,plan_id,period,used) SELECT user_id,'vip',period,used FROM ai_tier_usage WHERE plan_id='member' ON CONFLICT(user_id,plan_id,period) DO UPDATE SET used=max(used,excluded.used)"); err != nil {
		return err
	}
	if _, err = tx.Exec("UPDATE ai_plans SET enabled=0 WHERE id='member'"); err != nil {
		return err
	}
	if _, err = tx.Exec("INSERT INTO settings(key,value) VALUES('ai_membership_levels_migrated','1')"); err != nil {
		return err
	}
	return tx.Commit()
}

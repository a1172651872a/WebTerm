package main

import (
	"database/sql"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	aiGlobalPlanSetting  = "ai_default_plan_id"
	aiGlobalQuotaSetting = "ai_account_quota"
)

type aiModelConfig struct {
	ID        string         `json:"id"`
	Name      string         `json:"name,omitempty"`
	Reasoning string         `json:"reasoning_effort"`
	Quota     *int           `json:"quota"`
	Usage     map[string]any `json:"usage,omitempty"`
}

type aiModelRef struct {
	ProfileID string `json:"profile_id"`
	ModelID   string `json:"model_id"`
}

func (a *App) storeAIPlan(p aiPlan, create bool) error {
	if create || !validAIPlanID(p.ID) {
		return fmt.Errorf("用户类型固定为免费用户、VIP用户、SVIP用户和星耀用户")
	}
	if p.Quota == nil || !validAIQuota(p.Quota) {
		return fmt.Errorf("请设置用户类型的月额度：-1 不限量，0 停用，最多 1000000 次")
	}
	p.Name = aiPlanName(p.ID)
	if !p.RestrictModels {
		profiles, err := a.listAIProfiles("global", "")
		if err != nil {
			return err
		}
		p.Models = nil
		for _, profile := range profiles {
			for _, model := range profile.Models {
				p.Models = append(p.Models, aiModelRef{profile.ID, model.ID})
			}
		}
	}
	p.RestrictModels = true
	seen := map[aiModelRef]bool{}
	for _, ref := range p.Models {
		profile, err := a.loadAIProfile("global", "", ref.ProfileID)
		if err != nil {
			return fmt.Errorf("用户类型中的全局配置不存在，请重新选择")
		}
		found := false
		for _, m := range profile.Models {
			if m.ID == ref.ModelID {
				found = true
			}
		}
		if !found || seen[ref] {
			return fmt.Errorf("用户类型模型不存在或重复：%s", ref.ModelID)
		}
		seen[ref] = true
	}
	tx, err := a.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.Exec("UPDATE ai_plans SET name=?,quota=?,inherit_quota=0,restrict_models=1,updated_at=? WHERE id=?", p.Name, *p.Quota, time.Now().Unix(), p.ID)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return fmt.Errorf("用户类型不存在")
	}
	if err = storeAIModelIDs(tx, p.ID, p.Models); err != nil {
		return err
	}
	if _, err = tx.Exec("DELETE FROM ai_plan_models WHERE plan_id=?", p.ID); err != nil {
		return err
	}
	for _, ref := range p.Models {
		if _, err = tx.Exec("INSERT INTO ai_plan_models(plan_id,profile_id,model_id) VALUES(?,?,?)", p.ID, ref.ProfileID, ref.ModelID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (p *aiProfile) normalizeModels() {
	if p.Models == nil && p.Model != "" {
		p.Models = []aiModelConfig{{ID: p.Model, Reasoning: p.Reasoning}}
	}
	if len(p.Models) > 0 {
		p.Model, p.Reasoning = p.Models[0].ID, p.Models[0].Reasoning
	}
	for i := range p.Models {
		p.Models[i].Quota = nil
	}
}

func validAIQuota(quota *int) bool { return quota == nil || *quota >= -1 && *quota <= 1000000 }

func validateAIModels(p *aiProfile, scope string) error {
	if len(p.Models) == 0 || len(p.Models) > 50 {
		return fmt.Errorf("每个配置需保存 1 到 50 个模型")
	}
	seen := map[string]bool{}
	for i := range p.Models {
		m := &p.Models[i]
		m.ID, m.Name, m.Reasoning = strings.TrimSpace(m.ID), strings.TrimSpace(m.Name), strings.TrimSpace(m.Reasoning)
		if m.ID == "" || len(m.ID) > 200 || len(m.Name) > 80 || strings.ContainsAny(m.ID+m.Name, "\r\n\x00") || seen[m.ID] {
			return fmt.Errorf("模型 ID 不能为空、重复或包含换行，名称最多 80 字节")
		}
		seen[m.ID] = true
		if m.Reasoning == "" {
			m.Reasoning = "auto"
		}
		if err := applyReasoning(map[string]any{}, m.ID, m.Reasoning); err != nil {
			return fmt.Errorf("模型 %s：%w", m.ID, err)
		}
		if !validAIQuota(m.Quota) {
			return fmt.Errorf("模型额度须为 -1（不限量）、0（停用）或 1 到 1000000；留空继承")
		}
		// Shared models use the user's type allowance. Personal APIs are
		// independent of platform allowances; neither stores a model override.
		m.Quota = nil
		m.Usage = nil
	}
	p.Model, p.Reasoning = p.Models[0].ID, p.Models[0].Reasoning
	return nil
}

func (a *App) migrateAIModelUsage() error {
	for _, column := range []struct{ table, name, definition string }{
		{"users", "ai_quota", "INTEGER"},
		{"ai_preferences", "model_id", "TEXT NOT NULL DEFAULT ''"},
		{"ai_plans", "inherit_quota", "INTEGER NOT NULL DEFAULT 0"},
		{"ai_plans", "restrict_models", "INTEGER NOT NULL DEFAULT 0"},
		{"ai_usage", "bonus_used", "INTEGER NOT NULL DEFAULT 0"},
	} {
		var count int
		if err := a.db.QueryRow("SELECT COUNT(*) FROM pragma_table_info(?) WHERE name=?", column.table, column.name).Scan(&count); err != nil {
			return err
		}
		if count == 0 {
			if _, err := a.db.Exec("ALTER TABLE " + column.table + " ADD COLUMN " + column.name + " " + column.definition); err != nil {
				return err
			}
		}
	}
	return nil
}

// The old globally selected plan is read only during the one-time migration.
// Every account thereafter keeps its own type, including across restarts.
func (a *App) migrateGlobalAIQuotaPolicy() error {
	var migrated int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM settings WHERE key='ai_membership_migrated'").Scan(&migrated); err != nil {
		return err
	}
	if migrated != 0 {
		return nil
	}
	tx, err := a.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var legacyPlan string
	err = tx.QueryRow("SELECT CAST(value AS TEXT) FROM settings WHERE key=?", aiGlobalPlanSetting).Scan(&legacyPlan)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	var legacyQuota sql.NullString
	err = tx.QueryRow("SELECT CAST(value AS TEXT) FROM settings WHERE key=?", aiGlobalQuotaSetting).Scan(&legacyQuota)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	fallbackQuota := 0
	if legacyQuota.Valid && strings.TrimSpace(legacyQuota.String) != "" {
		value, parseErr := strconv.Atoi(strings.TrimSpace(legacyQuota.String))
		if parseErr == nil && validAIQuota(&value) {
			fallbackQuota = value
		}
	}
	now := time.Now().Unix()
	// Preserve an existing membership configuration. When membership is new,
	// copy the formerly selected custom plan and its explicit model grants.
	var memberExists int
	if err = tx.QueryRow("SELECT COUNT(*) FROM ai_plans WHERE id='member'").Scan(&memberExists); err != nil {
		return err
	}
	if memberExists == 0 {
		if _, err = tx.Exec("INSERT INTO ai_plans(id,name,quota,enabled,created_at,updated_at,inherit_quota,restrict_models) VALUES('member','会员用户',1000,1,?,?,0,1)", now, now); err != nil {
			return err
		}
	}
	if memberExists == 0 && legacyPlan != "" && legacyPlan != "free" && legacyPlan != "member" {
		var quota, inherit, restricted, enabled int
		scanErr := tx.QueryRow("SELECT quota,inherit_quota,restrict_models,enabled FROM ai_plans WHERE id=?", legacyPlan).Scan(&quota, &inherit, &restricted, &enabled)
		if scanErr != nil && scanErr != sql.ErrNoRows {
			return scanErr
		}
		if scanErr == nil && enabled == 1 {
			if inherit == 1 {
				quota = fallbackQuota
			}
			if _, err = tx.Exec("UPDATE ai_plans SET quota=?,restrict_models=? WHERE id='member'", quota, restricted); err != nil {
				return err
			}
			if _, err = tx.Exec("DELETE FROM ai_plan_models WHERE plan_id='member'"); err != nil {
				return err
			}
			if _, err = tx.Exec("INSERT OR IGNORE INTO ai_plan_models(plan_id,profile_id,model_id) SELECT 'member',profile_id,model_id FROM ai_plan_models WHERE plan_id=?", legacyPlan); err != nil {
				return err
			}
		}
	}
	// Unset inherited allowances previously fell back to zero. Resolve them
	// once so the new model has only one explicit allowance per user type.
	if _, err = tx.Exec("UPDATE ai_plans SET quota=CASE WHEN enabled=0 THEN 0 WHEN inherit_quota=1 THEN ? ELSE quota END,inherit_quota=0,enabled=1,name=CASE WHEN id='free' THEN '免费用户' ELSE '会员用户' END WHERE id IN ('free','member')", fallbackQuota); err != nil {
		return err
	}
	if _, err = tx.Exec("UPDATE users SET plan_id=CASE WHEN role='admin' THEN '' WHEN plan_id='' OR plan_id='free' THEN 'free' ELSE 'member' END"); err != nil {
		return err
	}
	if _, err = tx.Exec("UPDATE ai_plans SET enabled=0 WHERE id NOT IN ('free','member')"); err != nil {
		return err
	}
	// Retain historical rows and carry total monthly usage into the new type.
	if _, err = tx.Exec("INSERT OR IGNORE INTO ai_tier_usage(user_id,plan_id,period,used) SELECT v.user_id,u.plan_id,v.period,v.used FROM ai_usage v JOIN users u ON u.id=v.user_id WHERE u.role!='admin'"); err != nil {
		return err
	}
	if _, err = tx.Exec("INSERT INTO settings(key,value) VALUES('ai_membership_migrated','1')"); err != nil {
		return err
	}
	return tx.Commit()
}

func (a *App) modelAllowed(u user, profileID, model string) (bool, error) {
	// Read the current role/type rather than trusting a request or resumed
	// task's earlier snapshot of the account.
	membership, err := currentAIMembership(a.db, u.ID, time.Now())
	if err != nil {
		return false, err
	}
	if membership.Role == "admin" {
		return true, nil
	}
	planID := membership.PlanID
	var allowed bool
	err = a.db.QueryRow("SELECT EXISTS(SELECT 1 FROM ai_plan_model_ids m JOIN ai_plans p ON p.id=m.plan_id WHERE m.plan_id=? AND m.model_id=? AND p.enabled=1)", planID, model).Scan(&allowed)
	return allowed, err
}

func (a *App) availableGlobalProfiles(u user) ([]aiProfile, error) {
	profiles, err := a.listAIProfiles("global", "")
	if err != nil {
		return nil, err
	}
	items := []aiProfile{}
	for _, p := range profiles {
		models := []aiModelConfig{}
		for _, m := range p.Models {
			allowed, err := a.modelAllowed(u, p.ID, m.ID)
			if err != nil {
				return nil, err
			}
			if allowed {
				models = append(models, m)
			}
		}
		if len(models) > 0 {
			p.Models = models
			p.normalizeModels()
			items = append(items, p)
		}
	}
	return items, nil
}

func (a *App) selectedAIModel(u user, source, profileID, model string) (string, aiProfile, aiModelConfig, error) {
	explicitProfile := profileID != ""
	preferredSource, preferredID, err := a.aiPreference(u.ID)
	if err != nil {
		return "", aiProfile{}, aiModelConfig{}, err
	}
	if source == "" {
		source = preferredSource
	}
	if source != "global" && source != "personal" {
		return "", aiProfile{}, aiModelConfig{}, fmt.Errorf("请选择全局或个人 AI 来源")
	}
	if profileID == "" && source == preferredSource {
		profileID = preferredID
	}
	var profiles []aiProfile
	if source == "global" {
		profiles, err = a.availableGlobalProfiles(u)
	} else {
		profiles, err = a.listAIProfiles("personal", u.ID)
	}
	if err != nil {
		return source, aiProfile{}, aiModelConfig{}, err
	}
	// Model-only selection searches every authorized configuration, even when
	// the saved default belongs to another API. Actual routing happens later.
	if source == "global" && !explicitProfile {
		requestedModel := model != ""
		if model == "" && source == preferredSource {
			_ = a.db.QueryRow("SELECT model_id FROM ai_preferences WHERE user_id=?", u.ID).Scan(&model)
		}
		if model != "" {
			// Keep a still-valid saved configuration in configuration responses.
			// The routing helper randomizes requests unless explicitly pinned.
			for _, candidate := range profiles {
				if candidate.ID != profileID {
					continue
				}
				for _, m := range candidate.Models {
					if m.ID == model {
						return source, candidate, m, nil
					}
				}
			}
			for _, candidate := range profiles {
				for _, m := range candidate.Models {
					if m.ID == model {
						return source, candidate, m, nil
					}
				}
			}
			if requestedModel {
				return source, aiProfile{}, aiModelConfig{}, fmt.Errorf("模型 %s 未保存或未授权给当前用户类型", model)
			}
			model = ""
		}
	}
	var profile aiProfile
	for _, p := range profiles {
		if p.ID == profileID {
			profile = p
			break
		}
	}
	if profile.ID == "" && !explicitProfile && len(profiles) > 0 {
		profile = profiles[0]
	}
	if profile.ID == "" {
		return source, profile, aiModelConfig{}, fmt.Errorf("所选配置不存在或未授权给当前用户类型，请重新选择可用配置")
	}
	if model == "" {
		if profile.ID == preferredID && source == preferredSource {
			_ = a.db.QueryRow("SELECT model_id FROM ai_preferences WHERE user_id=?", u.ID).Scan(&model)
		}
		found := false
		for _, m := range profile.Models {
			if m.ID == model {
				found = true
			}
		}
		if !found {
			model = profile.Models[0].ID
		}
	}
	for _, m := range profile.Models {
		if m.ID == model {
			return source, profile, m, nil
		}
	}
	return source, profile, aiModelConfig{}, fmt.Errorf("模型 %s 未保存或未授权给当前用户类型，请选择配置中的可用模型", model)
}

type aiQuotaPolicy struct {
	Period, Source, PlanID, PlanName                string
	Quota, Used, AccountUsed, PlanUsed, ModelUsed   int
	AccountQuota, PlanQuota                         *int
	MonthlyUsed, BonusUsed, BonusRemaining          int
	BonusExpiringRemaining, BonusPermanentRemaining int
	BonusNextExpiry                                 int64
}

type aiUsageQuerier interface{ QueryRow(string, ...any) *sql.Row }

func quotaPolicy(q aiUsageQuerier, u user, p aiProfile, m aiModelConfig) (aiQuotaPolicy, error) {
	policy := aiQuotaPolicy{Period: time.Now().UTC().Format("2006-01"), Source: "plan", PlanName: "免费用户"}
	membership, err := currentAIMembership(q, u.ID, time.Now())
	if err != nil {
		return policy, err
	}
	policy.PlanID, policy.PlanName = membership.PlanID, membership.PlanName
	var quota sql.NullInt64
	err = q.QueryRow(`SELECT CASE WHEN p.enabled=1 AND p.inherit_quota=0 THEN p.quota ELSE NULL END,
 COALESCE((SELECT used FROM ai_usage WHERE user_id=u.id AND period=?),0),
 COALESCE((SELECT used FROM ai_tier_usage WHERE user_id=u.id AND plan_id=? AND period=?),0),
 COALESCE((SELECT used FROM ai_model_usage WHERE user_id=u.id AND profile_id=? AND model_id=? AND period=?),0)
 FROM users u LEFT JOIN ai_plans p ON p.id=? WHERE u.id=?`, policy.Period, policy.PlanID, policy.Period, p.ID, m.ID, policy.Period, policy.PlanID, u.ID).Scan(&quota, &policy.AccountUsed, &policy.PlanUsed, &policy.ModelUsed)
	if err != nil {
		return policy, err
	}
	policy.Used = policy.AccountUsed
	if err = q.QueryRow("SELECT COALESCE((SELECT bonus_used FROM ai_usage WHERE user_id=? AND period=?),0)", u.ID, policy.Period).Scan(&policy.BonusUsed); err != nil {
		return policy, err
	}
	policy.MonthlyUsed = max(0, policy.AccountUsed-policy.BonusUsed)
	if membership.Role == "admin" {
		policy.Source, policy.Quota, policy.PlanID, policy.PlanName = "admin", -1, "", "管理员"
		return policy, nil
	}
	if !validAIPlanID(policy.PlanID) || !quota.Valid {
		return policy, fmt.Errorf("用户类型未配置，请联系管理员")
	}
	policy.Quota = int(quota.Int64)
	policy.PlanQuota = &policy.Quota
	balance, err := aiUsageGrantBalances(q, u.ID, time.Now().Unix())
	if err != nil {
		return policy, err
	}
	policy.BonusExpiringRemaining, policy.BonusPermanentRemaining = balance.Expiring, balance.Permanent
	policy.BonusRemaining, policy.BonusNextExpiry = balance.Expiring+balance.Permanent, balance.NextExpiry
	return policy, nil
}

func (p aiQuotaPolicy) view() map[string]any {
	monthlyRemaining := max(0, p.Quota-p.MonthlyUsed)
	remaining := monthlyRemaining + p.BonusRemaining
	if p.Quota == -1 {
		remaining = -1
		monthlyRemaining = -1
	}
	return map[string]any{"period": p.Period, "source": p.Source, "quota": p.Quota, "used": p.Used, "remaining": remaining, "unlimited": p.Quota == -1, "plan_id": p.PlanID, "plan_name": p.PlanName, "account_used": p.AccountUsed, "plan_used": p.PlanUsed, "model_used": p.ModelUsed, "account_quota": p.AccountQuota, "plan_quota": p.PlanQuota, "unit": "模型请求次数", "reset_timezone": "UTC", "monthly_used": p.MonthlyUsed, "monthly_remaining": monthlyRemaining, "bonus_used": p.BonusUsed, "bonus_remaining": p.BonusRemaining, "bonus_next_expiry": p.BonusNextExpiry, "bonus_expiring_remaining": p.BonusExpiringRemaining, "bonus_permanent_remaining": p.BonusPermanentRemaining}
}

func (a *App) modelUsage(u user, source string, p aiProfile, m aiModelConfig) (map[string]any, error) {
	if source == "personal" {
		return (aiQuotaPolicy{Period: time.Now().UTC().Format("2006-01"), Source: "personal", Quota: -1}).view(), nil
	}
	policy, err := quotaPolicy(a.db, u, p, m)
	if err != nil {
		return nil, err
	}
	return policy.view(), nil
}

func (a *App) profileUsageViews(u user, source string, profiles []aiProfile, public bool) ([]map[string]any, error) {
	items := []map[string]any{}
	for _, p := range profiles {
		p.Models = append([]aiModelConfig(nil), p.Models...)
		for i := range p.Models {
			usage, err := a.modelUsage(u, source, p, p.Models[i])
			if err != nil {
				return nil, err
			}
			p.Models[i].Usage = usage
		}
		if public {
			items = append(items, publicProfileView(p))
		} else {
			items = append(items, profileView(p))
		}
	}
	return items, nil
}

type aiReservation struct{ UserID, Period, PlanID, ProfileID, ModelID, BonusGrantID string }

func (a *App) reserveAIModel(u user, source string, p aiProfile, m aiModelConfig) (*aiReservation, error) {
	if source == "personal" {
		return nil, nil
	}
	allowed, err := a.modelAllowed(u, p.ID, m.ID)
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, fmt.Errorf("当前用户类型未授权模型 %s，请重新选择", m.ID)
	}
	current, err := a.loadAIProfile("global", "", p.ID)
	if err != nil {
		return nil, fmt.Errorf("全局配置已删除或停用，请重新选择")
	}
	found := false
	for _, configured := range current.Models {
		if configured.ID == m.ID {
			m = configured
			found = true
			break
		}
	}
	if !found {
		return nil, fmt.Errorf("模型 %s 已从配置中移除，请重新选择", m.ID)
	}
	tx, err := a.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// Take the write lock before reading usage so concurrent workers cannot
	// both reserve the final remaining request from a stale SQLite snapshot.
	period := time.Now().UTC().Format("2006-01")
	if _, err = tx.Exec("INSERT OR IGNORE INTO ai_usage(user_id,period,used) VALUES(?,?,0)", u.ID, period); err != nil {
		return nil, err
	}
	// PostgreSQL's ON CONFLICT DO NOTHING does not lock an existing row.
	// Lock this account's counter before reading its remaining allowance.
	if _, err = tx.Exec("UPDATE ai_usage SET used=used WHERE user_id=? AND period=?", u.ID, period); err != nil {
		return nil, err
	}
	policy, err := quotaPolicy(tx, u, p, m)
	if err != nil {
		return nil, err
	}
	bonusID := ""
	bonusUsed := 0
	if policy.Source != "admin" {
		now := time.Now().Unix()
		// Spend expiring packages first, earliest expiry first. Permanent
		// packages are only eligible once the monthly allowance is exhausted.
		err = tx.QueryRow(`SELECT id FROM ai_usage_grants WHERE user_id=? AND remaining>0 AND expires_at>?
 ORDER BY expires_at,created_at,id LIMIT 1`, u.ID, now).Scan(&bonusID)
		if err == sql.ErrNoRows && policy.Quota != -1 && policy.MonthlyUsed >= policy.Quota {
			err = tx.QueryRow(`SELECT id FROM ai_usage_grants WHERE user_id=? AND remaining>0 AND expires_at=0
 ORDER BY created_at,id LIMIT 1`, u.ID).Scan(&bonusID)
			if err == sql.ErrNoRows {
				return nil, fmt.Errorf("%s / %s 的用户类型月额度已达上限：%s 已用 %d / %d 次，兑换次数也已用完或到期；可兑换更多次数、使用个人 API，或等待下月额度重置", p.Name, m.ID, policy.Period, policy.MonthlyUsed, policy.Quota)
			}
		}
		if err != nil && err != sql.ErrNoRows {
			return nil, err
		}
	}
	if bonusID != "" {
		now := time.Now().Unix()
		result, err := tx.Exec("UPDATE ai_usage_grants SET remaining=remaining-1 WHERE id=? AND user_id=? AND remaining>0 AND (expires_at=0 OR expires_at>?)", bonusID, u.ID, now)
		if err != nil {
			return nil, err
		}
		if n, _ := result.RowsAffected(); n != 1 {
			return nil, fmt.Errorf("兑换次数状态已变化，请重新发送")
		}
		bonusUsed = 1
	}
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{"INSERT INTO ai_usage(user_id,period,used,bonus_used) VALUES(?,?,1,?) ON CONFLICT(user_id,period) DO UPDATE SET used=used+1,bonus_used=bonus_used+excluded.bonus_used", []any{u.ID, policy.Period, bonusUsed}},
		{"INSERT INTO ai_tier_usage(user_id,plan_id,period,used) VALUES(?,?,?,1) ON CONFLICT(user_id,plan_id,period) DO UPDATE SET used=used+1", []any{u.ID, policy.PlanID, policy.Period}},
		{"INSERT INTO ai_model_usage(user_id,profile_id,model_id,period,used) VALUES(?,?,?,?,1) ON CONFLICT(user_id,profile_id,model_id,period) DO UPDATE SET used=used+1", []any{u.ID, p.ID, m.ID, policy.Period}},
	} {
		if _, err := tx.Exec(statement.sql, statement.args...); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &aiReservation{UserID: u.ID, Period: policy.Period, PlanID: policy.PlanID, ProfileID: p.ID, ModelID: m.ID, BonusGrantID: bonusID}, nil
}

func (a *App) refundAIModel(r *aiReservation) {
	if r == nil {
		return
	}
	tx, err := a.db.Begin()
	if err != nil {
		return
	}
	defer tx.Rollback()
	bonusUsed := 0
	if r.BonusGrantID != "" {
		bonusUsed = 1
	}
	// Use the same account-then-grant lock order as reservation.
	if _, err = tx.Exec("UPDATE ai_usage SET used=max(0,used-1),bonus_used=max(0,bonus_used-?) WHERE user_id=? AND period=?", bonusUsed, r.UserID, r.Period); err != nil {
		return
	}
	if r.BonusGrantID != "" {
		if _, err = tx.Exec("UPDATE ai_usage_grants SET remaining=min(total,remaining+1) WHERE id=? AND user_id=?", r.BonusGrantID, r.UserID); err != nil {
			return
		}
	}
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{"UPDATE ai_tier_usage SET used=max(0,used-1) WHERE user_id=? AND plan_id=? AND period=?", []any{r.UserID, r.PlanID, r.Period}},
		{"UPDATE ai_model_usage SET used=max(0,used-1) WHERE user_id=? AND profile_id=? AND model_id=? AND period=?", []any{r.UserID, r.ProfileID, r.ModelID, r.Period}},
	} {
		if _, err := tx.Exec(statement.sql, statement.args...); err != nil {
			return
		}
	}
	_ = tx.Commit()
}

// Retired mutation endpoints fail explicitly, so old clients cannot change
// every account through a URL that appears to target only one user.
func (a *App) setUserAIQuota(w http.ResponseWriter, _ *http.Request, _ user) {
	apiError(w, http.StatusGone, "AI_POLICY_REPLACED", "请分别设置免费用户、VIP用户、SVIP用户和星耀用户的月额度")
}
func (a *App) getGlobalAIQuotaPolicy(w http.ResponseWriter, _ *http.Request, _ user) {
	jsonOut(w, 200, map[string]any{"scope": "user_type", "per_account": true, "admin_unlimited": true})
}
func (a *App) saveGlobalAIQuotaPolicyHandler(w http.ResponseWriter, _ *http.Request, _ user) {
	apiError(w, http.StatusGone, "AI_POLICY_REPLACED", "请分别设置四种用户等级，不能再给所有账户切换同一档位")
}

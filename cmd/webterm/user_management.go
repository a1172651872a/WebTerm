package main

import (
	"database/sql"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Only the requested page and its model counters are loaded, regardless of
// how many accounts exist. Expired memberships use their permanent type in
// both the filters and the displayed quota.
func (a *App) listUsers(w http.ResponseWriter, r *http.Request, _ user) {
	query := r.URL.Query()
	page, pageSize := 1, 50
	for _, field := range []struct {
		name   string
		target *int
		max    int
	}{{"page", &page, 100000000}, {"page_size", &pageSize, 100}} {
		if value := query.Get(field.name); value != "" {
			n, err := strconv.Atoi(value)
			if err != nil || n < 1 || n > field.max {
				apiError(w, 400, "USER_QUERY_INVALID", "页码须大于 0，每页最多 100 个用户")
				return
			}
			*field.target = n
		}
	}
	search, planID, role, status := strings.TrimSpace(query.Get("search")), query.Get("plan_id"), query.Get("role"), query.Get("status")
	if len(search) > 200 || (planID != "" && !validAIPlanID(planID)) || (role != "" && role != "user" && role != "admin") || (status != "" && status != "active" && status != "banned") {
		apiError(w, 400, "USER_QUERY_INVALID", "搜索内容过长，或用户等级、角色、状态筛选无效")
		return
	}
	now := time.Now()
	period := now.UTC().Format("2006-01")
	from := ` FROM (SELECT users.*, CASE WHEN role='admin' THEN ''
 WHEN plan_expires_at>0 AND plan_expires_at<=? THEN permanent_plan_id ELSE plan_id END AS effective_plan_id FROM users) u`
	where := " WHERE 1=1"
	filters := []any{}
	if search != "" {
		// Treat %, _ and the escape character as literal username text.
		literal := strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(search)
		where += " AND LOWER(u.username) LIKE LOWER(?) ESCAPE '!'"
		filters = append(filters, "%"+literal+"%")
	}
	if planID != "" {
		where += " AND u.role!='admin' AND u.effective_plan_id=?"
		filters = append(filters, planID)
	}
	if role != "" {
		where += " AND u.role=?"
		filters = append(filters, role)
	}
	if status != "" {
		where += " AND u.disabled=?"
		filters = append(filters, status == "banned")
	}
	var total int
	countArgs := append([]any{now.Unix()}, filters...)
	if err := a.db.QueryRow("SELECT COUNT(*)"+from+where, countArgs...).Scan(&total); err != nil {
		apiError(w, 500, "DB_ERROR", "读取用户数量失败")
		return
	}
	pages := max(1, (total+pageSize-1)/pageSize)
	page = min(page, pages)
	joins := ` LEFT JOIN ai_plans p ON p.id=u.effective_plan_id AND p.enabled=1
 LEFT JOIN ai_usage v ON v.user_id=u.id AND v.period=?
 LEFT JOIN ai_tier_usage t ON t.user_id=u.id AND t.plan_id=u.effective_plan_id AND t.period=?
 LEFT JOIN (SELECT user_id,SUM(remaining) AS remaining,MIN(CASE WHEN expires_at>0 THEN expires_at END) AS next_expiry,
 SUM(CASE WHEN expires_at>0 THEN remaining ELSE 0 END) AS expiring_remaining,
 SUM(CASE WHEN expires_at=0 THEN remaining ELSE 0 END) AS permanent_remaining
 FROM ai_usage_grants WHERE remaining>0 AND (expires_at=0 OR expires_at>?) GROUP BY user_id) g ON g.user_id=u.id`
	args := []any{now.Unix(), period, period, now.Unix()}
	args = append(args, filters...)
	args = append(args, pageSize, (page-1)*pageSize)
	rows, err := a.db.Query(`SELECT u.id,u.username,u.role,u.plan_id,u.permanent_plan_id,u.plan_expires_at,u.disabled,
 COALESCE(p.quota,0),COALESCE(v.used,0),COALESCE(v.bonus_used,0),COALESCE(t.used,0),COALESCE(g.remaining,0),COALESCE(g.next_expiry,0),COALESCE(g.expiring_remaining,0),COALESCE(g.permanent_remaining,0)`+
		from+joins+where+" ORDER BY LOWER(u.username),u.username,u.id LIMIT ? OFFSET ?", args...)
	if err != nil {
		apiError(w, 500, "DB_ERROR", "读取用户失败")
		return
	}
	items := []map[string]any{}
	byID := map[string]map[string]any{}
	ids := []any{period}
	for rows.Next() {
		var id, name, userRole, plan, permanent string
		var expires, nextExpiry int64
		var disabled, quota, used, bonusUsed, planUsed, bonus, expiringBonus, permanentBonus int
		if err = rows.Scan(&id, &name, &userRole, &plan, &permanent, &expires, &disabled, &quota, &used, &bonusUsed, &planUsed, &bonus, &nextExpiry, &expiringBonus, &permanentBonus); err != nil {
			break
		}
		m := effectiveAIMembership(userRole, plan, permanent, expires, now.Unix())
		if userRole == "admin" {
			quota, bonus, nextExpiry, expiringBonus, permanentBonus = -1, 0, 0, 0, 0
		}
		monthlyUsed := max(0, used-bonusUsed)
		monthlyRemaining := max(0, quota-monthlyUsed)
		if quota == -1 {
			monthlyRemaining = -1
		}
		item := map[string]any{"id": id, "username": name, "role": userRole, "disabled": disabled != 0,
			"plan_id": m.PlanID, "plan_name": m.PlanName, "permanent_plan_id": m.PermanentPlanID,
			"permanent_plan_name": m.PermanentPlanName, "plan_expires_at": m.ExpiresAt, "permanent": m.Permanent,
			"quota": quota, "used": used, "plan_used": planUsed, "unlimited": quota == -1,
			"monthly_used": monthlyUsed, "monthly_remaining": monthlyRemaining, "bonus_used": bonusUsed,
			"bonus_remaining": bonus, "bonus_next_expiry": nextExpiry, "model_usage": []map[string]any{}}
		item["bonus_expiring_remaining"], item["bonus_permanent_remaining"] = expiringBonus, permanentBonus
		items = append(items, item)
		byID[id] = item
		ids = append(ids, id)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		apiError(w, 500, "DB_ERROR", "读取用户失败")
		return
	}
	if len(items) > 0 {
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(items)), ",")
		usageRows, err := a.db.Query(fmt.Sprintf(`SELECT v.user_id,v.profile_id,COALESCE(p.name,'已删除配置'),v.model_id,v.used
 FROM ai_model_usage v LEFT JOIN ai_profiles p ON p.id=v.profile_id
 WHERE v.period=? AND v.used>0 AND v.user_id IN (%s) ORDER BY v.user_id,v.profile_id,v.model_id`, placeholders), ids...)
		if err != nil {
			apiError(w, 500, "DB_ERROR", "读取账户模型用量失败")
			return
		}
		for usageRows.Next() {
			var id, profileID, profileName, model string
			var used int
			if err = usageRows.Scan(&id, &profileID, &profileName, &model, &used); err != nil {
				break
			}
			if item := byID[id]; item != nil {
				item["model_usage"] = append(item["model_usage"].([]map[string]any), map[string]any{"profile_id": profileID, "profile_name": profileName, "model_id": model, "used": used})
			}
		}
		if err == nil {
			err = usageRows.Err()
		}
		usageRows.Close()
		if err != nil {
			apiError(w, 500, "DB_ERROR", "读取账户模型用量失败")
			return
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonOut(w, 200, map[string]any{"items": items, "period": period, "page": page, "page_size": pageSize,
		"total": total, "pages": pages, "has_next": page < pages, "has_prev": page > 1,
		"search": search, "plan_id": planID, "role": role, "status": status,
		"policy": map[string]any{"per_account": true, "scope": "user_type", "admin_unlimited": true}})
}

func (a *App) setUserStatus(w http.ResponseWriter, r *http.Request, u user) {
	var input struct {
		Disabled *bool `json:"disabled"`
	}
	if !decodeBody(w, r, &input) {
		return
	}
	if input.Disabled == nil {
		apiError(w, 400, "USER_STATUS_INVALID", "请指定封禁或解封状态")
		return
	}
	id := r.PathValue("id")
	if id == u.ID {
		apiError(w, 409, "SELF_PROTECTED", "不能封禁自己的账户")
		return
	}
	tx, err := a.db.Begin()
	if err != nil {
		apiError(w, 500, "DB_ERROR", "更新账户状态失败")
		return
	}
	defer tx.Rollback()
	// Serialize administrators, including across workers. Recheck the actor
	// under this lock so two administrators cannot ban each other at once.
	if _, err = tx.Exec("INSERT INTO settings(key,value) VALUES('user_status_lock','1') ON CONFLICT(key) DO UPDATE SET value=excluded.value"); err != nil {
		apiError(w, 500, "DB_ERROR", "更新账户状态失败")
		return
	}
	var active int
	if err = tx.QueryRow("SELECT COUNT(*) FROM users WHERE id=? AND role='admin' AND disabled=0", u.ID).Scan(&active); err != nil || active == 0 {
		apiError(w, 403, "ADMIN_REQUIRED", "管理员权限已失效，请重新登录")
		return
	}
	var disabled int
	err = tx.QueryRow("SELECT disabled FROM users WHERE id=?", id).Scan(&disabled)
	if err == sql.ErrNoRows {
		apiError(w, 404, "USER_NOT_FOUND", "用户不存在")
		return
	}
	if err == nil {
		_, err = tx.Exec("UPDATE users SET disabled=? WHERE id=?", *input.Disabled, id)
	}
	if err == nil {
		_, err = tx.Exec("DELETE FROM sessions WHERE user_id=?", id)
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		apiError(w, 500, "DB_ERROR", "更新账户状态失败")
		return
	}
	action := "user.unban"
	if *input.Disabled {
		action = "user.ban"
		a.stopTerminals(func(term *terminalSession) bool { return term.UserID == id })
	}
	a.auditUser(u, "", action, id, true)
	w.Header().Set("Cache-Control", "no-store")
	jsonOut(w, 200, map[string]any{"id": id, "disabled": *input.Disabled})
}

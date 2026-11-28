package main

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
)

// aiUsageGrant is the per-user balance created when a usage code is redeemed.
// It is separate from monthly counters: expiring grants precede the monthly
// allowance, while permanent grants are held until that allowance runs out.
type aiUsageGrant struct {
	ID        string `json:"id"`
	Total     int    `json:"total"`
	Remaining int    `json:"remaining"`
	CreatedAt int64  `json:"created_at"`
	ExpiresAt int64  `json:"expires_at"`
	Permanent bool   `json:"permanent"`
}

type aiUsageRedemptionCode struct {
	ID             string `json:"id"`
	Code           string `json:"code,omitempty"`
	CodeHint       string `json:"code_hint"`
	Uses           int    `json:"uses"`
	ValidityDays   int    `json:"validity_days"`
	CreatedAt      int64  `json:"created_at"`
	CreatedBy      string `json:"created_by"`
	CreatedByName  string `json:"created_by_name"`
	RedeemedAt     int64  `json:"redeemed_at"`
	RedeemedBy     string `json:"redeemed_by"`
	RedeemedByName string `json:"redeemed_by_name"`
	RevokedAt      int64  `json:"revoked_at"`
	Status         string `json:"status"`
}

func aiUsageCodeValidityLabel(days int) string {
	if days == 0 {
		return "永久有效"
	}
	return fmt.Sprintf("%d 天有效", days)
}

func aiUsageGrantSummary(q aiUsageQuerier, userID string, now int64) (remaining int, nextExpiry int64, err error) {
	balance, err := aiUsageGrantBalances(q, userID, now)
	return balance.Expiring + balance.Permanent, balance.NextExpiry, err
}

type aiUsageBalance struct {
	Expiring, Permanent int
	NextExpiry          int64
}

func aiUsageGrantBalances(q aiUsageQuerier, userID string, now int64) (balance aiUsageBalance, err error) {
	err = q.QueryRow(`SELECT COALESCE(SUM(CASE WHEN expires_at>0 THEN remaining ELSE 0 END),0),
 COALESCE(SUM(CASE WHEN expires_at=0 THEN remaining ELSE 0 END),0),
 COALESCE(MIN(CASE WHEN expires_at>0 THEN expires_at END),0)
 FROM ai_usage_grants WHERE user_id=? AND remaining>0 AND (expires_at=0 OR expires_at>?)`, userID, now).Scan(&balance.Expiring, &balance.Permanent, &balance.NextExpiry)
	return balance, err
}

func (a *App) createAIUsageRedemptionCodes(w http.ResponseWriter, r *http.Request, u user) {
	var input struct {
		Uses         int `json:"uses"`
		ValidityDays int `json:"validity_days"`
		Count        int `json:"count"`
	}
	if !decodeBody(w, r, &input) {
		return
	}
	if input.Uses < 1 || input.Uses > 1000000 || input.ValidityDays < 0 || input.ValidityDays > 3650 || input.Count < 1 || input.Count > 100 {
		apiError(w, 400, "USAGE_CODE_INVALID", "兑换次数须为 1 到 1000000，期限为永久或 1 到 3650 天，每批 1 到 100 个")
		return
	}
	now := time.Now().Unix()
	items := make([]aiUsageRedemptionCode, 0, input.Count)
	for i := 0; i < input.Count; i++ {
		code, err := newAIRedemptionCode()
		if err != nil {
			apiError(w, 500, "USAGE_CODE_CREATE_FAILED", "生成次数兑换码失败")
			return
		}
		items = append(items, aiUsageRedemptionCode{
			ID: uuid.NewString(), Code: code, CodeHint: "••••" + code[len(code)-4:],
			Uses: input.Uses, ValidityDays: input.ValidityDays, CreatedAt: now,
			CreatedBy: u.ID, CreatedByName: u.Username, Status: "unused",
		})
	}
	tx, err := a.db.Begin()
	if err != nil {
		apiError(w, 500, "DB_ERROR", "保存次数兑换码失败")
		return
	}
	defer tx.Rollback()
	for _, item := range items {
		normalized, _ := normalizedAIRedemptionCode(item.Code)
		if _, err = tx.Exec(`INSERT INTO ai_usage_redemption_codes(id,code_hash,code_hint,uses,validity_days,created_at,created_by)
 VALUES(?,?,?,?,?,?,?)`, item.ID, tokenHash(normalized), item.CodeHint, item.Uses, item.ValidityDays, item.CreatedAt, item.CreatedBy); err != nil {
			apiError(w, 500, "DB_ERROR", "保存次数兑换码失败")
			return
		}
	}
	if err = tx.Commit(); err != nil {
		apiError(w, 500, "DB_ERROR", "保存次数兑换码失败")
		return
	}
	a.auditUser(u, "", "ai.usage_code.create", fmt.Sprintf("uses:%d validity:%d count:%d", input.Uses, input.ValidityDays, input.Count), true)
	w.Header().Set("Cache-Control", "no-store")
	jsonOut(w, 201, map[string]any{"items": items, "validity_label": aiUsageCodeValidityLabel(input.ValidityDays)})
}

func (a *App) listAIUsageRedemptionCodes(w http.ResponseWriter, _ *http.Request, _ user) {
	rows, err := a.db.Query(`SELECT c.id,c.code_hint,c.uses,c.validity_days,c.created_at,c.created_by,
 COALESCE(creator.username,''),c.redeemed_at,c.redeemed_by,COALESCE(redeemer.username,''),c.revoked_at
 FROM ai_usage_redemption_codes c
 LEFT JOIN users creator ON creator.id=c.created_by
 LEFT JOIN users redeemer ON redeemer.id=c.redeemed_by
 ORDER BY c.created_at DESC,c.id DESC LIMIT 500`)
	if err != nil {
		apiError(w, 500, "DB_ERROR", "读取次数兑换码失败")
		return
	}
	defer rows.Close()
	items := []aiUsageRedemptionCode{}
	for rows.Next() {
		var item aiUsageRedemptionCode
		if err = rows.Scan(&item.ID, &item.CodeHint, &item.Uses, &item.ValidityDays, &item.CreatedAt, &item.CreatedBy,
			&item.CreatedByName, &item.RedeemedAt, &item.RedeemedBy, &item.RedeemedByName, &item.RevokedAt); err != nil {
			apiError(w, 500, "DB_ERROR", "读取次数兑换码失败")
			return
		}
		item.Status = "unused"
		if item.RevokedAt > 0 {
			item.Status = "revoked"
		}
		if item.RedeemedAt > 0 {
			item.Status = "used"
		}
		items = append(items, item)
	}
	if err = rows.Err(); err != nil {
		apiError(w, 500, "DB_ERROR", "读取次数兑换码失败")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonOut(w, 200, map[string]any{"items": items})
}

func (a *App) revokeAIUsageRedemptionCode(w http.ResponseWriter, r *http.Request, u user) {
	id := r.PathValue("id")
	result, err := a.db.Exec("UPDATE ai_usage_redemption_codes SET revoked_at=? WHERE id=? AND redeemed_at=0 AND revoked_at=0", time.Now().Unix(), id)
	if err != nil {
		apiError(w, 500, "DB_ERROR", "撤销次数兑换码失败")
		return
	}
	if count, _ := result.RowsAffected(); count == 1 {
		a.auditUser(u, "", "ai.usage_code.revoke", id, true)
		w.WriteHeader(204)
		return
	}
	var redeemed, revoked int64
	err = a.db.QueryRow("SELECT redeemed_at,revoked_at FROM ai_usage_redemption_codes WHERE id=?", id).Scan(&redeemed, &revoked)
	if errors.Is(err, sql.ErrNoRows) {
		apiError(w, 404, "USAGE_CODE_NOT_FOUND", "次数兑换码不存在")
		return
	}
	if err != nil {
		apiError(w, 500, "DB_ERROR", "读取次数兑换码失败")
		return
	}
	if redeemed > 0 {
		apiError(w, 409, "USAGE_CODE_USED", "次数兑换码已使用，不能撤销")
		return
	}
	if revoked > 0 {
		w.WriteHeader(204)
		return
	}
	apiError(w, 409, "USAGE_CODE_CHANGED", "次数兑换码状态已变化，请刷新后重试")
}

func (a *App) redeemAIUsageCode(userID, code string, now time.Time) (aiUsageGrant, string, error) {
	normalized, valid := normalizedAIRedemptionCode(code)
	if !valid {
		return aiUsageGrant{}, "", &aiRedemptionError{400, "USAGE_CODE_UNAVAILABLE", "次数兑换码无效、已使用或已撤销"}
	}
	tx, err := a.db.Begin()
	if err != nil {
		return aiUsageGrant{}, "", err
	}
	defer tx.Rollback()
	if result, execErr := tx.Exec("UPDATE users SET plan_id=plan_id WHERE id=? AND disabled=0", userID); execErr != nil {
		return aiUsageGrant{}, "", execErr
	} else if count, _ := result.RowsAffected(); count == 0 {
		return aiUsageGrant{}, "", &aiRedemptionError{401, "AUTH_EXPIRED", "账户不可用，请重新登录"}
	}
	var role string
	if err := tx.QueryRow("SELECT role FROM users WHERE id=?", userID).Scan(&role); err != nil {
		return aiUsageGrant{}, "", err
	}
	if role == "admin" {
		return aiUsageGrant{}, "", &aiRedemptionError{409, "ADMIN_UNLIMITED", "管理员不限额度，无需兑换 AI 使用次数"}
	}
	var id string
	var uses, validity int
	err = tx.QueryRow(`SELECT id,uses,validity_days FROM ai_usage_redemption_codes
 WHERE code_hash=? AND redeemed_at=0 AND revoked_at=0`, tokenHash(normalized)).Scan(&id, &uses, &validity)
	if errors.Is(err, sql.ErrNoRows) {
		return aiUsageGrant{}, "", &aiRedemptionError{400, "USAGE_CODE_UNAVAILABLE", "次数兑换码无效、已使用或已撤销"}
	}
	if err != nil {
		return aiUsageGrant{}, "", err
	}
	expires := int64(0)
	if validity > 0 {
		expires = now.Add(time.Duration(validity) * 24 * time.Hour).Unix()
	}
	grant := aiUsageGrant{ID: uuid.NewString(), Total: uses, Remaining: uses, CreatedAt: now.Unix(), ExpiresAt: expires, Permanent: expires == 0}
	result, err := tx.Exec("UPDATE ai_usage_redemption_codes SET redeemed_at=?,redeemed_by=? WHERE id=? AND redeemed_at=0 AND revoked_at=0", now.Unix(), userID, id)
	if err != nil {
		return aiUsageGrant{}, "", err
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return aiUsageGrant{}, "", &aiRedemptionError{400, "USAGE_CODE_UNAVAILABLE", "次数兑换码已被使用，请换一个兑换码"}
	}
	if _, err = tx.Exec(`INSERT INTO ai_usage_grants(id,user_id,code_id,total,remaining,created_at,expires_at) VALUES(?,?,?,?,?,?,?)`, grant.ID, userID, id, grant.Total, grant.Remaining, grant.CreatedAt, grant.ExpiresAt); err != nil {
		return aiUsageGrant{}, "", err
	}
	if err = tx.Commit(); err != nil {
		return aiUsageGrant{}, "", err
	}
	return grant, id, nil
}

func (a *App) redeemAIUsage(w http.ResponseWriter, r *http.Request, u user) {
	allowed, err := a.allowAIRedemptionAttempt(u.ID, time.Now())
	if err != nil {
		apiError(w, 500, "DB_ERROR", "暂时无法兑换，请稍后重试")
		return
	}
	if !allowed {
		w.Header().Set("Retry-After", "60")
		apiError(w, 429, "REDEMPTION_RATE_LIMIT", "兑换尝试过于频繁，请一分钟后重试")
		return
	}
	var input struct {
		Code string `json:"code"`
	}
	if !decodeBody(w, r, &input) {
		return
	}
	grant, id, err := a.redeemAIUsageCode(u.ID, strings.TrimSpace(input.Code), time.Now())
	if err != nil {
		var failure *aiRedemptionError
		if errors.As(err, &failure) {
			apiError(w, failure.Status, failure.Code, failure.Message)
		} else {
			apiError(w, 500, "DB_ERROR", "兑换次数失败，请稍后重试")
		}
		return
	}
	a.auditUser(u, "", "ai.usage.redeem", id, true)
	balance, err := aiUsageGrantBalances(a.db, u.ID, time.Now().Unix())
	if err != nil {
		apiError(w, 500, "DB_ERROR", "读取兑换次数失败")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonOut(w, 200, map[string]any{"grant": grant, "bonus_remaining": balance.Expiring + balance.Permanent, "bonus_next_expiry": balance.NextExpiry,
		"bonus_expiring_remaining": balance.Expiring, "bonus_permanent_remaining": balance.Permanent})
}

func (a *App) listAIUsageGrants(w http.ResponseWriter, _ *http.Request, u user) {
	rows, err := a.db.Query(`SELECT id,total,remaining,created_at,expires_at
 FROM ai_usage_grants WHERE user_id=? AND remaining>0 AND (expires_at=0 OR expires_at>?)
 ORDER BY CASE WHEN expires_at=0 THEN 1 ELSE 0 END,expires_at,created_at,id`, u.ID, time.Now().Unix())
	if err != nil {
		apiError(w, 500, "DB_ERROR", "读取兑换次数失败")
		return
	}
	defer rows.Close()
	items := []aiUsageGrant{}
	for rows.Next() {
		var item aiUsageGrant
		if err = rows.Scan(&item.ID, &item.Total, &item.Remaining, &item.CreatedAt, &item.ExpiresAt); err != nil {
			apiError(w, 500, "DB_ERROR", "读取兑换次数失败")
			return
		}
		item.Permanent = item.ExpiresAt == 0
		items = append(items, item)
	}
	if err = rows.Err(); err != nil {
		apiError(w, 500, "DB_ERROR", "读取兑换次数失败")
		return
	}
	balance, err := aiUsageGrantBalances(a.db, u.ID, time.Now().Unix())
	if err != nil {
		apiError(w, 500, "DB_ERROR", "读取兑换次数失败")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonOut(w, 200, map[string]any{"items": items, "bonus_remaining": balance.Expiring + balance.Permanent, "bonus_next_expiry": balance.NextExpiry,
		"bonus_expiring_remaining": balance.Expiring, "bonus_permanent_remaining": balance.Permanent})
}

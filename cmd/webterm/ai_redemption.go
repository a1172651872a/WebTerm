package main

import (
	"crypto/rand"
	"database/sql"
	"encoding/base32"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
)

type aiRedemptionCode struct {
	ID             string `json:"id"`
	Code           string `json:"code,omitempty"`
	CodeHint       string `json:"code_hint"`
	PlanID         string `json:"plan_id"`
	PlanName       string `json:"plan_name"`
	Duration       string `json:"duration"`
	Status         string `json:"status"`
	CreatedAt      int64  `json:"created_at"`
	CreatedBy      string `json:"created_by"`
	CreatedByName  string `json:"created_by_name"`
	RedeemedAt     int64  `json:"redeemed_at"`
	RedeemedBy     string `json:"redeemed_by"`
	RedeemedByName string `json:"redeemed_by_name"`
	RevokedAt      int64  `json:"revoked_at"`
}

func newAIRedemptionCode() (string, error) {
	bytes := make([]byte, 20)
	if _, err := rand.Read(bytes); err != nil {
		return "", err
	}
	raw := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(bytes)
	return "WT-" + raw[:8] + "-" + raw[8:16] + "-" + raw[16:24] + "-" + raw[24:], nil
}
func normalizedAIRedemptionCode(code string) (string, bool) {
	if len(code) > 200 {
		return "", false
	}
	code = strings.ToUpper(strings.Map(func(r rune) rune {
		if r == '-' || unicode.IsSpace(r) {
			return -1
		}
		return r
	}, code))
	if len(code) != 34 || !strings.HasPrefix(code, "WT") {
		return "", false
	}
	for _, c := range code[2:] {
		if !(c >= 'A' && c <= 'Z' || c >= '2' && c <= '7') {
			return "", false
		}
	}
	return code, true
}

func (a *App) createAIRedemptionCodes(w http.ResponseWriter, r *http.Request, u user) {
	var input struct {
		PlanID   string `json:"plan_id"`
		Duration string `json:"duration"`
		Count    int    `json:"count"`
	}
	if !decodeBody(w, r, &input) {
		return
	}
	if aiPlanRank(input.PlanID) < 1 || (input.Duration != "permanent" && input.Duration != "year") || input.Count < 1 || input.Count > 100 {
		apiError(w, 400, "REDEMPTION_INVALID", "请选择 VIP、SVIP 或星耀，期限为永久或1年，每批 1 到 100 个")
		return
	}
	items := make([]aiRedemptionCode, 0, input.Count)
	now := time.Now().Unix()
	for i := 0; i < input.Count; i++ {
		code, err := newAIRedemptionCode()
		if err != nil {
			apiError(w, 500, "REDEMPTION_CREATE_FAILED", "生成兑换码失败")
			return
		}
		items = append(items, aiRedemptionCode{ID: uuid.NewString(), Code: code, CodeHint: "••••" + code[len(code)-4:], PlanID: input.PlanID, PlanName: aiPlanName(input.PlanID), Duration: input.Duration, Status: "unused", CreatedAt: now, CreatedBy: u.ID, CreatedByName: u.Username})
	}
	tx, err := a.db.Begin()
	if err != nil {
		apiError(w, 500, "DB_ERROR", "保存兑换码失败")
		return
	}
	defer tx.Rollback()
	for _, item := range items {
		normalized, _ := normalizedAIRedemptionCode(item.Code)
		if _, err = tx.Exec("INSERT INTO ai_redemption_codes(id,code_hash,code_hint,plan_id,duration,created_at,created_by) VALUES(?,?,?,?,?,?,?)", item.ID, tokenHash(normalized), item.CodeHint, item.PlanID, item.Duration, item.CreatedAt, item.CreatedBy); err != nil {
			apiError(w, 500, "DB_ERROR", "保存兑换码失败")
			return
		}
	}
	if err = tx.Commit(); err != nil {
		apiError(w, 500, "DB_ERROR", "保存兑换码失败")
		return
	}
	a.auditUser(u, "", "ai.redemption.create", fmt.Sprintf("plan:%s duration:%s count:%d", input.PlanID, input.Duration, input.Count), true)
	w.Header().Set("Cache-Control", "no-store")
	jsonOut(w, 201, map[string]any{"items": items})
}
func (a *App) listAIRedemptionCodes(w http.ResponseWriter, _ *http.Request, _ user) {
	rows, err := a.db.Query("SELECT c.id,c.code_hint,c.plan_id,c.duration,c.created_at,c.created_by,COALESCE(creator.username,''),c.redeemed_at,c.redeemed_by,COALESCE(redeemer.username,''),c.revoked_at FROM ai_redemption_codes c LEFT JOIN users creator ON creator.id=c.created_by LEFT JOIN users redeemer ON redeemer.id=c.redeemed_by ORDER BY c.created_at DESC,c.id DESC LIMIT 500")
	if err != nil {
		apiError(w, 500, "DB_ERROR", "读取兑换码失败")
		return
	}
	defer rows.Close()
	items := []aiRedemptionCode{}
	for rows.Next() {
		var item aiRedemptionCode
		if err = rows.Scan(&item.ID, &item.CodeHint, &item.PlanID, &item.Duration, &item.CreatedAt, &item.CreatedBy, &item.CreatedByName, &item.RedeemedAt, &item.RedeemedBy, &item.RedeemedByName, &item.RevokedAt); err != nil {
			apiError(w, 500, "DB_ERROR", "读取兑换码失败")
			return
		}
		item.PlanName = aiPlanName(item.PlanID)
		item.Status = "unused"
		if item.RevokedAt > 0 {
			item.Status = "revoked"
		}
		if item.RedeemedAt > 0 {
			item.Status = "used"
		}
		items = append(items, item)
	}
	if rows.Err() != nil {
		apiError(w, 500, "DB_ERROR", "读取兑换码失败")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonOut(w, 200, map[string]any{"items": items})
}
func (a *App) revokeAIRedemptionCode(w http.ResponseWriter, r *http.Request, u user) {
	id := r.PathValue("id")
	result, err := a.db.Exec("UPDATE ai_redemption_codes SET revoked_at=? WHERE id=? AND redeemed_at=0 AND revoked_at=0", time.Now().Unix(), id)
	if err != nil {
		apiError(w, 500, "DB_ERROR", "撤销兑换码失败")
		return
	}
	count, _ := result.RowsAffected()
	if count == 0 {
		var redeemed, revoked int64
		err = a.db.QueryRow("SELECT redeemed_at,revoked_at FROM ai_redemption_codes WHERE id=?", id).Scan(&redeemed, &revoked)
		if errors.Is(err, sql.ErrNoRows) {
			apiError(w, 404, "REDEMPTION_NOT_FOUND", "兑换码不存在")
			return
		}
		if err != nil {
			apiError(w, 500, "DB_ERROR", "读取兑换码失败")
			return
		}
		if redeemed > 0 {
			apiError(w, 409, "REDEMPTION_USED", "兑换码已使用，不能撤销")
			return
		}
		w.WriteHeader(204)
		return
	}
	a.auditUser(u, "", "ai.redemption.revoke", id, true)
	w.WriteHeader(204)
}

type aiRedemptionError struct {
	Status        int
	Code, Message string
}

func (e *aiRedemptionError) Error() string { return e.Message }
func invalidAIRedemption() error {
	return &aiRedemptionError{400, "REDEMPTION_UNAVAILABLE", "兑换码无效、已使用或已撤销"}
}

func (a *App) redeemAICode(userID, code string, now time.Time) (aiMembership, string, error) {
	normalized, valid := normalizedAIRedemptionCode(code)
	if !valid {
		return aiMembership{}, "", invalidAIRedemption()
	}
	tx, err := a.db.Begin()
	if err != nil {
		return aiMembership{}, "", err
	}
	defer tx.Rollback()
	// Lock the account before reading membership. Two different codes redeemed
	// concurrently by the same account must renew/upgrade sequentially.
	result, err := tx.Exec("UPDATE users SET plan_id=plan_id WHERE id=? AND disabled=0", userID)
	if err != nil {
		return aiMembership{}, "", err
	}
	if count, _ := result.RowsAffected(); count == 0 {
		return aiMembership{}, "", &aiRedemptionError{401, "AUTH_EXPIRED", "账户不可用，请重新登录"}
	}
	membership, err := currentAIMembership(tx, userID, now)
	if err != nil {
		return aiMembership{}, "", err
	}
	if membership.Role == "admin" {
		return membership, "", &aiRedemptionError{409, "ADMIN_TYPE_INDEPENDENT", "管理员独立于用户等级，无需兑换"}
	}
	var id, plan, duration string
	err = tx.QueryRow("SELECT id,plan_id,duration FROM ai_redemption_codes WHERE code_hash=? AND redeemed_at=0 AND revoked_at=0", tokenHash(normalized)).Scan(&id, &plan, &duration)
	if errors.Is(err, sql.ErrNoRows) {
		return membership, "", invalidAIRedemption()
	}
	if err != nil {
		return membership, "", err
	}
	next, err := redeemedMembership(membership, plan, duration, now)
	if err != nil {
		return membership, "", &aiRedemptionError{409, "REDEMPTION_NO_UPGRADE", err.Error()}
	}
	// Conditional claim and membership update commit together. Any conflict or
	// failed upgrade rolls back the claim, leaving an unused code available.
	result, err = tx.Exec("UPDATE ai_redemption_codes SET redeemed_at=?,redeemed_by=? WHERE id=? AND redeemed_at=0 AND revoked_at=0", now.Unix(), userID, id)
	if err != nil {
		return membership, "", err
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return membership, "", invalidAIRedemption()
	}
	result, err = tx.Exec("UPDATE users SET plan_id=?,permanent_plan_id=?,plan_expires_at=? WHERE id=? AND role!='admin' AND disabled=0", next.PlanID, next.PermanentPlanID, next.ExpiresAt, userID)
	if err != nil {
		return membership, "", err
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return membership, "", &aiRedemptionError{409, "USER_CHANGED", "账户状态已变化，请刷新后重试"}
	}
	if err = tx.Commit(); err != nil {
		return membership, "", err
	}
	return next, id, nil
}

// Persistent, per-account attempts work across workers and restart. A failed
// code never appears in audit logs or this counter table.
func (a *App) allowAIRedemptionAttempt(userID string, now time.Time) (bool, error) {
	window := now.Unix() / 60
	tx, err := a.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if _, err = tx.Exec("INSERT OR IGNORE INTO ai_redemption_attempts(user_id,window_start,attempts) VALUES(?,?,0)", userID, window); err != nil {
		return false, err
	}
	if _, err = tx.Exec("UPDATE ai_redemption_attempts SET attempts=CASE WHEN window_start=? THEN attempts+1 ELSE 1 END,window_start=? WHERE user_id=?", window, window, userID); err != nil {
		return false, err
	}
	var attempts int
	if err = tx.QueryRow("SELECT attempts FROM ai_redemption_attempts WHERE user_id=?", userID).Scan(&attempts); err != nil {
		return false, err
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	return attempts <= 10, nil
}
func (a *App) redeemAIUpgrade(w http.ResponseWriter, r *http.Request, u user) {
	if u.Role == "admin" {
		apiError(w, 409, "ADMIN_TYPE_INDEPENDENT", "管理员独立于用户等级，无需兑换")
		return
	}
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
	membership, id, err := a.redeemAICode(u.ID, input.Code, time.Now())
	if err != nil {
		var failure *aiRedemptionError
		if errors.As(err, &failure) {
			apiError(w, failure.Status, failure.Code, failure.Message)
		} else {
			apiError(w, 500, "DB_ERROR", "兑换失败，请稍后重试")
		}
		return
	}
	a.auditUser(u, "", "ai.plan.redeem", id+":"+membership.PlanID, true)
	u.PlanID, u.PlanName, u.PermanentPlanID, u.PlanExpiresAt = membership.PlanID, membership.PlanName, membership.PermanentPlanID, membership.ExpiresAt
	w.Header().Set("Cache-Control", "no-store")
	jsonOut(w, 200, map[string]any{"membership": membership, "user": u})
}

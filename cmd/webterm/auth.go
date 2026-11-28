package main

import (
	"context"
	"database/sql"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
)

type user struct {
	LoginHash       string   `json:"-"`
	RequestIP       string   `json:"-"`
	ID              string   `json:"id"`
	Username        string   `json:"username"`
	Role            string   `json:"role"`
	PlanID          string   `json:"plan_id"`
	PlanName        string   `json:"plan_name"`
	PermanentPlanID string   `json:"permanent_plan_id"`
	PlanExpiresAt   int64    `json:"plan_expires_at"`
	Permissions     []string `json:"permissions,omitempty"`
	TOTPEnabled     bool     `json:"totp_enabled"`
}

type authedHandler func(http.ResponseWriter, *http.Request, user)

func (a *App) withAuth(next authedHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !ipAllowed(a.loginPolicy().Allow, a.clientIP(r)) {
			apiError(w, 403, "IP_DENIED", "当前 IP 不在访问白名单内")
			return
		}
		cookie, err := r.Cookie("webterm_session")
		if err != nil || cookie.Value == "" {
			apiError(w, 401, "AUTH_REQUIRED", "请先登录")
			return
		}
		var u user
		err = a.db.QueryRow(`SELECT u.id,u.username,u.role,u.plan_id,u.totp_enabled FROM sessions s JOIN users u ON u.id=s.user_id WHERE s.token_hash=? AND s.expires_at>? AND u.disabled=0`, tokenHash(cookie.Value), time.Now().Unix()).Scan(&u.ID, &u.Username, &u.Role, &u.PlanID, &u.TOTPEnabled)
		if err != nil {
			apiError(w, 401, "AUTH_EXPIRED", "登录已过期，请重新登录")
			return
		}
		if err := a.populateUserMembership(&u); err != nil {
			apiError(w, 500, "AI_MEMBERSHIP_ERROR", "读取用户等级失败")
			return
		}
		u.Permissions = a.rolePermissions(u)
		u.RequestIP = a.clientIP(r)
		u.LoginHash = tokenHash(cookie.Value)
		if !a.authorizeRoute(w, r, u) {
			return
		}
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		go a.watchRequestAccess(ctx, cancel, r, u)
		next(w, r.WithContext(ctx), u)
	}
}

var usernamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{2,31}$`)

func (a *App) register(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !decodeBody(w, r, &input) {
		return
	}
	input.Username = strings.TrimSpace(input.Username)
	if !usernamePattern.MatchString(input.Username) {
		apiError(w, 400, "USERNAME_INVALID", "用户名需为 3-32 位字母、数字、下划线、点或短横线")
		return
	}
	if len(input.Password) < 10 || len(input.Password) > 200 {
		apiError(w, 400, "PASSWORD_WEAK", "密码至少 10 位")
		return
	}
	planID := "free"
	_, err := a.db.Exec("INSERT INTO users(id,username,password_hash,role,plan_id) VALUES(?,?,?,?,?)", uuid.NewString(), input.Username, hashPassword(input.Password), "user", planID)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			apiError(w, 409, "USERNAME_EXISTS", "用户名已存在")
			return
		}
		apiError(w, 500, "DB_ERROR", "注册失败")
		return
	}
	jsonOut(w, 201, map[string]string{"message": "注册成功，请登录"})
}

func (a *App) requireAdmin(next authedHandler) http.HandlerFunc {
	return a.withAuth(func(w http.ResponseWriter, r *http.Request, u user) {
		if u.Role != "admin" {
			apiError(w, 403, "ADMIN_REQUIRED", "只有管理员可以执行此操作")
			return
		}
		next(w, r, u)
	})
}

func (a *App) login(w http.ResponseWriter, r *http.Request) {
	if !ipAllowed(a.loginPolicy().Allow, a.clientIP(r)) {
		apiError(w, 403, "IP_DENIED", "当前 IP 不在访问白名单内")
		return
	}
	var input struct {
		Username string `json:"username"`
		Password string `json:"password"`
		TOTP     string `json:"totp"`
	}
	if !decodeBody(w, r, &input) {
		return
	}
	input.Username = strings.TrimSpace(input.Username)
	var u user
	u.RequestIP = a.clientIP(r)
	var encoded string
	var failed, disabled int
	var locked int64
	err := a.db.QueryRow("SELECT id,username,password_hash,failed_attempts,locked_until,role,plan_id,totp_enabled,disabled FROM users WHERE username=?", input.Username).Scan(&u.ID, &u.Username, &encoded, &failed, &locked, &u.Role, &u.PlanID, &u.TOTPEnabled, &disabled)
	if err == sql.ErrNoRows {
		_ = verifyPassword(input.Password, hashPassword("invalid-login-placeholder"))
		apiError(w, 401, "AUTH_FAILED", "用户名或密码错误")
		return
	}
	if err != nil {
		apiError(w, 500, "DB_ERROR", "登录失败")
		return
	}
	if locked > time.Now().Unix() {
		apiError(w, 423, "AUTH_LOCKED", "登录尝试过多，请稍后再试")
		return
	}
	if !verifyPassword(input.Password, encoded) {
		failed++
		until := int64(0)
		if failed >= 5 {
			until = time.Now().Add(15 * time.Minute).Unix()
			failed = 0
		}
		_, _ = a.db.Exec("UPDATE users SET failed_attempts=?,locked_until=? WHERE id=?", failed, until, u.ID)
		a.auditUser(u, "", "auth.login", "failed", false)
		apiError(w, 401, "AUTH_FAILED", "用户名或密码错误")
		return
	}
	if disabled != 0 {
		apiError(w, 403, "ACCOUNT_BANNED", "账户已被封禁，请联系管理员")
		return
	}
	if u.TOTPEnabled {
		if input.TOTP == "" {
			apiError(w, 401, "TOTP_REQUIRED", "请输入认证器中的六位验证码")
			return
		}
		if !a.consumeTOTP(u.ID, strings.TrimSpace(input.TOTP)) && !a.consumeRecovery(u.ID, strings.TrimSpace(input.TOTP)) {
			failed++
			until := int64(0)
			if failed >= 5 {
				until = time.Now().Add(15 * time.Minute).Unix()
				failed = 0
			}
			_, _ = a.db.Exec("UPDATE users SET failed_attempts=?,locked_until=? WHERE id=?", failed, until, u.ID)
			a.auditUser(u, "", "auth.totp.failed", "", false)
			apiError(w, 401, "TOTP_INVALID", "验证码无效或已使用")
			return
		}
	}
	token := randomToken(32)
	expires := time.Now().Add(time.Duration(a.loginPolicy().SessionHours) * time.Hour)
	tx, err := a.db.Begin()
	if err != nil {
		apiError(w, 500, "DB_ERROR", "创建会话失败")
		return
	}
	defer tx.Rollback()
	// Lock and recheck the account before creating a session. A simultaneous
	// ban must either prevent this login or remove its newly created session.
	result, err := tx.Exec("UPDATE users SET failed_attempts=0,locked_until=0 WHERE id=? AND disabled=0", u.ID)
	if err == nil {
		if n, _ := result.RowsAffected(); n == 0 {
			apiError(w, 403, "ACCOUNT_BANNED", "账户已被封禁，请联系管理员")
			return
		}
		_, err = tx.Exec("INSERT INTO sessions(token_hash,user_id,expires_at,created_at,ip,device) VALUES(?,?,?,?,?,?)", tokenHash(token), u.ID, expires.Unix(), time.Now().Unix(), u.RequestIP, r.UserAgent()[:min(300, len(r.UserAgent()))])
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		apiError(w, 500, "DB_ERROR", "创建会话失败")
		return
	}
	http.SetCookie(w, &http.Cookie{Name: "webterm_session", Value: token, Path: "/", HttpOnly: true, Secure: a.secure, SameSite: http.SameSiteStrictMode, Expires: expires})
	a.auditUser(u, "", "auth.login", "success", true)
	if err := a.populateUserMembership(&u); err != nil {
		apiError(w, 500, "AI_MEMBERSHIP_ERROR", "读取用户等级失败")
		return
	}
	u.Permissions = a.rolePermissions(u)
	jsonOut(w, 200, map[string]any{"user": u})
}

func (a *App) logout(w http.ResponseWriter, r *http.Request, u user) {
	if cookie, err := r.Cookie("webterm_session"); err == nil {
		_, _ = a.db.Exec("DELETE FROM sessions WHERE token_hash=?", tokenHash(cookie.Value))
	}
	a.stopTerminals(func(term *terminalSession) bool { return term.UserID == u.ID })
	http.SetCookie(w, &http.Cookie{Name: "webterm_session", Value: "", Path: "/", HttpOnly: true, Secure: a.secure, SameSite: http.SameSiteStrictMode, MaxAge: -1})
	a.auditUser(u, "", "auth.logout", "", true)
	w.WriteHeader(204)
}

func (a *App) me(w http.ResponseWriter, _ *http.Request, u user) {
	jsonOut(w, 200, map[string]any{"user": u})
}

func (a *App) changePassword(w http.ResponseWriter, r *http.Request, u user) {
	var input struct {
		Old string `json:"old_password"`
		New string `json:"new_password"`
	}
	if !decodeBody(w, r, &input) {
		return
	}
	if len(input.New) < 10 || len(input.New) > 200 || input.New == input.Old {
		apiError(w, 400, "PASSWORD_WEAK", "新密码至少 10 位，且不能与旧密码相同")
		return
	}
	var encoded string
	if err := a.db.QueryRow("SELECT password_hash FROM users WHERE id=?", u.ID).Scan(&encoded); err != nil || !verifyPassword(input.Old, encoded) {
		apiError(w, 403, "PASSWORD_INCORRECT", "当前密码错误")
		return
	}
	if _, err := a.db.Exec("UPDATE users SET password_hash=? WHERE id=?", hashPassword(input.New), u.ID); err != nil {
		apiError(w, 500, "DB_ERROR", "更新密码失败")
		return
	}
	_, _ = a.db.Exec("DELETE FROM sessions WHERE user_id=?", u.ID)
	a.stopTerminals(func(term *terminalSession) bool { return term.UserID == u.ID })
	_ = os.Remove(filepath.Join(a.dataDir, "initial-password"))
	http.SetCookie(w, &http.Cookie{Name: "webterm_session", Value: "", Path: "/", HttpOnly: true, Secure: a.secure, SameSite: http.SameSiteStrictMode, MaxAge: -1})
	a.auditUser(u, "", "auth.password", "changed", true)
	w.WriteHeader(204)
}

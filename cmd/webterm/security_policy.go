package main

import (
	"encoding/json"
	"log"
	"net"
	"net/http"
	"strings"
	"time"
)

type loginPolicy struct {
	Allow         []string `json:"allow"`
	SessionHours  int      `json:"session_hours"`
	RecordingDays int      `json:"recording_days"`
}

func (a *App) loginPolicy() loginPolicy {
	p := loginPolicy{SessionHours: 12, RecordingDays: 30}
	var raw []byte
	if a.db.QueryRow("SELECT value FROM settings WHERE key='login_policy'").Scan(&raw) == nil {
		_ = json.Unmarshal(raw, &p)
	}
	return p
}
func ipAllowed(rules []string, ip string) bool {
	if len(rules) == 0 {
		return true
	}
	p := net.ParseIP(ip)
	if p == nil {
		return false
	}
	for _, v := range rules {
		if strings.Contains(v, "/") {
			_, n, e := net.ParseCIDR(v)
			if e == nil && n.Contains(p) {
				return true
			}
		} else if q := net.ParseIP(v); q != nil && q.Equal(p) {
			return true
		}
	}
	return false
}
func (a *App) clientIP(r *http.Request) string {
	ip, _, _ := net.SplitHostPort(r.RemoteAddr)
	if ip == "" {
		ip = r.RemoteAddr
	}
	trusted := strings.FieldsFunc(env("WEBTERM_TRUSTED_PROXIES", ""), func(r rune) bool { return r == ',' || r == ' ' })
	if a.role == "web" {
		trusted = append(trusted, "127.0.0.1", "::1")
	}
	if len(trusted) > 0 && ipAllowed(trusted, ip) {
		parts := strings.Split(r.Header.Get("X-Forwarded-For"), ",")
		for i := len(parts) - 1; i >= 0; i-- {
			candidate := strings.TrimSpace(parts[i])
			if net.ParseIP(candidate) == nil {
				continue
			}
			ip = candidate
			if !ipAllowed(trusted, ip) {
				break
			}
		}
	}
	return ip
}
func (a *App) auditUser(u user, hostID, action, detail string, success bool) {
	if err := a.appendAudit(u.ID, hostID, action, detail, u.RequestIP, success); err != nil {
		log.Printf("audit %s failed: %v", action, err)
	}
	if success {
		a.publishClusterChange(u.ID, hostID, action)
	}
	if strings.Contains(action, "danger") || action == "command.confirm" || action == "terminal.confirm" {
		a.dangerousOperationAlert(hostID, action, detail)
	}
}
func (a *App) securityPolicy(w http.ResponseWriter, r *http.Request, u user) {
	p := a.loginPolicy()
	if r.Method == "GET" {
		jsonOut(w, 200, p)
		return
	}
	if !decodeBody(w, r, &p) {
		return
	}
	if len(p.Allow) > 100 || p.SessionHours < 1 || p.SessionHours > 720 || p.RecordingDays < 0 || p.RecordingDays > 3650 {
		apiError(w, 400, "POLICY_INVALID", "白名单最多 100 项，会话有效期 1~720 小时")
		return
	}
	for _, v := range p.Allow {
		if strings.Contains(v, "/") {
			if _, _, e := net.ParseCIDR(v); e != nil {
				apiError(w, 400, "POLICY_INVALID", "无效网段："+v)
				return
			}
		} else if net.ParseIP(v) == nil {
			apiError(w, 400, "POLICY_INVALID", "无效 IP："+v)
			return
		}
	}
	if !ipAllowed(p.Allow, a.clientIP(r)) {
		apiError(w, 400, "POLICY_LOCKOUT", "请保留当前访问 IP，避免锁定自己")
		return
	}
	raw, _ := json.Marshal(p)
	if _, e := a.db.Exec("INSERT INTO settings(key,value) VALUES('login_policy',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", raw); e != nil {
		apiError(w, 500, "DB_ERROR", e.Error())
		return
	}
	a.auditUser(u, "", "auth.policy.save", "", true)
	jsonOut(w, 200, p)
}
func (a *App) deviceSessions(w http.ResponseWriter, r *http.Request, u user) {
	cookie, _ := r.Cookie("webterm_session")
	current := ""
	if cookie != nil {
		current = tokenHash(cookie.Value)
	}
	if r.Method == "DELETE" {
		id := r.PathValue("session")
		var count int
		_ = a.db.QueryRow("SELECT COUNT(*) FROM sessions WHERE token_hash=? AND user_id=?", id, u.ID).Scan(&count)
		if count == 0 {
			apiError(w, 404, "SESSION_NOT_FOUND", "登录会话不存在")
			return
		}
		_, _ = a.db.Exec("DELETE FROM sessions WHERE token_hash=? AND user_id=?", id, u.ID)
		a.auditUser(u, "", "auth.session.revoke", id[:min(8, len(id))], true)
		w.WriteHeader(204)
		return
	}
	rows, err := a.db.Query("SELECT token_hash,expires_at,created_at,ip,device FROM sessions WHERE user_id=? AND expires_at>? ORDER BY created_at DESC", u.ID, time.Now().Unix())
	if err != nil {
		apiError(w, 500, "DB_ERROR", err.Error())
		return
	}
	defer rows.Close()
	items := []map[string]any{}
	for rows.Next() {
		var id, ip, device string
		var expires, created int64
		if rows.Scan(&id, &expires, &created, &ip, &device) == nil {
			items = append(items, map[string]any{"id": id, "expires_at": expires, "created_at": created, "ip": ip, "device": device, "current": id == current})
		}
	}
	jsonOut(w, 200, map[string]any{"items": items})
}

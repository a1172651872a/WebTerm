package main

import (
	"net/http"
	"time"

	"github.com/google/uuid"
)

func (a *App) shareValid(id, sessionID string) bool {
	var count int
	_ = a.db.QueryRow("SELECT COUNT(*) FROM session_shares WHERE id=? AND session_id=? AND revoked=0 AND expires_at>?", id, sessionID, time.Now().Unix()).Scan(&count)
	return count == 1
}
func (a *App) createShare(w http.ResponseWriter, r *http.Request, u user) {
	a.mu.Lock()
	term := a.terms[r.PathValue("id")]
	a.mu.Unlock()
	if term == nil || term.UserID != u.ID {
		apiError(w, 404, "SESSION_NOT_FOUND", "会话不存在")
		return
	}
	if !a.can(u, term.HostID, "terminal.share") {
		apiError(w, 403, "PERMISSION_DENIED", "没有会话分享权限")
		return
	}
	var in struct {
		Writable bool `json:"writable"`
		Expires  int  `json:"expires_in"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	if in.Expires == 0 {
		in.Expires = 3600
	}
	if in.Expires < 60 || in.Expires > 86400 {
		apiError(w, 400, "SHARE_INVALID", "分享有效期为 1 分钟至 24 小时")
		return
	}
	if in.Writable && !a.can(u, term.HostID, "terminal.write") {
		apiError(w, 403, "PERMISSION_DENIED", "不能分享写入权限")
		return
	}
	id, token := uuid.NewString(), randomToken(32)
	expires := time.Now().Unix() + int64(in.Expires)
	if _, err := a.db.Exec("INSERT INTO session_shares(id,session_id,user_id,token_hash,writable,expires_at) VALUES(?,?,?,?,?,?)", id, term.ID, u.ID, tokenHash(token), in.Writable, expires); err != nil {
		apiError(w, 500, "DB_ERROR", err.Error())
		return
	}
	a.auditUser(u, term.HostID, "terminal.share", id, true)
	jsonOut(w, 201, map[string]any{"id": id, "token": token, "path": "/share/" + id + "#" + token, "writable": in.Writable, "expires_at": expires})
}
func (a *App) listShares(w http.ResponseWriter, r *http.Request, u user) {
	rows, err := a.db.Query("SELECT id,session_id,writable,expires_at,revoked FROM session_shares WHERE user_id=? ORDER BY expires_at DESC LIMIT 200", u.ID)
	if err != nil {
		apiError(w, 500, "DB_ERROR", err.Error())
		return
	}
	defer rows.Close()
	items := []map[string]any{}
	for rows.Next() {
		var id, sid string
		var writable, revoked bool
		var at int64
		if rows.Scan(&id, &sid, &writable, &at, &revoked) == nil {
			items = append(items, map[string]any{"id": id, "session_id": sid, "writable": writable, "expires_at": at, "revoked": revoked})
		}
	}
	jsonOut(w, 200, map[string]any{"items": items})
}
func (a *App) revokeShare(w http.ResponseWriter, r *http.Request, u user) {
	_, err := a.db.Exec("UPDATE session_shares SET revoked=1 WHERE id=? AND user_id=?", r.PathValue("id"), u.ID)
	if err != nil {
		apiError(w, 500, "DB_ERROR", err.Error())
		return
	}
	a.auditUser(u, "", "terminal.share.revoke", r.PathValue("id"), true)
	w.WriteHeader(204)
}
func (a *App) joinShare(w http.ResponseWriter, r *http.Request) {
	if !ipAllowed(a.loginPolicy().Allow, a.clientIP(r)) {
		apiError(w, 403, "IP_DENIED", "当前 IP 不在访问白名单内")
		return
	}
	var in struct {
		Token string `json:"token"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	var sid, uid string
	var writable bool
	id := r.PathValue("id")
	if len(in.Token) < 20 || a.db.QueryRow("SELECT session_id,user_id,writable FROM session_shares WHERE id=? AND token_hash=? AND revoked=0 AND expires_at>?", id, tokenHash(in.Token), time.Now().Unix()).Scan(&sid, &uid, &writable) != nil {
		apiError(w, 404, "SHARE_NOT_FOUND", "分享已失效、被撤销或链接无效")
		return
	}
	a.mu.Lock()
	term := a.terms[sid]
	a.mu.Unlock()
	if term == nil || !a.currentPermission(uid, term.HostID, "terminal.share") || !a.currentPermission(uid, term.HostID, "terminal.open") {
		apiError(w, 410, "SESSION_CLOSED", "分享会话已关闭或权限已撤销")
		return
	}
	value := randomToken(24)
	a.mu.Lock()
	a.tickets[tokenHash(value)] = ticket{SessionID: sid, UserID: uid, RequestIP: a.clientIP(r), Expires: time.Now().Add(30 * time.Second), ShareID: id, Writable: writable}
	a.mu.Unlock()
	jsonOut(w, 200, map[string]any{"id": sid, "ticket": value, "name": "共享终端", "writable": writable, "shareID": id})
}

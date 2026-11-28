package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
)

var permissionCatalog = []string{"host.view", "host.edit", "host.delete", "host.connect", "terminal.open", "terminal.write", "terminal.share", "sftp.browse", "sftp.upload", "sftp.download", "sftp.edit", "sftp.delete", "process.view", "process.kill", "process.renice", "service.view", "service.manage", "log.view", "log.download", "docker.view", "docker.manage", "system.view", "system.manage", "audit.view", "session.view", "batch.exec", "diagnose.run", "tunnel.manage", "credential.manage", "alert.manage"}

func permits(permissions []string, action string) bool {
	for _, permission := range permissions {
		if permission == "*" || permission == action || strings.HasSuffix(permission, ".*") && strings.HasPrefix(action, strings.TrimSuffix(permission, "*")) {
			return true
		}
	}
	return false
}

func (a *App) rolePermissions(u user) []string {
	if u.Role == "admin" {
		return []string{"*"}
	}
	role := u.Role
	if role == "" || role == "user" {
		role = "ops"
	}
	var raw string
	if a.db.QueryRow("SELECT permissions FROM roles WHERE id=?", role).Scan(&raw) != nil {
		return nil
	}
	var result []string
	_ = json.Unmarshal([]byte(raw), &result)
	return result
}

func (a *App) can(u user, hostID, permission string) bool {
	if !permits(a.rolePermissions(u), permission) {
		return false
	}
	if hostID == "" {
		return true
	}
	var owner string
	var protocol string
	if a.db.QueryRow("SELECT owner_id,protocol FROM hosts WHERE id=?", hostID).Scan(&owner, &protocol) != nil {
		return false
	}
	if protocol == "local" && (u.Role != "admin" || !localShellEnabled()) {
		return false
	}
	if owner == u.ID {
		return true
	}
	var raw string
	if a.db.QueryRow("SELECT permissions FROM host_acl WHERE host_id=? AND user_id=?", hostID, u.ID).Scan(&raw) != nil {
		return false
	}
	var result []string
	_ = json.Unmarshal([]byte(raw), &result)
	return permits(result, permission)
}

func routePermission(r *http.Request) string {
	p := r.URL.Path
	read := r.Method == http.MethodGet
	switch {
	case strings.HasPrefix(p, "/api/v1/alerts"):
		return "alert.manage"
	case strings.HasPrefix(p, "/api/v1/audit"):
		return "audit.view"
	case strings.Contains(p, "/recordings"):
		return "session.view"
	case strings.HasPrefix(p, "/api/v1/tunnels"):
		return "tunnel.manage"
	case strings.HasPrefix(p, "/api/v1/credentials"):
		return "credential.manage"
	case p == "/api/v1/hosts" && !read:
		return "host.edit"
	case !strings.HasPrefix(p, "/api/v1/hosts/"):
		return ""
	case strings.Contains(p, "/files/download"):
		return "sftp.download"
	case strings.Contains(p, "/files/upload"):
		return "sftp.upload"
	case strings.Contains(p, "/files"):
		if read {
			return "sftp.browse"
		}
		if r.Method == http.MethodDelete || strings.HasSuffix(p, "/batch-delete") {
			return "sftp.delete"
		}
		return "sftp.edit"
	case strings.Contains(p, "/processes"):
		if read {
			return "process.view"
		}
		if strings.HasSuffix(p, "/renice") {
			return "process.renice"
		}
		return "process.kill"
	case strings.Contains(p, "/services"):
		if read {
			return "service.view"
		}
		return "service.manage"
	case strings.Contains(p, "/logs"):
		if strings.Contains(p, "/download") {
			return "log.download"
		}
		return "log.view"
	case strings.Contains(p, "/docker"):
		if read {
			return "docker.view"
		}
		return "docker.manage"
	case strings.Contains(p, "/crontab") || strings.Contains(p, "/system") || strings.Contains(p, "/packages") || strings.Contains(p, "/hardware") || strings.Contains(p, "/security"):
		if read {
			return "system.view"
		}
		return "system.manage"
	case strings.HasSuffix(p, "/terminal") || strings.HasSuffix(p, "/desktop"):
		return "terminal.open"
	case strings.HasSuffix(p, "/commands") || strings.HasSuffix(p, "/commands/check") || strings.HasSuffix(p, "/ai/task"):
		return "terminal.write"
	case strings.HasSuffix(p, "/diagnose"):
		return "diagnose.run"
	case strings.HasSuffix(p, "/warm") || strings.HasSuffix(p, "/probe") || strings.HasSuffix(p, "/test"):
		return "host.connect"
	case strings.HasSuffix(p, "/trust"):
		return "host.edit"
	case read:
		return "host.view"
	case r.Method == http.MethodDelete:
		return "host.delete"
	default:
		return "host.edit"
	}
}

func (a *App) authorizeRoute(w http.ResponseWriter, r *http.Request, u user) bool {
	permission := routePermission(r)
	if permission == "" {
		return true
	}
	hostID := ""
	if strings.HasPrefix(r.URL.Path, "/api/v1/hosts/") {
		hostID = r.PathValue("id")
	}
	if hostID != "" {
		var count int
		_ = a.db.QueryRow("SELECT COUNT(*) FROM hosts WHERE id=? AND (owner_id=? OR EXISTS(SELECT 1 FROM host_acl WHERE host_id=hosts.id AND user_id=?))", hostID, u.ID, u.ID).Scan(&count)
		if count == 0 {
			apiError(w, 404, "HOST_NOT_FOUND", "主机不存在")
			return false
		}
	}
	if !a.can(u, hostID, permission) {
		apiError(w, 403, "PERMISSION_DENIED", "没有此操作权限："+permission)
		return false
	}
	return true
}

func (a *App) listRoles(w http.ResponseWriter, _ *http.Request, _ user) {
	rows, err := a.db.Query("SELECT id,name,description,permissions,builtin FROM roles ORDER BY builtin DESC,name")
	if err != nil {
		apiError(w, 500, "DB_ERROR", err.Error())
		return
	}
	defer rows.Close()
	items := []map[string]any{}
	for rows.Next() {
		var id, name, description, raw string
		var builtin bool
		if rows.Scan(&id, &name, &description, &raw, &builtin) != nil {
			continue
		}
		var permissions []string
		_ = json.Unmarshal([]byte(raw), &permissions)
		items = append(items, map[string]any{"id": id, "name": name, "description": description, "permissions": permissions, "builtin": builtin})
	}
	jsonOut(w, 200, map[string]any{"items": items, "catalog": permissionCatalog})
}

func validPermissions(items []string) bool {
	for _, p := range items {
		valid := p == "*"
		for _, action := range permissionCatalog {
			valid = valid || p == action || strings.HasSuffix(p, ".*") && strings.HasPrefix(action, strings.TrimSuffix(p, "*"))
		}
		if !valid {
			return false
		}
	}
	return len(items) <= 100
}

func (a *App) saveRole(w http.ResponseWriter, r *http.Request, u user) {
	var input struct {
		Name        string   `json:"name"`
		Description string   `json:"description"`
		Permissions []string `json:"permissions"`
	}
	if !decodeBody(w, r, &input) {
		return
	}
	if strings.TrimSpace(input.Name) == "" || len(input.Name) > 80 || !validPermissions(input.Permissions) {
		apiError(w, 400, "ROLE_INVALID", "角色名称或权限无效")
		return
	}
	id := r.PathValue("role")
	if id == "" {
		id = uuid.NewString()
	}
	var builtin bool
	_ = a.db.QueryRow("SELECT builtin FROM roles WHERE id=?", id).Scan(&builtin)
	if builtin {
		apiError(w, 409, "BUILTIN_ROLE", "内置角色不能修改")
		return
	}
	raw, _ := json.Marshal(input.Permissions)
	_, err := a.db.Exec("INSERT INTO roles(id,name,description,permissions) VALUES(?,?,?,?) ON CONFLICT(id) DO UPDATE SET name=excluded.name,description=excluded.description,permissions=excluded.permissions", id, input.Name, input.Description, string(raw))
	if err != nil {
		apiError(w, 409, "ROLE_SAVE_FAILED", err.Error())
		return
	}
	a.auditUser(u, "", "role.save", id, true)
	jsonOut(w, 200, map[string]string{"id": id})
}

func (a *App) deleteRole(w http.ResponseWriter, r *http.Request, u user) {
	id := r.PathValue("role")
	var count int
	_ = a.db.QueryRow("SELECT COUNT(*) FROM users WHERE role=?", id).Scan(&count)
	if count > 0 {
		apiError(w, 409, "ROLE_IN_USE", "仍有账户使用这个角色")
		return
	}
	result, err := a.db.Exec("DELETE FROM roles WHERE id=? AND builtin=0", id)
	if err != nil {
		apiError(w, 500, "DB_ERROR", err.Error())
		return
	}
	n, _ := result.RowsAffected()
	if n == 0 {
		apiError(w, 409, "ROLE_PROTECTED", "角色不存在或为内置角色")
		return
	}
	a.auditUser(u, "", "role.delete", id, true)
	w.WriteHeader(204)
}

func (a *App) setUserRole(w http.ResponseWriter, r *http.Request, u user) {
	var input struct {
		Role     string `json:"role"`
		Disabled bool   `json:"disabled"`
	}
	if !decodeBody(w, r, &input) {
		return
	}
	id := r.PathValue("id")
	if id == u.ID {
		apiError(w, 409, "SELF_PROTECTED", "不能修改自己的角色或停用自己的账户")
		return
	}
	var count int
	_ = a.db.QueryRow("SELECT COUNT(*) FROM roles WHERE id=?", input.Role).Scan(&count)
	if input.Role != "user" && count == 0 {
		apiError(w, 400, "ROLE_INVALID", "角色不存在")
		return
	}
	_, err := a.db.Exec("UPDATE users SET role=?,disabled=?,plan_id=CASE WHEN ?='admin' THEN '' WHEN plan_id IN ('free','vip','svip','starlight') THEN plan_id ELSE 'free' END,permanent_plan_id=CASE WHEN ?='admin' THEN '' WHEN permanent_plan_id IN ('free','vip','svip','starlight') THEN permanent_plan_id ELSE 'free' END,plan_expires_at=CASE WHEN ?='admin' THEN 0 ELSE plan_expires_at END WHERE id=?", input.Role, input.Disabled, input.Role, input.Role, input.Role, id)
	if err != nil {
		apiError(w, 500, "DB_ERROR", err.Error())
		return
	}
	_, _ = a.db.Exec("DELETE FROM sessions WHERE user_id=?", id)
	a.auditUser(u, "", "user.role", id+" "+input.Role, true)
	jsonOut(w, 200, map[string]any{"ok": true})
}

func (a *App) hostACL(w http.ResponseWriter, r *http.Request, u user) {
	id := r.PathValue("id")
	var owner string
	if a.db.QueryRow("SELECT owner_id FROM hosts WHERE id=?", id).Scan(&owner) != nil || owner != u.ID {
		apiError(w, 403, "OWNER_REQUIRED", "只有主机所有者可以授权")
		return
	}
	if r.Method == http.MethodGet {
		rows, err := a.db.Query("SELECT a.user_id,u.username,a.permissions FROM host_acl a JOIN users u ON u.id=a.user_id WHERE a.host_id=?", id)
		if err != nil {
			apiError(w, 500, "DB_ERROR", err.Error())
			return
		}
		defer rows.Close()
		items := []map[string]any{}
		for rows.Next() {
			var uid, name, raw string
			_ = rows.Scan(&uid, &name, &raw)
			var permissions []string
			_ = json.Unmarshal([]byte(raw), &permissions)
			items = append(items, map[string]any{"user_id": uid, "username": name, "permissions": permissions})
		}
		jsonOut(w, 200, map[string]any{"items": items})
		return
	}
	var input struct {
		UserID      string   `json:"user_id"`
		Permissions []string `json:"permissions"`
	}
	if !decodeBody(w, r, &input) {
		return
	}
	if input.UserID == owner || !validPermissions(input.Permissions) {
		apiError(w, 400, "ACL_INVALID", "授权账户或权限无效")
		return
	}
	var err error
	if len(input.Permissions) == 0 {
		_, err = a.db.Exec("DELETE FROM host_acl WHERE host_id=? AND user_id=?", id, input.UserID)
	} else {
		raw, _ := json.Marshal(input.Permissions)
		_, err = a.db.Exec("INSERT INTO host_acl(host_id,user_id,permissions,created_at) VALUES(?,?,?,?) ON CONFLICT(host_id,user_id) DO UPDATE SET permissions=excluded.permissions", id, input.UserID, string(raw), time.Now().Unix())
	}
	if err != nil {
		apiError(w, 400, "ACL_SAVE_FAILED", err.Error())
		return
	}
	a.auditUser(u, id, "host.acl", input.UserID, true)
	jsonOut(w, 200, map[string]any{"ok": true})
}

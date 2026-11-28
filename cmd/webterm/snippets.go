package main

import (
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Quick-command snippets. Two scopes share one table: "global" snippets are
// maintained by admins and visible to everyone, "personal" snippets belong to
// a single user. Reads always return the union visible to the caller.

type snippet struct {
	ID        string `json:"id"`
	Scope     string `json:"scope"`
	Name      string `json:"name"`
	Command   string `json:"command"`
	CreatedAt int64  `json:"created_at"`
	UpdatedAt int64  `json:"updated_at"`
}

type snippetInput struct {
	Name    string `json:"name"`
	Command string `json:"command"`
	Scope   string `json:"scope"`
}

func validSnippet(name, command string) bool {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 120 {
		return false
	}
	if command == "" || len(command) > 2000 || strings.ContainsRune(command, 0) {
		return false
	}
	return true
}

func (a *App) listSnippets(w http.ResponseWriter, _ *http.Request, u user) {
	rows, err := a.db.Query(`SELECT id,scope,name,command,created_at,updated_at FROM snippets WHERE scope='global' OR (scope='personal' AND owner_id=?) ORDER BY scope DESC, name`, u.ID)
	if err != nil {
		apiError(w, 500, "DB_ERROR", "读取快捷命令失败")
		return
	}
	defer rows.Close()
	items := []snippet{}
	for rows.Next() {
		var item snippet
		if err := rows.Scan(&item.ID, &item.Scope, &item.Name, &item.Command, &item.CreatedAt, &item.UpdatedAt); err != nil {
			continue
		}
		items = append(items, item)
	}
	jsonOut(w, 200, map[string]any{"items": items})
}

func (a *App) createSnippet(w http.ResponseWriter, r *http.Request, u user) {
	var input snippetInput
	if !decodeBody(w, r, &input) {
		return
	}
	input.Name = strings.TrimSpace(input.Name)
	if !validSnippet(input.Name, input.Command) {
		apiError(w, 400, "SNIPPET_INVALID", "名称需为 1-120 字符，命令需为 1-2000 字符且不含空字节")
		return
	}
	scope := "personal"
	if input.Scope == "global" {
		if u.Role != "admin" {
			apiError(w, 403, "ADMIN_REQUIRED", "只有管理员可以创建全局快捷命令")
			return
		}
		scope = "global"
	}
	owner := u.ID
	if scope == "global" {
		owner = ""
	}
	var count int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM snippets WHERE scope=? AND owner_id=?`, scope, owner).Scan(&count); err != nil {
		apiError(w, 500, "DB_ERROR", "读取快捷命令失败")
		return
	}
	if count >= 100 {
		apiError(w, 400, "SNIPPET_INVALID", "快捷命令数量已达上限（100 条）")
		return
	}
	now := time.Now().Unix()
	item := snippet{ID: uuid.NewString(), Scope: scope, Name: input.Name, Command: input.Command, CreatedAt: now, UpdatedAt: now}
	if _, err := a.db.Exec(`INSERT INTO snippets(id,scope,owner_id,name,command,created_at,updated_at) VALUES(?,?,?,?,?,?,?)`, item.ID, scope, owner, item.Name, item.Command, now, now); err != nil {
		apiError(w, 409, "SNIPPET_EXISTS", "同名快捷命令已存在")
		return
	}
	a.auditUser(u, "", "snippet.create", scope+":"+item.Name, true)
	jsonOut(w, 201, item)
}

// snippetForUpdate loads a snippet and checks whether the user may modify it.
func (a *App) snippetForUpdate(w http.ResponseWriter, r *http.Request, u user) (snippet, bool) {
	id := r.PathValue("id")
	var item snippet
	var owner string
	err := a.db.QueryRow(`SELECT id,scope,owner_id,name,command,created_at,updated_at FROM snippets WHERE id=?`, id).
		Scan(&item.ID, &item.Scope, &owner, &item.Name, &item.Command, &item.CreatedAt, &item.UpdatedAt)
	if err != nil {
		apiError(w, 404, "SNIPPET_NOT_FOUND", "快捷命令不存在")
		return snippet{}, false
	}
	if item.Scope == "global" {
		if u.Role != "admin" {
			apiError(w, 403, "ADMIN_REQUIRED", "只有管理员可以修改全局快捷命令")
			return snippet{}, false
		}
	} else if owner != u.ID {
		apiError(w, 403, "FORBIDDEN", "只能修改自己的快捷命令")
		return snippet{}, false
	}
	return item, true
}

func (a *App) updateSnippet(w http.ResponseWriter, r *http.Request, u user) {
	item, ok := a.snippetForUpdate(w, r, u)
	if !ok {
		return
	}
	var input snippetInput
	if !decodeBody(w, r, &input) {
		return
	}
	input.Name = strings.TrimSpace(input.Name)
	if !validSnippet(input.Name, input.Command) {
		apiError(w, 400, "SNIPPET_INVALID", "名称需为 1-120 字符，命令需为 1-2000 字符且不含空字节")
		return
	}
	item.Name = input.Name
	item.Command = input.Command
	item.UpdatedAt = time.Now().Unix()
	if _, err := a.db.Exec(`UPDATE snippets SET name=?, command=?, updated_at=? WHERE id=?`, item.Name, item.Command, item.UpdatedAt, item.ID); err != nil {
		apiError(w, 409, "SNIPPET_EXISTS", "同名快捷命令已存在")
		return
	}
	a.auditUser(u, "", "snippet.update", item.Scope+":"+item.Name, true)
	jsonOut(w, 200, item)
}

func (a *App) deleteSnippet(w http.ResponseWriter, r *http.Request, u user) {
	item, ok := a.snippetForUpdate(w, r, u)
	if !ok {
		return
	}
	if _, err := a.db.Exec(`DELETE FROM snippets WHERE id=?`, item.ID); err != nil {
		apiError(w, 500, "DB_ERROR", "删除快捷命令失败")
		return
	}
	a.auditUser(u, "", "snippet.delete", item.Scope+":"+item.Name, true)
	w.WriteHeader(204)
}

package main

import "net/http"

func (a *App) userDirectory(w http.ResponseWriter, r *http.Request, u user) {
	rows, err := a.db.Query("SELECT id,username FROM users WHERE disabled=0 ORDER BY username")
	if err != nil {
		apiError(w, 500, "DB_ERROR", err.Error())
		return
	}
	defer rows.Close()
	items := []map[string]string{}
	for rows.Next() {
		var id, name string
		_ = rows.Scan(&id, &name)
		items = append(items, map[string]string{"id": id, "username": name})
	}
	jsonOut(w, 200, map[string]any{"items": items})
}
func (a *App) accessUsers(w http.ResponseWriter, r *http.Request, u user) {
	rows, err := a.db.Query("SELECT id,username,role,disabled,totp_enabled FROM users ORDER BY username")
	if err != nil {
		apiError(w, 500, "DB_ERROR", err.Error())
		return
	}
	defer rows.Close()
	items := []map[string]any{}
	for rows.Next() {
		var id, name, role string
		var disabled, totp bool
		_ = rows.Scan(&id, &name, &role, &disabled, &totp)
		items = append(items, map[string]any{"id": id, "username": name, "role": role, "disabled": disabled, "totp_enabled": totp})
	}
	jsonOut(w, 200, map[string]any{"items": items})
}

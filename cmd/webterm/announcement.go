package main

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

type announcement struct {
	Enabled   bool   `json:"enabled"`
	Title     string `json:"title"`
	Content   string `json:"content"`
	UpdatedAt int64  `json:"updated_at"`
}

// A user's daily preference uses the same calendar day on every device.
func announcementDay(now time.Time) string {
	return now.In(time.FixedZone("Asia/Shanghai", 8*60*60)).Format("2006-01-02")
}

func (a *App) loadAnnouncement() (announcement, error) {
	var item announcement
	var raw []byte
	err := a.db.QueryRow("SELECT value FROM settings WHERE key='announcement'").Scan(&raw)
	if err == sql.ErrNoRows {
		return item, nil
	}
	if err != nil {
		return item, err
	}
	err = json.Unmarshal(raw, &item)
	return item, err
}

func (a *App) adminAnnouncement(w http.ResponseWriter, r *http.Request, u user) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodGet {
		item, err := a.loadAnnouncement()
		if err != nil {
			apiError(w, 500, "DB_ERROR", "读取公告失败")
			return
		}
		jsonOut(w, 200, item)
		return
	}
	var item announcement
	if !decodeBody(w, r, &item) {
		return
	}
	item.Title, item.Content = strings.TrimSpace(item.Title), strings.TrimSpace(item.Content)
	if utf8.RuneCountInString(item.Title) > 100 || utf8.RuneCountInString(item.Content) > 10000 || strings.ContainsAny(item.Title, "\r\n\x00") || strings.ContainsRune(item.Content, '\x00') || item.Enabled && (item.Title == "" || item.Content == "") {
		apiError(w, 400, "ANNOUNCEMENT_INVALID", "启用公告时须填写标题和内容；标题最多 100 字，内容最多 10000 字")
		return
	}
	item.UpdatedAt = time.Now().Unix()
	raw, err := json.Marshal(item)
	if err == nil {
		_, err = a.db.Exec("INSERT INTO settings(key,value) VALUES('announcement',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", raw)
	}
	if err != nil {
		apiError(w, 500, "DB_ERROR", "保存公告失败")
		return
	}
	a.auditUser(u, "", "announcement.save", "", true)
	jsonOut(w, 200, item)
}

func (a *App) getAnnouncement(w http.ResponseWriter, _ *http.Request, u user) {
	w.Header().Set("Cache-Control", "no-store")
	item, err := a.loadAnnouncement()
	if err != nil {
		apiError(w, 500, "DB_ERROR", "读取公告失败")
		return
	}
	var dismissedOn string
	err = a.db.QueryRow("SELECT dismissed_on FROM announcement_dismissals WHERE user_id=?", u.ID).Scan(&dismissedOn)
	if err != nil && err != sql.ErrNoRows {
		apiError(w, 500, "DB_ERROR", "读取公告偏好失败")
		return
	}
	if !item.Enabled || dismissedOn == announcementDay(time.Now()) {
		jsonOut(w, 200, map[string]any{"announcement": nil})
		return
	}
	jsonOut(w, 200, map[string]any{"announcement": item})
}

func (a *App) dismissAnnouncementToday(w http.ResponseWriter, _ *http.Request, u user) {
	w.Header().Set("Cache-Control", "no-store")
	day := announcementDay(time.Now())
	_, err := a.db.Exec("INSERT INTO announcement_dismissals(user_id,dismissed_on) VALUES(?,?) ON CONFLICT(user_id) DO UPDATE SET dismissed_on=excluded.dismissed_on", u.ID, day)
	if err != nil {
		apiError(w, 500, "DB_ERROR", "保存公告偏好失败，请重试")
		return
	}
	jsonOut(w, 200, map[string]string{"dismissed_on": day})
}

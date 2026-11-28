package main

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

type auditEntry struct {
	ID      string `json:"id"`
	At      int64  `json:"at"`
	UserID  string `json:"user_id"`
	HostID  string `json:"host_id"`
	Action  string `json:"action"`
	Detail  string `json:"detail"`
	Success int    `json:"success"`
	IP      string `json:"ip"`
}

func auditDigest(prev string, e auditEntry) string {
	raw, _ := json.Marshal(e)
	h := sha256.Sum256(append([]byte(prev+"\n"), raw...))
	return hex.EncodeToString(h[:])
}

func (a *App) migrateAuditChain() error {
	var migrated int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM settings WHERE key='audit_chain_v1'").Scan(&migrated); err != nil {
		return err
	}
	if migrated > 0 {
		return nil
	}
	rows, err := a.db.Query("SELECT id,at,user_id,host_id,action,detail,success FROM audit ORDER BY at,id")
	if err != nil {
		return err
	}
	var entries []auditEntry
	for rows.Next() {
		var e auditEntry
		if err = rows.Scan(&e.ID, &e.At, &e.UserID, &e.HostID, &e.Action, &e.Detail, &e.Success); err != nil {
			rows.Close()
			return err
		}
		entries = append(entries, e)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	tx, err := a.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	prev := ""
	for _, e := range entries {
		hash := auditDigest(prev, e)
		if _, err = tx.Exec("INSERT OR IGNORE INTO audit_chain(id,at,user_id,host_id,action,detail,success,ip,prev_hash,hash) VALUES(?,?,?,?,?,?,?,?,?,?)", e.ID, e.At, e.UserID, e.HostID, e.Action, e.Detail, e.Success, e.IP, prev, hash); err != nil {
			return err
		}
		prev = hash
	}
	if _, err = tx.Exec("INSERT OR IGNORE INTO settings(key,value) VALUES('audit_chain_v1','1')"); err != nil {
		return err
	}
	return tx.Commit()
}

// Both split services use the SQLite transaction as the single append boundary.
// Retry a busy snapshot rather than ever inserting against a stale previous hash.
func (a *App) appendAudit(userID, hostID, action, detail, ip string, success bool) error {
	e := auditEntry{ID: uuid.NewString(), At: time.Now().Unix(), UserID: userID, HostID: hostID, Action: action, Detail: detail, IP: ip}
	if success {
		e.Success = 1
	}
	var last error
	for attempt := 0; attempt < 5; attempt++ {
		tx, err := a.db.Begin()
		if err != nil {
			last = err
			continue
		}
		var prev string
		err = tx.QueryRow("SELECT hash FROM audit_chain ORDER BY seq DESC LIMIT 1").Scan(&prev)
		if err != nil && err != sql.ErrNoRows {
			tx.Rollback()
			last = err
			continue
		}
		hash := auditDigest(prev, e)
		_, err = tx.Exec("INSERT INTO audit_chain(id,at,user_id,host_id,action,detail,success,ip,prev_hash,hash) VALUES(?,?,?,?,?,?,?,?,?,?)", e.ID, e.At, e.UserID, e.HostID, e.Action, e.Detail, e.Success, e.IP, prev, hash)
		if err == nil {
			_, err = tx.Exec("INSERT INTO audit(id,at,user_id,host_id,action,detail,success) VALUES(?,?,?,?,?,?,?)", e.ID, e.At, e.UserID, e.HostID, e.Action, e.Detail, e.Success)
		}
		if err == nil {
			err = tx.Commit()
		} else {
			tx.Rollback()
		}
		if err == nil {
			return nil
		}
		last = err
		if !strings.Contains(strings.ToLower(err.Error()), "busy") && !strings.Contains(strings.ToLower(err.Error()), "locked") {
			break
		}
		time.Sleep(time.Duration(attempt+1) * 20 * time.Millisecond)
	}
	return last
}

func (a *App) verifyAudit(w http.ResponseWriter, _ *http.Request, _ user) {
	rows, err := a.db.Query("SELECT seq,id,at,user_id,host_id,action,detail,success,ip,prev_hash,hash FROM audit_chain ORDER BY seq")
	if err != nil {
		apiError(w, 500, "DB_ERROR", err.Error())
		return
	}
	defer rows.Close()
	prev := ""
	count := 0
	for rows.Next() {
		var seq int64
		var e auditEntry
		var before, hash string
		if rows.Scan(&seq, &e.ID, &e.At, &e.UserID, &e.HostID, &e.Action, &e.Detail, &e.Success, &e.IP, &before, &hash) != nil {
			apiError(w, 500, "DB_ERROR", "读取哈希链失败")
			return
		}
		if before != prev || hash != auditDigest(before, e) {
			jsonOut(w, 200, map[string]any{"valid": false, "broken_at": seq, "checked": count})
			return
		}
		prev = hash
		count++
	}
	if rows.Err() != nil {
		apiError(w, 500, "DB_ERROR", rows.Err().Error())
		return
	}
	jsonOut(w, 200, map[string]any{"valid": true, "checked": count, "head": prev})
}

func (a *App) listOperationalAudit(w http.ResponseWriter, r *http.Request, _ user) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit < 1 || limit > 1000 {
		limit = 100
	}
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	if offset < 0 {
		offset = 0
	}
	query, args := auditFilter(r)
	var total int
	if err := a.db.QueryRow("SELECT COUNT(*)"+query, args...).Scan(&total); err != nil {
		apiError(w, 500, "DB_ERROR", err.Error())
		return
	}
	args = append(args, limit, offset)
	rows, err := a.db.Query("SELECT a.seq,a.id,a.at,a.user_id,COALESCE(u.username,''),a.host_id,a.action,a.detail,a.success,a.ip,a.hash"+query+" ORDER BY a.seq DESC LIMIT ? OFFSET ?", args...)
	if err != nil {
		apiError(w, 500, "DB_ERROR", err.Error())
		return
	}
	defer rows.Close()
	items := []map[string]any{}
	for rows.Next() {
		var seq, at int64
		var id, uid, name, hid, action, detail, ip, hash string
		var success bool
		if err := rows.Scan(&seq, &id, &at, &uid, &name, &hid, &action, &detail, &success, &ip, &hash); err != nil {
			apiError(w, 500, "DB_ERROR", fmt.Sprint(err))
			return
		}
		items = append(items, map[string]any{"seq": seq, "id": id, "at": at, "user_id": uid, "username": name, "host_id": hid, "action": action, "detail": detail, "success": success, "ip": ip, "hash": hash})
	}
	jsonOut(w, 200, map[string]any{"items": items, "total": total})
}

func auditFilter(r *http.Request) (string, []any) {
	query := " FROM audit_chain a LEFT JOIN users u ON u.id=a.user_id WHERE 1=1"
	args := []any{}
	for _, key := range []string{"host", "user", "action"} {
		if value := r.URL.Query().Get(key); value != "" {
			field := map[string]string{"host": "a.host_id", "user": "a.user_id", "action": "a.action"}[key]
			query += " AND " + field + "=?"
			args = append(args, value)
		}
	}
	if q := r.URL.Query().Get("q"); q != "" {
		query += " AND (a.detail LIKE ? OR a.action LIKE ? OR u.username LIKE ?)"
		args = append(args, "%"+q+"%", "%"+q+"%", "%"+q+"%")
	}
	for _, key := range []string{"from", "to"} {
		if at, err := strconv.ParseInt(r.URL.Query().Get(key), 10, 64); err == nil {
			op := ">="
			if key == "to" {
				op = "<="
			}
			query += " AND a.at" + op + "?"
			args = append(args, at)
		}
	}
	return query, args
}

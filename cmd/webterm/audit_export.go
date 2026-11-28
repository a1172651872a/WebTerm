package main

import (
	"encoding/csv"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
)

func csvSafe(value string) string {
	if strings.HasPrefix(strings.TrimLeft(value, " \t\r\n"), "=") || strings.HasPrefix(strings.TrimLeft(value, " \t\r\n"), "+") || strings.HasPrefix(strings.TrimLeft(value, " \t\r\n"), "-") || strings.HasPrefix(strings.TrimLeft(value, " \t\r\n"), "@") {
		return "'" + value
	}
	return value
}

func (a *App) exportAudit(w http.ResponseWriter, r *http.Request, u user) {
	format := r.URL.Query().Get("format")
	if format != "csv" && format != "jsonl" {
		apiError(w, 400, "FORMAT_INVALID", "请选择 CSV 或 JSONL")
		return
	}
	query, args := auditFilter(r)
	rows, err := a.db.QueryContext(r.Context(), "SELECT a.seq,a.id,a.at,a.user_id,COALESCE(u.username,''),a.host_id,a.action,a.detail,a.success,a.ip,a.hash"+query+" ORDER BY a.seq", args...)
	if err != nil {
		apiError(w, 500, "DB_ERROR", err.Error())
		return
	}
	defer rows.Close()
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Disposition", `attachment; filename="webterm-audit.`+format+`"`)
	encoder := json.NewEncoder(w)
	writer := csv.NewWriter(w)
	if format == "csv" {
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		_, _ = w.Write([]byte{0xef, 0xbb, 0xbf})
		_ = writer.Write([]string{"序号", "ID", "时间戳", "用户ID", "用户名", "主机ID", "操作", "详情", "结果", "来源IP", "哈希"})
	} else {
		w.Header().Set("Content-Type", "application/x-ndjson")
	}
	for rows.Next() {
		if r.Context().Err() != nil {
			return
		}
		var seq, at int64
		var id, uid, name, hid, action, detail, ip, hash string
		var success bool
		if rows.Scan(&seq, &id, &at, &uid, &name, &hid, &action, &detail, &success, &ip, &hash) != nil {
			return
		}
		if format == "csv" {
			err = writer.Write([]string{strconv.FormatInt(seq, 10), id, strconv.FormatInt(at, 10), uid, csvSafe(name), hid, csvSafe(action), csvSafe(detail), strconv.FormatBool(success), ip, hash})
			writer.Flush()
			if err != nil || writer.Error() != nil {
				return
			}
		} else {
			if encoder.Encode(map[string]any{"seq": seq, "id": id, "at": at, "user_id": uid, "username": name, "host_id": hid, "action": action, "detail": detail, "success": success, "ip": ip, "hash": hash}) != nil {
				return
			}
		}
	}
}

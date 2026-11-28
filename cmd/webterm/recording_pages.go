package main

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"

	"github.com/google/uuid"
)

// Byte cursors bound both server and browser memory independently of total
// recording length. A cursor must point at a JSONL boundary, never mid-event.
func (a *App) recordingEvents(w http.ResponseWriter, r *http.Request, u user) {
	id := r.PathValue("id")
	if _, err := uuid.Parse(id); err != nil {
		apiError(w, 404, "RECORDING_NOT_FOUND", "录制不存在")
		return
	}
	var owner, status string
	var start, end int64
	if a.db.QueryRow("SELECT user_id,status,started_at,ended_at FROM recordings WHERE id=?", id).Scan(&owner, &status, &start, &end) != nil || owner != u.ID && u.Role != "admin" && u.Role != "auditor" {
		apiError(w, 404, "RECORDING_NOT_FOUND", "录制不存在")
		return
	}
	offset, err := strconv.ParseInt(r.URL.Query().Get("cursor"), 10, 64)
	if r.URL.Query().Get("cursor") == "" {
		offset, err = 0, nil
	}
	if err != nil || offset < 0 {
		apiError(w, 400, "CURSOR_INVALID", "回放位置无效")
		return
	}
	file, err := os.Open(filepath.Join(a.dataDir, "recordings", id+".jsonl"))
	if err != nil {
		apiError(w, 404, "RECORDING_NOT_FOUND", "录制文件不存在")
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || offset > info.Size() {
		apiError(w, 400, "CURSOR_INVALID", "回放位置超出文件")
		return
	}
	if offset > 0 {
		var b [1]byte
		_, _ = file.ReadAt(b[:], offset-1)
		if b[0] != '\n' {
			apiError(w, 400, "CURSOR_INVALID", "回放位置不在完整事件边界")
			return
		}
	}
	_, _ = file.Seek(offset, io.SeekStart)
	reader := bufio.NewReaderSize(file, 256*1024)
	items := []recordingEvent{}
	pageStart := offset
	for len(items) < 250 && offset-pageStart < 1<<20 {
		line, e := reader.ReadSlice('\n')
		if e != nil {
			if e != io.EOF {
				apiError(w, 422, "RECORDING_CORRUPT", "录制事件超过长度限制或读取失败")
				return
			}
			break
		} // a recording in progress may have a partial last line
		offset += int64(len(line))
		var event recordingEvent
		if json.Unmarshal(line, &event) != nil {
			apiError(w, 422, "RECORDING_CORRUPT", "录制事件损坏")
			return
		}
		if event.Type == "" {
			continue
		} // header
		items = append(items, event)
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonOut(w, 200, map[string]any{"items": items, "cursor": offset, "eof": offset >= info.Size(), "status": status, "duration": max(int64(0), end-start)})
}

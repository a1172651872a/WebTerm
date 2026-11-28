package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/google/uuid"
)

type recordingEvent struct {
	Time float64 `json:"time"`
	Type string  `json:"type"`
	Data string  `json:"data"`
	Rows int     `json:"rows,omitempty"`
	Cols int     `json:"cols,omitempty"`
}
type sessionRecorder struct {
	id        string
	app       *App
	started   time.Time
	events    chan recordingEvent
	done      chan struct{}
	mu        sync.Mutex
	closed    bool
	suspended bool
	error     string
}

func (a *App) startRecorder(term *terminalSession) (*sessionRecorder, error) {
	id := uuid.NewString()
	dir := filepath.Join(a.dataDir, "recordings")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(filepath.Join(dir, id+".jsonl"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	header, _ := json.Marshal(map[string]any{"version": 1, "format": "webterm-jsonl", "encoding": "base64", "started_at": now.Unix(), "session_id": term.ID, "host_id": term.HostID})
	if _, err = file.Write(append(header, '\n')); err != nil {
		file.Close()
		return nil, err
	}
	if _, err = a.db.Exec("INSERT INTO recordings(id,session_id,host_id,user_id,started_at) VALUES(?,?,?,?,?)", id, term.ID, term.HostID, term.UserID, now.Unix()); err != nil {
		file.Close()
		return nil, err
	}
	rec := &sessionRecorder{id: id, app: a, started: now, events: make(chan recordingEvent, 512), done: make(chan struct{})}
	a.opsMu.Lock()
	if a.recorders == nil {
		a.recorders = map[string]*sessionRecorder{}
	}
	a.recorders[id] = rec
	a.opsMu.Unlock()
	_, _ = a.db.Exec("UPDATE terminal_sessions SET recording_id=? WHERE id=?", id, term.ID)
	go rec.write(file, int64(len(header)+1))
	return rec, nil
}
func (rec *sessionRecorder) write(file *os.File, size int64) {
	defer close(rec.done)
	defer file.Close()
	encoder := json.NewEncoder(file)
	for event := range rec.events {
		if size >= 512<<20 {
			rec.mu.Lock()
			rec.error = "录制已达到 512 MB 上限"
			rec.mu.Unlock()
			continue
		}
		if err := encoder.Encode(event); err != nil {
			rec.mu.Lock()
			rec.error = err.Error()
			rec.mu.Unlock()
			continue
		}
		size += int64(len(event.Data) + 80)
	}
	_ = file.Sync()
	if info, err := file.Stat(); err == nil {
		size = info.Size()
	}
	rec.mu.Lock()
	message := rec.error
	suspended := rec.suspended
	rec.mu.Unlock()
	status := "complete"
	if message != "" {
		status = "incomplete"
	}
	ended := time.Now().Unix()
	if suspended {
		status, ended = "recording", 0
	}
	_, _ = rec.app.db.Exec("UPDATE recordings SET ended_at=?,bytes=?,status=?,error=? WHERE id=?", ended, size, status, message, rec.id)
	rec.app.opsMu.Lock()
	delete(rec.app.recorders, rec.id)
	rec.app.opsMu.Unlock()
}
func (rec *sessionRecorder) append(kind string, data []byte, rows, cols int) {
	if rec == nil {
		return
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.closed {
		return
	}
	event := recordingEvent{Time: time.Since(rec.started).Seconds(), Type: kind, Data: base64.StdEncoding.EncodeToString(data), Rows: rows, Cols: cols}
	select {
	case rec.events <- event:
	default:
		rec.error = "磁盘写入速度不足，录制缺少部分数据"
	}
}
func (rec *sessionRecorder) close() {
	if rec == nil {
		return
	}
	rec.mu.Lock()
	if !rec.closed {
		rec.closed = true
		close(rec.events)
	}
	rec.mu.Unlock()
}

func (rec *sessionRecorder) suspend() {
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.suspended = true
	rec.mu.Unlock()
	rec.close()
	<-rec.done
}

func (a *App) recordingControl(w http.ResponseWriter, r *http.Request, u user) {
	id := r.PathValue("id")
	a.mu.Lock()
	term := a.terms[id]
	a.mu.Unlock()
	if term == nil || term.UserID != u.ID {
		apiError(w, 404, "SESSION_NOT_FOUND", "会话不存在")
		return
	}
	if !a.can(u, term.HostID, "terminal.write") {
		apiError(w, 403, "PERMISSION_DENIED", "没有终端操作权限")
		return
	}
	term.writeMu.Lock()
	defer term.writeMu.Unlock()
	if r.Method == http.MethodGet {
		id := ""
		if term.recorder != nil {
			id = term.recorder.id
		}
		jsonOut(w, 200, map[string]any{"recording": id != "", "id": id})
		return
	}
	if r.Method == http.MethodDelete {
		term.recorder.close()
		term.recorder = nil
		_, _ = a.db.Exec("UPDATE terminal_sessions SET recording_id='' WHERE id=?", term.ID)
		jsonOut(w, 200, map[string]any{"recording": false})
		return
	}
	if term.recorder != nil {
		jsonOut(w, 200, map[string]any{"recording": true, "id": term.recorder.id})
		return
	}
	rec, err := a.startRecorder(term)
	if err != nil {
		apiError(w, 500, "RECORDING_FAILED", err.Error())
		return
	}
	term.recorder = rec
	a.auditUser(u, term.HostID, "recording.start", rec.id, true)
	jsonOut(w, 201, map[string]any{"recording": true, "id": rec.id})
}
func (a *App) listRecordings(w http.ResponseWriter, r *http.Request, u user) {
	query := "SELECT r.id,r.session_id,r.host_id,r.user_id,r.started_at,r.ended_at,r.bytes,r.status,r.error,COALESCE(h.name,'') FROM recordings r LEFT JOIN hosts h ON h.id=r.host_id WHERE r.user_id=?"
	args := []any{u.ID}
	if u.Role == "admin" || u.Role == "auditor" {
		query = "SELECT r.id,r.session_id,r.host_id,r.user_id,r.started_at,r.ended_at,r.bytes,r.status,r.error,COALESCE(h.name,'') FROM recordings r LEFT JOIN hosts h ON h.id=r.host_id WHERE 1=1"
		args = nil
	}
	query += " ORDER BY r.started_at DESC LIMIT 300"
	rows, err := a.db.Query(query, args...)
	if err != nil {
		apiError(w, 500, "DB_ERROR", err.Error())
		return
	}
	defer rows.Close()
	items := []map[string]any{}
	for rows.Next() {
		var id, sid, hid, uid, status, message, name string
		var start, end, size int64
		_ = rows.Scan(&id, &sid, &hid, &uid, &start, &end, &size, &status, &message, &name)
		items = append(items, map[string]any{"id": id, "session_id": sid, "host_id": hid, "user_id": uid, "host_name": name, "started_at": start, "ended_at": end, "bytes": size, "status": status, "error": message})
	}
	jsonOut(w, 200, map[string]any{"items": items})
}
func (a *App) getRecording(w http.ResponseWriter, r *http.Request, u user) {
	id := r.PathValue("id")
	if _, err := uuid.Parse(id); err != nil {
		apiError(w, 404, "RECORDING_NOT_FOUND", "录制不存在")
		return
	}
	var owner string
	if a.db.QueryRow("SELECT user_id FROM recordings WHERE id=?", id).Scan(&owner) != nil || owner != u.ID && u.Role != "admin" && u.Role != "auditor" {
		apiError(w, 404, "RECORDING_NOT_FOUND", "录制不存在")
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.Query().Get("download") == "1" {
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", id+".jsonl"))
	}
	http.ServeFile(w, r, filepath.Join(a.dataDir, "recordings", id+".jsonl"))
}
func (a *App) deleteRecording(w http.ResponseWriter, r *http.Request, u user) {
	id := r.PathValue("id")
	if _, err := uuid.Parse(id); err != nil {
		apiError(w, 404, "RECORDING_NOT_FOUND", "录制不存在")
		return
	}
	var owner, status string
	if a.db.QueryRow("SELECT user_id,status FROM recordings WHERE id=?", id).Scan(&owner, &status) != nil || owner != u.ID && u.Role != "admin" {
		apiError(w, 404, "RECORDING_NOT_FOUND", "录制不存在")
		return
	}
	if status == "recording" {
		apiError(w, 409, "RECORDING_ACTIVE", "请先停止录制")
		return
	}
	if err := os.Remove(filepath.Join(a.dataDir, "recordings", id+".jsonl")); err != nil && !os.IsNotExist(err) {
		apiError(w, 500, "DELETE_FAILED", err.Error())
		return
	}
	_, _ = a.db.Exec("DELETE FROM recordings WHERE id=?", id)
	w.WriteHeader(204)
}

func decodeRecording(reader io.Reader) ([]recordingEvent, error) {
	decoder := json.NewDecoder(reader)
	var header map[string]any
	if err := decoder.Decode(&header); err != nil {
		return nil, err
	}
	events := []recordingEvent{}
	for {
		var event recordingEvent
		err := decoder.Decode(&event)
		if err == io.EOF {
			return events, nil
		}
		if err != nil {
			return nil, err
		}
		events = append(events, event)
	}
}

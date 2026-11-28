package main

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/google/uuid"
)

// Resume the original recording only for an existing persistent session.
// A gap marker makes the unobserved interval visible in playback.
func (a *App) resumeRecordings() error {
	rows, err := a.db.Query("SELECT id,session_id,started_at,error FROM recordings WHERE status='recording'")
	if err != nil {
		return err
	}
	type saved struct {
		id, sid string
		at      int64
		message string
	}
	items := []saved{}
	for rows.Next() {
		var x saved
		if err = rows.Scan(&x.id, &x.sid, &x.at, &x.message); err != nil {
			rows.Close()
			return err
		}
		items = append(items, x)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, x := range items {
		a.mu.Lock()
		term := a.terms[x.sid]
		a.mu.Unlock()
		var current string
		_ = a.db.QueryRow("SELECT recording_id FROM terminal_sessions WHERE id=?", x.sid).Scan(&current)
		if term == nil || !term.Persistent || current != x.id {
			_, _ = a.db.Exec("UPDATE recordings SET status='incomplete',ended_at=?,error='原终端已结束，录制在服务重启时停止' WHERE id=?", time.Now().Unix(), x.id)
			continue
		}
		if _, err := uuid.Parse(x.id); err != nil {
			return fmt.Errorf("invalid recording ID")
		}
		file, err := os.OpenFile(filepath.Join(a.dataDir, "recordings", x.id+".jsonl"), os.O_RDWR, 0600)
		if err == nil {
			var info os.FileInfo
			info, err = file.Stat()
			if err == nil {
				err = trimPartialRecording(file, info.Size())
			}
		}
		if err != nil {
			if file != nil {
				file.Close()
			}
			_, _ = a.db.Exec("UPDATE recordings SET status='incomplete',ended_at=?,error='无法恢复原录制文件' WHERE id=?", time.Now().Unix(), x.id)
			continue
		}
		info, _ := file.Stat()
		rec := &sessionRecorder{id: x.id, app: a, started: time.Unix(x.at, 0), events: make(chan recordingEvent, 512), done: make(chan struct{}), error: x.message}
		a.opsMu.Lock()
		if a.recorders == nil {
			a.recorders = map[string]*sessionRecorder{}
		}
		a.recorders[x.id] = rec
		a.opsMu.Unlock()
		term.writeMu.Lock()
		term.recorder = rec
		term.writeMu.Unlock()
		go rec.write(file, info.Size())
		rec.events <- recordingEvent{Time: time.Since(rec.started).Seconds(), Type: "gap", Data: base64.StdEncoding.EncodeToString([]byte("\r\n[WebTerm：服务重启后恢复录制；重启期间的输出可能未被录制]\r\n"))}
	}
	return nil
}

func trimPartialRecording(file *os.File, size int64) error {
	if size == 0 {
		return fmt.Errorf("empty recording")
	}
	start := max(int64(0), size-(256<<10))
	b := make([]byte, size-start)
	if _, err := file.ReadAt(b, start); err != nil {
		return err
	}
	for i := len(b) - 1; i >= 0; i-- {
		if b[i] == '\n' {
			end := start + int64(i+1)
			if err := file.Truncate(end); err != nil {
				return err
			}
			_, err := file.Seek(end, 0)
			return err
		}
	}
	return fmt.Errorf("recording event too large")
}

func (a *App) pruneRecordings() {
	days := a.loginPolicy().RecordingDays
	if days <= 0 {
		return
	}
	rows, err := a.db.Query("SELECT id FROM recordings WHERE status<>'recording' AND ended_at>0 AND ended_at<?", time.Now().Add(-time.Duration(days)*24*time.Hour).Unix())
	if err != nil {
		return
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	for _, id := range ids {
		if _, err := uuid.Parse(id); err != nil {
			continue
		}
		if err := os.Remove(filepath.Join(a.dataDir, "recordings", id+".jsonl")); err == nil || os.IsNotExist(err) {
			_, _ = a.db.Exec("DELETE FROM recordings WHERE id=? AND status<>'recording'", id)
		}
	}
}

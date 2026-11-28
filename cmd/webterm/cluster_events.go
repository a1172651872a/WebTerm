package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type clusterEvent struct {
	Seq    int64  `json:"seq"`
	At     int64  `json:"at"`
	Type   string `json:"type"`
	UserID string `json:"-"`
	HostID string `json:"host_id,omitempty"`
	Origin string `json:"-"`
}

func (a *App) eventOrigin() string {
	a.eventOnce.Do(func() { a.eventID = randomToken(12) })
	return a.eventID
}
func clusterChangeType(action string) string {
	switch {
	case action == "host.create" || action == "host.update" || action == "host.delete" || action == "host.trust":
		return "hosts.changed"
	case strings.HasPrefix(action, "credential."):
		return "credentials.changed"
	case strings.HasPrefix(action, "file.") && !strings.HasSuffix(action, "download") && !strings.Contains(action, "read"):
		return "files.changed"
	case strings.HasPrefix(action, "ai.global.") || strings.HasPrefix(action, "ai.plan."):
		return "ai.global.changed"
	case strings.HasPrefix(action, "ai.personal."):
		return "ai.personal.changed"
	case strings.HasPrefix(action, "role.") || strings.HasPrefix(action, "acl.") || action == "user.role" || action == "user.disable":
		return "access.changed"
	}
	return ""
}

// Durable sequence numbers make invalidation independent of which worker
// accepted a request. Only identifiers are stored; audit details stay private.
func (a *App) publishClusterChange(userID, hostID, action string) {
	kind := clusterChangeType(action)
	if kind == "" {
		return
	}
	if kind == "ai.global.changed" || kind == "access.changed" {
		userID = ""
		hostID = ""
	}
	e := clusterEvent{Type: kind, UserID: userID, HostID: hostID, Origin: a.eventOrigin(), At: time.Now().Unix()}
	if _, err := a.db.Exec("INSERT INTO cluster_events(at,type,user_id,host_id,origin) VALUES(?,?,?,?,?)", e.At, e.Type, e.UserID, e.HostID, e.Origin); err != nil {
		log.Printf("event write failed: %v", err)
		return
	}
	a.applyClusterEvent(e)
}

func (a *App) applyClusterEvent(e clusterEvent) {
	invalidate := func(id string) {
		a.invalidateSSH(id)
		a.invalidateSFTP(id)
		a.invalidateNetwork(id)
		a.mu.Lock()
		delete(a.sysInfo, id)
		delete(a.metrics, id)
		delete(a.previous, id)
		delete(a.procs, id)
		delete(a.procCache, id)
		a.mu.Unlock()
	}
	if e.Type == "hosts.changed" {
		invalidate(e.HostID)
	}
	if e.Type == "credentials.changed" {
		rows, err := a.db.Query("SELECT id FROM hosts WHERE owner_id=? AND credential_id<>''", e.UserID)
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
			invalidate(id)
		}
	}
	// Active SSH backends are deliberately retained; future leases and samples
	// reload current configuration while existing jobs keep their original shell.
}

func (a *App) clusterHead() int64 {
	var seq int64
	_ = a.db.QueryRow("SELECT COALESCE(MAX(seq),0) FROM cluster_events").Scan(&seq)
	return seq
}
func (a *App) clusterEventsAfter(ctx context.Context, cursor int64) ([]clusterEvent, error) {
	rows, err := a.db.QueryContext(ctx, "SELECT seq,at,type,user_id,host_id,origin FROM cluster_events WHERE seq>? ORDER BY seq LIMIT 256", cursor)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []clusterEvent{}
	for rows.Next() {
		var e clusterEvent
		if err := rows.Scan(&e.Seq, &e.At, &e.Type, &e.UserID, &e.HostID, &e.Origin); err != nil {
			return nil, err
		}
		items = append(items, e)
	}
	return items, rows.Err()
}

func (a *App) clusterLoop(ctx context.Context) {
	cursor := a.clusterHead()
	origin := a.eventOrigin()
	ticker := time.NewTicker(750 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		items, err := a.clusterEventsAfter(ctx, cursor)
		if err != nil {
			continue
		}
		for _, e := range items {
			if e.Origin != origin {
				a.applyClusterEvent(e)
			}
			cursor = e.Seq
		}
	}
}

func (a *App) clusterEventVisible(u user, e clusterEvent) bool {
	if e.UserID == "" || e.UserID == u.ID {
		return true
	}
	return e.HostID != "" && a.currentPermission(u.ID, e.HostID, "host.view")
}

func (a *App) streamClusterEvents(w http.ResponseWriter, r *http.Request, u user) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		apiError(w, 500, "STREAM_UNAVAILABLE", "当前服务不支持事件流")
		return
	}
	cursor := a.clusterHead()
	text := r.Header.Get("Last-Event-ID")
	if text == "" {
		text = r.URL.Query().Get("cursor")
	}
	if text != "" {
		value, err := strconv.ParseInt(text, 10, 64)
		if err != nil || value < 0 {
			apiError(w, 400, "CURSOR_INVALID", "事件位置无效")
			return
		}
		cursor = value
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("X-Accel-Buffering", "no")
	write := func(kind string, data any) error {
		b, err := json.Marshal(data)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", cursor, kind, b)
		flusher.Flush()
		return err
	}
	if write("ready", map[string]any{"cursor": cursor}) != nil {
		return
	}
	ticker := time.NewTicker(750 * time.Millisecond)
	defer ticker.Stop()
	lastHeartbeat := time.Now()
	for {
		var first int64
		_ = a.db.QueryRow("SELECT COALESCE(MIN(seq),0) FROM cluster_events").Scan(&first)
		if cursor < a.clusterHead() && first > cursor+1 || cursor > a.clusterHead() {
			cursor = a.clusterHead()
			if write("reset", map[string]any{"cursor": cursor}) != nil {
				return
			}
		}
		items, err := a.clusterEventsAfter(r.Context(), cursor)
		if err != nil {
			return
		}
		for _, e := range items {
			cursor = e.Seq
			if a.clusterEventVisible(u, e) && write("change", e) != nil {
				return
			}
		}
		if time.Since(lastHeartbeat) > 15*time.Second {
			if write("heartbeat", map[string]any{"at": time.Now().Unix()}) != nil {
				return
			}
			lastHeartbeat = time.Now()
		}
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
		}
	}
}

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"net/http"
	"strconv"
	"time"
)

type metricCollection struct {
	done    chan struct{}
	result  map[string]any
	current cpuSample
	err     error
}

func (a *App) sharedMetrics(ctx context.Context, h host, previous cpuSample, exists bool) (map[string]any, cpuSample, error) {
	a.mu.Lock()
	if snapshot, ok := a.metrics[h.ID]; ok && time.Since(snapshot.at) < 650*time.Millisecond {
		a.mu.Unlock()
		return cloneMetricResult(snapshot.result), snapshot.current, nil
	}
	if snapshot, ok := a.metrics[h.ID]; ok {
		previous, exists = snapshot.current, true
	}
	if a.metricPending == nil {
		a.metricPending = map[string]*metricCollection{}
	}
	pending := a.metricPending[h.ID]
	if pending == nil {
		pending = &metricCollection{done: make(chan struct{})}
		a.metricPending[h.ID] = pending
		go func() {
			collectCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			result, current, err := a.collectRawMetricsContext(collectCtx, h, previous, exists)
			a.mu.Lock()
			pending.result, pending.current, pending.err = result, current, err
			delete(a.metricPending, h.ID)
			close(pending.done)
			a.mu.Unlock()
		}()
	}
	a.mu.Unlock()
	select {
	case <-ctx.Done():
		return nil, cpuSample{}, ctx.Err()
	case <-pending.done:
		if pending.err != nil {
			return nil, cpuSample{}, pending.err
		}
		return cloneMetricResult(pending.result), pending.current, nil
	}
}

func metricNumber(result map[string]any, key string) float64 {
	var n float64
	switch v := result[key].(type) {
	case float64:
		n = v
	case uint64:
		n = float64(v)
	case int64:
		n = float64(v)
	case int:
		n = float64(v)
	case json.Number:
		n, _ = v.Float64()
	}
	if math.IsNaN(n) || math.IsInf(n, 0) {
		return 0
	}
	return n
}

func (a *App) persistMetric(hostID string, result map[string]any, at time.Time) {
	a.opsMu.Lock()
	if a.metricWrites == nil {
		a.metricWrites = map[string]int64{}
	}
	if at.UnixNano() <= a.metricWrites[hostID] {
		a.opsMu.Unlock()
		return
	}
	a.metricWrites[hostID] = at.UnixNano()
	a.opsMu.Unlock()
	payload, err := json.Marshal(result)
	if err != nil {
		return
	}
	cpu, mem, disk, rx, tx := metricNumber(result, "cpu"), metricNumber(result, "memory_percent"), metricNumber(result, "disk_percent"), metricNumber(result, "network_rx"), metricNumber(result, "network_tx")
	txDB, err := a.db.Begin()
	if err != nil {
		log.Printf("metric history: %v", err)
		return
	}
	defer txDB.Rollback()
	for _, step := range []int64{10, 60, 300} {
		_, err = txDB.Exec(`INSERT INTO metric_history(host_id,at,step,count,cpu_sum,cpu_min,cpu_max,memory_sum,disk_sum,rx_sum,tx_sum,payload) VALUES(?,?,?,1,?,?,?,?,?,?,?,?) ON CONFLICT(host_id,step,at) DO UPDATE SET count=count+1,cpu_sum=cpu_sum+excluded.cpu_sum,cpu_min=MIN(cpu_min,excluded.cpu_min),cpu_max=MAX(cpu_max,excluded.cpu_max),memory_sum=memory_sum+excluded.memory_sum,disk_sum=disk_sum+excluded.disk_sum,rx_sum=rx_sum+excluded.rx_sum,tx_sum=tx_sum+excluded.tx_sum,payload=excluded.payload`, hostID, at.Unix()/step*step, step, cpu, cpu, cpu, mem, disk, rx, tx, payload)
		if err != nil {
			log.Printf("metric history: %v", err)
			return
		}
	}
	if err = txDB.Commit(); err != nil {
		log.Printf("metric history: %v", err)
	}
}

func (a *App) historyCollector(ctx context.Context) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	cleanup := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		rows, err := a.db.Query("SELECT id FROM hosts WHERE (collect_mode='agent' OR (fingerprint<>'' AND protocol='ssh')) AND EXISTS(SELECT 1 FROM users WHERE id=hosts.owner_id AND disabled=0)")
		if err != nil {
			continue
		}
		var ids []string
		for rows.Next() {
			var id string
			if rows.Scan(&id) == nil {
				ids = append(ids, id)
			}
		}
		rows.Close()
		sem := make(chan struct{}, 4)
		done := make(chan struct{}, len(ids))
		for _, id := range ids {
			select {
			case <-ctx.Done():
				return
			case sem <- struct{}{}:
			}
			go func(id string) {
				defer func() { <-sem; done <- struct{}{} }()
				h, err := a.loadHost(id)
				if err != nil {
					return
				}
				_, _, _ = a.collectMetricsContext(ctx, h, cpuSample{}, false)
			}(id)
		}
		for range ids {
			select {
			case <-ctx.Done():
				return
			case <-done:
			}
		}
		if time.Since(cleanup) > time.Hour {
			a.pruneMetricHistory()
			cleanup = time.Now()
		}
		a.scheduleInspections(ctx)
	}
}

func (a *App) pruneMetricHistory() {
	now := time.Now().Unix()
	_, _ = a.db.Exec("DELETE FROM metric_history WHERE (step=10 AND at<?) OR (step=60 AND at<?) OR (step=300 AND at<?)", now-86400, now-7*86400, now-90*86400)
}

func (a *App) metricHistory(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	to := time.Now().Unix()
	from := to - 3600
	if n, err := strconv.ParseInt(r.URL.Query().Get("from"), 10, 64); err == nil {
		from = n
	}
	if n, err := strconv.ParseInt(r.URL.Query().Get("to"), 10, 64); err == nil {
		to = n
	}
	if from < 0 || to < from || to-from > 90*86400 {
		apiError(w, 400, "RANGE_INVALID", "查询范围需在 90 天内")
		return
	}
	step := int64(10)
	if to-from > 86400 {
		step = 60
	}
	if to-from > 7*86400 {
		step = 300
	}
	if n, err := strconv.ParseInt(r.URL.Query().Get("step"), 10, 64); err == nil {
		if n != 10 && n != 60 && n != 300 {
			apiError(w, 400, "STEP_INVALID", "分辨率支持 10、60、300 秒")
			return
		}
		step = n
	}
	rows, err := a.db.Query("SELECT at,count,cpu_sum,cpu_min,cpu_max,memory_sum,disk_sum,rx_sum,tx_sum FROM metric_history WHERE host_id=? AND step=? AND at>=? AND at<=? ORDER BY at LIMIT 10000", h.ID, step, from, to)
	if err != nil {
		apiError(w, 500, "DB_ERROR", err.Error())
		return
	}
	defer rows.Close()
	items := []map[string]any{}
	for rows.Next() {
		var at, count int64
		var cpu, minCPU, maxCPU, mem, disk, rx, tx float64
		if rows.Scan(&at, &count, &cpu, &minCPU, &maxCPU, &mem, &disk, &rx, &tx) != nil {
			continue
		}
		n := float64(max(count, 1))
		items = append(items, map[string]any{"at": at, "cpu": cpu / n, "cpu_min": minCPU, "cpu_max": maxCPU, "memory_percent": mem / n, "disk_percent": disk / n, "network_rx": rx / n, "network_tx": tx / n, "samples": count})
	}
	jsonOut(w, 200, map[string]any{"items": items, "step": step, "from": from, "to": to, "retention": "10秒/24小时，1分钟/7天，5分钟/90天"})
}

func (a *App) dashboardSummary(w http.ResponseWriter, r *http.Request, u user) {
	rows, err := a.db.Query("SELECT id,name,address,group_name FROM hosts WHERE owner_id=? OR EXISTS(SELECT 1 FROM host_acl WHERE host_id=hosts.id AND user_id=?) ORDER BY group_name,name", u.ID, u.ID)
	if err != nil {
		apiError(w, 500, "DB_ERROR", err.Error())
		return
	}
	items := []map[string]any{}
	for rows.Next() {
		var id, name, address, group string
		_ = rows.Scan(&id, &name, &address, &group)
		items = append(items, map[string]any{"id": id, "name": name, "address": address, "group": group})
	}
	rows.Close()
	for _, item := range items {
		var raw []byte
		var at int64
		if a.db.QueryRow("SELECT payload,at FROM metric_history WHERE host_id=? AND step=10 ORDER BY at DESC LIMIT 1", item["id"]).Scan(&raw, &at) == nil {
			var sample map[string]any
			_ = json.Unmarshal(raw, &sample)
			item["metrics"] = sample
			item["at"] = at
			item["online"] = time.Now().Unix()-at < 45
		} else {
			item["online"] = false
		}
		item["detail"] = fmt.Sprint(item["address"])
	}
	jsonOut(w, 200, map[string]any{"items": items})
}

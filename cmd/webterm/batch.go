package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

type batchRequest struct {
	HostIDs       []string          `json:"host_ids"`
	Command       string            `json:"command"`
	Timeout       int               `json:"timeout"`
	Concurrency   int               `json:"concurrency"`
	Confirmations map[string]string `json:"confirmations"`
	Unit          string            `json:"unit"`
	Action        string            `json:"action"`
}
type batchTask struct {
	mu                 sync.Mutex
	id, userID, action string
	status             string
	result             []map[string]any
	cancel             context.CancelFunc
	app                *App
	created            int64
}

func (t *batchTask) persist() {
	raw, _ := json.Marshal(t.result)
	_, _ = t.app.db.Exec("UPDATE batch_tasks SET status=?,result=?,updated_at=? WHERE id=?", t.status, raw, time.Now().Unix(), t.id)
}

// recoverBatchTasks makes an interrupted worker visible after a process
// restart. The task cannot safely resume an SSH command without its original
// in-memory context, so every queued/running item is marked explicitly while
// preserving completed and failed results for the operator.
func (a *App) recoverBatchTasks() error {
	// A healthy worker refreshes updated_at every few seconds. Only stale
	// rows are recovered, so starting a second web worker cannot interrupt a
	// task that is still executing in the first worker.
	cutoff := time.Now().Add(-20 * time.Second).Unix()
	rows, err := a.db.Query("SELECT id,result FROM batch_tasks WHERE status=? AND (updated_at=0 OR updated_at<?)", "running", cutoff)
	if err != nil {
		return err
	}
	type pendingTask struct {
		id  string
		raw []byte
	}
	pending := []pendingTask{}
	for rows.Next() {
		var task pendingTask
		if err := rows.Scan(&task.id, &task.raw); err != nil {
			return err
		}
		pending = append(pending, task)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, task := range pending {
		var items []map[string]any
		if json.Unmarshal(task.raw, &items) != nil {
			items = nil
		}
		for _, item := range items {
			status, _ := item["status"].(string)
			if status == "queued" || status == "running" {
				item["status"] = "interrupted"
				item["error"] = "执行 worker 已重启，原命令未继续执行"
			}
		}
		updated, _ := json.Marshal(items)
		_, err = a.db.Exec("UPDATE batch_tasks SET status=?,cancel_requested=0,result=?,updated_at=? WHERE id=? AND status=?", "interrupted", updated, time.Now().Unix(), task.id, "running")
		if err != nil {
			return err
		}
	}
	return nil
}

// watchBatchCancel lets a task running in one worker observe cancellation
// requested through another worker or browser process. The database flag is
// intentionally separate from the local context so the API remains useful in
// a multi-process deployment.
func (a *App) watchBatchCancel(ctx context.Context, taskID string, cancel context.CancelFunc) {
	ticker := time.NewTicker(300 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			var requested int
			if err := a.db.QueryRow("SELECT cancel_requested FROM batch_tasks WHERE id=?", taskID).Scan(&requested); err == nil && requested != 0 {
				cancel()
				return
			}
		}
	}
}

func (a *App) batchHeartbeat(ctx context.Context, taskID string) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_, _ = a.db.Exec("UPDATE batch_tasks SET updated_at=? WHERE id=? AND status=?", time.Now().Unix(), taskID, "running")
		}
	}
}
func (a *App) validateBatch(u user, ids []string, permission string) ([]host, error) {
	if len(ids) == 0 || len(ids) > 100 {
		return nil, fmt.Errorf("请选择 1-100 台主机")
	}
	seen := map[string]bool{}
	hosts := []host{}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		h, err := a.loadUserHost(id, u.ID)
		if err != nil || !a.can(u, id, permission) {
			return nil, fmt.Errorf("没有主机 %s 的 %s 权限", id, permission)
		}
		hosts = append(hosts, h)
	}
	return hosts, nil
}
func (a *App) launchBatch(u user, hosts []host, action string, timeout, concurrency int, run func(context.Context, host) (any, error)) (*batchTask, error) {
	if timeout < 1 {
		timeout = 60
	}
	if timeout > 300 {
		timeout = 300
	}
	if concurrency < 1 {
		concurrency = 10
	}
	if concurrency > 20 {
		concurrency = 20
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeout)*time.Second)
	t := &batchTask{id: uuid.NewString(), userID: u.ID, action: action, status: "running", cancel: cancel, app: a, created: time.Now().Unix()}
	for _, h := range hosts {
		t.result = append(t.result, map[string]any{"host_id": h.ID, "host_name": h.Name, "status": "queued"})
	}
	raw, _ := json.Marshal(t.result)
	if _, err := a.db.Exec("INSERT INTO batch_tasks(id,user_id,action,created_at,updated_at,status,cancel_requested,result) VALUES(?,?,?,?,?,?,?,?)", t.id, u.ID, action, t.created, t.created, t.status, 0, raw); err != nil {
		cancel()
		return nil, err
	}
	a.opsMu.Lock()
	if a.batchTasks == nil {
		a.batchTasks = map[string]*batchTask{}
	}
	a.batchTasks[t.id] = t
	a.opsMu.Unlock()
	go a.watchBatchCancel(ctx, t.id, cancel)
	go a.batchHeartbeat(ctx, t.id)
	go func() {
		defer cancel()
		sem := make(chan struct{}, concurrency)
		var wg sync.WaitGroup
		for index, h := range hosts {
			index, h := index, h
			wg.Add(1)
			go func() {
				defer wg.Done()
				select {
				case sem <- struct{}{}:
				case <-ctx.Done():
					t.mu.Lock()
					t.result[index]["status"] = "cancelled"
					t.result[index]["error"] = ctx.Err().Error()
					t.persist()
					t.mu.Unlock()
					return
				}
				defer func() { <-sem }()
				t.mu.Lock()
				t.result[index]["status"] = "running"
				t.persist()
				t.mu.Unlock()
				value, err := run(ctx, h)
				t.mu.Lock()
				t.result[index]["result"] = value
				t.result[index]["status"] = "complete"
				if err != nil {
					t.result[index]["status"] = "failed"
					t.result[index]["error"] = err.Error()
					if ctx.Err() != nil {
						t.result[index]["status"] = "cancelled"
					}
				}
				t.persist()
				t.mu.Unlock()
				a.auditUser(u, h.ID, "batch."+action, t.id, err == nil)
			}()
		}
		wg.Wait()
		t.mu.Lock()
		t.status = "complete"
		if ctx.Err() != nil {
			t.status = "cancelled"
		}
		t.persist()
		t.mu.Unlock()
		a.opsMu.Lock()
		delete(a.batchTasks, t.id)
		a.opsMu.Unlock()
	}()
	return t, nil
}
func (a *App) batchExec(w http.ResponseWriter, r *http.Request, u user) {
	var input batchRequest
	if !decodeBody(w, r, &input) {
		return
	}
	permission := "batch.exec"
	if strings.HasSuffix(r.URL.Path, "/services") {
		permission = "service.manage"
		command, err := serviceActionCommand(input.Unit, input.Action)
		if err != nil {
			apiError(w, 400, "ACTION_INVALID", err.Error())
			return
		}
		input.Command = command
	}
	hosts, err := a.validateBatch(u, input.HostIDs, permission)
	if err != nil {
		apiError(w, 403, "PERMISSION_DENIED", err.Error())
		return
	}
	if input.Command == "" || len(input.Command) > 4000 {
		apiError(w, 400, "COMMAND_INVALID", "命令无效")
		return
	}
	for _, h := range hosts {
		if !a.can(u, h.ID, "terminal.write") && permission == "batch.exec" {
			apiError(w, 403, "PERMISSION_DENIED", "没有终端写入权限")
			return
		}
		if !a.commandAllowed(w, u, h, input.Command, input.Confirmations[h.ID]) {
			return
		}
	}
	action := "exec"
	if permission == "service.manage" {
		action = "services"
	}
	task, err := a.launchBatch(u, hosts, action, input.Timeout, input.Concurrency, func(ctx context.Context, h host) (any, error) {
		if !a.currentPermission(u.ID, h.ID, permission) || permission == "batch.exec" && !a.currentPermission(u.ID, h.ID, "terminal.write") {
			return nil, fmt.Errorf("批量任务权限已撤销")
		}
		result, err := a.runInteractiveCommandWithTimeout(ctx, h, input.Command, 5*time.Minute)
		if err == nil {
			a.rememberCommand(u.ID, h.ID, input.Command, result.ExitCode)
		}
		if err == nil && result.ExitCode != 0 {
			err = fmt.Errorf("命令退出码 %d", result.ExitCode)
		}
		return result, err
	})
	if err != nil {
		apiError(w, 500, "BATCH_FAILED", err.Error())
		return
	}
	jsonOut(w, 202, map[string]any{"id": task.id, "status": "running"})
}
func (a *App) getBatch(w http.ResponseWriter, r *http.Request, u user) {
	var raw []byte
	var status, action string
	var at, updated int64
	var cancelRequested bool
	if a.db.QueryRow("SELECT result,status,action,created_at,updated_at,cancel_requested FROM batch_tasks WHERE id=? AND user_id=?", r.PathValue("id"), u.ID).Scan(&raw, &status, &action, &at, &updated, &cancelRequested) != nil {
		apiError(w, 404, "TASK_NOT_FOUND", "任务不存在")
		return
	}
	var result any
	_ = json.Unmarshal(raw, &result)
	jsonOut(w, 200, map[string]any{"id": r.PathValue("id"), "status": status, "action": action, "created_at": at, "updated_at": updated, "cancel_requested": cancelRequested, "items": result})
}
func (a *App) cancelBatch(w http.ResponseWriter, r *http.Request, u user) {
	id := r.PathValue("id")
	var status string
	if a.db.QueryRow("SELECT status FROM batch_tasks WHERE id=? AND user_id=?", id, u.ID).Scan(&status) != nil {
		apiError(w, 404, "TASK_NOT_FOUND", "任务不存在")
		return
	}
	if status != "running" {
		jsonOut(w, 200, map[string]any{"status": status})
		return
	}
	result, err := a.db.Exec("UPDATE batch_tasks SET cancel_requested=1,updated_at=? WHERE id=? AND user_id=? AND status=?", time.Now().Unix(), id, u.ID, "running")
	if err != nil {
		apiError(w, 500, "TASK_CANCEL_FAILED", "取消批量任务失败")
		return
	}
	if affected, _ := result.RowsAffected(); affected == 0 {
		jsonOut(w, 200, map[string]any{"status": "complete"})
		return
	}
	a.opsMu.Lock()
	task := a.batchTasks[id]
	a.opsMu.Unlock()
	if task != nil && task.userID == u.ID {
		task.cancel()
	}
	jsonOut(w, 200, map[string]any{"status": "cancelling"})
}

const inspectionCommand = `export LC_ALL=C; printf '__WT_UPTIME__\n'; uptime; printf '__WT_DISK__\n'; df -Pk; printf '__WT_MEMORY__\n'; cat /proc/meminfo | head -n 8; printf '__WT_FAILED_SERVICES__\n'; systemctl --failed --no-legend --no-pager 2>/dev/null; printf '__WT_NETWORK__\n'; ss -s 2>/dev/null; printf '__WT_INODES__\n'; df -Pi; true`

func (a *App) runInspection(ctx context.Context, u user, hosts []host, jobID string) (map[string]any, error) {
	results := []map[string]any{}
	for _, h := range hosts {
		raw, err := a.runHostCommandContext(ctx, h, inspectionCommand)
		item := map[string]any{"host_id": h.ID, "host_name": h.Name, "sections": remoteSections(raw), "ok": err == nil}
		if err != nil {
			item["error"] = err.Error()
		}
		results = append(results, item)
	}
	report := map[string]any{"id": uuid.NewString(), "at": time.Now().Unix(), "items": results}
	raw, _ := json.Marshal(report)
	_, err := a.db.Exec("INSERT INTO inspection_reports(id,job_id,user_id,at,result) VALUES(?,?,?,?,?)", report["id"], jobID, u.ID, report["at"], raw)
	return report, err
}
func (a *App) inspectHosts(w http.ResponseWriter, r *http.Request, u user) {
	var input struct {
		HostIDs []string `json:"host_ids"`
	}
	if !decodeBody(w, r, &input) {
		return
	}
	hosts, err := a.validateBatch(u, input.HostIDs, "system.view")
	if err != nil {
		apiError(w, 403, "PERMISSION_DENIED", err.Error())
		return
	}
	report, err := a.runInspection(r.Context(), u, hosts, "")
	if err != nil {
		apiError(w, 500, "INSPECT_FAILED", err.Error())
		return
	}
	jsonOut(w, 200, report)
}
func (a *App) inspectionJobs(w http.ResponseWriter, r *http.Request, u user) {
	if r.Method == http.MethodGet {
		rows, err := a.db.Query("SELECT id,name,host_ids,interval_seconds,next_at,enabled FROM inspection_jobs WHERE user_id=?", u.ID)
		if err != nil {
			apiError(w, 500, "DB_ERROR", err.Error())
			return
		}
		defer rows.Close()
		items := []map[string]any{}
		for rows.Next() {
			var id, name, raw string
			var interval, next int64
			var enabled bool
			_ = rows.Scan(&id, &name, &raw, &interval, &next, &enabled)
			var ids []string
			_ = json.Unmarshal([]byte(raw), &ids)
			items = append(items, map[string]any{"id": id, "name": name, "host_ids": ids, "interval_seconds": interval, "next_at": next, "enabled": enabled})
		}
		jsonOut(w, 200, map[string]any{"items": items})
		return
	}
	if r.Method == http.MethodDelete {
		_, _ = a.db.Exec("DELETE FROM inspection_jobs WHERE id=? AND user_id=?", r.PathValue("id"), u.ID)
		w.WriteHeader(204)
		return
	}
	var input struct {
		Name     string   `json:"name"`
		HostIDs  []string `json:"host_ids"`
		Interval int      `json:"interval_seconds"`
		Enabled  bool     `json:"enabled"`
	}
	if !decodeBody(w, r, &input) {
		return
	}
	if input.Name == "" || input.Interval < 300 || input.Interval > 30*86400 {
		apiError(w, 400, "JOB_INVALID", "巡检名称不能为空，间隔为 5 分钟至 30 天")
		return
	}
	if _, err := a.validateBatch(u, input.HostIDs, "system.view"); err != nil {
		apiError(w, 403, "PERMISSION_DENIED", err.Error())
		return
	}
	id := uuid.NewString()
	raw, _ := json.Marshal(input.HostIDs)
	_, err := a.db.Exec("INSERT INTO inspection_jobs(id,user_id,host_ids,name,interval_seconds,next_at,enabled) VALUES(?,?,?,?,?,?,?)", id, u.ID, string(raw), input.Name, input.Interval, time.Now().Add(time.Duration(input.Interval)*time.Second).Unix(), input.Enabled)
	if err != nil {
		apiError(w, 500, "DB_ERROR", err.Error())
		return
	}
	jsonOut(w, 201, map[string]string{"id": id})
}
func (a *App) inspectionReports(w http.ResponseWriter, r *http.Request, u user) {
	rows, err := a.db.Query("SELECT result FROM inspection_reports WHERE user_id=? ORDER BY at DESC LIMIT 100", u.ID)
	if err != nil {
		apiError(w, 500, "DB_ERROR", err.Error())
		return
	}
	defer rows.Close()
	items := []any{}
	for rows.Next() {
		var raw []byte
		_ = rows.Scan(&raw)
		var item any
		_ = json.Unmarshal(raw, &item)
		items = append(items, item)
	}
	jsonOut(w, 200, map[string]any{"items": items})
}
func (a *App) scheduleInspections(ctx context.Context) {
	rows, err := a.db.Query("SELECT id,user_id,host_ids,interval_seconds,next_at FROM inspection_jobs WHERE enabled=1 AND next_at<=?", time.Now().Unix())
	if err != nil {
		return
	}
	type job struct {
		id, uid, raw   string
		interval, next int64
	}
	var jobs []job
	for rows.Next() {
		var j job
		if rows.Scan(&j.id, &j.uid, &j.raw, &j.interval, &j.next) == nil {
			jobs = append(jobs, j)
		}
	}
	rows.Close()
	for _, j := range jobs {
		result, err := a.db.Exec("UPDATE inspection_jobs SET next_at=? WHERE id=? AND next_at=?", time.Now().Unix()+j.interval, j.id, j.next)
		if err != nil {
			continue
		}
		n, _ := result.RowsAffected()
		if n != 1 {
			continue
		}
		var u user
		if a.db.QueryRow("SELECT id,role FROM users WHERE id=? AND disabled=0", j.uid).Scan(&u.ID, &u.Role) != nil {
			continue
		}
		var ids []string
		_ = json.Unmarshal([]byte(j.raw), &ids)
		hosts, err := a.validateBatch(u, ids, "system.view")
		if err != nil {
			continue
		}
		_, _ = a.runInspection(ctx, u, hosts, j.id)
	}
}

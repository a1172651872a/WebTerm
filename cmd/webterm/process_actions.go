package main

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
)

func processGuard(h host, pid int) string {
	return processGuardWithIdentity(h, pid, "")
}

// processGuardWithIdentity verifies the process start time immediately before
// acting. PIDs are reusable on Linux; carrying the /proc stat starttime from
// the rendered row prevents a delayed click from signalling a different
// process that inherited the same PID.
func processGuardWithIdentity(h host, pid int, expectedStart string) string {
	roots := "$$"
	if h.Protocol == "local" || h.Address == "localhost" || func() bool { p := net.ParseIP(h.Address); return p != nil && p.IsLoopback() }() {
		roots += " " + strconv.Itoa(os.Getpid())
	}
	// Check on the target machine immediately before acting. Protect the
	// executing SSH service and, for local targets, WebTerm's ancestor chain.
	identity := ""
	if strings.TrimSpace(expectedStart) != "" {
		identity = fmt.Sprintf(`current=$(awk '{l=$0; sub(/^[^)]*\) /,"",l); n=split(l,f," "); if(n>=20) print f[20]}' /proc/$target/stat 2>/dev/null); test "$current" = %s || { echo 'process identity changed; refresh the process list' >&2; exit 125; }; `, shellQuote(strings.TrimSpace(expectedStart)))
	}
	return fmt.Sprintf(`target=%d; %sfor root in %s; do p=$root; n=0; while test "$p" -gt 0 2>/dev/null && test "$n" -lt 100; do if test "$p" = "$target"; then echo 'protected process or ancestor' >&2; exit 126; fi; p=$(ps -o ppid= -p "$p" 2>/dev/null | tr -d ' '); n=$((n+1)); done; done; `, pid, identity, roots)
}
func (a *App) reniceProcess(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	pid, err := positiveInt(r.PathValue("pid"))
	if err != nil || pid <= 1 {
		apiError(w, 400, "PID_INVALID", "不能操作该进程")
		return
	}
	var input struct {
		Nice      int    `json:"nice"`
		Starttime string `json:"starttime"`
	}
	if !decodeBody(w, r, &input) {
		return
	}
	if input.Nice < -20 || input.Nice > 19 {
		apiError(w, 400, "NICE_INVALID", "优先级范围为 -20 至 19")
		return
	}
	command := processGuardWithIdentity(h, pid, input.Starttime) + fmt.Sprintf("renice -n %d -p %d", input.Nice, pid)
	result, err := a.runInteractiveCommand(r.Context(), h, command)
	a.auditUser(u, h.ID, "process.renice", fmt.Sprintf("PID %d nice %d", pid, input.Nice), err == nil && result.ExitCode == 0)
	if err != nil {
		apiError(w, 502, "PROCESS_FAILED", err.Error())
		return
	}
	if result.ExitCode != 0 {
		apiError(w, 409, "PROCESS_PROTECTED", result.Stderr)
		return
	}
	jsonOut(w, 200, result)
}
func (a *App) batchSignal(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	var input struct {
		PIDs       []int             `json:"pids"`
		Starttimes map[string]string `json:"starttimes"`
		Signal     string            `json:"signal"`
	}
	if !decodeBody(w, r, &input) {
		return
	}
	input.Signal = strings.ToUpper(input.Signal)
	if len(input.PIDs) == 0 || len(input.PIDs) > 100 || !map[string]bool{"TERM": true, "KILL": true, "HUP": true, "INT": true, "STOP": true, "CONT": true}[input.Signal] {
		apiError(w, 400, "SIGNAL_INVALID", "选择 1~100 个进程及有效信号")
		return
	}
	for _, pid := range input.PIDs {
		if pid <= 1 {
			apiError(w, 400, "PID_INVALID", "不能操作系统进程")
			return
		}
	}
	items := []map[string]any{}
	for _, pid := range input.PIDs {
		if r.Context().Err() != nil {
			return
		}
		if !a.currentPermission(u.ID, h.ID, "process.kill") {
			apiError(w, 403, "PERMISSION_DENIED", "权限已撤销")
			return
		}
		result, err := a.runInteractiveCommand(r.Context(), h, processGuardWithIdentity(h, pid, input.Starttimes[strconv.Itoa(pid)])+fmt.Sprintf("kill -%s %d", input.Signal, pid))
		message := result.Stderr
		if err != nil {
			message = err.Error()
		}
		ok := err == nil && result.ExitCode == 0
		a.auditUser(u, h.ID, "process.signal", fmt.Sprintf("PID %d SIG%s", pid, input.Signal), ok)
		items = append(items, map[string]any{"pid": pid, "ok": ok, "error": message})
	}
	jsonOut(w, 200, map[string]any{"items": items})
}

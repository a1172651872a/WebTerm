package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

type cpuSample struct {
	Idle, Total uint64
	RX, TX      uint64
	At          time.Time
	Cores       map[string]cpuCoreTicks
	DiskIO      map[string]diskIOTicks
	SwapIn      uint64
	SwapOut     uint64
	OOMKills    uint64
}

type cpuCoreTicks struct{ Idle, Total uint64 }
type diskIOTicks struct{ ReadBytes, WriteBytes uint64 }

type metricSnapshot struct {
	result  map[string]any
	current cpuSample
	at      time.Time
}

func (a *App) runHostCommand(h host, command string) (string, error) {
	return a.runHostCommandContext(context.Background(), h, command)
}

func (a *App) runHostCommandContext(ctx context.Context, h host, command string) (string, error) {
	return a.runHostCommandContextLimit(ctx, h, command, 1<<20)
}

func (a *App) runHostCommandContextLimit(ctx context.Context, h host, command string, limit int) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	client, release, err := a.sshClientLeaseContext(ctx, h)
	if err != nil {
		return "", err
	}
	stop := watchSSHContext(ctx, client)
	discard := true
	defer func() { stop(); release(discard || ctx.Err() != nil) }()
	session, err := client.NewSession()
	if err != nil {
		return "", err
	}
	defer session.Close()
	// SSH copies stdout and stderr from independent goroutines. Keep their
	// buffers separate so a warning cannot corrupt the sampled data stream.
	var output, diagnostics limitedOutput
	output.limit, diagnostics.limit = limit, limit
	session.Stdout, session.Stderr = &output, &diagnostics
	err = session.Run(command)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	var exit *ssh.ExitError
	discard = err != nil && !errors.As(err, &exit)
	if output.truncated || diagnostics.truncated || output.Len()+diagnostics.Len() > limit*2 {
		return "", fmt.Errorf("remote output too large")
	}
	if err != nil && diagnostics.Len() > 0 {
		return output.String() + "\n" + diagnostics.String(), err
	}
	return output.String(), err
}

type limitedOutput struct {
	bytes.Buffer
	truncated bool
	limit     int
}

type commandResult struct {
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr"`
	ExitCode   int    `json:"exit_code"`
	Truncated  bool   `json:"truncated"`
	DurationMS int64  `json:"duration_ms"`
}

func (a *App) runInteractiveCommand(ctx context.Context, h host, command string) (commandResult, error) {
	return a.runInteractiveCommandWithTimeout(ctx, h, command, 60*time.Second)
}

func (a *App) runInteractiveCommandWithTimeout(ctx context.Context, h host, command string, timeout time.Duration) (commandResult, error) {
	return a.runCommandWithInput(ctx, h, command, "", timeout)
}

func (a *App) runCommandWithInput(ctx context.Context, h host, command, input string, timeout time.Duration) (commandResult, error) {
	var result commandResult
	command = strings.TrimSpace(command)
	if command == "" || len(command) > 4000 || strings.ContainsRune(command, 0) {
		return result, fmt.Errorf("命令不能为空且不能超过 4000 字节")
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	client, release, err := a.sshClientLeaseContext(ctx, h)
	if err != nil {
		return result, err
	}
	stop := watchSSHContext(ctx, client)
	discard := true
	defer func() { stop(); release(discard || ctx.Err() != nil) }()
	session, err := client.NewSession()
	if err != nil {
		return result, err
	}
	defer session.Close()
	if input != "" {
		session.Stdin = strings.NewReader(input)
	}
	var stdout, stderr limitedOutput
	session.Stdout, session.Stderr = &stdout, &stderr
	start := time.Now()
	err = session.Run(command)
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	if err != nil {
		var exit *ssh.ExitError
		if errors.As(err, &exit) {
			result.ExitCode = exit.ExitStatus()
		} else {
			return result, err
		}
	}
	discard = false
	result.Stdout = stdout.String()
	result.Stderr = stderr.String()
	result.Truncated = stdout.truncated || stderr.truncated
	result.DurationMS = time.Since(start).Milliseconds()
	return result, nil
}

func (o *limitedOutput) Write(p []byte) (int, error) {
	limit := o.limit
	if limit <= 0 {
		limit = 1 << 20
	}
	n := len(p)
	if o.Len() < limit {
		keep := n
		if keep > limit-o.Len() {
			keep = limit - o.Len()
		}
		_, _ = o.Buffer.Write(p[:keep])
	}
	if o.Len() == limit {
		o.truncated = true
	}
	return n, nil
}

func (a *App) executeCommand(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	var input struct {
		Command      string `json:"command"`
		Confirmation string `json:"confirmation"`
	}
	if !decodeBody(w, r, &input) {
		return
	}
	if command := strings.TrimSpace(input.Command); command == "" || len(command) > 4000 || strings.ContainsRune(command, 0) {
		apiError(w, 400, "COMMAND_INVALID", "命令不能为空且不能超过 4000 字节")
		return
	}
	if !a.commandAllowed(w, u, h, input.Command, input.Confirmation) {
		return
	}
	result, err := a.runInteractiveCommand(r.Context(), h, input.Command)
	if err != nil {
		apiError(w, 502, "COMMAND_FAILED", err.Error())
		return
	}
	digest := sha256.Sum256([]byte(strings.TrimSpace(input.Command)))
	a.rememberCommand(u.ID, h.ID, input.Command, result.ExitCode)
	a.auditUser(u, h.ID, "command.execute", fmt.Sprintf("sha256:%x exit:%d", digest[:8], result.ExitCode), result.ExitCode == 0)
	jsonOut(w, 200, result)
}

const metricsCommand = `export LC_ALL=C; printf '__CPU__\n'; awk 'NR==1 {print; exit}' /proc/stat 2>/dev/null; printf '__CPU_CORES__\n'; awk '/^cpu[0-9]+ /{print}' /proc/stat 2>/dev/null; printf '__MEM__\n'; awk '/^(MemTotal|MemAvailable|MemFree|Buffers|Cached|SwapTotal|SwapFree):/ {print}' /proc/meminfo 2>/dev/null; printf '__VMSTAT__\n'; awk '/^(pswpin|pswpout|oom_kill) /{print}' /proc/vmstat 2>/dev/null; printf '__LOAD__\n'; cat /proc/loadavg 2>/dev/null; printf '__DISK__\n'; df -Pk / 2>/dev/null | awk 'NR==2 {print}'; printf '__DISKS__\n'; df -Pk 2>/dev/null | awk 'NR>1 {print}'; printf '__DISK_IO__\n'; cat /proc/diskstats 2>/dev/null; printf '__NET__\n'; awk 'NR>2 {print}' /proc/net/dev 2>/dev/null; printf '__UPTIME__\n'; cat /proc/uptime 2>/dev/null; printf '__SYS__\n'; hostname 2>/dev/null; uname -srmo 2>/dev/null; if test -r /etc/os-release; then . /etc/os-release 2>/dev/null && printf '%s\n' "$PRETTY_NAME"; fi; true`

func parseMetrics(raw string) (map[string]any, cpuSample) {
	result := map[string]any{"cpu": 0.0, "memory_percent": 0.0, "disk_percent": 0.0, "network_rx": uint64(0), "network_tx": uint64(0), "at": time.Now().Unix()}
	var sample cpuSample
	sample.At = time.Now()
	section := ""
	mem := map[string]uint64{}
	sysLine := 0
	disks := []map[string]any{}
	sample.Cores = map[string]cpuCoreTicks{}
	sample.DiskIO = map[string]diskIOTicks{}
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "__") && strings.HasSuffix(line, "__") {
			section = line
			continue
		}
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		switch section {
		case "__CPU__":
			if fields[0] != "cpu" || len(fields) < 6 {
				continue
			}
			for _, part := range fields[1:] {
				v, _ := strconv.ParseUint(part, 10, 64)
				sample.Total += v
			}
			idle, _ := strconv.ParseUint(fields[4], 10, 64)
			iowait, _ := strconv.ParseUint(fields[5], 10, 64)
			sample.Idle = idle + iowait
		case "__CPU_CORES__":
			if len(fields) >= 6 && strings.HasPrefix(fields[0], "cpu") {
				var total, idle uint64
				for index, part := range fields[1:] {
					value, err := strconv.ParseUint(part, 10, 64)
					if err != nil {
						continue
					}
					total += value
					if index == 3 || index == 4 {
						idle += value
					}
				}
				sample.Cores[fields[0]] = cpuCoreTicks{Idle: idle, Total: total}
			}
		case "__MEM__":
			if len(fields) >= 2 {
				v, _ := strconv.ParseUint(fields[1], 10, 64)
				mem[strings.TrimSuffix(fields[0], ":")] = v * 1024
			}
		case "__VMSTAT__":
			if len(fields) >= 2 {
				value, _ := strconv.ParseUint(fields[1], 10, 64)
				switch fields[0] {
				case "pswpin":
					sample.SwapIn = value
				case "pswpout":
					sample.SwapOut = value
				case "oom_kill":
					sample.OOMKills = value
				}
			}
		case "__LOAD__":
			if len(fields) >= 3 {
				result["load1"], _ = strconv.ParseFloat(fields[0], 64)
				result["load5"], _ = strconv.ParseFloat(fields[1], 64)
				result["load15"], _ = strconv.ParseFloat(fields[2], 64)
			}
		case "__DISK__":
			if len(fields) >= 5 {
				capacityIndex := -1
				for index, field := range fields {
					if strings.HasSuffix(field, "%") {
						capacityIndex = index
						break
					}
				}
				if capacityIndex < 3 {
					continue
				}
				total, _ := strconv.ParseUint(fields[capacityIndex-3], 10, 64)
				used, _ := strconv.ParseUint(fields[capacityIndex-2], 10, 64)
				total *= 1024
				used *= 1024
				result["disk_total"] = total
				result["disk_used"] = used
				if total > 0 {
					result["disk_percent"] = float64(used) / float64(total) * 100
				}
			}
		case "__DISKS__":
			if len(fields) >= 6 {
				capacityIndex := -1
				for index, field := range fields {
					if strings.HasSuffix(field, "%") {
						capacityIndex = index
						break
					}
				}
				if capacityIndex >= 3 {
					total, _ := strconv.ParseUint(fields[capacityIndex-3], 10, 64)
					used, _ := strconv.ParseUint(fields[capacityIndex-2], 10, 64)
					available, _ := strconv.ParseUint(fields[capacityIndex-1], 10, 64)
					disks = append(disks, map[string]any{"filesystem": fields[0], "mountpoint": fields[capacityIndex+1], "total": total * 1024, "used": used * 1024, "available": available * 1024})
				}
			}
		case "__DISK_IO__":
			if len(fields) >= 14 {
				readSectors, readErr := strconv.ParseUint(fields[5], 10, 64)
				writeSectors, writeErr := strconv.ParseUint(fields[9], 10, 64)
				if readErr == nil && writeErr == nil && fields[2] != "" {
					sample.DiskIO[fields[2]] = diskIOTicks{ReadBytes: readSectors * 512, WriteBytes: writeSectors * 512}
				}
			}
		case "__NET__":
			if strings.Contains(line, ":") {
				parts := strings.SplitN(line, ":", 2)
				iface := strings.TrimSpace(parts[0])
				stats := strings.Fields(parts[1])
				if iface != "lo" && len(stats) >= 9 {
					rx, _ := strconv.ParseUint(stats[0], 10, 64)
					tx, _ := strconv.ParseUint(stats[8], 10, 64)
					sample.RX += rx
					sample.TX += tx
				}
			}
		case "__UPTIME__":
			result["uptime_seconds"], _ = strconv.ParseFloat(fields[0], 64)
		case "__SYS__":
			switch sysLine {
			case 0:
				result["hostname"] = line
			case 1:
				result["kernel"] = line
			case 2:
				result["os"] = line
			}
			sysLine++
		}
	}
	if len(disks) > 0 {
		if len(disks) > 128 {
			disks = disks[:128]
		}
		result["disks"] = disks
	}
	if len(sample.Cores) > 0 {
		cores := make([]map[string]any, 0, len(sample.Cores))
		for name := range sample.Cores {
			cores = append(cores, map[string]any{"name": name, "percent": 0.0})
		}
		sort.Slice(cores, func(i, j int) bool { return fmt.Sprint(cores[i]["name"]) < fmt.Sprint(cores[j]["name"]) })
		result["cpu_cores"] = cores
	}
	if sample.OOMKills > 0 {
		result["oom_kills"] = sample.OOMKills
	}
	if total, ok := mem["MemTotal"]; ok {
		result["memory_total"] = total
		available, availableOK := mem["MemAvailable"]
		if !availableOK {
			// MemAvailable is absent on some older kernels. This is the same
			// conservative fallback used by free(1) on those systems.
			free, freeOK := mem["MemFree"]
			buffers, buffersOK := mem["Buffers"]
			cached, cachedOK := mem["Cached"]
			if buffersOK {
				free += buffers
			}
			if cachedOK {
				free += cached
			}
			freeOK = freeOK || buffersOK || cachedOK
			if freeOK && free <= total {
				available, availableOK = free, true
			}
		}
		if availableOK && available <= total {
			used := total - available
			result["memory_used"] = used
			if total > 0 {
				result["memory_percent"] = float64(used) / float64(total) * 100
			}
		}
	}
	if total, ok := mem["SwapTotal"]; ok {
		result["swap_total"] = total
		if free, freeOK := mem["SwapFree"]; freeOK && free <= total {
			result["swap_used"] = total - free
		}
	}
	return result, sample
}

func metricsComplete(result map[string]any) bool {
	// Only the numeric core fields are mandatory: hostname/kernel/os are
	// informational and get backfilled from the per-host cache, and the CPU /
	// network rates legitimately start at zero on the first sample.
	memoryTotal, ok := metricUint(result["memory_total"])
	if !ok || memoryTotal == 0 {
		return false
	}
	memoryUsed, ok := metricUint(result["memory_used"])
	if !ok || memoryUsed > memoryTotal {
		// A missing MemAvailable entry used to underflow this subtraction and
		// make a partial response look complete.
		return false
	}
	diskTotal, ok := metricUint(result["disk_total"])
	if !ok || diskTotal == 0 {
		return false
	}
	diskUsed, ok := metricUint(result["disk_used"])
	if !ok || diskUsed > diskTotal {
		return false
	}
	memoryPercent, memoryPercentOK := result["memory_percent"].(float64)
	diskPercent, diskPercentOK := result["disk_percent"].(float64)
	return memoryPercentOK && memoryPercent >= 0 && memoryPercent <= 100 &&
		diskPercentOK && diskPercent >= 0 && diskPercent <= 100
}

func (a *App) getMetrics(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	a.mu.Lock()
	previous, exists := a.previous[h.ID]
	a.mu.Unlock()
	result, current, err := a.collectMetricsContext(r.Context(), h, previous, exists)
	if err != nil {
		if cached, ok := a.cachedMetrics(h.ID); ok {
			cached["stale"] = true
			cached["collection_error"] = err.Error()
			jsonOut(w, 200, cached)
			return
		}
		apiError(w, 502, "METRICS_FAILED", "读取远端指标失败: "+err.Error())
		return
	}
	a.mu.Lock()
	a.previous[h.ID] = current
	a.mu.Unlock()
	a.rememberMetrics(h.ID, result, current)
	jsonOut(w, 200, result)
}

func (a *App) collectMetrics(h host, previous cpuSample, exists bool) (map[string]any, cpuSample, error) {
	return a.collectMetricsContext(context.Background(), h, previous, exists)
}

func (a *App) collectMetricsContext(ctx context.Context, h host, previous cpuSample, exists bool) (map[string]any, cpuSample, error) {
	return a.sharedMetrics(ctx, h, previous, exists)
}

func (a *App) collectAgentMetricsContext(ctx context.Context, h host, _ cpuSample, _ bool) (map[string]any, cpuSample, error) {
	var at int64
	var payload []byte
	if err := a.db.QueryRowContext(ctx, "SELECT at,payload FROM agent_samples WHERE host_id=?", h.ID).Scan(&at, &payload); err != nil {
		return nil, cpuSample{}, fmt.Errorf("Agent 尚未上报指标")
	}
	if time.Now().Unix()-at > 30 {
		return nil, cpuSample{}, fmt.Errorf("Agent 指标已超过 30 秒未更新")
	}
	result, current, err := agentMetricResult(payload, at)
	if err != nil {
		return nil, cpuSample{}, err
	}
	a.backfillSysInfo(h, result)
	a.rememberMetrics(h.ID, result, current)
	return result, current, nil
}

func (a *App) collectSSHMetricsContext(ctx context.Context, h host, previous cpuSample, exists bool) (map[string]any, cpuSample, error) {
	// The remote snapshot occasionally arrives truncated (slow link, congested
	// SSH channel, shell noise). Retry a couple of times before giving up so a
	// single bad read never surfaces as a user-facing failure.
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, cpuSample{}, ctx.Err()
			case <-time.After(time.Duration(attempt) * 300 * time.Millisecond):
			}
		}
		raw, err := a.runHostCommandContext(ctx, h, metricsCommand)
		// A shell can return a non-zero status after writing a complete
		// snapshot (for example when an optional system file is unavailable).
		// Parse the output before treating the exit status as fatal.
		if err != nil && strings.TrimSpace(raw) == "" {
			lastErr = err
			continue
		}
		result, current := parseMetrics(raw)
		if !metricsComplete(result) {
			if err != nil {
				lastErr = err
			} else {
				lastErr = fmt.Errorf("远端指标数据不完整")
			}
			continue
		}
		a.backfillSysInfo(h, result)
		if exists && current.Total > previous.Total {
			delta := current.Total - previous.Total
			idle := current.Idle - previous.Idle
			if idle <= delta {
				result["cpu"] = float64(delta-idle) / float64(delta) * 100
			}
		}
		if exists && current.At.After(previous.At) {
			seconds := current.At.Sub(previous.At).Seconds()
			if seconds > 0 && current.RX >= previous.RX && current.TX >= previous.TX {
				result["network_rx"] = float64(current.RX-previous.RX) / seconds
				result["network_tx"] = float64(current.TX-previous.TX) / seconds
			}
			if len(current.Cores) > 0 {
				cores := make([]map[string]any, 0, len(current.Cores))
				for name, now := range current.Cores {
					percent := 0.0
					if before, ok := previous.Cores[name]; ok && now.Total >= before.Total && now.Idle >= before.Idle {
						total := now.Total - before.Total
						idle := now.Idle - before.Idle
						if total > 0 && idle <= total {
							percent = float64(total-idle) / float64(total) * 100
						}
					}
					cores = append(cores, map[string]any{"name": name, "percent": percent})
				}
				sort.Slice(cores, func(i, j int) bool { return fmt.Sprint(cores[i]["name"]) < fmt.Sprint(cores[j]["name"]) })
				result["cpu_cores"] = cores
			}
			if len(current.DiskIO) > 0 {
				ioItems := make([]map[string]any, 0, len(current.DiskIO))
				for name, now := range current.DiskIO {
					item := map[string]any{"name": name, "read_bytes": now.ReadBytes, "write_bytes": now.WriteBytes, "read_rate": 0.0, "write_rate": 0.0}
					if before, ok := previous.DiskIO[name]; ok {
						if now.ReadBytes >= before.ReadBytes {
							item["read_rate"] = float64(now.ReadBytes-before.ReadBytes) / seconds
						}
						if now.WriteBytes >= before.WriteBytes {
							item["write_rate"] = float64(now.WriteBytes-before.WriteBytes) / seconds
						}
					}
					ioItems = append(ioItems, item)
				}
				sort.Slice(ioItems, func(i, j int) bool { return fmt.Sprint(ioItems[i]["name"]) < fmt.Sprint(ioItems[j]["name"]) })
				if len(ioItems) > 128 {
					ioItems = ioItems[:128]
				}
				result["disk_io"] = ioItems
			}
			if current.SwapIn >= previous.SwapIn {
				result["swap_in_rate"] = float64(current.SwapIn-previous.SwapIn) * 4096 / seconds
			}
			if current.SwapOut >= previous.SwapOut {
				result["swap_out_rate"] = float64(current.SwapOut-previous.SwapOut) * 4096 / seconds
			}
		}
		a.rememberMetrics(h.ID, result, current)
		return result, current, nil
	}
	return nil, cpuSample{}, lastErr
}

func cloneMetricResult(result map[string]any) map[string]any {
	clone := make(map[string]any, len(result))
	for key, value := range result {
		clone[key] = value
	}
	return clone
}

func (a *App) rememberMetrics(hostID string, result map[string]any, current cpuSample) {
	a.mu.Lock()
	if a.metrics == nil {
		a.metrics = make(map[string]metricSnapshot)
	}
	a.metrics[hostID] = metricSnapshot{result: cloneMetricResult(result), current: current, at: time.Now()}
	a.mu.Unlock()
	a.persistMetric(hostID, result, current.At)
}

func (a *App) cachedMetrics(hostID string) (map[string]any, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	snapshot, ok := a.metrics[hostID]
	if !ok || len(snapshot.result) == 0 {
		return nil, false
	}
	return cloneMetricResult(snapshot.result), true
}

// backfillSysInfo keeps a per-host cache of the slow-changing informational
// fields. A truncated snapshot that loses the __SYS__ section then still
// renders a complete overview instead of failing the whole sample.
func (a *App) backfillSysInfo(h host, result map[string]any) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.sysInfo == nil {
		a.sysInfo = make(map[string]map[string]string)
	}
	cached := a.sysInfo[h.ID]
	if cached == nil {
		cached = map[string]string{}
		a.sysInfo[h.ID] = cached
	}
	for _, key := range []string{"hostname", "kernel", "os"} {
		if value, ok := result[key].(string); ok && strings.TrimSpace(value) != "" {
			cached[key] = value
			continue
		}
		if cached[key] != "" {
			result[key] = cached[key]
		}
	}
	if value, ok := result["hostname"].(string); !ok || strings.TrimSpace(value) == "" {
		// Last-resort fallbacks keep the UI meaningful on hosts where the
		// hostname command itself is unavailable.
		if h.Name != "" {
			result["hostname"] = h.Name
		} else {
			result["hostname"] = h.Address
		}
	}
}

func streamInterval(r *http.Request) time.Duration {
	value, err := strconv.Atoi(r.URL.Query().Get("interval_ms"))
	if err != nil || value == 0 {
		value = 2000
	}
	if value < 1000 {
		value = 1000
	}
	if value > 10000 {
		value = 10000
	}
	return time.Duration(value) * time.Millisecond
}

func writeSSE(w http.ResponseWriter, flusher http.Flusher, event string, value any) error {
	payload, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if event != "" {
		if _, err := fmt.Fprintf(w, "event: %s\n", event); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintf(w, "data: %s\n\n", payload); err != nil {
		return err
	}
	flusher.Flush()
	return nil
}

func (a *App) streamMetrics(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		apiError(w, 500, "STREAM_UNSUPPORTED", "当前服务器不支持实时数据流")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	_, _ = fmt.Fprint(w, "retry: 1500\n: connected\n\n")
	flusher.Flush()
	var previous cpuSample
	exists := false
	failures := 0
	ticker := time.NewTicker(streamInterval(r))
	defer ticker.Stop()
	for {
		result, current, err := a.collectMetricsContext(r.Context(), h, previous, exists)
		if err != nil {
			failures++
			if cached, ok := a.cachedMetrics(h.ID); ok {
				cached["stale"] = true
				cached["collection_error"] = err.Error()
				if writeSSE(w, flusher, "metrics", cached) != nil {
					return
				}
				// Keep the stream usable while the next retry repairs the
				// connection. A cached frame is preferable to flipping the
				// whole dashboard into an error state.
				failures = 0
			} else if failures >= 3 {
				if writeSSE(w, flusher, "metrics-error", map[string]string{"message": "读取远端指标失败: " + err.Error()}) != nil {
					return
				}
			}
		} else {
			failures = 0
			if writeSSE(w, flusher, "metrics", result) != nil {
				return
			}
			previous, exists = current, true
		}
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
		}
	}
}

func parseProcesses(raw string) []map[string]any {
	items := []map[string]any{}
	for _, line := range strings.Split(raw, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 8 {
			continue
		}
		pid, err := strconv.Atoi(fields[0])
		if err != nil {
			continue
		}
		cpu, _ := strconv.ParseFloat(fields[3], 64)
		memory, _ := strconv.ParseFloat(fields[4], 64)
		rss, _ := strconv.ParseUint(fields[5], 10, 64)
		items = append(items, map[string]any{"pid": pid, "ppid": fields[1], "user": fields[2], "cpu": cpu, "memory": memory, "rss": rss * 1024, "state": fields[6], "name": fields[7], "command": strings.Join(fields[8:], " ")})
	}
	return items
}

// processListCommand 一次性取出：CPU 总 jiffies、核心数、每个进程的
// utime+stime、以及 ps 元数据。进程的实时 CPU 占用必须由两次采样的差值
// 算出（ps 的 %cpu 是进程生命周期平均值，几乎不动）。
const processListCommand = `export LC_ALL=C; printf '__CPU__\n'; awk '/^cpu /{print; exit}' /proc/stat 2>/dev/null; printf '__NCPU__\n'; grep -c '^processor' /proc/cpuinfo 2>/dev/null; printf '__JIFF__\n'; awk '{l=$0; sub(/^[^)]*\) /,"",l); n=split(l,f," "); if(n>=20) print FILENAME, f[12]+f[13], f[20]}' /proc/[0-9]*/stat 2>/dev/null; printf '__EXE__\n'; for d in /proc/[0-9]*; do t=$(readlink "$d/exe" 2>/dev/null) && echo "${d#/proc/} $t"; done; printf '__PS__\n'; ps -eo pid,ppid,user,%cpu,%mem,rss,stat,comm,args --no-headers 2>/dev/null | head -n 300; true`

type processSnapshot struct {
	items   []map[string]any
	jiffies map[int]uint64
	starts  map[int]uint64
	total   uint64
	ncpu    int
}

func parseProcessSnapshot(raw string) processSnapshot {
	snapshot := processSnapshot{jiffies: map[int]uint64{}, starts: map[int]uint64{}, ncpu: 1}
	section := ""
	psLines := []string{}
	exeByPID := map[int]string{}
	for _, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		switch trimmed {
		case "__CPU__":
			section = "cpu"
			continue
		case "__NCPU__":
			section = "ncpu"
			continue
		case "__JIFF__":
			section = "jiff"
			continue
		case "__EXE__":
			section = "exe"
			continue
		case "__PS__":
			section = "ps"
			continue
		}
		if trimmed == "" {
			continue
		}
		switch section {
		case "cpu":
			fields := strings.Fields(trimmed)
			for index := 1; index < len(fields) && index <= 8; index++ {
				if value, err := strconv.ParseUint(fields[index], 10, 64); err == nil {
					snapshot.total += value
				}
			}
		case "ncpu":
			if value, err := strconv.Atoi(trimmed); err == nil && value > 0 {
				snapshot.ncpu = value
			}
		case "jiff":
			fields := strings.Fields(trimmed)
			if len(fields) < 2 {
				continue
			}
			parts := strings.Split(fields[0], "/")
			if len(parts) < 3 {
				continue
			}
			pid, err := strconv.Atoi(parts[2])
			if err != nil {
				continue
			}
			if value, err := strconv.ParseUint(fields[1], 10, 64); err == nil {
				snapshot.jiffies[pid] = value
			}
			if len(fields) >= 3 {
				if value, err := strconv.ParseUint(fields[2], 10, 64); err == nil {
					snapshot.starts[pid] = value
				}
			}
		case "exe":
			if strings.HasSuffix(trimmed, " (deleted)") {
				trimmed = strings.TrimSuffix(trimmed, " (deleted)")
			}
			fields := strings.SplitN(trimmed, " ", 2)
			if len(fields) != 2 {
				continue
			}
			pid, err := strconv.Atoi(fields[0])
			if err != nil {
				continue
			}
			exeByPID[pid] = strings.TrimSpace(fields[1])
		case "ps":
			psLines = append(psLines, trimmed)
		}
	}
	snapshot.items = parseProcesses(strings.Join(psLines, "\n"))
	for _, item := range snapshot.items {
		pid, _ := item["pid"].(int)
		if path, ok := exeByPID[pid]; ok && path != "" {
			item["exe"] = path
		}
		if start, ok := snapshot.starts[pid]; ok {
			item["starttime"] = strconv.FormatUint(start, 10)
		}
	}
	return snapshot
}

// computeProcesses 用前后两次采样算出每个进程的实时 CPU 占用，并缓存本次快照。
// 返回的第二个值表示这一帧是否可用（items 非空）。
func (a *App) computeProcesses(hostID, raw string) map[string]any {
	snapshot := parseProcessSnapshot(raw)

	a.mu.Lock()
	if a.procs == nil {
		a.procs = make(map[string]processSnapshot)
	}
	previous, hasPrevious := a.procs[hostID]
	// 远端偶发一次空采样（命令被打断、/proc 读取竞争、SSH 复用抖动）时
	// 不要覆盖上一次的好快照，否则基准值丢失会让下一帧的差值全部失真。
	if len(snapshot.items) == 0 {
		if cached, ok := a.procCache[hostID]; ok {
			a.mu.Unlock()
			return cached
		}
		a.mu.Unlock()
		return map[string]any{"items": []map[string]any{}}
	}
	a.procs[hostID] = snapshot
	if a.procCache == nil {
		a.procCache = make(map[string]map[string]any)
	}

	deltaTotal := uint64(0)
	if hasPrevious && snapshot.total > previous.total {
		deltaTotal = snapshot.total - previous.total
	}
	ncpu := snapshot.ncpu
	if ncpu <= 0 {
		ncpu = previous.ncpu
	}
	if ncpu <= 0 {
		ncpu = 1
	}
	ceiling := 100 * float64(ncpu)

	if hasPrevious && deltaTotal > 0 {
		for _, item := range snapshot.items {
			pid, _ := item["pid"].(int)
			current, ok := snapshot.jiffies[pid]
			prev, hadPrev := previous.jiffies[pid]
			// 缺少基准时保留 ps 的平均值，避免整屏显示 0。
			if !hadPrev || !ok || current < prev {
				continue
			}
			value := float64(current-prev) / float64(deltaTotal) * float64(ncpu) * 100
			if value < 0 {
				value = 0
			}
			if value > ceiling {
				value = ceiling
			}
			item["cpu"] = math.Round(value*10) / 10
		}
	}
	result := map[string]any{"items": snapshot.items}
	a.procCache[hostID] = result
	a.mu.Unlock()
	return result
}

func (a *App) streamProcesses(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		apiError(w, 500, "STREAM_UNSUPPORTED", "当前服务器不支持实时数据流")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	_, _ = fmt.Fprint(w, "retry: 2000\n: connected\n\n")
	flusher.Flush()
	ticker := time.NewTicker(streamInterval(r))
	defer ticker.Stop()
	failures := 0
	for {
		raw, err := a.runHostCommandContext(r.Context(), h, processListCommand)
		if err != nil {
			failures++
			// 连续 3 次失败才上报错误；单次抖动继续沿用上一次的好数据，
			// 避免列表闪空。
			if failures >= 3 {
				if writeSSE(w, flusher, "process-error", map[string]string{"message": "读取进程失败: " + err.Error()}) != nil {
					return
				}
			} else if cached, ok := a.cachedProcesses(h.ID); ok {
				if writeSSE(w, flusher, "processes", cached) != nil {
					return
				}
			}
		} else {
			failures = 0
			if writeSSE(w, flusher, "processes", a.computeProcesses(h.ID, raw)) != nil {
				return
			}
		}
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
		}
	}
}

func (a *App) cachedProcesses(hostID string) (map[string]any, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	cached, ok := a.procCache[hostID]
	if !ok {
		return nil, false
	}
	items, _ := cached["items"].([]map[string]any)
	return cached, len(items) > 0
}

// processDetailCommand 读取单个进程的完整信息：可执行文件、工作目录、环境
// 变量、线程数、父子进程、打开的文件与网络句柄等。
func processDetailCommand(pid int) string {
	// 注意：/proc/<pid>/environ 只有在与目标进程同属一个用户（或 root）时才可读，
	// 且读取方式必须是「先重定向再交给 tr」；某些 BusyBox 环境下 tr 直接对
	// 文件参数读取会被拒绝，因此统一用 cat 管道。
	return fmt.Sprintf(`export LC_ALL=C; p=%d
printf '__EXE__\n'; readlink /proc/$p/exe 2>/dev/null
printf '__CWD__\n'; readlink /proc/$p/cwd 2>/dev/null
printf '__ROOT__\n'; readlink /proc/$p/root 2>/dev/null
printf '__CMDLINE__\n'; cat /proc/$p/cmdline 2>/dev/null | tr '\0' ' '; echo
printf '__ENVIRON__\n'; cat /proc/$p/environ 2>/dev/null | tr '\0' '\n'
printf '__ENVCHECK__\n'; ls -ld /proc/$p/environ 2>&1 | head -n 1
printf '__EUID__\n'; id -u 2>/dev/null; id -un 2>/dev/null
printf '__STATUS__\n'; cat /proc/$p/status 2>/dev/null | grep -E '^(Name|State|PPid|Pid|Threads|VmRSS|VmSize|VmPeak|VmSwap|Uid|Gid|voluntary_ctxt_switches|nonvoluntary_ctxt_switches):'
printf '__START__\n'; awk '{line=$0; sub(/^.*\) /,"",line); split(line,fields," "); print fields[20]}' /proc/$p/stat 2>/dev/null
printf '__IO__\n'; cat /proc/$p/io 2>/dev/null
printf '__FDS__\n'; ls /proc/$p/fd 2>/dev/null | wc -l
printf '__LIMITS__\n'; cat /proc/$p/limits 2>/dev/null | grep -E '^(Max open files|Max processes)'
printf '__CGROUP__\n'; head -n 1 /proc/$p/cgroup 2>/dev/null | awk -F: '{print $3}'
printf '__SOCKETS__\n'; ls -l /proc/$p/fd 2>/dev/null | grep -c socket
printf '__CONNECTIONS__\n'; if command -v ss >/dev/null 2>&1; then ss -tunap 2>/dev/null | grep -F "pid=$p," | awk '{print $1, $5, $6}'; fi
printf '__THREADS__\n'; for task in /proc/$p/task/*; do [ -d "$task" ] || continue; printf 'TID %%s ' "${task##*/}"; awk '/^(Name|State):/{printf "%%s ",$0} END{printf "\n"}' "$task/status" 2>/dev/null; done | head -n 256
printf '__FILES__\n'; for fd in /proc/$p/fd/*; do [ -L "$fd" ] || continue; target=$(readlink "$fd" 2>/dev/null) || continue; printf '%%s -> %%s\n' "${fd##*/}" "$target"; done | head -n 256
printf '__END__\n'; true`, pid)
}

// detailSections 是进程详情输出的全部合法段标记。用白名单而不是「以 __ 开头
// 结尾」判断，避免环境变量值恰好形如 __X__ 时被误当作段分隔符。
var detailSections = map[string]string{
	"__EXE__": "__EXE__", "__CWD__": "__CWD__", "__ROOT__": "__ROOT__",
	"__CMDLINE__": "__CMDLINE__", "__ENVIRON__": "__ENVIRON__", "__STATUS__": "__STATUS__",
	"__ENVCHECK__": "__ENVCHECK__", "__EUID__": "__EUID__",
	"__START__": "__START__", "__IO__": "__IO__", "__FDS__": "__FDS__",
	"__LIMITS__": "__LIMITS__", "__CGROUP__": "__CGROUP__", "__SOCKETS__": "__SOCKETS__",
	"__CONNECTIONS__": "__CONNECTIONS__", "__THREADS__": "__THREADS__", "__FILES__": "__FILES__",
	"__END__": "__END__",
}

func parseProcessDetail(pid int, raw string) map[string]any {
	sections := map[string][]string{}
	section := ""
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSuffix(line, "\r")
		// 只把「完全符合 __NAME__ 且是已知段名」的行当作分隔标记。否则环境变量
		// 里形如 __FOO__ 的值（或 bash 的 __bp_ 前缀函数变量）会被误判成新段，
		// 导致 __ENVIRON__ 数据被截断成空。
		if key, ok := detailSections[strings.TrimSpace(line)]; ok {
			section = key
			continue
		}
		if section != "" {
			sections[section] = append(sections[section], line)
		}
	}
	join := func(key string) string { return strings.TrimSpace(strings.Join(sections[key], "\n")) }
	env := []map[string]string{}
	for _, line := range sections["__ENVIRON__"] {
		if line == "" {
			continue
		}
		if index := strings.Index(line, "="); index > 0 {
			env = append(env, map[string]string{"key": line[:index], "value": line[index+1:]})
		}
	}
	status := map[string]string{}
	for _, line := range sections["__STATUS__"] {
		if index := strings.Index(line, ":"); index > 0 {
			status[strings.TrimSpace(line[:index])] = strings.TrimSpace(line[index+1:])
		}
	}
	io := map[string]string{}
	for _, line := range sections["__IO__"] {
		if fields := strings.Fields(line); len(fields) == 2 {
			io[strings.TrimSuffix(fields[0], ":")] = fields[1]
		}
	}
	connections := []string{}
	for _, line := range sections["__CONNECTIONS__"] {
		if strings.TrimSpace(line) != "" {
			connections = append(connections, strings.Join(strings.Fields(line), " "))
		}
	}
	threads := []string{}
	for _, line := range sections["__THREADS__"] {
		if value := strings.TrimSpace(line); value != "" {
			threads = append(threads, value)
		}
	}
	files := []string{}
	for _, line := range sections["__FILES__"] {
		if value := strings.TrimSpace(line); value != "" {
			files = append(files, value)
		}
	}
	limits := []string{}
	for _, line := range sections["__LIMITS__"] {
		if strings.TrimSpace(line) != "" {
			limits = append(limits, strings.Join(strings.Fields(line), " "))
		}
	}
	return map[string]any{
		"pid": pid, "exe": join("__EXE__"), "cwd": join("__CWD__"), "root": join("__ROOT__"),
		"cmdline": join("__CMDLINE__"), "environ": env, "status": status, "io": io,
		"fd_count": strings.TrimSpace(join("__FDS__")), "socket_count": strings.TrimSpace(join("__SOCKETS__")),
		"limits": limits, "cgroup": join("__CGROUP__"), "connections": connections,
		"threads": threads, "files": files,
		"starttime":   strings.TrimSpace(join("__START__")),
		"env_check":   strings.TrimSpace(join("__ENVCHECK__")),
		"remote_user": strings.Join(strings.Fields(join("__EUID__")), " · "),
	}
}

func (a *App) getProcessDetail(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	pid, err := positiveInt(r.PathValue("pid"))
	if err != nil {
		apiError(w, 400, "PID_INVALID", "进程号无效")
		return
	}
	raw, err := a.runHostCommandContext(r.Context(), h, processDetailCommand(pid))
	if err != nil {
		apiError(w, 502, "PROCESS_DETAIL_FAILED", "读取进程详情失败: "+err.Error())
		return
	}
	jsonOut(w, 200, parseProcessDetail(pid, raw))
}

func (a *App) getProcesses(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	raw, err := a.runHostCommandContext(r.Context(), h, processListCommand)
	if err != nil {
		// 一次性请求失败时优先返回上一次的好快照。
		if cached, ok := a.cachedProcesses(h.ID); ok {
			jsonOut(w, 200, cached)
			return
		}
		apiError(w, 502, "PROCESS_FAILED", "读取进程失败: "+err.Error())
		return
	}
	jsonOut(w, 200, a.computeProcesses(h.ID, raw))
}

func (a *App) signalProcess(w http.ResponseWriter, r *http.Request, u user) {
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
		Signal    string `json:"signal"`
		Starttime string `json:"starttime"`
	}
	if !decodeBody(w, r, &input) {
		return
	}
	allowed := map[string]bool{"TERM": true, "KILL": true, "INT": true, "HUP": true, "STOP": true, "CONT": true}
	input.Signal = strings.ToUpper(input.Signal)
	if !allowed[input.Signal] {
		apiError(w, 400, "SIGNAL_INVALID", "不支持该信号")
		return
	}
	command := processGuardWithIdentity(h, pid, input.Starttime) + fmt.Sprintf("kill -%s %d", input.Signal, pid)
	_, err = a.runHostCommand(h, command)
	a.auditUser(u, h.ID, "process.signal", fmt.Sprintf("PID %d SIG%s", pid, input.Signal), err == nil)
	if err != nil {
		apiError(w, 502, "SIGNAL_FAILED", "发送信号失败: "+err.Error())
		return
	}
	jsonOut(w, 200, map[string]bool{"ok": true})
}

func cleanRemotePath(input string) (string, bool) {
	if input == "" || !strings.HasPrefix(input, "/") || strings.ContainsRune(input, 0) {
		return "", false
	}
	return path.Clean(input), true
}

func (a *App) listFiles(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	dir, ok := cleanRemotePath(r.URL.Query().Get("path"))
	if !ok {
		apiError(w, 400, "PATH_INVALID", "请选择绝对路径")
		return
	}
	client, done, err := a.sftpClient(h)
	if err != nil {
		apiError(w, 502, "SFTP_FAILED", err.Error())
		return
	}
	defer done()
	files, err := client.ReadDir(dir)
	if err != nil {
		apiError(w, 502, "SFTP_FAILED", err.Error())
		return
	}
	items := []map[string]any{}
	for _, file := range files {
		item := map[string]any{"name": file.Name(), "path": path.Join(dir, file.Name()), "directory": file.IsDir(), "size": file.Size(), "mode": file.Mode().String(), "mode_octal": fmt.Sprintf("%04o", file.Mode().Perm()), "modified": file.ModTime().Unix()}
		if file.Mode()&os.ModeSymlink != 0 {
			item["symlink"] = true
			if target, err := client.ReadLink(path.Join(dir, file.Name())); err == nil {
				item["target"] = target
			}
			if target, err := client.Stat(path.Join(dir, file.Name())); err == nil {
				item["directory"] = target.IsDir()
			} else {
				item["broken"] = true
			}
		}
		if stat, ok := file.Sys().(*sftp.FileStat); ok {
			item["uid"], item["gid"] = stat.UID, stat.GID
		}
		items = append(items, item)
	}
	jsonOut(w, 200, map[string]any{"path": dir, "items": items})
}

func (a *App) downloadFile(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	remote, ok := cleanRemotePath(r.URL.Query().Get("path"))
	if !ok {
		apiError(w, 400, "PATH_INVALID", "路径无效")
		return
	}
	client, done, err := a.sftpClient(h)
	if err != nil {
		apiError(w, 502, "SFTP_FAILED", err.Error())
		return
	}
	defer done()
	info, err := client.Stat(remote)
	if err != nil || info.IsDir() {
		apiError(w, 400, "DOWNLOAD_INVALID", "只能下载普通文件")
		return
	}
	file, err := client.Open(remote)
	if err != nil {
		apiError(w, 502, "SFTP_FAILED", err.Error())
		return
	}
	defer file.Close()
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", path.Base(remote)))
	http.ServeContent(w, r, path.Base(remote), info.ModTime(), file)
	a.auditUser(u, h.ID, "file.download", remote, err == nil)
}

func (a *App) uploadFile(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	remote, ok := cleanRemotePath(r.URL.Query().Get("path"))
	if !ok {
		apiError(w, 400, "PATH_INVALID", "路径无效")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 50<<20)
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		apiError(w, 400, "UPLOAD_INVALID", "上传内容无效或超过 50 MB")
		return
	}
	source, _, err := r.FormFile("file")
	if err != nil {
		apiError(w, 400, "UPLOAD_INVALID", "缺少文件")
		return
	}
	defer source.Close()
	client, done, err := a.sftpClient(h)
	if err != nil {
		apiError(w, 502, "SFTP_FAILED", err.Error())
		return
	}
	defer done()
	if r.URL.Query().Get("overwrite") != "1" {
		if _, err := client.Lstat(remote); err == nil {
			apiError(w, 409, "FILE_EXISTS", "同名文件已存在，请确认是否覆盖")
			return
		} else if !os.IsNotExist(err) {
			apiError(w, 502, "SFTP_FAILED", err.Error())
			return
		}
	}
	dest, err := client.OpenFile(remote, os.O_WRONLY|os.O_CREATE|os.O_TRUNC)
	if err != nil {
		apiError(w, 502, "SFTP_FAILED", err.Error())
		return
	}
	_, err = io.Copy(dest, source)
	closeErr := dest.Close()
	if err == nil {
		err = closeErr
	}
	a.auditUser(u, h.ID, "file.upload", remote, err == nil)
	if err != nil {
		apiError(w, 502, "UPLOAD_FAILED", err.Error())
		return
	}
	jsonOut(w, 201, map[string]bool{"ok": true})
}

func (a *App) mkdir(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	var input struct {
		Path string `json:"path"`
	}
	if !decodeBody(w, r, &input) {
		return
	}
	remote, ok := cleanRemotePath(input.Path)
	if !ok {
		apiError(w, 400, "PATH_INVALID", "路径无效")
		return
	}
	client, done, err := a.sftpClient(h)
	if err != nil {
		apiError(w, 502, "SFTP_FAILED", err.Error())
		return
	}
	defer done()
	err = client.Mkdir(remote)
	a.auditUser(u, h.ID, "file.mkdir", remote, err == nil)
	if err != nil {
		apiError(w, 502, "SFTP_FAILED", err.Error())
		return
	}
	jsonOut(w, 201, map[string]bool{"ok": true})
}

func (a *App) removeFile(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	remote, ok := cleanRemotePath(r.URL.Query().Get("path"))
	if !ok || remote == "/" {
		apiError(w, 400, "PATH_INVALID", "不能删除该路径")
		return
	}
	client, done, err := a.sftpClient(h)
	if err != nil {
		apiError(w, 502, "SFTP_FAILED", err.Error())
		return
	}
	defer done()
	count := 0
	err = removeRemotePath(r.Context(), client, remote, r.URL.Query().Get("recursive") == "1", 0, &count)
	a.auditUser(u, h.ID, "file.delete", remote, err == nil)
	if err != nil {
		apiError(w, 502, "SFTP_FAILED", err.Error())
		return
	}
	w.WriteHeader(204)
}

func removeRemotePath(ctx context.Context, client *sftp.Client, remote string, recursive bool, depth int, count *int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if remote == "/" || depth > 32 || *count >= 10000 {
		return fmt.Errorf("删除范围过大或路径无效")
	}
	*count++
	info, err := client.Lstat(remote)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return client.Remove(remote)
	}
	if recursive {
		entries, err := client.ReadDir(remote)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if err := removeRemotePath(ctx, client, path.Join(remote, entry.Name()), true, depth+1, count); err != nil {
				return err
			}
		}
	}
	return client.RemoveDirectory(remote)
}

func (a *App) batchDeleteFiles(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	var input struct {
		Paths []string `json:"paths"`
	}
	if !decodeBody(w, r, &input) {
		return
	}
	if len(input.Paths) == 0 || len(input.Paths) > 100 {
		apiError(w, 400, "PATH_INVALID", "每次请选择 1 到 100 个文件或目录")
		return
	}
	for _, raw := range input.Paths {
		remote, valid := cleanRemotePath(raw)
		if !valid || remote == "/" || remote != raw {
			apiError(w, 400, "PATH_INVALID", "包含无效的删除路径")
			return
		}
	}
	client, done, err := a.sftpClient(h)
	if err != nil {
		apiError(w, 502, "SFTP_FAILED", err.Error())
		return
	}
	defer done()
	deleted := []string{}
	failures := map[string]string{}
	count := 0
	for _, remote := range input.Paths {
		err := removeRemotePath(r.Context(), client, remote, true, 0, &count)
		a.auditUser(u, h.ID, "file.delete", remote, err == nil)
		if err != nil {
			failures[remote] = err.Error()
		} else {
			deleted = append(deleted, remote)
		}
		if r.Context().Err() != nil {
			break
		}
	}
	jsonOut(w, 200, map[string]any{"deleted": deleted, "errors": failures})
}

func validFileName(name string) bool {
	return name != "" && name != "." && name != ".." && len(name) <= 255 && !strings.ContainsAny(name, "/\x00")
}

func (a *App) renameFile(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	var input struct {
		Path string `json:"path"`
		Name string `json:"name"`
	}
	if !decodeBody(w, r, &input) {
		return
	}
	oldPath, ok := cleanRemotePath(input.Path)
	if !ok || oldPath == "/" || !validFileName(input.Name) {
		apiError(w, 400, "PATH_INVALID", "文件路径或新名称无效")
		return
	}
	newPath := path.Join(path.Dir(oldPath), input.Name)
	if oldPath == newPath {
		jsonOut(w, 200, map[string]string{"path": oldPath})
		return
	}
	client, done, err := a.sftpClient(h)
	if err != nil {
		apiError(w, 502, "SFTP_FAILED", err.Error())
		return
	}
	defer done()
	if _, err = client.Lstat(newPath); err == nil {
		apiError(w, 409, "FILE_EXISTS", "目标名称已存在")
		return
	} else if !os.IsNotExist(err) {
		apiError(w, 502, "SFTP_FAILED", err.Error())
		return
	}
	err = client.Rename(oldPath, newPath)
	a.auditUser(u, h.ID, "file.rename", oldPath+" -> "+newPath, err == nil)
	if err != nil {
		apiError(w, 502, "SFTP_FAILED", err.Error())
		return
	}
	jsonOut(w, 200, map[string]string{"path": newPath})
}

func (a *App) moveFiles(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	var input struct {
		Paths       []string `json:"paths"`
		Destination string   `json:"destination"`
	}
	if !decodeBody(w, r, &input) {
		return
	}
	destination, valid := cleanRemotePath(input.Destination)
	if !valid || destination != input.Destination || len(input.Paths) == 0 || len(input.Paths) > 100 {
		apiError(w, 400, "PATH_INVALID", "请选择有效的目标目录和 1 到 100 个文件")
		return
	}
	client, done, err := a.sftpClient(h)
	if err != nil {
		apiError(w, 502, "SFTP_FAILED", err.Error())
		return
	}
	defer done()
	info, err := client.Stat(destination)
	if err != nil || !info.IsDir() {
		apiError(w, 400, "DESTINATION_INVALID", "目标目录不存在或无法访问")
		return
	}
	type move struct{ from, to string }
	moves := make([]move, 0, len(input.Paths))
	sources := make(map[string]bool, len(input.Paths))
	targets := make(map[string]bool, len(input.Paths))
	for _, raw := range input.Paths {
		from, valid := cleanRemotePath(raw)
		if !valid || from != raw || from == "/" || sources[from] {
			apiError(w, 400, "PATH_INVALID", "包含无效或重复的源路径")
			return
		}
		sources[from] = true
		to := path.Join(destination, path.Base(from))
		if targets[to] {
			apiError(w, 409, "FILE_EXISTS", "多个文件在目标目录中同名")
			return
		}
		targets[to] = true
		moves = append(moves, move{from, to})
	}
	for _, item := range moves {
		info, err := client.Lstat(item.from)
		if err != nil {
			apiError(w, 404, "SOURCE_NOT_FOUND", "源文件不存在: "+item.from)
			return
		}
		if info.IsDir() && strings.HasPrefix(destination+"/", item.from+"/") && destination != path.Dir(item.from) {
			apiError(w, 400, "PATH_INVALID", "不能将目录移动到自身或子目录")
			return
		}
		for source := range sources {
			if source != item.from && strings.HasPrefix(source, item.from+"/") {
				apiError(w, 400, "PATH_INVALID", "不能同时剪切目录及其内部文件")
				return
			}
		}
		if item.from != item.to {
			if _, err := client.Lstat(item.to); err == nil {
				apiError(w, 409, "FILE_EXISTS", "目标已存在: "+item.to)
				return
			} else if !os.IsNotExist(err) {
				apiError(w, 502, "SFTP_FAILED", err.Error())
				return
			}
		}
	}
	moved := make([]string, 0, len(moves))
	failures := map[string]string{}
	for _, item := range moves {
		if err := r.Context().Err(); err != nil {
			failures[item.from] = err.Error()
			break
		}
		if item.from != item.to {
			err = client.Rename(item.from, item.to)
			if err != nil {
				failures[item.from] = err.Error()
				a.auditUser(u, h.ID, "file.move", item.from+" -> "+item.to, false)
				continue
			}
		}
		moved = append(moved, item.from)
		a.auditUser(u, h.ID, "file.move", item.from+" -> "+item.to, true)
	}
	jsonOut(w, 200, map[string]any{"moved": moved, "errors": failures})
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

func copyRemotePath(ctx context.Context, client *sftp.Client, source, destination string, depth int, count *int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if depth > 32 || *count >= 10000 {
		return fmt.Errorf("复制范围过大或路径无效")
	}
	info, err := client.Lstat(source)
	if err != nil {
		return err
	}
	*count++
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := client.ReadLink(source)
		if err != nil {
			return err
		}
		return client.Symlink(target, destination)
	}
	if info.IsDir() {
		if err := client.Mkdir(destination); err != nil {
			return err
		}
		entries, err := client.ReadDir(source)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if err := copyRemotePath(ctx, client, path.Join(source, entry.Name()), path.Join(destination, entry.Name()), depth+1, count); err != nil {
				return err
			}
		}
		return client.Chmod(destination, info.Mode().Perm())
	}
	in, err := client.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := client.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	return client.Chmod(destination, info.Mode().Perm())
}

func (a *App) copyFiles(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	var input struct {
		Paths       []string `json:"paths"`
		Destination string   `json:"destination"`
	}
	if !decodeBody(w, r, &input) {
		return
	}
	destination, valid := cleanRemotePath(input.Destination)
	if !valid || destination != input.Destination || len(input.Paths) == 0 || len(input.Paths) > 100 {
		apiError(w, 400, "PATH_INVALID", "请选择有效的目标目录和 1 到 100 个文件")
		return
	}
	client, done, err := a.sftpClient(h)
	if err != nil {
		apiError(w, 502, "SFTP_FAILED", err.Error())
		return
	}
	defer done()
	info, err := client.Stat(destination)
	if err != nil || !info.IsDir() {
		apiError(w, 400, "DESTINATION_INVALID", "目标目录不存在或无法访问")
		return
	}
	type copyItem struct{ source, target string }
	items := make([]copyItem, 0, len(input.Paths))
	seen := make(map[string]bool, len(input.Paths))
	for _, raw := range input.Paths {
		source, valid := cleanRemotePath(raw)
		if !valid || source != raw || source == "/" || seen[source] {
			apiError(w, 400, "PATH_INVALID", "包含无效或重复的源路径")
			return
		}
		seen[source] = true
		target := path.Join(destination, path.Base(source))
		if source == target || strings.HasPrefix(destination+"/", source+"/") {
			apiError(w, 400, "PATH_INVALID", "不能将文件复制到自身或子目录")
			return
		}
		if _, err := client.Lstat(target); err == nil {
			apiError(w, 409, "FILE_EXISTS", "目标已存在: "+target)
			return
		} else if !os.IsNotExist(err) {
			apiError(w, 502, "SFTP_FAILED", err.Error())
			return
		}
		items = append(items, copyItem{source, target})
	}
	copied := make([]string, 0, len(items))
	targets := make([]string, 0, len(items))
	for _, item := range items {
		count := 0
		temporary := path.Join(destination, ".webterm-copy-"+uuid.NewString())
		copyErr := copyRemotePath(r.Context(), client, item.source, temporary, 0, &count)
		if copyErr == nil {
			copyErr = client.Rename(temporary, item.target)
		}
		if copyErr != nil {
			cleanupCount := 0
			_ = removeRemotePath(context.Background(), client, temporary, true, 0, &cleanupCount)
			a.auditUser(u, h.ID, "file.copy", item.source+" -> "+item.target, false)
			apiError(w, 502, "COPY_FAILED", copyErr.Error())
			return
		}
		copied = append(copied, item.source)
		targets = append(targets, item.target)
		a.auditUser(u, h.ID, "file.copy", item.source+" -> "+item.target, true)
	}
	jsonOut(w, 200, map[string]any{"copied": copied, "targets": targets, "errors": map[string]string{}})
}

func parseFileMode(raw string) (os.FileMode, error) {
	value := strings.TrimSpace(raw)
	value = strings.TrimPrefix(value, "0o")
	value = strings.TrimPrefix(value, "0O")
	if value == "" || len(value) > 4 {
		return 0, fmt.Errorf("权限格式无效")
	}
	number, err := strconv.ParseUint(value, 8, 32)
	if err != nil || number > 07777 {
		return 0, fmt.Errorf("权限必须是 0000 到 7777")
	}
	return os.FileMode(number), nil
}

func (a *App) chmodFiles(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	var input struct {
		Paths []string `json:"paths"`
		Path  string   `json:"path"`
		Mode  string   `json:"mode"`
	}
	if !decodeBody(w, r, &input) {
		return
	}
	if input.Path != "" {
		input.Paths = append(input.Paths, input.Path)
	}
	mode, err := parseFileMode(input.Mode)
	if err != nil || len(input.Paths) == 0 || len(input.Paths) > 100 {
		apiError(w, 400, "MODE_INVALID", "请输入有效权限和文件路径")
		return
	}
	client, done, err := a.sftpClient(h)
	if err != nil {
		apiError(w, 502, "SFTP_FAILED", err.Error())
		return
	}
	defer done()
	changed := []string{}
	failures := map[string]string{}
	for _, raw := range input.Paths {
		remote, valid := cleanRemotePath(raw)
		if !valid || remote != raw || remote == "/" {
			failures[raw] = "路径无效"
			continue
		}
		if err := client.Chmod(remote, mode); err != nil {
			failures[remote] = err.Error()
			a.auditUser(u, h.ID, "file.chmod", remote, false)
			continue
		}
		changed = append(changed, remote)
		a.auditUser(u, h.ID, "file.chmod", fmt.Sprintf("%s %04o", remote, uint32(mode)), true)
	}
	jsonOut(w, 200, map[string]any{"changed": changed, "errors": failures, "mode": fmt.Sprintf("%04o", uint32(mode))})
}

func (a *App) chownFile(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	var input struct {
		Path string `json:"path"`
		UID  int    `json:"uid"`
		GID  int    `json:"gid"`
	}
	if !decodeBody(w, r, &input) {
		return
	}
	remote, valid := cleanRemotePath(input.Path)
	if !valid || remote == "/" || input.UID < 0 || input.GID < 0 {
		apiError(w, 400, "OWNER_INVALID", "属主或路径无效")
		return
	}
	client, done, err := a.sftpClient(h)
	if err != nil {
		apiError(w, 502, "SFTP_FAILED", err.Error())
		return
	}
	defer done()
	err = client.Chown(remote, input.UID, input.GID)
	a.auditUser(u, h.ID, "file.chown", fmt.Sprintf("%s %d:%d", remote, input.UID, input.GID), err == nil)
	if err != nil {
		apiError(w, 502, "CHOWN_FAILED", err.Error())
		return
	}
	jsonOut(w, 200, map[string]any{"ok": true, "path": remote, "uid": input.UID, "gid": input.GID})
}

func archiveExtension(format string) string {
	switch format {
	case "tar":
		return ".tar"
	case "zip":
		return ".zip"
	default:
		return ".tar.gz"
	}
}

func (a *App) compressFiles(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	var input struct {
		Paths       []string `json:"paths"`
		Destination string   `json:"destination"`
		Format      string   `json:"format"`
	}
	if !decodeBody(w, r, &input) {
		return
	}
	format := strings.ToLower(strings.TrimSpace(input.Format))
	if format == "" {
		format = "tar.gz"
	}
	if format != "tar.gz" && format != "tar" && format != "zip" {
		apiError(w, 400, "ARCHIVE_INVALID", "仅支持 tar.gz、tar 或 zip")
		return
	}
	if len(input.Paths) == 0 || len(input.Paths) > 100 {
		apiError(w, 400, "PATH_INVALID", "请选择 1 到 100 个文件或目录")
		return
	}
	paths := make([]string, 0, len(input.Paths))
	for _, raw := range input.Paths {
		remote, valid := cleanRemotePath(raw)
		if !valid || remote != raw || remote == "/" {
			apiError(w, 400, "PATH_INVALID", "包含无效的源路径")
			return
		}
		paths = append(paths, remote)
	}
	destination := strings.TrimSpace(input.Destination)
	if destination == "" {
		destination = path.Join(path.Dir(paths[0]), strings.TrimSuffix(path.Base(paths[0]), path.Ext(paths[0]))+archiveExtension(format))
	}
	destination, valid := cleanRemotePath(destination)
	if !valid || destination == "/" {
		apiError(w, 400, "PATH_INVALID", "压缩包路径无效")
		return
	}
	for _, source := range paths {
		if destination == source || strings.HasPrefix(destination+"/", source+"/") {
			apiError(w, 400, "PATH_INVALID", "压缩包不能放在源目录内部")
			return
		}
	}
	client, done, err := a.sftpClient(h)
	if err != nil {
		apiError(w, 502, "SFTP_FAILED", err.Error())
		return
	}
	defer done()
	if _, err := client.Lstat(destination); err == nil {
		apiError(w, 409, "FILE_EXISTS", "压缩包已存在")
		return
	} else if !os.IsNotExist(err) {
		apiError(w, 502, "SFTP_FAILED", err.Error())
		return
	}
	quoted := make([]string, 0, len(paths))
	for _, source := range paths {
		quoted = append(quoted, shellQuote(source))
	}
	command := ""
	switch format {
	case "zip":
		command = "zip -rq -- " + shellQuote(destination) + " " + strings.Join(quoted, " ")
	case "tar":
		command = "tar -cf " + shellQuote(destination) + " -- " + strings.Join(quoted, " ")
	default:
		command = "tar -czf " + shellQuote(destination) + " -- " + strings.Join(quoted, " ")
	}
	if _, err := a.runHostCommand(h, command); err != nil {
		a.auditUser(u, h.ID, "file.compress", destination, false)
		apiError(w, 502, "ARCHIVE_FAILED", err.Error())
		return
	}
	a.auditUser(u, h.ID, "file.compress", destination, true)
	jsonOut(w, 201, map[string]any{"path": destination, "format": format})
}

func archiveFormat(remote string) string {
	name := strings.ToLower(remote)
	switch {
	case strings.HasSuffix(name, ".tar.gz"), strings.HasSuffix(name, ".tgz"):
		return "tar.gz"
	case strings.HasSuffix(name, ".tar"):
		return "tar"
	case strings.HasSuffix(name, ".zip"):
		return "zip"
	case strings.HasSuffix(name, ".gz"):
		return "gz"
	default:
		return ""
	}
}

// archiveSafetyCommand validates member names and rejects links before an
// archive is extracted. The temporary listing lets us preserve the exit code
// from unzip/tar instead of hiding it behind a pipeline.
func archiveSafetyCommand(format, archive string) string {
	archiveArg := shellQuote(archive)
	pathCheck := `awk '{ name=$0; gsub(/\\/, "/", name); if (name ~ /^\// || name ~ /^[A-Za-z]:\// || name ~ /(^|\/)\.\.(\/|$)/) bad=1 } END { exit bad }'`
	linkCheck := `awk '$1 ~ /^[lh]/ { bad=1 } END { exit bad }'`
	var listCommand, modeCommand string
	switch format {
	case "zip":
		listCommand = "unzip -Z1 -- " + archiveArg
		modeCommand = "unzip -Z -l -- " + archiveArg
	default:
		listCommand = "tar -tf " + archiveArg
		modeCommand = "tar -tvf " + archiveArg
	}
	return "set -e; __webterm_archive_tmp=$(mktemp); trap 'rm -f -- \"$__webterm_archive_tmp\"' EXIT; " + listCommand + " > \"$__webterm_archive_tmp\"; " + pathCheck + " \"$__webterm_archive_tmp\"; " + modeCommand + " > \"$__webterm_archive_tmp\"; " + linkCheck + " \"$__webterm_archive_tmp\""
}

func (a *App) extractFile(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	var input struct {
		Path        string `json:"path"`
		Destination string `json:"destination"`
	}
	if !decodeBody(w, r, &input) {
		return
	}
	archive, valid := cleanRemotePath(input.Path)
	if !valid || archive == "/" {
		apiError(w, 400, "PATH_INVALID", "压缩包路径无效")
		return
	}
	format := archiveFormat(archive)
	if format == "" {
		apiError(w, 400, "ARCHIVE_INVALID", "无法识别压缩包格式")
		return
	}
	destination := strings.TrimSpace(input.Destination)
	if destination == "" {
		name := path.Base(archive)
		for _, suffix := range []string{".tar.gz", ".tgz", ".zip", ".tar", ".gz"} {
			name = strings.TrimSuffix(name, suffix)
		}
		destination = path.Join(path.Dir(archive), name)
	}
	destination, valid = cleanRemotePath(destination)
	if !valid || destination == "/" || destination == archive {
		apiError(w, 400, "PATH_INVALID", "解压目录无效")
		return
	}
	if strings.HasPrefix(archive, destination+"/") {
		apiError(w, 400, "PATH_INVALID", "解压目录不能是压缩包所在目录的父级限制路径")
		return
	}
	command := archiveSafetyCommand(format, archive) + " && mkdir -p " + shellQuote(destination) + " && "
	switch format {
	case "zip":
		command += "unzip -oq " + shellQuote(archive) + " -d " + shellQuote(destination)
	case "tar":
		command += "tar -xf " + shellQuote(archive) + " -C " + shellQuote(destination) + " --no-same-owner --no-same-permissions"
	case "tar.gz":
		command += "tar -xzf " + shellQuote(archive) + " -C " + shellQuote(destination) + " --no-same-owner --no-same-permissions"
	default:
		command += "gzip -dk " + shellQuote(archive)
	}
	if _, err := a.runHostCommand(h, command); err != nil {
		a.auditUser(u, h.ID, "file.extract", archive, false)
		apiError(w, 502, "EXTRACT_FAILED", err.Error())
		return
	}
	a.auditUser(u, h.ID, "file.extract", archive+" -> "+destination, true)
	jsonOut(w, 201, map[string]any{"path": destination, "format": format})
}

func (a *App) searchFiles(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	root, valid := cleanRemotePath(r.URL.Query().Get("root"))
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	fileType := r.URL.Query().Get("type")
	if !valid || query == "" || len(query) > 120 || (fileType != "" && fileType != "f" && fileType != "d") {
		apiError(w, 400, "SEARCH_INVALID", "搜索路径、关键词或类型无效")
		return
	}
	namePattern := "*" + query + "*"
	typeArg := ""
	if fileType != "" {
		typeArg = " -type " + fileType
	}
	command := "find " + shellQuote(root) + " -maxdepth 8" + typeArg + " -iname " + shellQuote(namePattern) + " -print 2>/dev/null | head -n 500"
	raw, err := a.runHostCommand(h, command)
	if err != nil {
		apiError(w, 502, "SEARCH_FAILED", err.Error())
		return
	}
	client, done, clientErr := a.sftpClient(h)
	if clientErr != nil {
		apiError(w, 502, "SFTP_FAILED", clientErr.Error())
		return
	}
	defer done()
	items := []map[string]any{}
	for _, line := range strings.Split(raw, "\n") {
		remote := strings.TrimSpace(line)
		if remote == "" || !strings.HasPrefix(remote, "/") {
			continue
		}
		item := map[string]any{"name": path.Base(remote), "path": remote}
		if info, statErr := client.Lstat(remote); statErr == nil {
			item["directory"] = info.IsDir()
			item["size"] = info.Size()
			item["modified"] = info.ModTime().Unix()
		}
		items = append(items, item)
	}
	jsonOut(w, 200, map[string]any{"items": items, "root": root, "query": query})
}

func (a *App) sizeFile(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	remote, valid := cleanRemotePath(r.URL.Query().Get("path"))
	if !valid {
		apiError(w, 400, "PATH_INVALID", "路径无效")
		return
	}
	raw, err := a.runHostCommand(h, "du -sb -- "+shellQuote(remote)+" 2>/dev/null | awk '{print $1}'")
	if err != nil {
		apiError(w, 502, "SIZE_FAILED", err.Error())
		return
	}
	value, err := strconv.ParseUint(strings.TrimSpace(raw), 10, 64)
	if err != nil {
		apiError(w, 502, "SIZE_FAILED", "远端未返回目录大小")
		return
	}
	jsonOut(w, 200, map[string]any{"path": remote, "size": value})
}

func (a *App) createFile(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	var input struct {
		Path string `json:"path"`
	}
	if !decodeBody(w, r, &input) {
		return
	}
	remote, ok := cleanRemotePath(input.Path)
	if !ok || remote == "/" || !validFileName(path.Base(remote)) {
		apiError(w, 400, "PATH_INVALID", "文件路径无效")
		return
	}
	client, done, err := a.sftpClient(h)
	if err != nil {
		apiError(w, 502, "SFTP_FAILED", err.Error())
		return
	}
	defer done()
	file, err := client.OpenFile(remote, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
	if err == nil {
		err = file.Close()
	}
	a.auditUser(u, h.ID, "file.create", remote, err == nil)
	if err != nil {
		apiError(w, 502, "SFTP_FAILED", err.Error())
		return
	}
	jsonOut(w, 201, map[string]bool{"ok": true})
}

func (a *App) readTextFile(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	remote, ok := cleanRemotePath(r.URL.Query().Get("path"))
	if !ok || remote == "/" {
		apiError(w, 400, "PATH_INVALID", "文件路径无效")
		return
	}
	client, done, err := a.sftpClient(h)
	if err != nil {
		apiError(w, 502, "SFTP_FAILED", err.Error())
		return
	}
	defer done()
	info, err := client.Lstat(remote)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
		apiError(w, 400, "FILE_NOT_TEXT", "仅支持预览 1 MB 内的普通文本文件")
		return
	}
	file, err := client.Open(remote)
	if err != nil {
		apiError(w, 502, "SFTP_FAILED", err.Error())
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 1<<20+1))
	if err != nil || len(data) > 1<<20 || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		apiError(w, 400, "FILE_NOT_TEXT", "文件不是可预览的 UTF-8 文本")
		return
	}
	jsonOut(w, 200, map[string]any{"content": string(data), "modified": info.ModTime().Unix()})
}

func (a *App) writeTextFile(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	var input struct {
		Path     string `json:"path"`
		Content  string `json:"content"`
		Modified int64  `json:"modified"`
	}
	if !decodeBody(w, r, &input) {
		return
	}
	remote, ok := cleanRemotePath(input.Path)
	if !ok || remote == "/" || len(input.Content) > 1<<20 || !utf8.ValidString(input.Content) || strings.ContainsRune(input.Content, 0) {
		apiError(w, 400, "FILE_NOT_TEXT", "仅支持保存 1 MB 内的 UTF-8 文本")
		return
	}
	client, done, err := a.sftpClient(h)
	if err != nil {
		apiError(w, 502, "SFTP_FAILED", err.Error())
		return
	}
	defer done()
	info, err := client.Lstat(remote)
	if err != nil || !info.Mode().IsRegular() {
		apiError(w, 400, "FILE_NOT_TEXT", "只能编辑普通文件")
		return
	}
	if input.Modified != 0 && input.Modified != info.ModTime().Unix() {
		apiError(w, 409, "FILE_CHANGED", "文件已被其他操作修改，请重新打开")
		return
	}
	file, err := client.OpenFile(remote, os.O_WRONLY|os.O_TRUNC)
	if err == nil {
		_, err = io.WriteString(file, input.Content)
		closeErr := file.Close()
		if err == nil {
			err = closeErr
		}
	}
	a.auditUser(u, h.ID, "file.edit", remote, err == nil)
	if err != nil {
		apiError(w, 502, "SFTP_FAILED", err.Error())
		return
	}
	jsonOut(w, 200, map[string]bool{"ok": true})
}

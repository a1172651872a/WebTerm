package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var unitPattern = regexp.MustCompile(`^[A-Za-z0-9_.:@\\-]{1,220}\.(service|socket|timer|mount|target|path)$`)
var containerPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,128}$`)
var systemNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]{0,63}$`)

func remoteSections(raw string) map[string]string {
	sections := map[string]string{}
	current := "output"
	for _, line := range strings.Split(raw, "\n") {
		if strings.HasPrefix(line, "__WT_") && strings.HasSuffix(line, "__") {
			current = strings.TrimSuffix(strings.TrimPrefix(line, "__WT_"), "__")
			continue
		}
		sections[current] += line + "\n"
	}
	for key, value := range sections {
		sections[key] = strings.TrimSpace(value)
	}
	return sections
}

const servicesCommand = `export LC_ALL=C; command -v systemctl >/dev/null 2>&1 || { echo 'systemd unavailable' >&2; exit 127; }; printf '__WT_UNITS__\n'; systemctl list-units --all --type=service,socket,timer,mount --no-legend --no-pager --plain; printf '__WT_FILES__\n'; systemctl list-unit-files --type=service,socket,timer,mount --no-legend --no-pager; true`

func parseServices(raw string) []map[string]any {
	sections := remoteSections(raw)
	enabled := map[string]string{}
	for _, line := range strings.Split(sections["FILES"], "\n") {
		fields := strings.Fields(line)
		if len(fields) > 1 {
			enabled[fields[0]] = fields[1]
		}
	}
	items := []map[string]any{}
	seen := map[string]bool{}
	for _, line := range strings.Split(sections["UNITS"], "\n") {
		fields := strings.Fields(strings.TrimLeft(line, "● "))
		if len(fields) < 4 || !unitPattern.MatchString(fields[0]) {
			continue
		}
		name := fields[0]
		items = append(items, map[string]any{"unit": name, "load": fields[1], "active": fields[2], "sub": fields[3], "description": strings.Join(fields[4:], " "), "enabled": enabled[name]})
		seen[name] = true
	}
	for name, state := range enabled {
		if !seen[name] && unitPattern.MatchString(name) {
			items = append(items, map[string]any{"unit": name, "load": "not-loaded", "active": "inactive", "sub": "dead", "description": "", "enabled": state})
		}
	}
	return items
}
func (a *App) listServices(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	raw, err := a.runHostCommandContextLimit(r.Context(), h, servicesCommand, 4<<20)
	if err != nil {
		apiError(w, 502, "SERVICE_UNAVAILABLE", "目标机未使用 systemd 或当前用户无权限："+err.Error())
		return
	}
	items := parseServices(raw)
	jsonOut(w, 200, map[string]any{"items": items})
}
func (a *App) serviceDetail(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	unit := r.PathValue("unit")
	if !unitPattern.MatchString(unit) {
		apiError(w, 400, "UNIT_INVALID", "单元名称无效")
		return
	}
	raw, err := a.runHostCommandContext(r.Context(), h, "systemctl show --no-pager -- "+shellQuote(unit)+"; printf '__WT_DEPENDENCIES__\\n'; systemctl list-dependencies --plain --no-pager -- "+shellQuote(unit))
	if err != nil {
		apiError(w, 502, "SERVICE_FAILED", err.Error())
		return
	}
	sections := remoteSections(raw)
	properties := map[string]string{}
	for _, line := range strings.Split(sections["output"], "\n") {
		pair := strings.SplitN(line, "=", 2)
		if len(pair) == 2 {
			properties[pair[0]] = pair[1]
		}
	}
	jsonOut(w, 200, map[string]any{"properties": properties, "dependencies": sections["DEPENDENCIES"]})
}
func serviceActionCommand(unit, action string) (string, error) {
	if !unitPattern.MatchString(unit) {
		return "", fmt.Errorf("单元名称无效")
	}
	switch action {
	case "start", "stop", "restart", "reload", "enable", "disable", "reset-failed":
	default:
		return "", fmt.Errorf("服务动作无效")
	}
	return "systemctl " + action + " -- " + shellQuote(unit), nil
}
func (a *App) serviceAction(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	var input struct {
		Action  string `json:"action"`
		Enabled *bool  `json:"enabled"`
	}
	if !decodeBody(w, r, &input) {
		return
	}
	if input.Enabled != nil {
		input.Action = "disable"
		if *input.Enabled {
			input.Action = "enable"
		}
	}
	command, err := serviceActionCommand(r.PathValue("unit"), input.Action)
	if err != nil {
		apiError(w, 400, "ACTION_INVALID", err.Error())
		return
	}
	result, err := a.runInteractiveCommand(r.Context(), h, command)
	a.auditUser(u, h.ID, "service."+input.Action, r.PathValue("unit"), err == nil && result.ExitCode == 0)
	if err != nil {
		apiError(w, 502, "SERVICE_FAILED", err.Error())
		return
	}
	jsonOut(w, 200, result)
}

var knownLogPaths = []string{"/var/log/syslog", "/var/log/messages", "/var/log/auth.log", "/var/log/secure", "/var/log/nginx/access.log", "/var/log/nginx/error.log", "/var/log/mysql/error.log", "/var/log/redis/redis-server.log", "/var/log/docker.log"}

func (a *App) logSources(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	command := "if command -v journalctl >/dev/null 2>&1; then echo journal; fi; "
	for _, p := range knownLogPaths {
		command += "if test -r " + shellQuote(p) + "; then printf '%s\\n' " + shellQuote(p) + "; fi; "
	}
	raw, err := a.runHostCommandContext(r.Context(), h, command)
	if err != nil {
		apiError(w, 502, "LOG_FAILED", err.Error())
		return
	}
	items := []string{}
	for _, line := range strings.Split(raw, "\n") {
		if strings.TrimSpace(line) != "" {
			items = append(items, line)
		}
	}
	jsonOut(w, 200, map[string]any{"items": items})
}
func logCommand(q url.Values, follow bool) (string, error) {
	lines, _ := strconv.Atoi(q.Get("lines"))
	if lines < 1 {
		lines = 200
	}
	if lines > 5000 {
		lines = 5000
	}
	source := q.Get("source")
	if source == "" {
		source = "journal"
	}
	if source != "journal" {
		p, ok := cleanRemotePath(source)
		if !ok || p == "/" {
			return "", fmt.Errorf("日志路径无效")
		}
		flag := ""
		if follow {
			flag = " -F"
		}
		return "tail -n " + strconv.Itoa(lines) + flag + " -- " + shellQuote(p), nil
	}
	command := "journalctl --no-pager -o short-iso -n " + strconv.Itoa(lines)
	if follow {
		command += " -f"
	}
	if unit := q.Get("unit"); unit != "" {
		if !unitPattern.MatchString(unit) {
			return "", fmt.Errorf("单元名称无效")
		}
		command += " -u " + shellQuote(unit)
	}
	if priority := q.Get("priority"); priority != "" {
		n, err := strconv.Atoi(priority)
		if err != nil || n < 0 || n > 7 {
			return "", fmt.Errorf("日志优先级应为 0-7")
		}
		command += " -p " + strconv.Itoa(n)
	}
	for _, key := range []string{"since", "until"} {
		if value := q.Get(key); value != "" {
			if len(value) > 80 || strings.ContainsAny(value, "\x00\n\r") {
				return "", fmt.Errorf("时间范围无效")
			}
			command += " --" + key + " " + shellQuote(value)
		}
	}
	return command, nil
}
func (a *App) getLogs(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	command, err := logCommand(r.URL.Query(), false)
	if err != nil {
		apiError(w, 400, "LOG_INVALID", err.Error())
		return
	}
	result, err := a.runInteractiveCommand(r.Context(), h, command)
	if err != nil {
		apiError(w, 502, "LOG_FAILED", err.Error())
		return
	}
	if strings.HasSuffix(r.URL.Path, "/download") {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="webterm-logs.txt"`)
		fmt.Fprint(w, result.Stdout)
		return
	}
	jsonOut(w, 200, result)
}
func (a *App) streamLogs(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	command, err := logCommand(r.URL.Query(), true)
	if err != nil {
		apiError(w, 400, "LOG_INVALID", err.Error())
		return
	}
	a.streamRemoteOutput(w, r, h, command, "log")
}
func (a *App) streamRemoteOutput(w http.ResponseWriter, r *http.Request, h host, command, event string) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		apiError(w, 500, "STREAM_UNSUPPORTED", "不支持实时流")
		return
	}
	client, release, err := a.sshClientLeaseContext(r.Context(), h)
	if err != nil {
		apiError(w, 502, "SSH_FAILED", err.Error())
		return
	}
	defer release(true)
	s, err := client.NewSession()
	if err != nil {
		apiError(w, 502, "SSH_FAILED", err.Error())
		return
	}
	defer s.Close()
	stdout, err := s.StdoutPipe()
	if err != nil {
		apiError(w, 502, "SSH_FAILED", err.Error())
		return
	}
	// Merge at the remote shell. StdoutPipe does not set s.Stdout, so copying
	// that field to Stderr discards errors (including Docker stderr logs).
	if err = s.Start("{ " + command + "; } 2>&1"); err != nil {
		apiError(w, 502, "LOG_FAILED", err.Error())
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	fmt.Fprint(w, ": connected\n\n")
	flusher.Flush()
	stop := context.AfterFunc(r.Context(), func() { s.Close(); client.Close() })
	defer stop()
	lines := make(chan string, 128)
	done := make(chan error, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 4096), 256*1024)
		for scanner.Scan() {
			select {
			case lines <- scanner.Text():
			case <-r.Context().Done():
				return
			}
		}
		err := scanner.Err()
		if err == nil {
			err = s.Wait()
		}
		done <- err
		close(lines)
	}()
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case line, ok := <-lines:
			if !ok {
				err := <-done
				message := "日志流结束"
				if err != nil {
					message = err.Error()
				}
				_ = writeSSE(w, flusher, event+"-end", map[string]string{"message": message})
				return
			}
			if err := writeSSE(w, flusher, event, map[string]any{"line": line, "at": time.Now().UnixMilli()}); err != nil {
				return
			}
		case <-ticker.C:
			if _, err := fmt.Fprint(w, ": heartbeat\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

type diagnoseInput struct {
	Tool   string `json:"tool"`
	Target string `json:"target"`
	Port   int    `json:"port"`
	Count  int    `json:"count"`
}

func diagnoseCommand(input diagnoseInput) (string, error) {
	if input.Count < 1 {
		input.Count = 4
	}
	if input.Count > 20 {
		input.Count = 20
	}
	if len(input.Target) > 500 || strings.ContainsAny(input.Target, "\x00\r\n") {
		return "", fmt.Errorf("诊断目标无效")
	}
	if input.Tool == "curl" {
		parsed, err := url.Parse(input.Target)
		if err != nil || parsed.Hostname() == "" || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.User != nil {
			return "", fmt.Errorf("请输入 HTTP/HTTPS 地址")
		}
		return "curl --head --location --max-redirs 5 --connect-timeout 5 --max-time 20 --proto '=http,https' --proto-redir '=http,https' -- " + shellQuote(input.Target), nil
	}
	if !hostnamePattern.MatchString(input.Target) {
		return "", fmt.Errorf("请输入有效的域名或 IP 地址")
	}
	target := shellQuote(input.Target)
	switch input.Tool {
	case "ping":
		return "ping -c " + strconv.Itoa(input.Count) + " -W 2 -- " + target, nil
	case "traceroute":
		return "traceroute -m 15 -w 1 -- " + target, nil
	case "mtr":
		return "mtr --report --report-cycles " + strconv.Itoa(input.Count) + " -- " + target, nil
	case "dig":
		return "dig +time=3 +tries=1 " + target, nil
	case "port":
		if input.Port < 1 || input.Port > 65535 {
			return "", fmt.Errorf("端口范围应为 1-65535")
		}
		return "nc -vz -w 5 -- " + target + " " + strconv.Itoa(input.Port), nil
	default:
		return "", fmt.Errorf("不支持的诊断工具")
	}
}
func (a *App) diagnose(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	var input diagnoseInput
	if !decodeBody(w, r, &input) {
		return
	}
	command, err := diagnoseCommand(input)
	if err != nil {
		apiError(w, 400, "DIAGNOSE_INVALID", err.Error())
		return
	}
	result, err := a.runInteractiveCommand(r.Context(), h, command)
	a.auditUser(u, h.ID, "diagnose."+input.Tool, input.Target, err == nil && result.ExitCode == 0)
	if err != nil {
		apiError(w, 502, "DIAGNOSE_FAILED", err.Error())
		return
	}
	jsonOut(w, 200, result)
}

const dockerPrefix = `if command -v docker >/dev/null 2>&1; then engine=docker; elif command -v podman >/dev/null 2>&1; then engine=podman; else echo 'Docker/Podman unavailable' >&2; exit 127; fi; `

func (a *App) dockerList(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	command := dockerPrefix + `printf '__WT_ENGINE__\n%s\n' "$engine"; printf '__WT_CONTAINERS__\n'; "$engine" ps -a --format '{{json .}}'; printf '__WT_STATS__\n'; "$engine" stats --no-stream --format '{{json .}}'; printf '__WT_IMAGES__\n'; "$engine" images --format '{{json .}}'`
	raw, err := a.runHostCommandContextLimit(r.Context(), h, command, 4<<20)
	if err != nil {
		apiError(w, 502, "DOCKER_UNAVAILABLE", err.Error())
		return
	}
	sections := remoteSections(raw)
	result := map[string]any{"engine": sections["ENGINE"]}
	for _, key := range []string{"CONTAINERS", "STATS", "IMAGES"} {
		items := []map[string]any{}
		for _, line := range strings.Split(sections[key], "\n") {
			var item map[string]any
			if json.Unmarshal([]byte(line), &item) == nil {
				items = append(items, item)
			}
		}
		result[strings.ToLower(key)] = items
	}
	jsonOut(w, 200, result)
}
func (a *App) dockerAction(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	cid := r.PathValue("cid")
	if !containerPattern.MatchString(cid) {
		apiError(w, 400, "CONTAINER_INVALID", "容器名称无效")
		return
	}
	var input struct {
		Action string `json:"action"`
	}
	if !decodeBody(w, r, &input) {
		return
	}
	switch input.Action {
	case "start", "stop", "restart", "pause", "unpause":
	default:
		apiError(w, 400, "ACTION_INVALID", "容器动作无效")
		return
	}
	result, err := a.runInteractiveCommand(r.Context(), h, dockerPrefix+`"$engine" `+input.Action+" -- "+shellQuote(cid))
	a.auditUser(u, h.ID, "docker."+input.Action, cid, err == nil && result.ExitCode == 0)
	if err != nil {
		apiError(w, 502, "DOCKER_FAILED", err.Error())
		return
	}
	jsonOut(w, 200, result)
}
func (a *App) dockerLogs(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	cid := r.PathValue("cid")
	if !containerPattern.MatchString(cid) {
		apiError(w, 400, "CONTAINER_INVALID", "容器名称无效")
		return
	}
	a.streamRemoteOutput(w, r, h, dockerPrefix+`"$engine" logs --tail 200 --timestamps --follow -- `+shellQuote(cid), "log")
}

const hardwareCommand = `export LC_ALL=C; printf '__WT_GPU__\n'; if command -v nvidia-smi >/dev/null 2>&1; then nvidia-smi --query-gpu=name,temperature.gpu,utilization.gpu,memory.total,memory.used,power.draw --format=csv,noheader,nounits; fi; printf '__WT_SENSORS__\n'; sensors 2>/dev/null; printf '__WT_RAID__\n'; cat /proc/mdstat 2>/dev/null; printf '__WT_PCI__\n'; lspci 2>/dev/null; printf '__WT_USB__\n'; lsusb 2>/dev/null; printf '__WT_DMI__\n'; dmidecode --type system 2>/dev/null; printf '__WT_DISKS__\n'; lsblk -J -o NAME,TYPE,SIZE,FSTYPE,MOUNTPOINT,MODEL 2>/dev/null; printf '__WT_SMART__\n'; if command -v smartctl >/dev/null 2>&1; then for d in /dev/sd? /dev/nvme?n1; do test -b "$d" && smartctl -H -A "$d" 2>/dev/null; done; fi; printf '__WT_BATTERY__\n'; for p in /sys/class/power_supply/BAT*; do test -d "$p" && cat "$p/uevent" 2>/dev/null; done; true`
const securityCommand = `export LC_ALL=C; printf '__WT_WHO__\n'; who 2>/dev/null; printf '__WT_LAST__\n'; last -n 40 2>/dev/null; printf '__WT_FAILED__\n'; lastb -n 40 2>/dev/null; printf '__WT_SSH__\n'; if command -v sshd >/dev/null 2>&1; then sshd -T 2>/dev/null | grep -E '^(port|permitrootlogin|passwordauthentication|pubkeyauthentication|allowusers|allowgroups|x11forwarding) '; fi; printf '__WT_FIREWALL__\n'; if command -v firewall-cmd >/dev/null 2>&1; then firewall-cmd --list-all 2>/dev/null; elif command -v ufw >/dev/null 2>&1; then ufw status verbose 2>/dev/null; elif command -v nft >/dev/null 2>&1; then nft list ruleset 2>/dev/null; else iptables -S 2>/dev/null; fi; printf '__WT_SUDO__\n'; sudo -n -l 2>/dev/null; printf '__WT_PORTS__\n'; ss -lntup 2>/dev/null; true`
const systemInfoCommand = `export LC_ALL=C; printf '__WT_CPU__\n'; cat /proc/cpuinfo 2>/dev/null | head -n 60; printf '__WT_MEMORY__\n'; cat /proc/meminfo 2>/dev/null; printf '__WT_DISKS__\n'; df -PT 2>/dev/null; df -Pi 2>/dev/null; printf '__WT_NETWORK__\n'; ip -j address 2>/dev/null; printf '__WT_VIRT__\n'; systemd-detect-virt 2>/dev/null; printf '__WT_TIME__\n'; timedatectl 2>/dev/null; date -Iseconds; printf '__WT_USERS__\n'; getent passwd 2>/dev/null; printf '__WT_GROUPS__\n'; getent group 2>/dev/null; printf '__WT_HOSTS__\n'; cat /etc/hosts 2>/dev/null; printf '__WT_STARTUP__\n'; systemctl list-unit-files --state=enabled --no-legend --no-pager 2>/dev/null; true`

func (a *App) systemPanel(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	command := systemInfoCommand
	switch {
	case strings.HasSuffix(r.URL.Path, "/hardware"):
		command = hardwareCommand
	case strings.HasSuffix(r.URL.Path, "/security"):
		command = securityCommand
	}
	raw, err := a.runHostCommandContextLimit(r.Context(), h, command, 4<<20)
	if err != nil {
		apiError(w, 502, "SYSTEM_FAILED", err.Error())
		return
	}
	jsonOut(w, 200, map[string]any{"sections": remoteSections(raw), "at": time.Now().Unix(), "notice": "未显示的硬件或系统项可能未安装采集工具、当前主机不支持，或 SSH 用户权限不足"})
}
func (a *App) packages(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	command := `export LC_ALL=C; if command -v dpkg-query >/dev/null 2>&1; then dpkg-query -W -f='${binary:Package}\t${Version}\n'; elif command -v rpm >/dev/null 2>&1; then rpm -qa --qf '%{NAME}\t%{VERSION}-%{RELEASE}\n'; elif command -v apk >/dev/null 2>&1; then apk info -v; elif command -v pacman >/dev/null 2>&1; then pacman -Q; else echo 'No supported package manager' >&2; exit 127; fi`
	raw, err := a.runHostCommandContextLimit(r.Context(), h, command, 8<<20)
	if err != nil {
		apiError(w, 502, "PACKAGES_FAILED", err.Error())
		return
	}
	q := strings.ToLower(r.URL.Query().Get("q"))
	items := []map[string]string{}
	for _, line := range strings.Split(raw, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || q != "" && !strings.Contains(strings.ToLower(line), q) {
			continue
		}
		version := ""
		if len(fields) > 1 {
			version = fields[1]
		}
		items = append(items, map[string]string{"name": fields[0], "version": version})
	}
	jsonOut(w, 200, map[string]any{"items": items})
}

func validateCrontab(value string) error {
	if len(value) > 128*1024 || strings.ContainsRune(value, 0) {
		return fmt.Errorf("crontab 内容无效或过长")
	}
	for index, line := range strings.Split(value, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*\s*=`).MatchString(line) {
			continue
		}
		fields := strings.Fields(line)
		if strings.HasPrefix(line, "@") {
			if len(fields) < 2 || !strings.Contains(" @reboot @yearly @annually @monthly @weekly @daily @midnight @hourly ", " "+fields[0]+" ") {
				return fmt.Errorf("第 %d 行调度格式无效", index+1)
			}
			continue
		}
		if len(fields) < 6 {
			return fmt.Errorf("第 %d 行缺少五个时间字段或命令", index+1)
		}
		ranges := []int{59, 23, 31, 12, 7}
		for i, f := range fields[:5] {
			if !regexp.MustCompile(`^[0-9*/,-]+$`).MatchString(f) {
				return fmt.Errorf("第 %d 行时间字段无效", index+1)
			}
			for _, n := range regexp.MustCompile(`[0-9]+`).FindAllString(f, -1) {
				number, _ := strconv.Atoi(n)
				if number > ranges[i] {
					return fmt.Errorf("第 %d 行时间超出范围", index+1)
				}
			}
		}
	}
	return nil
}
func (a *App) crontab(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	if r.Method == http.MethodGet {
		result, err := a.runInteractiveCommand(r.Context(), h, "crontab -l")
		if err != nil {
			apiError(w, 502, "CRON_FAILED", err.Error())
			return
		}
		jsonOut(w, 200, map[string]any{"content": result.Stdout, "version": tokenHash(result.Stdout), "stderr": result.Stderr})
		return
	}
	var input struct {
		Content string `json:"content"`
		Version string `json:"version"`
	}
	if !decodeBody(w, r, &input) {
		return
	}
	if err := validateCrontab(input.Content); err != nil {
		apiError(w, 400, "CRON_INVALID", err.Error())
		return
	}
	current, err := a.runInteractiveCommand(r.Context(), h, "crontab -l")
	if err != nil {
		apiError(w, 502, "CRON_FAILED", err.Error())
		return
	}
	if input.Version == "" || tokenHash(current.Stdout) != input.Version {
		apiError(w, 409, "CONFLICT_VERSION", "crontab 已变化，请重新读取")
		return
	}
	result, err := a.runInteractiveCommand(r.Context(), h, "printf '%s\\n' "+shellQuote(input.Content)+" | crontab -")
	a.auditUser(u, h.ID, "crontab.save", "", err == nil && result.ExitCode == 0)
	if err != nil {
		apiError(w, 502, "CRON_FAILED", err.Error())
		return
	}
	jsonOut(w, 200, result)
}
func (a *App) systemManage(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	var input struct {
		Action     string   `json:"action"`
		Name       string   `json:"name"`
		Value      string   `json:"value"`
		Groups     []string `json:"groups"`
		RemoveHome bool     `json:"remove_home"`
	}
	if !decodeBody(w, r, &input) {
		return
	}
	command := ""
	stdin := ""
	switch input.Action {
	case "user-add", "user-lock", "user-unlock", "group-add", "user-delete", "group-delete", "user-password", "user-shell", "user-primary-group", "group-remove-user":
		if !systemNamePattern.MatchString(input.Name) || input.Name == "root" || input.Name == h.Username && input.Action != "group-add" {
			apiError(w, 400, "USER_INVALID", "用户或组名称无效")
			return
		}
		switch input.Action {
		case "user-add":
			command = "useradd --create-home -- " + shellQuote(input.Name)
		case "user-lock":
			command = "usermod --lock -- " + shellQuote(input.Name)
		case "user-unlock":
			command = "usermod --unlock -- " + shellQuote(input.Name)
		case "group-add":
			command = "groupadd -- " + shellQuote(input.Name)
		case "user-delete":
			flag := ""
			if input.RemoveHome {
				flag = " --remove"
			}
			command = "userdel" + flag + " -- " + shellQuote(input.Name)
		case "group-delete":
			command = "groupdel -- " + shellQuote(input.Name)
		case "user-password":
			if len(input.Value) < 10 || len(input.Value) > 200 || strings.ContainsAny(input.Value, "\r\n\x00") {
				apiError(w, 400, "PASSWORD_INVALID", "密码需为 10~200 字节且不能包含换行")
				return
			}
			command, stdin = "chpasswd", input.Name+":"+input.Value+"\n"
		case "user-shell":
			if !regexp.MustCompile(`^/[A-Za-z0-9_./+-]+$`).MatchString(input.Value) {
				apiError(w, 400, "SHELL_INVALID", "登录 shell 路径无效")
				return
			}
			command = "grep -Fx -- " + shellQuote(input.Value) + " /etc/shells >/dev/null || { echo 'Shell not listed in /etc/shells' >&2; exit 1; }; usermod --shell " + shellQuote(input.Value) + " -- " + shellQuote(input.Name)
		case "user-primary-group", "group-remove-user":
			if !systemNamePattern.MatchString(input.Value) {
				apiError(w, 400, "GROUP_INVALID", "组名无效")
				return
			}
			if input.Action == "user-primary-group" {
				command = "usermod --gid " + shellQuote(input.Value) + " -- " + shellQuote(input.Name)
			} else {
				command = "gpasswd --delete " + shellQuote(input.Name) + " -- " + shellQuote(input.Value)
			}
		}
	case "user-groups":
		if !systemNamePattern.MatchString(input.Name) || len(input.Groups) > 20 || len(input.Groups) == 0 {
			apiError(w, 400, "USER_INVALID", "用户或组名称无效")
			return
		}
		for _, group := range input.Groups {
			if !systemNamePattern.MatchString(group) {
				apiError(w, 400, "GROUP_INVALID", "组名称无效")
				return
			}
		}
		command = "usermod -a -G " + shellQuote(strings.Join(input.Groups, ",")) + " -- " + shellQuote(input.Name)
	case "timezone":
		if !regexp.MustCompile(`^[A-Za-z_+-]+(?:/[A-Za-z0-9_+-]+){0,3}$`).MatchString(input.Value) {
			apiError(w, 400, "TIMEZONE_INVALID", "时区无效")
			return
		}
		command = "timedatectl set-timezone " + shellQuote(input.Value)
	case "ntp":
		if input.Value != "true" && input.Value != "false" {
			apiError(w, 400, "VALUE_INVALID", "NTP 值无效")
			return
		}
		command = "timedatectl set-ntp " + input.Value
	default:
		apiError(w, 400, "ACTION_INVALID", "不支持的系统操作")
		return
	}
	result, err := a.runCommandWithInput(r.Context(), h, command, stdin, time.Minute)
	a.auditUser(u, h.ID, "system."+input.Action, input.Name, err == nil && result.ExitCode == 0)
	if err != nil {
		apiError(w, 502, "SYSTEM_FAILED", err.Error())
		return
	}
	jsonOut(w, 200, result)
}

func localProbe(ctx context.Context, address string) (int64, error) {
	start := time.Now()
	conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp", address)
	if err != nil {
		return 0, err
	}
	conn.Close()
	return time.Since(start).Milliseconds(), nil
}

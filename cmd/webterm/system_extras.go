package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/pkg/sftp"
)

var packageNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.+:_@-]{0,160}$`)

func packageCommand(action string, packages []string) (string, error) {
	if action != "install" && action != "remove" || len(packages) < 1 || len(packages) > 40 {
		return "", fmt.Errorf("请选择安装或卸载，并填写 1~40 个软件包名")
	}
	quoted := []string{}
	for _, name := range packages {
		if !packageNamePattern.MatchString(name) {
			return "", fmt.Errorf("软件包名无效：%s", name)
		}
		quoted = append(quoted, shellQuote(name))
	}
	apt, rpm, apk, pacman, zypper := "install", "install", "add", "-S", "install"
	if action == "remove" {
		apt, rpm, apk, pacman, zypper = "remove", "remove", "del", "-R", "remove"
	}
	args := strings.Join(quoted, " ")
	return `export LC_ALL=C DEBIAN_FRONTEND=noninteractive; if command -v apt-get >/dev/null 2>&1; then exec apt-get -y ` + apt + ` -- ` + args + `; elif command -v dnf >/dev/null 2>&1; then exec dnf -y ` + rpm + ` -- ` + args + `; elif command -v yum >/dev/null 2>&1; then exec yum -y ` + rpm + ` -- ` + args + `; elif command -v apk >/dev/null 2>&1; then exec apk ` + apk + ` -- ` + args + `; elif command -v pacman >/dev/null 2>&1; then exec pacman --noconfirm ` + pacman + ` -- ` + args + `; elif command -v zypper >/dev/null 2>&1; then exec zypper --non-interactive ` + zypper + ` -- ` + args + `; else echo 'No supported package manager' >&2; exit 127; fi`, nil
}

func (a *App) managePackages(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	var in struct {
		Action   string   `json:"action"`
		Packages []string `json:"packages"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	command, err := packageCommand(in.Action, in.Packages)
	if err != nil {
		apiError(w, 400, "PACKAGE_INVALID", err.Error())
		return
	}
	task, err := a.launchBatch(u, []host{h}, "packages."+in.Action, 300, 1, func(ctx context.Context, target host) (any, error) {
		if !a.currentPermission(u.ID, target.ID, "system.manage") {
			return nil, fmt.Errorf("系统管理权限已撤销")
		}
		result, err := a.runInteractiveCommandWithTimeout(ctx, target, command, 5*time.Minute)
		if err == nil && result.ExitCode != 0 {
			err = fmt.Errorf("软件包管理退出码 %d", result.ExitCode)
		}
		return result, err
	})
	if err != nil {
		apiError(w, 500, "TASK_FAILED", err.Error())
		return
	}
	a.auditUser(u, h.ID, "packages."+in.Action, strings.Join(in.Packages, ","), true)
	jsonOut(w, 202, map[string]any{"id": task.id, "status": "running"})
}

// Only these fixed paths can be edited through the system configuration API.
func systemConfigPath(name string) string {
	return map[string]string{"hosts": "/etc/hosts", "environment": "/etc/environment"}[name]
}

func validHostsLine(fields []string) bool {
	if net.ParseIP(fields[0]) == nil {
		return false
	}
	for _, name := range fields[1:] {
		if !hostnamePattern.MatchString(name) {
			return false
		}
	}
	return true
}

func (a *App) systemConfig(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	remote := systemConfigPath(r.PathValue("name"))
	if remote == "" {
		apiError(w, 400, "CONFIG_INVALID", "请选择 hosts 或系统环境变量文件")
		return
	}
	client, release, err := a.uploadClient(r.Context(), h)
	if err != nil {
		apiError(w, 502, "SFTP_FAILED", err.Error())
		return
	}
	defer release()
	info, err := client.Lstat(remote)
	content := ""
	if err == nil {
		if !info.Mode().IsRegular() || info.Size() > 128<<10 {
			apiError(w, 400, "CONFIG_INVALID", "系统配置必须是小于 128 KB 的普通文件")
			return
		}
		file, openErr := client.Open(remote)
		if openErr != nil {
			apiError(w, 502, "SFTP_FAILED", openErr.Error())
			return
		}
		b, readErr := io.ReadAll(io.LimitReader(file, (128<<10)+1))
		file.Close()
		if readErr != nil || len(b) > 128<<10 || !utf8.Valid(b) {
			apiError(w, 502, "CONFIG_READ_FAILED", "无法读取 UTF-8 配置")
			return
		}
		content = string(b)
	} else if !os.IsNotExist(err) {
		apiError(w, 502, "SFTP_FAILED", err.Error())
		return
	}
	if r.Method == http.MethodGet {
		jsonOut(w, 200, map[string]any{"path": remote, "content": content, "version": tokenHash(content)})
		return
	}
	var in struct {
		Content string `json:"content"`
		Version string `json:"version"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	if len(in.Content) > 128<<10 || strings.ContainsRune(in.Content, 0) || !utf8.ValidString(in.Content) {
		apiError(w, 400, "CONFIG_INVALID", "配置内容无效或过长")
		return
	}
	if in.Version == "" || in.Version != tokenHash(content) {
		apiError(w, 409, "CONFIG_CONFLICT", "配置已被其他操作修改，请重新读取")
		return
	}
	if r.PathValue("name") == "hosts" {
		for i, line := range strings.Split(in.Content, "\n") {
			line = strings.TrimSpace(strings.SplitN(line, "#", 2)[0])
			if line == "" {
				continue
			}
			fields := strings.Fields(line)
			if len(fields) < 2 || !validHostsLine(fields) {
				apiError(w, 400, "CONFIG_INVALID", fmt.Sprintf("hosts 第 %d 行的 IP 或主机名无效", i+1))
				return
			}
		}
	}
	temp := remote + ".webterm-" + uuid.NewString()
	file, err := client.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
	if err == nil {
		_, err = io.WriteString(file, in.Content)
		closeErr := file.Close()
		if err == nil {
			err = closeErr
		}
	}
	defer client.Remove(temp)
	mode := os.FileMode(0644)
	if info != nil {
		mode = info.Mode().Perm()
	}
	if err == nil {
		err = client.Chmod(temp, mode)
	}
	if err == nil && info != nil {
		if stat, ok := info.Sys().(*sftp.FileStat); ok {
			err = client.Chown(temp, int(stat.UID), int(stat.GID))
		}
	}
	if err == nil {
		err = client.PosixRename(temp, remote)
	}
	a.auditUser(u, h.ID, "system.config.save", remote, err == nil)
	if err != nil {
		apiError(w, 502, "CONFIG_SAVE_FAILED", "原配置已保留；无法原子更新："+err.Error())
		return
	}
	jsonOut(w, 200, map[string]any{"path": remote, "content": in.Content, "version": tokenHash(in.Content)})
}

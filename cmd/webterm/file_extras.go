package main

import (
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"
	"unicode/utf8"
)

func (a *App) archiveDownload(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	paths := r.URL.Query()["path"]
	if len(paths) < 1 || len(paths) > 100 {
		apiError(w, 400, "PATH_INVALID", "选择 1~100 个文件或目录")
		return
	}
	parent := ""
	names := []string{}
	for _, p := range paths {
		clean, ok := cleanRemotePath(p)
		if !ok || p != clean || p == "/" {
			apiError(w, 400, "PATH_INVALID", "路径无效")
			return
		}
		if parent == "" {
			parent = path.Dir(p)
		}
		if parent != path.Dir(p) {
			apiError(w, 400, "PATH_INVALID", "请选择同一目录下的项目")
			return
		}
		names = append(names, shellQuote(path.Base(p)))
	}
	client, release, err := a.sshClientLeaseContext(r.Context(), h)
	if err != nil {
		apiError(w, 502, "SSH_CONNECT_FAILED", err.Error())
		return
	}
	defer release(true)
	stop := watchSSHContext(r.Context(), client)
	defer stop()
	s, err := client.NewSession()
	if err != nil {
		apiError(w, 502, "ARCHIVE_FAILED", err.Error())
		return
	}
	defer s.Close()
	out, err := s.StdoutPipe()
	if err != nil {
		apiError(w, 502, "ARCHIVE_FAILED", err.Error())
		return
	}
	s.Stderr = io.Discard
	command := "tar -C " + shellQuote(parent) + " -czf - -- " + strings.Join(names, " ")
	if err = s.Start(command); err != nil {
		apiError(w, 502, "ARCHIVE_FAILED", err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", `attachment; filename="webterm-files.tar.gz"`)
	w.Header().Set("X-Accel-Buffering", "no")
	// The tar stream may already have sent bytes when the remote command
	// discovers a missing file. Expose that late failure through an HTTP
	// trailer so clients can discard the archive instead of treating a partial
	// download as valid.
	w.Header().Add("Trailer", "X-WebTerm-Archive-Error")
	_, err = io.Copy(w, out)
	if err == nil {
		err = s.Wait()
	}
	if err != nil {
		w.Header().Set("X-WebTerm-Archive-Error", err.Error())
	}
	a.auditUser(u, h.ID, "file.archive.download", strings.Join(paths, "\n"), err == nil)
}
func (a *App) previewText(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	p, ok := cleanRemotePath(r.URL.Query().Get("path"))
	if !ok {
		apiError(w, 400, "PATH_INVALID", "路径无效")
		return
	}
	client, done, err := a.uploadClient(r.Context(), h)
	if err != nil {
		apiError(w, 502, "SFTP_FAILED", err.Error())
		return
	}
	defer done()
	file, err := client.Open(p)
	if err != nil {
		apiError(w, 404, "FILE_NOT_FOUND", err.Error())
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || info.IsDir() {
		apiError(w, 400, "FILE_INVALID", "请选择文件")
		return
	}
	b, err := io.ReadAll(io.LimitReader(file, 1<<20))
	if err != nil {
		apiError(w, 502, "SFTP_FAILED", err.Error())
		return
	}
	for i := 0; i < 3 && len(b) > 0 && !utf8.Valid(b) && info.Size() > int64(len(b)); i++ {
		b = b[:len(b)-1]
	}
	if !utf8.Valid(b) || strings.ContainsRune(string(b), 0) {
		apiError(w, 415, "FILE_BINARY", "二进制文件请下载查看")
		return
	}
	jsonOut(w, 200, map[string]any{"path": p, "content": string(b), "readonly": true, "truncated": info.Size() > int64(len(b)), "size": info.Size(), "modified": info.ModTime().Unix()})
}
func (a *App) terminalCWD(w http.ResponseWriter, r *http.Request, u user) {
	a.mu.Lock()
	term := a.terms[r.PathValue("id")]
	a.mu.Unlock()
	if term == nil || term.UserID != u.ID || !a.can(u, term.HostID, "sftp.browse") {
		apiError(w, 404, "SESSION_NOT_FOUND", "终端不存在或没有文件权限")
		return
	}
	if !term.Persistent {
		jsonOut(w, 200, map[string]any{"path": "", "supported": false})
		return
	}
	h, err := a.loadUserHost(term.HostID, u.ID)
	if err != nil {
		apiError(w, 404, "HOST_NOT_FOUND", "主机不存在")
		return
	}
	value, err := a.runHostCommandContext(r.Context(), h, terminalTmux+"display-message -p -t "+shellQuote(term.remoteName())+" '#{pane_current_path}'")
	if err != nil {
		apiError(w, 502, "CWD_FAILED", err.Error())
		return
	}
	p, ok := cleanRemotePath(strings.TrimSpace(value))
	if !ok {
		apiError(w, 502, "CWD_FAILED", fmt.Sprintf("终端目录不可用"))
		return
	}
	jsonOut(w, 200, map[string]any{"path": p, "supported": true})
}

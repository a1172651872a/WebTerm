package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/pkg/sftp"
)

type uploadSession struct {
	ID, UserID, HostID, Path string
	Size, Offset, Expires    int64
	Overwrite                bool
	Status, LeaseToken       string
	HashState                []byte
	FinalizeHash             string
}

func (s uploadSession) tempPath() string { return path.Join(path.Dir(s.Path), ".webterm-upload-"+s.ID) }
func (a *App) loadUpload(id, userID, hostID string) (uploadSession, error) {
	var s uploadSession
	err := a.db.QueryRow(`SELECT id,user_id,host_id,path,size,"offset",expires_at,overwrite,status,hash_state,finalize_hash FROM upload_sessions WHERE id=? AND user_id=? AND host_id=?`, id, userID, hostID).Scan(&s.ID, &s.UserID, &s.HostID, &s.Path, &s.Size, &s.Offset, &s.Expires, &s.Overwrite, &s.Status, &s.HashState, &s.FinalizeHash)
	if err == nil && s.Expires < time.Now().Unix() {
		err = fmt.Errorf("上传会话已过期")
	}
	return s, err
}
func (s uploadSession) view() map[string]any {
	return map[string]any{"id": s.ID, "path": s.Path, "size": s.Size, "offset": s.Offset, "expires_at": s.Expires, "chunk_size": 4 << 20, "completed": s.Status == "complete"}
}

func (a *App) uploadClient(ctx context.Context, h host) (*sftp.Client, func(), error) {
	client, done, err := a.sftpClient(h)
	if err != nil {
		return nil, nil, err
	}
	discard := func() {
		a.invalidateSFTP(h.ID)
		_ = client.Close()
	}
	stop := context.AfterFunc(ctx, discard)
	timer := time.AfterFunc(50*time.Second, discard)
	return client, func() { stop(); timer.Stop(); done() }, nil
}

func (a *App) createUpload(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	var in struct {
		Path      string `json:"path"`
		Size      int64  `json:"size"`
		Overwrite bool   `json:"overwrite"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	remote, valid := cleanRemotePath(in.Path)
	if !valid || remote == "/" || in.Size < 0 || in.Size > 100<<30 {
		apiError(w, 400, "UPLOAD_INVALID", "路径无效；分片上传支持 0~100 GB")
		return
	}
	var count int
	_ = a.db.QueryRow("SELECT COUNT(*) FROM upload_sessions WHERE user_id=? AND expires_at>? AND status='uploading'", u.ID, time.Now().Unix()).Scan(&count)
	if count >= 20 {
		apiError(w, 429, "UPLOAD_LIMIT", "最多同时保留 20 个上传会话，请完成或取消已有上传")
		return
	}
	client, done, err := a.uploadClient(r.Context(), h)
	if err != nil {
		apiError(w, 502, "SFTP_FAILED", err.Error())
		return
	}
	defer done()
	if _, err := client.Lstat(remote); err == nil && !in.Overwrite {
		apiError(w, 409, "FILE_EXISTS", "同名文件已存在，请确认覆盖")
		return
	} else if err != nil && !os.IsNotExist(err) {
		apiError(w, 502, "SFTP_FAILED", err.Error())
		return
	}
	s := uploadSession{ID: uuid.NewString(), UserID: u.ID, HostID: h.ID, Path: remote, Size: in.Size, Expires: time.Now().Add(24 * time.Hour).Unix(), Overwrite: in.Overwrite}
	file, err := client.OpenFile(s.tempPath(), os.O_CREATE|os.O_EXCL|os.O_WRONLY)
	if err != nil {
		apiError(w, 502, "UPLOAD_FAILED", err.Error())
		return
	}
	_ = file.Close()
	_ = client.Chmod(s.tempPath(), 0600)
	s.HashState = emptyUploadHash()
	_, err = a.db.Exec("INSERT INTO upload_sessions(id,user_id,host_id,path,size,expires_at,overwrite,hash_state) VALUES(?,?,?,?,?,?,?,?)", s.ID, s.UserID, s.HostID, s.Path, s.Size, s.Expires, s.Overwrite, s.HashState)
	if err != nil {
		_ = client.Remove(s.tempPath())
		apiError(w, 500, "DB_ERROR", err.Error())
		return
	}
	jsonOut(w, 201, s.view())
}

func (a *App) uploadStatus(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	s, err := a.loadUpload(r.PathValue("upload"), u.ID, h.ID)
	if err != nil {
		apiError(w, 404, "UPLOAD_NOT_FOUND", err.Error())
		return
	}
	jsonOut(w, 200, s.view())
}

// A database lease serializes chunks across application workers. Failed
// writes never advance the committed offset; the next attempt truncates the
// temporary file to that offset before writing, making retries idempotent.
func (a *App) leaseUpload(s *uploadSession) (func(), bool) {
	now := time.Now().Unix()
	s.LeaseToken = uuid.NewString()
	res, err := a.db.Exec("UPDATE upload_sessions SET lock_until=?,lease_token=? WHERE id=? AND lock_until<?", now+120, s.LeaseToken, s.ID, now)
	if err != nil {
		return func() {}, false
	}
	n, _ := res.RowsAffected()
	if n != 1 {
		return func() {}, false
	}
	leaseToken := s.LeaseToken
	return func() {
		_, _ = a.db.Exec("UPDATE upload_sessions SET lock_until=0,lease_token='' WHERE id=? AND lease_token=?", s.ID, leaseToken)
	}, true
}
func (a *App) uploadChunk(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	s, err := a.loadUpload(r.PathValue("upload"), u.ID, h.ID)
	if err != nil {
		apiError(w, 404, "UPLOAD_NOT_FOUND", err.Error())
		return
	}
	offset, err := strconv.ParseInt(r.Header.Get("Upload-Offset"), 10, 64)
	if err != nil || offset < 0 {
		apiError(w, 400, "OFFSET_INVALID", "缺少有效 Upload-Offset")
		return
	}
	unlock, ok := a.leaseUpload(&s)
	if !ok {
		apiError(w, 409, "UPLOAD_BUSY", "上一分片仍在处理，请稍后重试")
		return
	}
	defer unlock()
	leaseToken := s.LeaseToken
	s, err = a.loadUpload(s.ID, u.ID, h.ID)
	if err != nil {
		apiError(w, 404, "UPLOAD_NOT_FOUND", err.Error())
		return
	}
	if offset != s.Offset {
		jsonOut(w, 409, map[string]any{"error": map[string]string{"code": "OFFSET_MISMATCH", "message": "上传位置已更新，请读取会话后继续"}, "offset": s.Offset})
		return
	}
	if s.Status == "complete" {
		jsonOut(w, 200, s.view())
		return
	}
	if s.Status != "uploading" {
		apiError(w, 409, "UPLOAD_FINALIZING", "文件正在完成保存，请重试完成上传")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<20)
	chunk, err := io.ReadAll(r.Body)
	if err != nil || len(chunk) == 0 || s.Offset+int64(len(chunk)) > s.Size {
		apiError(w, 400, "CHUNK_INVALID", "分片不能为空、不能超过 4 MB 或文件大小")
		return
	}
	client, done, err := a.uploadClient(r.Context(), h)
	if err != nil {
		apiError(w, 502, "SFTP_FAILED", err.Error())
		return
	}
	defer done()
	hash, err := uploadHasher(client, s)
	if err != nil {
		apiError(w, 409, "UPLOAD_HASH_INVALID", err.Error())
		return
	}
	file, err := client.OpenFile(s.tempPath(), os.O_WRONLY)
	if err == nil {
		err = file.Truncate(s.Offset)
	}
	if err == nil {
		_, err = file.Seek(s.Offset, io.SeekStart)
	}
	if err == nil {
		_, err = io.Copy(file, bytes.NewReader(chunk))
	}
	if file != nil {
		closeErr := file.Close()
		if err == nil {
			err = closeErr
		}
	}
	if err != nil {
		apiError(w, 502, "UPLOAD_FAILED", err.Error())
		return
	}
	s.Offset += int64(len(chunk))
	_, _ = hash.Write(chunk)
	s.HashState = marshalUploadHash(hash)
	s.Expires = time.Now().Add(24 * time.Hour).Unix()
	res, err := a.db.Exec(`UPDATE upload_sessions SET "offset"=?,expires_at=?,hash_state=? WHERE id=? AND lease_token=? AND status='uploading'`, s.Offset, s.Expires, s.HashState, s.ID, leaseToken)
	if err != nil {
		apiError(w, 500, "DB_ERROR", err.Error())
		return
	}
	if n, _ := res.RowsAffected(); n != 1 {
		apiError(w, 409, "UPLOAD_LEASE_LOST", "分片租约已变化，请读取最新位置后重试")
		return
	}
	jsonOut(w, 200, s.view())
}

func (a *App) completeUpload(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	s, err := a.loadUpload(r.PathValue("upload"), u.ID, h.ID)
	if err != nil {
		apiError(w, 404, "UPLOAD_NOT_FOUND", err.Error())
		return
	}
	if s.Status == "complete" {
		jsonOut(w, 200, s.view())
		return
	}
	unlock, ok := a.leaseUpload(&s)
	if !ok {
		apiError(w, 409, "UPLOAD_BUSY", "上传仍在处理")
		return
	}
	defer unlock()
	leaseToken := s.LeaseToken
	s, err = a.loadUpload(s.ID, u.ID, h.ID)
	if err != nil || s.Offset != s.Size {
		apiError(w, 409, "UPLOAD_INCOMPLETE", "尚未上传全部分片")
		return
	}
	if s.Status == "complete" {
		jsonOut(w, 200, s.view())
		return
	}
	client, done, err := a.uploadClient(r.Context(), h)
	if err != nil {
		apiError(w, 502, "SFTP_FAILED", err.Error())
		return
	}
	defer done()
	if err := a.finalizeUpload(client, &s, leaseToken); err != nil {
		apiError(w, 409, "UPLOAD_FINALIZE_FAILED", err.Error())
		return
	}
	a.auditUser(u, h.ID, "file.upload.complete", s.Path, true)
	jsonOut(w, 200, map[string]any{"ok": true, "path": s.Path, "size": s.Size})
}
func (a *App) cancelUpload(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	s, err := a.loadUpload(r.PathValue("upload"), u.ID, h.ID)
	if err != nil {
		apiError(w, 404, "UPLOAD_NOT_FOUND", err.Error())
		return
	}
	unlock, ok := a.leaseUpload(&s)
	if !ok {
		apiError(w, 409, "UPLOAD_BUSY", "分片仍在处理")
		return
	}
	defer unlock()
	client, done, err := a.uploadClient(r.Context(), h)
	if err != nil {
		apiError(w, 502, "SFTP_FAILED", err.Error())
		return
	}
	defer done()
	if err := client.Remove(s.tempPath()); err != nil && !os.IsNotExist(err) {
		apiError(w, 502, "UPLOAD_FAILED", err.Error())
		return
	}
	_, _ = a.db.Exec("DELETE FROM upload_sessions WHERE id=?", s.ID)
	w.WriteHeader(204)
}

// pruneUploads removes expired resumable-upload rows and their remote
// temporary files. Cleanup is best effort: an unreachable host is retried on
// the next janitor pass, while a deleted host's database row can be removed
// immediately because there is no longer a reachable temporary file owner.
func (a *App) pruneUploads() {
	now := time.Now().Unix()
	_, _ = a.db.Exec("DELETE FROM upload_sessions WHERE status='complete' AND expires_at<?", now)
	rows, err := a.db.Query(`SELECT id,user_id,host_id,path,size,"offset",expires_at,overwrite,status,hash_state,finalize_hash FROM upload_sessions WHERE status IN ('uploading','finalizing') AND expires_at<? ORDER BY expires_at LIMIT 20`, now)
	if err != nil {
		return
	}
	items := []uploadSession{}
	for rows.Next() {
		var item uploadSession
		if rows.Scan(&item.ID, &item.UserID, &item.HostID, &item.Path, &item.Size, &item.Offset, &item.Expires, &item.Overwrite, &item.Status, &item.HashState, &item.FinalizeHash) == nil {
			items = append(items, item)
		}
	}
	rows.Close()
	for _, item := range items {
		unlock, leased := a.leaseUpload(&item)
		if !leased {
			continue
		}
		var expires int64
		if a.db.QueryRow("SELECT expires_at FROM upload_sessions WHERE id=?", item.ID).Scan(&expires) != nil || expires >= now {
			unlock()
			continue
		}
		h, hostErr := a.loadHost(item.HostID)
		if hostErr != nil {
			_, _ = a.db.Exec("DELETE FROM upload_sessions WHERE id=? AND lease_token=?", item.ID, item.LeaseToken)
			unlock()
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		client, done, connectErr := a.uploadClient(ctx, h)
		if connectErr == nil {
			var removeErr error
			if item.Status == "finalizing" {
				// A finalizing row may represent a successful remote rename whose
				// database update was interrupted. Recover it before any cleanup.
				if err := a.finalizeUpload(client, &item, item.LeaseToken); err != nil {
					_, _ = a.db.Exec("UPDATE upload_sessions SET expires_at=? WHERE id=? AND lease_token=?", time.Now().Add(24*time.Hour).Unix(), item.ID, item.LeaseToken)
					done()
					cancel()
					unlock()
					continue
				}
			} else {
				removeErr = client.Remove(item.tempPath())
			}
			done()
			cancel()
			if removeErr != nil && !os.IsNotExist(removeErr) {
				unlock()
				continue
			}
		} else {
			cancel()
			unlock()
			continue
		}
		_, _ = a.db.Exec("DELETE FROM upload_sessions WHERE id=? AND lease_token=?", item.ID, item.LeaseToken)
		unlock()
	}
}

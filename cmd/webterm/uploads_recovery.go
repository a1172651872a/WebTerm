package main

import (
	"crypto/sha256"
	"encoding"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"os"

	"github.com/pkg/sftp"
)

func marshalUploadHash(h hash.Hash) []byte {
	data, _ := h.(encoding.BinaryMarshaler).MarshalBinary()
	return data
}
func emptyUploadHash() []byte { return marshalUploadHash(sha256.New()) }

// Save the digest state in the same database update as the committed offset.
// Retries restore that state after truncating any uncommitted remote bytes.
func uploadHasher(client *sftp.Client, s uploadSession) (hash.Hash, error) {
	h := sha256.New()
	if len(s.HashState) > 0 {
		if err := h.(encoding.BinaryUnmarshaler).UnmarshalBinary(s.HashState); err != nil {
			return nil, fmt.Errorf("上传校验状态无效，请取消并重新上传")
		}
		return h, nil
	}
	// Compatibility with uploads created before incremental hashing existed.
	if s.Offset > 0 {
		file, err := client.Open(s.tempPath())
		if err != nil {
			return nil, err
		}
		defer file.Close()
		if _, err = io.CopyN(h, file, s.Offset); err != nil {
			return nil, fmt.Errorf("临时文件不足已提交的上传长度: %w", err)
		}
	}
	return h, nil
}

func uploadedTargetMatches(client *sftp.Client, s uploadSession) bool {
	if s.FinalizeHash == "" {
		return false
	}
	info, err := client.Lstat(s.Path)
	if err != nil || !info.Mode().IsRegular() || info.Size() != s.Size {
		return false
	}
	file, err := client.Open(s.Path)
	if err != nil {
		return false
	}
	defer file.Close()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(file, s.Size+1))
	return err == nil && n == s.Size && hex.EncodeToString(h.Sum(nil)) == s.FinalizeHash
}

func (a *App) markUploadComplete(s *uploadSession, lease string) error {
	result, err := a.db.Exec("UPDATE upload_sessions SET status='complete' WHERE id=? AND lease_token=? AND status='finalizing'", s.ID, lease)
	if err != nil {
		return fmt.Errorf("文件已保存，记录暂未更新；重试完成上传会校验并恢复状态")
	}
	n, _ := result.RowsAffected()
	if n != 1 {
		return fmt.Errorf("上传租约已变化，请读取会话状态后重试")
	}
	s.Status = "complete"
	return nil
}

func (a *App) finalizeUpload(client *sftp.Client, s *uploadSession, lease string) error {
	info, err := client.Lstat(s.tempPath())
	if os.IsNotExist(err) && s.Status == "finalizing" {
		// A crash after rename leaves no temporary file. Size alone is not a
		// proof of completion: compare the SHA256 of the existing destination.
		if !uploadedTargetMatches(client, *s) {
			return fmt.Errorf("目标文件与上传校验值不一致，请检查文件；不会覆盖或删除目标")
		}
		return a.markUploadComplete(s, lease)
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() != s.Size {
		return fmt.Errorf("远端临时文件大小与完整文件不一致")
	}
	mode := os.FileMode(0644)
	if target, statErr := client.Lstat(s.Path); statErr == nil {
		if !s.Overwrite {
			return fmt.Errorf("目标文件已出现，请取消后重新确认覆盖")
		}
		if !target.Mode().IsRegular() {
			return fmt.Errorf("不能用上传文件覆盖目录或符号链接")
		}
		mode = target.Mode().Perm()
	} else if !os.IsNotExist(statErr) {
		return statErr
	}
	if s.Status != "finalizing" {
		h, err := uploadHasher(client, *s)
		if err != nil {
			return err
		}
		s.FinalizeHash = hex.EncodeToString(h.Sum(nil))
		result, err := a.db.Exec("UPDATE upload_sessions SET status='finalizing',finalize_hash=? WHERE id=? AND lease_token=? AND status='uploading'", s.FinalizeHash, s.ID, lease)
		if err != nil {
			return fmt.Errorf("保存上传完成检查点失败: %w", err)
		}
		n, _ := result.RowsAffected()
		if n != 1 {
			return fmt.Errorf("上传租约已变化，请稍后重试")
		}
		s.Status = "finalizing"
	}
	if err := client.Chmod(s.tempPath(), mode); err != nil {
		return err
	}
	if s.Overwrite {
		err = client.PosixRename(s.tempPath(), s.Path)
	} else {
		err = client.Rename(s.tempPath(), s.Path)
	}
	if err != nil {
		return fmt.Errorf("原文件未被删除，保存失败；可重试完成上传: %w", err)
	}
	return a.markUploadComplete(s, lease)
}

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
)

func (a *App) hydrateHost(h *host) error {
	var jumps, tags, serialText string
	err := a.db.QueryRow("SELECT protocol,jump_host_ids,credential_id,tags,favorite,collect_mode,owner_id,forward_agent,serial_config FROM hosts WHERE id=?", h.ID).Scan(&h.Protocol, &jumps, &h.CredentialID, &tags, &h.Favorite, &h.CollectMode, &h.OwnerID, &h.ForwardAgent, &serialText)
	if err != nil {
		return err
	}
	h.JumpHostIDs = []string{}
	h.Tags = []string{}
	_ = json.Unmarshal([]byte(jumps), &h.JumpHostIDs)
	_ = json.Unmarshal([]byte(tags), &h.Tags)
	_ = json.Unmarshal([]byte(serialText), &h.Serial)
	if h.Protocol == "serial" {
		if err := h.Serial.normalize(); err != nil {
			return err
		}
	}
	if h.CredentialID != "" {
		if err = a.db.QueryRow("SELECT username,auth_type,secret FROM credentials WHERE id=? AND owner_id=?", h.CredentialID, h.OwnerID).Scan(&h.Username, &h.AuthType, &h.CredentialCipher); err != nil {
			return fmt.Errorf("引用的凭据不存在")
		}
	}
	return nil
}
func (a *App) saveHostExtensions(id string, input hostInput) error {
	jumps, _ := json.Marshal(input.JumpHostIDs)
	tags, _ := json.Marshal(input.Tags)
	serialText, _ := json.Marshal(input.Serial)
	_, err := a.db.Exec("UPDATE hosts SET protocol=?,jump_host_ids=?,credential_id=?,tags=?,favorite=?,collect_mode=?,forward_agent=?,serial_config=? WHERE id=?", input.Protocol, string(jumps), input.CredentialID, string(tags), input.Favorite, input.CollectMode, input.ForwardAgent, string(serialText), id)
	return err
}
func (a *App) validateHostExtensions(id, userID string, input hostInput) error {
	if input.Protocol == "serial" && input.Serial.Target == "server" {
		if err := a.allowServerSerial(userID, input.Serial.Device); err != nil {
			return err
		}
	}
	if input.Protocol == "local" {
		var role string
		if !localShellEnabled() || a.db.QueryRow("SELECT role FROM users WHERE id=? AND disabled=0", userID).Scan(&role) != nil || role != "admin" {
			return fmt.Errorf("本地 Shell 需在部署配置中启用，且仅限管理员")
		}
	}
	if input.CredentialID != "" {
		var count int
		_ = a.db.QueryRow("SELECT COUNT(*) FROM credentials WHERE id=? AND owner_id=?", input.CredentialID, userID).Scan(&count)
		if count == 0 {
			return fmt.Errorf("引用的凭据不存在")
		}
	}
	for _, tag := range input.Tags {
		if strings.TrimSpace(tag) == "" || len(tag) > 80 {
			return fmt.Errorf("标签不能为空且最多 80 字节")
		}
	}
	seen := map[string]bool{id: true}
	var walk func(string, int) error
	walk = func(hid string, depth int) error {
		if depth > 8 || seen[hid] {
			return fmt.Errorf("跳板链存在循环或超过 8 跳")
		}
		seen[hid] = true
		h, err := a.loadUserHost(hid, userID)
		if err != nil || h.Protocol != "ssh" {
			return fmt.Errorf("跳板主机不存在或不是 SSH 主机")
		}
		for _, nested := range h.JumpHostIDs {
			if err := walk(nested, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	for _, hid := range input.JumpHostIDs {
		if err := walk(hid, 1); err != nil {
			return err
		}
	}
	return nil
}
func (a *App) hostCredentials(h host) (hostSecret, error) {
	var secret hostSecret
	id := "host:" + h.ID
	encrypted := h.Secret
	if h.CredentialID != "" {
		id = "credential:" + h.CredentialID
		encrypted = h.CredentialCipher
	}
	err := a.open(id, encrypted, &secret)
	return secret, err
}

func (a *App) sshPath(h host) ([]host, error) {
	path := []host{}
	seen := map[string]bool{}
	var walk func(host) error
	walk = func(current host) error {
		if seen[current.ID] || len(path) > 8 {
			return fmt.Errorf("SSH 跳板链存在循环或过长")
		}
		seen[current.ID] = true
		for _, id := range current.JumpHostIDs {
			jump, err := a.loadUserHost(id, h.OwnerID)
			if err != nil {
				return fmt.Errorf("跳板主机不可用")
			}
			if err = walk(jump); err != nil {
				return err
			}
		}
		path = append(path, current)
		return nil
	}
	err := walk(h)
	return path, err
}

type chainConn struct {
	net.Conn
	parents []*ssh.Client
	once    sync.Once
}

func (c *chainConn) Close() error {
	var err error
	c.once.Do(func() {
		err = c.Conn.Close()
		for i := len(c.parents) - 1; i >= 0; i-- {
			_ = c.parents[i].Close()
		}
	})
	return err
}

func (a *App) dialSSHChain(ctx context.Context, h host) (*ssh.Client, error) {
	path, err := a.sshPath(h)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var parents []*ssh.Client
	var current *ssh.Client
	cleanup := func() {
		for i := len(parents) - 1; i >= 0; i-- {
			_ = parents[i].Close()
		}
	}
	for index, node := range path {
		var conn net.Conn
		if current != nil {
			conn, err = current.DialContext(ctx, "tcp", net.JoinHostPort(node.Address, fmt.Sprint(node.Port)))
			if err != nil {
				cleanup()
				return nil, fmt.Errorf("跳板到 %s 失败：%w", node.Name, err)
			}
		}
		if index == len(path)-1 && conn != nil {
			conn = &chainConn{Conn: conn, parents: parents}
		}
		current, err = a.dialDirectSSH(ctx, node, conn)
		if err != nil {
			if conn != nil {
				conn.Close()
			}
			cleanup()
			return nil, fmt.Errorf("%s：%w", node.Name, err)
		}
		if index < len(path)-1 {
			parents = append(parents, current)
		}
	}
	return current, nil
}
func (a *App) observeHostFingerprint(ctx context.Context, h host) (string, error) {
	if len(h.JumpHostIDs) == 0 {
		return observedFingerprintContext(ctx, h)
	}
	path, err := a.sshPath(h)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var parents []*ssh.Client
	defer func() {
		for _, p := range parents {
			p.Close()
		}
	}()
	var current *ssh.Client
	for _, node := range path[:len(path)-1] {
		var conn net.Conn
		if current != nil {
			conn, err = current.DialContext(ctx, "tcp", net.JoinHostPort(node.Address, fmt.Sprint(node.Port)))
			if err != nil {
				return "", err
			}
		}
		current, err = a.dialDirectSSH(ctx, node, conn)
		if err != nil {
			return "", err
		}
		parents = append(parents, current)
	}
	conn, err := current.DialContext(ctx, "tcp", net.JoinHostPort(h.Address, fmt.Sprint(h.Port)))
	if err != nil {
		return "", err
	}
	defer conn.Close()
	var fp string
	config := &ssh.ClientConfig{User: h.Username, HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
		fp = ssh.FingerprintSHA256(key)
		return fmt.Errorf("observed")
	}}
	stop := context.AfterFunc(ctx, func() {
		conn.Close()
		for _, p := range parents {
			p.Close()
		}
	})
	defer stop()
	_, _, _, err = ssh.NewClientConn(conn, net.JoinHostPort(h.Address, fmt.Sprint(h.Port)), config)
	if fp != "" {
		return fp, nil
	}
	return "", err
}
func (a *App) testConnection(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	start := time.Now()
	if h.Protocol == "local" || h.Protocol == "serial" {
		if h.Protocol == "serial" && h.Serial.Target == "server" {
			if err := a.allowServerSerial(u.ID, h.Serial.Device); err != nil {
				apiError(w, 403, "SERIAL_UNAVAILABLE", err.Error())
				return
			}
		}
		jsonOut(w, 200, map[string]any{"ok": h.Protocol == "serial" || localShellEnabled(), "protocol": h.Protocol, "message": "本地协议，请通过终端连接按钮使用"})
		return
	}
	if h.Protocol != "ssh" {
		ms, err := localProbe(r.Context(), net.JoinHostPort(h.Address, fmt.Sprint(h.Port)))
		if err != nil {
			apiError(w, 502, "CONNECTION_FAILED", err.Error())
			return
		}
		jsonOut(w, 200, map[string]any{"ok": true, "latency_ms": ms, "protocol": h.Protocol})
		return
	}
	client, release, err := a.sshClientLeaseContext(r.Context(), h)
	if err != nil {
		apiError(w, 502, "SSH_FAILED", err.Error())
		return
	}
	defer release(false)
	jsonOut(w, 200, map[string]any{"ok": true, "latency_ms": time.Since(start).Milliseconds(), "server_version": string(client.ServerVersion()), "client_version": string(client.ClientVersion()), "fingerprint": h.Fingerprint, "hops": len(h.JumpHostIDs)})
}

func (a *App) listCredentials(w http.ResponseWriter, r *http.Request, u user) {
	rows, err := a.db.Query("SELECT id,name,username,auth_type,created_at,(SELECT COUNT(*) FROM hosts WHERE credential_id=credentials.id) FROM credentials WHERE owner_id=? ORDER BY name", u.ID)
	if err != nil {
		apiError(w, 500, "DB_ERROR", err.Error())
		return
	}
	defer rows.Close()
	items := []map[string]any{}
	for rows.Next() {
		var id, name, username, auth string
		var at int64
		var refs int
		_ = rows.Scan(&id, &name, &username, &auth, &at, &refs)
		items = append(items, map[string]any{"id": id, "name": name, "username": username, "auth_type": auth, "created_at": at, "hosts": refs})
	}
	jsonOut(w, 200, map[string]any{"items": items})
}
func (a *App) saveCredential(w http.ResponseWriter, r *http.Request, u user) {
	var input struct {
		Name       string `json:"name"`
		Username   string `json:"username"`
		AuthType   string `json:"auth_type"`
		Password   string `json:"password"`
		PrivateKey string `json:"private_key"`
		Passphrase string `json:"passphrase"`
		OTP        string `json:"otp"`
	}
	if !decodeBody(w, r, &input) {
		return
	}
	if strings.TrimSpace(input.Name) == "" || len(input.Name) > 100 || input.Username == "" || len(input.Username) > 100 || (input.AuthType != "password" && input.AuthType != "key") {
		apiError(w, 400, "CREDENTIAL_INVALID", "凭据内容无效")
		return
	}
	id := r.PathValue("id")
	var secret hostSecret
	if id != "" {
		var encrypted []byte
		if a.db.QueryRow("SELECT secret FROM credentials WHERE id=? AND owner_id=?", id, u.ID).Scan(&encrypted) != nil {
			apiError(w, 404, "CREDENTIAL_NOT_FOUND", "凭据不存在")
			return
		}
		if a.open("credential:"+id, encrypted, &secret) != nil {
			apiError(w, 500, "DECRYPT_FAILED", "凭据无法解密")
			return
		}
	} else {
		id = uuid.NewString()
	}
	if input.Password != "" {
		secret.Password = input.Password
	}
	if input.PrivateKey != "" {
		secret.PrivateKey = input.PrivateKey
	}
	if input.Passphrase != "" {
		secret.Passphrase = input.Passphrase
	}
	if input.OTP != "" {
		secret.OTP = input.OTP
	}
	if input.AuthType == "password" {
		secret.PrivateKey = ""
		secret.Passphrase = ""
	}
	if input.AuthType == "password" && secret.Password == "" || input.AuthType == "key" && secret.PrivateKey == "" {
		apiError(w, 400, "CREDENTIAL_REQUIRED", "请填写认证密钥或密码")
		return
	}
	encrypted, err := a.seal("credential:"+id, secret)
	if err == nil {
		_, err = a.db.Exec("INSERT INTO credentials(id,owner_id,name,username,auth_type,secret,created_at) VALUES(?,?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET name=excluded.name,username=excluded.username,auth_type=excluded.auth_type,secret=excluded.secret", id, u.ID, input.Name, input.Username, input.AuthType, encrypted, time.Now().Unix())
	}
	if err != nil {
		apiError(w, 500, "DB_ERROR", err.Error())
		return
	}
	a.closeIdleSSH()
	a.closeIdleSFTP()
	a.auditUser(u, "", "credential.save", id, true)
	jsonOut(w, 200, map[string]string{"id": id})
}
func (a *App) deleteCredential(w http.ResponseWriter, r *http.Request, u user) {
	id := r.PathValue("id")
	var count int
	_ = a.db.QueryRow("SELECT COUNT(*) FROM hosts WHERE credential_id=?", id).Scan(&count)
	if count > 0 {
		apiError(w, 409, "CREDENTIAL_IN_USE", "这个凭据仍被主机引用")
		return
	}
	_, err := a.db.Exec("DELETE FROM credentials WHERE id=? AND owner_id=?", id, u.ID)
	if err != nil {
		apiError(w, 500, "DB_ERROR", err.Error())
		return
	}
	a.auditUser(u, "", "credential.delete", id, true)
	w.WriteHeader(204)
}

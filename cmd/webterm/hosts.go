package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
)

type host struct {
	ID               string       `json:"id"`
	Name             string       `json:"name"`
	Address          string       `json:"address"`
	Port             int          `json:"port"`
	Username         string       `json:"username"`
	AuthType         string       `json:"auth_type"`
	Fingerprint      string       `json:"fingerprint"`
	Group            string       `json:"group"`
	Notes            string       `json:"notes"`
	CreatedAt        int64        `json:"created_at"`
	Secret           []byte       `json:"-"`
	CredentialCipher []byte       `json:"-"`
	Protocol         string       `json:"protocol"`
	JumpHostIDs      []string     `json:"jump_host_ids"`
	CredentialID     string       `json:"credential_id"`
	Tags             []string     `json:"tags"`
	Favorite         bool         `json:"favorite"`
	CollectMode      string       `json:"collect_mode"`
	OwnerID          string       `json:"owner_id"`
	Permissions      []string     `json:"permissions,omitempty"`
	ForwardAgent     bool         `json:"forward_agent"`
	Serial           serialConfig `json:"serial_config"`
}

type hostSecret struct {
	Password   string `json:"password"`
	PrivateKey string `json:"private_key"`
	Passphrase string `json:"passphrase"`
	OTP        string `json:"otp"`
}

type hostInput struct {
	Name            string       `json:"name"`
	Address         string       `json:"address"`
	Port            int          `json:"port"`
	Username        string       `json:"username"`
	AuthType        string       `json:"auth_type"`
	Group           string       `json:"group"`
	Notes           string       `json:"notes"`
	Password        string       `json:"password"`
	PrivateKey      string       `json:"private_key"`
	Passphrase      string       `json:"passphrase"`
	OTP             string       `json:"otp"`
	ClearPassword   bool         `json:"clear_password"`
	ClearPassphrase bool         `json:"clear_passphrase"`
	ClearOTP        bool         `json:"clear_otp"`
	Protocol        string       `json:"protocol"`
	JumpHostIDs     []string     `json:"jump_host_ids"`
	CredentialID    string       `json:"credential_id"`
	Tags            []string     `json:"tags"`
	Favorite        bool         `json:"favorite"`
	CollectMode     string       `json:"collect_mode"`
	ForwardAgent    bool         `json:"forward_agent"`
	Serial          serialConfig `json:"serial_config"`
}

var hostnamePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:-]{0,252}$`)

func validateHost(input *hostInput) string {
	input.Name = strings.TrimSpace(input.Name)
	input.Address = strings.TrimSpace(input.Address)
	input.Username = strings.TrimSpace(input.Username)
	input.Group = strings.TrimSpace(input.Group)
	if input.Protocol == "" {
		input.Protocol = "ssh"
	}
	if input.CollectMode == "" {
		input.CollectMode = "ssh"
	}
	if input.Protocol != "ssh" && input.Protocol != "telnet" && input.Protocol != "rdp" && input.Protocol != "vnc" && input.Protocol != "local" && input.Protocol != "serial" {
		return "请选择支持的连接协议"
	}
	if input.Protocol == "local" {
		input.Address, input.Port, input.Username, input.AuthType = "localhost", 1, "local", "password"
		input.JumpHostIDs = nil
		input.CredentialID = ""
		input.CollectMode = "ssh"
	}
	if input.Protocol != "ssh" {
		input.ForwardAgent = false
	}
	if input.Protocol == "serial" {
		if err := input.Serial.normalize(); err != nil {
			return err.Error()
		}
		input.Port, input.Username, input.AuthType = 1, "local", "password"
		input.JumpHostIDs = nil
		input.CredentialID = ""
		input.CollectMode = "ssh"
		if input.Serial.Target == "server" {
			input.Address = input.Serial.Device
		} else {
			input.Address = "localhost"
		}
	}
	if input.Protocol != "ssh" && input.Username == "" {
		input.Username = "default"
	}
	if input.AuthType == "" && input.Protocol != "ssh" {
		input.AuthType = "password"
	}
	if len(input.JumpHostIDs) > 8 || len(input.Tags) > 30 || (input.CollectMode != "ssh" && input.CollectMode != "agent") {
		return "跳板链、标签或采集方式无效"
	}
	if input.Port == 0 {
		input.Port = map[string]int{"ssh": 22, "telnet": 23, "rdp": 3389, "vnc": 5900}[input.Protocol]
	}
	addressOK := hostnamePattern.MatchString(input.Address)
	if input.Protocol == "serial" && input.Serial.Target == "server" {
		addressOK = input.Address == input.Serial.Device
	}
	if input.Name == "" || len(input.Name) > 100 || !addressOK || input.Port < 1 || input.Port > 65535 || input.Username == "" || len(input.Username) > 100 || len(input.Group) > 100 || len(input.Notes) > 1000 {
		return "请填写有效的主机名称、地址、端口和用户"
	}
	if input.AuthType != "password" && input.AuthType != "key" {
		return "请选择密码或私钥认证"
	}
	return ""
}

func (a *App) listHosts(w http.ResponseWriter, r *http.Request, u user) {
	q := "%" + strings.TrimSpace(r.URL.Query().Get("q")) + "%"
	rows, err := a.db.Query("SELECT id,name,address,port,username,auth_type,fingerprint,group_name,notes,created_at FROM hosts WHERE (owner_id=? OR EXISTS(SELECT 1 FROM host_acl WHERE host_id=hosts.id AND user_id=?)) AND (name LIKE ? OR address LIKE ? OR group_name LIKE ?) ORDER BY group_name,name", u.ID, u.ID, q, q, q)
	if err != nil {
		apiError(w, 500, "DB_ERROR", "无法读取主机")
		return
	}
	items := []host{}
	for rows.Next() {
		var h host
		if rows.Scan(&h.ID, &h.Name, &h.Address, &h.Port, &h.Username, &h.AuthType, &h.Fingerprint, &h.Group, &h.Notes, &h.CreatedAt) == nil {
			items = append(items, h)
		}
	}
	rows.Close()
	for i := range items {
		_ = a.hydrateHost(&items[i])
		for _, permission := range permissionCatalog {
			if a.can(u, items[i].ID, permission) {
				items[i].Permissions = append(items[i].Permissions, permission)
			}
		}
	}
	jsonOut(w, 200, map[string]any{"items": items})
}

func (a *App) loadHost(id string) (host, error) {
	var h host
	err := a.db.QueryRow("SELECT id,name,address,port,username,auth_type,secret,fingerprint,group_name,notes,created_at FROM hosts WHERE id=?", id).Scan(&h.ID, &h.Name, &h.Address, &h.Port, &h.Username, &h.AuthType, &h.Secret, &h.Fingerprint, &h.Group, &h.Notes, &h.CreatedAt)
	if err == nil {
		err = a.hydrateHost(&h)
	}
	return h, err
}

func (a *App) loadUserHost(id, userID string) (host, error) {
	var h host
	err := a.db.QueryRow("SELECT id,name,address,port,username,auth_type,secret,fingerprint,group_name,notes,created_at FROM hosts WHERE id=? AND (owner_id=? OR EXISTS(SELECT 1 FROM host_acl WHERE host_id=hosts.id AND user_id=?))", id, userID, userID).Scan(&h.ID, &h.Name, &h.Address, &h.Port, &h.Username, &h.AuthType, &h.Secret, &h.Fingerprint, &h.Group, &h.Notes, &h.CreatedAt)
	if err == nil {
		err = a.hydrateHost(&h)
	}
	return h, err
}

func (a *App) createHost(w http.ResponseWriter, r *http.Request, u user) {
	var input hostInput
	if !decodeBody(w, r, &input) {
		return
	}
	if msg := validateHost(&input); msg != "" {
		apiError(w, 400, "HOST_INVALID", msg)
		return
	}
	if input.Protocol == "ssh" && input.CredentialID == "" && (input.AuthType == "password" && input.Password == "" || input.AuthType == "key" && input.PrivateKey == "") {
		apiError(w, 400, "CREDENTIAL_REQUIRED", "请填写连接凭据")
		return
	}
	id := uuid.NewString()
	if err := a.validateHostExtensions(id, u.ID, input); err != nil {
		apiError(w, 400, "HOST_INVALID", err.Error())
		return
	}
	secret, err := a.seal("host:"+id, hostSecret{Password: input.Password, PrivateKey: input.PrivateKey, Passphrase: input.Passphrase, OTP: input.OTP})
	if err != nil {
		apiError(w, 500, "ENCRYPT_FAILED", "加密凭据失败")
		return
	}
	_, err = a.db.Exec("INSERT INTO hosts(id,name,address,port,username,auth_type,secret,group_name,notes,created_at,owner_id) VALUES(?,?,?,?,?,?,?,?,?,?,?)", id, input.Name, input.Address, input.Port, input.Username, input.AuthType, secret, input.Group, input.Notes, time.Now().Unix(), u.ID)
	if err != nil {
		apiError(w, 500, "DB_ERROR", "保存主机失败")
		return
	}
	if err = a.saveHostExtensions(id, input); err != nil {
		_, _ = a.db.Exec("DELETE FROM hosts WHERE id=?", id)
		apiError(w, 500, "DB_ERROR", err.Error())
		return
	}
	a.auditUser(u, id, "host.create", input.Name, true)
	h, _ := a.loadHost(id)
	jsonOut(w, 201, h)
}

func (a *App) updateHost(w http.ResponseWriter, r *http.Request, u user) {
	id := r.PathValue("id")
	old, err := a.loadUserHost(id, u.ID)
	if err != nil {
		apiError(w, 404, "HOST_NOT_FOUND", "主机不存在")
		return
	}
	if old.OwnerID != u.ID {
		apiError(w, 403, "OWNER_REQUIRED", "只有主机所有者可以修改连接凭据")
		return
	}
	var input hostInput
	if !decodeBody(w, r, &input) {
		return
	}
	if msg := validateHost(&input); msg != "" {
		apiError(w, 400, "HOST_INVALID", msg)
		return
	}
	if err := a.validateHostExtensions(id, u.ID, input); err != nil {
		apiError(w, 400, "HOST_INVALID", err.Error())
		return
	}
	var credentials hostSecret
	if input.AuthType == old.AuthType {
		if err := a.open("host:"+id, old.Secret, &credentials); err != nil {
			apiError(w, 500, "DECRYPT_FAILED", "无法解密原主机凭据")
			return
		}
	}
	if input.Password != "" {
		credentials.Password = input.Password
	} else if input.ClearPassword {
		credentials.Password = ""
	}
	if input.PrivateKey != "" {
		credentials.PrivateKey = input.PrivateKey
	}
	if input.Passphrase != "" {
		credentials.Passphrase = input.Passphrase
	} else if input.ClearPassphrase {
		credentials.Passphrase = ""
	}
	if input.OTP != "" {
		credentials.OTP = input.OTP
	} else if input.ClearOTP {
		credentials.OTP = ""
	}
	if input.AuthType == "password" {
		credentials.PrivateKey = ""
		credentials.Passphrase = ""
	}
	if input.Protocol == "ssh" && input.CredentialID == "" && (input.AuthType == "password" && credentials.Password == "" || input.AuthType == "key" && credentials.PrivateKey == "") {
		apiError(w, 400, "CREDENTIAL_REQUIRED", "请填写当前认证方式的连接凭据")
		return
	}
	secret, err := a.seal("host:"+id, credentials)
	if err != nil {
		apiError(w, 500, "ENCRYPT_FAILED", "加密凭据失败")
		return
	}
	fingerprint := old.Fingerprint
	if input.Address != old.Address || input.Port != old.Port {
		fingerprint = ""
	}
	_, err = a.db.Exec("UPDATE hosts SET name=?,address=?,port=?,username=?,auth_type=?,secret=?,fingerprint=?,group_name=?,notes=? WHERE id=? AND owner_id=?", input.Name, input.Address, input.Port, input.Username, input.AuthType, secret, fingerprint, input.Group, input.Notes, id, u.ID)
	if err != nil {
		apiError(w, 500, "DB_ERROR", "更新主机失败")
		return
	}
	if err = a.saveHostExtensions(id, input); err != nil {
		apiError(w, 500, "DB_ERROR", err.Error())
		return
	}
	a.invalidateSFTP(id)
	a.invalidateSSH(id)
	a.invalidateNetwork(id)
	a.auditUser(u, id, "host.update", input.Name, true)
	h, _ := a.loadHost(id)
	jsonOut(w, 200, h)
}

func (a *App) deleteHost(w http.ResponseWriter, r *http.Request, u user) {
	id := r.PathValue("id")
	if owned, err := a.loadUserHost(id, u.ID); err != nil || owned.OwnerID != u.ID {
		apiError(w, 404, "HOST_NOT_FOUND", "主机不存在")
		return
	}
	a.stopTerminals(func(term *terminalSession) bool { return term.HostID == id })
	result, err := a.db.Exec("DELETE FROM hosts WHERE id=? AND owner_id=?", id, u.ID)
	if err != nil {
		apiError(w, 500, "DB_ERROR", "删除主机失败")
		return
	}
	n, _ := result.RowsAffected()
	if n == 0 {
		apiError(w, 404, "HOST_NOT_FOUND", "主机不存在")
		return
	}
	a.invalidateSFTP(id)
	a.invalidateSSH(id)
	a.invalidateNetwork(id)
	a.auditUser(u, id, "host.delete", "", true)
	w.WriteHeader(204)
}

func observedFingerprint(h host) (string, error) {
	return observedFingerprintContext(context.Background(), h)
}

func observedFingerprintContext(ctx context.Context, h host) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var fingerprint string
	config := &ssh.ClientConfig{User: h.Username, Auth: []ssh.AuthMethod{ssh.Password("unused")}, Timeout: 10 * time.Second, HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
		fingerprint = ssh.FingerprintSHA256(key)
		return fmt.Errorf("host key observed")
	}}
	address := net.JoinHostPort(h.Address, fmt.Sprint(h.Port))
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", address)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	_ = conn.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	_, _, _, err = ssh.NewClientConn(conn, address, config)
	if fingerprint != "" {
		return fingerprint, nil
	}
	return "", err
}

func (a *App) probeHost(w http.ResponseWriter, r *http.Request, u user) {
	h, err := a.loadUserHost(r.PathValue("id"), u.ID)
	if err != nil {
		apiError(w, 404, "HOST_NOT_FOUND", "主机不存在")
		return
	}
	if h.Protocol != "ssh" {
		a.testConnection(w, r, u)
		return
	}
	fp, err := a.observeHostFingerprint(r.Context(), h)
	if err != nil {
		a.auditUser(u, h.ID, "host.probe", "network error", false)
		apiError(w, 502, "SSH_UNREACHABLE", "SSH 握手失败: "+err.Error())
		return
	}
	changed := h.Fingerprint != "" && h.Fingerprint != fp
	if changed {
		a.auditUser(u, h.ID, "host.probe", "host key changed", false)
	}
	jsonOut(w, 200, map[string]any{"fingerprint": fp, "previous_fingerprint": h.Fingerprint, "changed": changed, "trusted": h.Fingerprint == fp})
}

func (a *App) trustHost(w http.ResponseWriter, r *http.Request, u user) {
	h, err := a.loadUserHost(r.PathValue("id"), u.ID)
	if err != nil {
		apiError(w, 404, "HOST_NOT_FOUND", "主机不存在")
		return
	}
	var input struct {
		Fingerprint         string `json:"fingerprint"`
		PreviousFingerprint string `json:"previous_fingerprint"`
	}
	if !decodeBody(w, r, &input) {
		return
	}
	actual, err := a.observeHostFingerprint(r.Context(), h)
	if err != nil || actual != input.Fingerprint {
		apiError(w, 409, "HOST_KEY_CHANGED", "指纹与当前主机不一致，请重新检测")
		return
	}
	if actual != h.Fingerprint && h.Fingerprint != "" && input.PreviousFingerprint != h.Fingerprint {
		apiError(w, 409, "HOST_TRUST_CONFLICT", "已保存的指纹发生变化，请重新验证并确认旧、新指纹")
		return
	}
	result, err := a.db.Exec("UPDATE hosts SET fingerprint=? WHERE id=? AND owner_id=? AND fingerprint=? AND address=? AND port=?", actual, h.ID, u.ID, h.Fingerprint, h.Address, h.Port)
	if err != nil {
		apiError(w, 500, "DB_ERROR", "保存指纹失败")
		return
	}
	if n, _ := result.RowsAffected(); n == 0 {
		apiError(w, 409, "HOST_TRUST_CONFLICT", "主机配置已更新，请重新验证指纹")
		return
	}
	if actual != h.Fingerprint {
		a.invalidateSFTP(h.ID)
		a.invalidateSSH(h.ID)
		a.invalidateNetwork(h.ID)
		a.mu.Lock()
		delete(a.previous, h.ID)
		delete(a.sysInfo, h.ID)
		delete(a.metrics, h.ID)
		delete(a.procs, h.ID)
		delete(a.procCache, h.ID)
		a.mu.Unlock()
	}
	a.auditUser(u, h.ID, "host.trust", actual, true)
	jsonOut(w, 200, map[string]string{"fingerprint": actual})
}

func (a *App) sshClient(h host) (*ssh.Client, error) {
	return a.sshClientContext(context.Background(), h)
}

func (a *App) sshClientContext(ctx context.Context, h host) (*ssh.Client, error) {
	if len(h.JumpHostIDs) > 0 {
		return a.dialSSHChain(ctx, h)
	}
	return a.dialDirectSSH(ctx, h, nil)
}

func (a *App) dialDirectSSH(ctx context.Context, h host, existing net.Conn) (*ssh.Client, error) {
	if h.Protocol != "" && h.Protocol != "ssh" {
		return nil, fmt.Errorf("当前协议不支持 SSH 运维，请使用 SSH 主机")
	}
	if h.Fingerprint == "" {
		return nil, fmt.Errorf("请先确认主机指纹")
	}
	secret, decryptErr := a.hostCredentials(h)
	if decryptErr != nil {
		return nil, fmt.Errorf("无法解密主机凭据")
	}
	otp := secret.OTP
	if requestOTP := sshOTPFromContext(ctx); requestOTP != "" {
		// A just-in-time code wins for this connection only. The encrypted host
		// credential remains unchanged.
		otp = requestOTP
	}
	var auth []ssh.AuthMethod
	if h.AuthType == "key" {
		var signer ssh.Signer
		var err error
		if secret.Passphrase != "" {
			signer, err = ssh.ParsePrivateKeyWithPassphrase([]byte(secret.PrivateKey), []byte(secret.Passphrase))
		} else {
			signer, err = ssh.ParsePrivateKey([]byte(secret.PrivateKey))
		}
		if err != nil {
			return nil, fmt.Errorf("私钥无效: %w", err)
		}
		auth = []ssh.AuthMethod{ssh.PublicKeys(signer)}
		if secret.Password != "" {
			auth = append(auth, ssh.Password(secret.Password), passwordChallenge(secret.Password, otp))
		}
	} else {
		if secret.Password == "" {
			return nil, fmt.Errorf("未保存 SSH 密码，请编辑主机并重新输入密码")
		}
		auth = []ssh.AuthMethod{ssh.Password(secret.Password), passwordChallenge(secret.Password, otp)}
	}
	config := &ssh.ClientConfig{User: h.Username, Auth: auth, Timeout: 15 * time.Second, HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
		if ssh.FingerprintSHA256(key) != h.Fingerprint {
			return fmt.Errorf("主机指纹与已信任值不符")
		}
		return nil
	}}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	address := net.JoinHostPort(h.Address, fmt.Sprint(h.Port))
	conn := existing
	var err error
	if conn == nil {
		conn, err = (&net.Dialer{Timeout: 15 * time.Second}).DialContext(ctx, "tcp", address)
	}
	if err != nil {
		return nil, err
	}
	deadline, _ := ctx.Deadline()
	_ = conn.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	connection, channels, requests, err := ssh.NewClientConn(conn, address, config)
	stop()
	if err != nil || ctx.Err() != nil {
		_ = conn.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	} else {
		_ = conn.SetDeadline(time.Time{})
		client := ssh.NewClient(connection, channels, requests)
		if h.ForwardAgent {
			if err := a.forwardSSHAgent(client, h); err != nil {
				client.Close()
				return nil, err
			}
		}
		return client, nil
	}
	if err != nil && strings.Contains(err.Error(), "unable to authenticate") {
		return nil, fmt.Errorf("SSH 认证失败：请检查登录用户和密码/私钥；若服务器禁用了此认证方式，请在服务器 SSH 配置中启用或改用私钥")
	}
	return nil, err
}

func (a *App) warmHost(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	_, release, err := a.sshClientLeaseContext(r.Context(), h)
	if err != nil {
		apiError(w, 502, "SSH_WARM_FAILED", err.Error())
		return
	}
	release(false)
	w.WriteHeader(http.StatusNoContent)
}

func passwordChallenge(password, otp string) ssh.AuthMethod {
	return ssh.KeyboardInteractive(func(_, _ string, questions []string, echoes []bool) ([]string, error) {
		answers := make([]string, len(questions))
		for i, question := range questions {
			lower := strings.ToLower(question)
			if strings.Contains(lower, "otp") || strings.Contains(lower, "one-time") || strings.Contains(lower, "verification") || strings.Contains(lower, "验证码") || strings.Contains(lower, "动态") {
				if otp == "" {
					return nil, &sshOTPRequiredError{Questions: append([]string(nil), questions...), Echoes: append([]bool(nil), echoes...)}
				}
				answers[i] = otp
				continue
			}
			if !strings.Contains(lower, "password") && !strings.Contains(lower, "密码") && !strings.Contains(lower, "passcode") {
				return nil, fmt.Errorf("SSH 服务器要求交互式验证，当前提示无法使用已保存凭据回答：%s", question)
			}
			answers[i] = password
		}
		return answers, nil
	})
}

func (a *App) hostFromRequest(w http.ResponseWriter, r *http.Request, u user) (host, bool) {
	h, err := a.loadUserHost(r.PathValue("id"), u.ID)
	if err == sql.ErrNoRows {
		apiError(w, 404, "HOST_NOT_FOUND", "主机不存在")
		return host{}, false
	}
	if err != nil {
		apiError(w, 500, "DB_ERROR", "无法读取主机")
		return host{}, false
	}
	return h, true
}

func writeJSONControl(value any) []byte {
	b, _ := json.Marshal(value)
	return b
}

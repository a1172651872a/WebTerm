package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"
	"github.com/google/uuid"
)

type desktopTicket struct {
	LoginHash, RequestIP string
	HostID, UserID       string
	Expires              time.Time
	Width, Height        int
	Domain, Security     string
	IgnoreCertificate    bool
}

func guacInstruction(args ...string) string {
	parts := make([]string, len(args))
	for i, s := range args {
		parts[i] = strconv.Itoa(utf8.RuneCountInString(s)) + "." + s
	}
	return strings.Join(parts, ",") + ";"
}
func readGuac(r *bufio.Reader) ([]string, error) {
	args := []string{}
	total := 0
	for len(args) < 256 {
		length, err := r.ReadString('.')
		if err != nil {
			return nil, err
		}
		if len(length) > 9 {
			return nil, fmt.Errorf("invalid Guacamole length")
		}
		n, err := strconv.Atoi(strings.TrimSuffix(length, "."))
		if err != nil || n < 0 || n > 1<<20 || total+n > 2<<20 {
			return nil, fmt.Errorf("invalid Guacamole element")
		}
		total += n
		var b strings.Builder
		for i := 0; i < n; i++ {
			c, _, err := r.ReadRune()
			if err != nil {
				return nil, err
			}
			b.WriteRune(c)
		}
		args = append(args, b.String())
		sep, err := r.ReadByte()
		if err != nil {
			return nil, err
		}
		if sep == ';' {
			return args, nil
		}
		if sep != ',' {
			return nil, fmt.Errorf("invalid Guacamole separator")
		}
	}
	return nil, fmt.Errorf("too many Guacamole arguments")
}
func dialGuacd(ctx context.Context, h host, s hostSecret, t desktopTicket) (net.Conn, *bufio.Reader, error) {
	endpoint := env("WEBTERM_GUACD_ADDRESS", "127.0.0.1:4822")
	conn, err := (&net.Dialer{Timeout: 8 * time.Second}).DialContext(ctx, "tcp", endpoint)
	if err != nil {
		return nil, nil, fmt.Errorf("无法连接 guacd (%s)：%w", endpoint, err)
	}
	good := false
	defer func() {
		if !good {
			conn.Close()
		}
	}()
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	reader := bufio.NewReader(conn)
	if _, err = io.WriteString(conn, guacInstruction("select", h.Protocol)); err != nil {
		return nil, nil, err
	}
	args, err := readGuac(reader)
	if err != nil || len(args) < 1 || args[0] != "args" {
		return nil, nil, fmt.Errorf("guacd 协议握手失败")
	}
	params := map[string]string{"hostname": h.Address, "port": strconv.Itoa(h.Port), "username": h.Username, "password": s.Password, "domain": t.Domain, "security": t.Security, "ignore-cert": strconv.FormatBool(t.IgnoreCertificate), "read-only": "false", "enable-wallpaper": "false", "resize-method": "display-update", "disable-audio": "true", "disable-copy": "true", "disable-paste": "true"}
	if strings.HasPrefix(h.Username, "default") && h.Protocol == "vnc" {
		params["username"] = ""
	}
	for _, v := range [][]string{{"size", strconv.Itoa(t.Width), strconv.Itoa(t.Height), "96"}, {"audio"}, {"video"}, {"image", "image/png", "image/jpeg"}, {"timezone", "Asia/Shanghai"}} {
		if _, err = io.WriteString(conn, guacInstruction(v...)); err != nil {
			return nil, nil, err
		}
	}
	connect := []string{"connect"}
	for _, arg := range args[1:] {
		v := params[arg]
		if strings.HasPrefix(arg, "VERSION_") {
			v = arg
		}
		connect = append(connect, v)
	}
	if _, err = io.WriteString(conn, guacInstruction(connect...)); err != nil {
		return nil, nil, err
	}
	good = true
	_ = conn.SetDeadline(time.Time{})
	return conn, reader, nil
}
func (a *App) createDesktop(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	if h.Protocol != "rdp" && h.Protocol != "vnc" {
		apiError(w, 400, "PROTOCOL_INVALID", "请选择 RDP 或 VNC 主机")
		return
	}
	var t desktopTicket
	var input struct {
		Width             int    `json:"width"`
		Height            int    `json:"height"`
		Domain            string `json:"domain"`
		Security          string `json:"security"`
		IgnoreCertificate bool   `json:"ignore_certificate"`
	}
	if !decodeBody(w, r, &input) {
		return
	}
	t.Width = max(320, min(4096, input.Width))
	t.Height = max(240, min(2160, input.Height))
	t.Domain = input.Domain
	t.Security = input.Security
	t.IgnoreCertificate = input.IgnoreCertificate
	if t.Security == "" {
		t.Security = "any"
	}
	if len(t.Domain) > 200 || !map[string]bool{"any": true, "nla": true, "tls": true, "rdp": true}[t.Security] {
		apiError(w, 400, "DESKTOP_INVALID", "桌面参数无效")
		return
	}
	t.HostID = h.ID
	t.UserID = u.ID
	t.LoginHash, t.RequestIP = u.LoginHash, u.RequestIP
	t.Expires = time.Now().Add(30 * time.Second)
	token := randomToken(32)
	a.mu.Lock()
	if a.desktopTickets == nil {
		a.desktopTickets = map[string]desktopTicket{}
	}
	for k, v := range a.desktopTickets {
		if time.Now().After(v.Expires) {
			delete(a.desktopTickets, k)
		}
	}
	if len(a.desktopTickets) >= 1000 {
		a.mu.Unlock()
		apiError(w, 429, "TICKET_LIMIT", "待连接凭证过多，请稍后重试")
		return
	}
	a.desktopTickets[tokenHash(token)] = t
	a.mu.Unlock()
	jsonOut(w, 201, map[string]any{"ticket": token, "host_id": h.ID})
}
func (a *App) desktopWS(w http.ResponseWriter, r *http.Request) {
	value := r.URL.Query().Get("ticket")
	a.mu.Lock()
	t, ok := a.desktopTickets[tokenHash(value)]
	delete(a.desktopTickets, tokenHash(value))
	a.mu.Unlock()
	if !ok || t.HostID != r.PathValue("id") || time.Now().After(t.Expires) || !a.loginSessionValid(t.LoginHash, t.UserID, a.clientIP(r)) || !a.currentPermission(t.UserID, t.HostID, "terminal.open") {
		apiError(w, 401, "WS_TICKET_INVALID", "桌面连接凭证无效")
		return
	}
	h, err := a.loadUserHost(t.HostID, t.UserID)
	if err != nil {
		apiError(w, 404, "HOST_NOT_FOUND", "主机不存在")
		return
	}
	s, err := a.hostCredentials(h)
	if err != nil {
		apiError(w, 500, "CREDENTIAL_FAILED", "解密桌面凭据失败")
		return
	}
	if h.Protocol != "rdp" && h.Protocol != "vnc" {
		apiError(w, 400, "PROTOCOL_INVALID", "主机协议已变化")
		return
	}
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"guacamole"}, CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		return
	}
	defer conn.CloseNow()
	conn.SetReadLimit(2 << 20)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	remote, reader, err := dialGuacd(ctx, h, s, t)
	if err != nil {
		_ = conn.Write(ctx, websocket.MessageText, []byte(guacInstruction("error", err.Error(), "512")))
		return
	}
	defer remote.Close()
	stop := context.AfterFunc(ctx, func() { remote.Close(); conn.CloseNow() })
	defer stop()
	sid := uuid.NewString()
	_ = conn.Write(ctx, websocket.MessageText, []byte(guacInstruction("", sid)))
	u := user{ID: t.UserID, RequestIP: a.clientIP(r)}
	a.auditUser(u, h.ID, "desktop.open", h.Protocol, true)
	defer a.auditUser(u, h.ID, "desktop.close", h.Protocol, true)
	go func() {
		defer cancel()
		for {
			args, err := readGuac(reader)
			if err != nil {
				return
			}
			writeCtx, stop := context.WithTimeout(ctx, 15*time.Second)
			err = conn.Write(writeCtx, websocket.MessageText, []byte(guacInstruction(args...)))
			stop()
			if err != nil {
				return
			}
		}
	}()
	go func() {
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if !a.loginSessionValid(t.LoginHash, t.UserID, u.RequestIP) || !a.currentPermission(t.UserID, h.ID, "terminal.open") {
					cancel()
					return
				}
			}
		}
	}()
	for {
		kind, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		if kind != websocket.MessageText {
			continue
		}
		in := bufio.NewReader(strings.NewReader(string(data)))
		for in.Buffered() > 0 || func() bool { _, err := in.Peek(1); return err == nil }() {
			args, err := readGuac(in)
			if err != nil {
				return
			}
			if len(args) == 0 {
				continue
			}
			if args[0] == "" {
				continue
			}
			if !a.currentPermission(t.UserID, h.ID, "terminal.write") && !map[string]bool{"sync": true, "size": true, "nop": true}[args[0]] {
				continue
			}
			_ = remote.SetWriteDeadline(time.Now().Add(15 * time.Second))
			if _, err = io.WriteString(remote, guacInstruction(args...)); err != nil {
				return
			}
		}
	}
}

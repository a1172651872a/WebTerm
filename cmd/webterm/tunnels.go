package main

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
)

type tunnelInput struct {
	HostID string `json:"host_id"`
	Kind   string `json:"kind"`
	Listen string `json:"listen_address"`
	Target string `json:"target_address"`
}
type managedTunnel struct {
	id, userID, hostID string
	input              tunnelInput
	listener           net.Listener
	client             *ssh.Client
	release            func(bool)
	cancel             context.CancelFunc
	once               sync.Once
	mu                 sync.Mutex
	connections        map[net.Conn]struct{}
}

func (t *managedTunnel) close() {
	t.once.Do(func() {
		t.cancel()
		t.listener.Close()
		t.mu.Lock()
		for c := range t.connections {
			c.Close()
		}
		t.mu.Unlock()
		t.release(true)
	})
}
func validTunnelAddress(address string, listen bool) bool {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return false
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return false
	}
	if listen {
		ip := net.ParseIP(host)
		return ip != nil && ip.IsLoopback()
	}
	return hostnamePattern.MatchString(host)
}
func (a *App) startTunnel(u user, h host, input tunnelInput, id string) (*managedTunnel, error) {
	if input.Kind != "L" && input.Kind != "R" && input.Kind != "D" {
		return nil, fmt.Errorf("请选择 L、R 或 D 转发")
	}
	if !validTunnelAddress(input.Listen, true) {
		return nil, fmt.Errorf("监听地址必须是回环 IP 和有效端口，例如 127.0.0.1:3307")
	}
	if input.Kind != "D" && !validTunnelAddress(input.Target, false) {
		return nil, fmt.Errorf("目标地址需为主机:端口")
	}
	ctx, cancel := context.WithCancel(context.Background())
	client, release, err := a.sshClientLeaseContext(ctx, h)
	if err != nil {
		cancel()
		return nil, err
	}
	var listener net.Listener
	if input.Kind == "R" {
		listener, err = client.Listen("tcp", input.Listen)
	} else {
		listener, err = net.Listen("tcp", input.Listen)
	}
	if err != nil {
		cancel()
		release(true)
		return nil, err
	}
	t := &managedTunnel{id: id, userID: u.ID, hostID: h.ID, input: input, listener: listener, client: client, release: release, cancel: cancel, connections: map[net.Conn]struct{}{}}
	go func() {
		defer t.close()
		sem := make(chan struct{}, 64)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				conn.Close()
				return
			}
			t.mu.Lock()
			t.connections[conn] = struct{}{}
			t.mu.Unlock()
			go func(c net.Conn) {
				defer func() { <-sem; t.mu.Lock(); delete(t.connections, c); t.mu.Unlock(); c.Close() }()
				_ = c.SetDeadline(time.Now().Add(15 * time.Second))
				target := input.Target
				if input.Kind == "D" {
					var err error
					target, err = socksTarget(c)
					if err != nil {
						return
					}
				}
				var remote net.Conn
				var err error
				dialCtx, stop := context.WithTimeout(ctx, 15*time.Second)
				if input.Kind == "R" {
					remote, err = (&net.Dialer{}).DialContext(dialCtx, "tcp", target)
				} else {
					remote, err = client.DialContext(dialCtx, "tcp", target)
				}
				stop()
				if err != nil {
					if input.Kind == "D" {
						_, _ = c.Write([]byte{5, 5, 0, 1, 0, 0, 0, 0, 0, 0})
					}
					return
				}
				defer remote.Close()
				t.mu.Lock()
				t.connections[remote] = struct{}{}
				t.mu.Unlock()
				defer func() { t.mu.Lock(); delete(t.connections, remote); t.mu.Unlock() }()
				if input.Kind == "D" {
					_, _ = c.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
				}
				_ = c.SetDeadline(time.Time{})
				stopCopy := context.AfterFunc(ctx, func() { c.Close(); remote.Close() })
				defer stopCopy()
				finished := make(chan struct{})
				go func() {
					_, _ = io.Copy(remote, c)
					if tcp, ok := remote.(*net.TCPConn); ok {
						_ = tcp.CloseWrite()
					}
					close(finished)
				}()
				_, _ = io.Copy(c, remote)
				c.Close()
				remote.Close()
				<-finished
			}(conn)
		}
	}()
	go func() {
		ticker := time.NewTicker(20 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			timer := time.AfterFunc(10*time.Second, t.close)
			_, _, err := client.SendRequest("keepalive@openssh.com", true, nil)
			timer.Stop()
			if err != nil {
				t.close()
				return
			}
		}
	}()
	return t, nil
}

func socksTarget(c net.Conn) (string, error) {
	var header [2]byte
	if _, err := io.ReadFull(c, header[:]); err != nil || header[0] != 5 {
		return "", fmt.Errorf("SOCKS5 握手无效")
	}
	methods := make([]byte, int(header[1]))
	if _, err := io.ReadFull(c, methods); err != nil {
		return "", err
	}
	noAuth := false
	for _, m := range methods {
		noAuth = noAuth || m == 0
	}
	if !noAuth {
		_, _ = c.Write([]byte{5, 255})
		return "", fmt.Errorf("不支持认证方式")
	}
	_, _ = c.Write([]byte{5, 0})
	request := make([]byte, 4)
	if _, err := io.ReadFull(c, request); err != nil || request[0] != 5 || request[1] != 1 {
		return "", fmt.Errorf("只支持 CONNECT")
	}
	var address string
	switch request[3] {
	case 1:
		b := make([]byte, 4)
		if _, err := io.ReadFull(c, b); err != nil {
			return "", err
		}
		address = net.IP(b).String()
	case 4:
		b := make([]byte, 16)
		if _, err := io.ReadFull(c, b); err != nil {
			return "", err
		}
		address = net.IP(b).String()
	case 3:
		var size [1]byte
		if _, err := io.ReadFull(c, size[:]); err != nil {
			return "", err
		}
		b := make([]byte, int(size[0]))
		if _, err := io.ReadFull(c, b); err != nil {
			return "", err
		}
		address = string(b)
	default:
		return "", fmt.Errorf("目标地址类型无效")
	}
	var port [2]byte
	if _, err := io.ReadFull(c, port[:]); err != nil {
		return "", err
	}
	return net.JoinHostPort(address, strconv.Itoa(int(binary.BigEndian.Uint16(port[:])))), nil
}
func (a *App) listTunnels(w http.ResponseWriter, r *http.Request, u user) {
	rows, err := a.db.Query("SELECT id,host_id,kind,listen_address,target_address,created_at,status FROM tunnels WHERE user_id=? ORDER BY created_at DESC", u.ID)
	if err != nil {
		apiError(w, 500, "DB_ERROR", err.Error())
		return
	}
	defer rows.Close()
	items := []map[string]any{}
	for rows.Next() {
		var id, hid, kind, listen, target, status string
		var at int64
		_ = rows.Scan(&id, &hid, &kind, &listen, &target, &at, &status)
		a.opsMu.Lock()
		running := a.tunnels[id] != nil
		a.opsMu.Unlock()
		if !running {
			status = "stopped"
		}
		items = append(items, map[string]any{"id": id, "host_id": hid, "kind": kind, "listen_address": listen, "target_address": target, "created_at": at, "status": status})
	}
	jsonOut(w, 200, map[string]any{"items": items})
}
func (a *App) createTunnel(w http.ResponseWriter, r *http.Request, u user) {
	var input tunnelInput
	if !decodeBody(w, r, &input) {
		return
	}
	h, err := a.loadUserHost(input.HostID, u.ID)
	if err != nil || !a.can(u, input.HostID, "tunnel.manage") {
		apiError(w, 403, "PERMISSION_DENIED", "没有主机隧道权限")
		return
	}
	id := uuid.NewString()
	t, err := a.startTunnel(u, h, input, id)
	if err != nil {
		apiError(w, 502, "TUNNEL_FAILED", err.Error())
		return
	}
	_, err = a.db.Exec("INSERT INTO tunnels(id,user_id,host_id,kind,listen_address,target_address,created_at,status) VALUES(?,?,?,?,?,?,?,'running')", id, u.ID, h.ID, input.Kind, input.Listen, input.Target, time.Now().Unix())
	if err != nil {
		t.close()
		apiError(w, 500, "DB_ERROR", err.Error())
		return
	}
	a.opsMu.Lock()
	if a.tunnels == nil {
		a.tunnels = map[string]*managedTunnel{}
	}
	a.tunnels[id] = t
	a.opsMu.Unlock()
	a.auditUser(u, h.ID, "tunnel.open", input.Kind+" "+input.Listen+" -> "+input.Target, true)
	jsonOut(w, 201, map[string]any{"id": id, "status": "running"})
}
func (a *App) deleteTunnel(w http.ResponseWriter, r *http.Request, u user) {
	id := r.PathValue("id")
	a.opsMu.Lock()
	t := a.tunnels[id]
	if t != nil && t.userID == u.ID {
		delete(a.tunnels, id)
	} else {
		t = nil
	}
	a.opsMu.Unlock()
	if t != nil {
		t.close()
	}
	_, _ = a.db.Exec("DELETE FROM tunnels WHERE id=? AND user_id=?", id, u.ID)
	a.auditUser(u, "", "tunnel.close", id, true)
	w.WriteHeader(204)
}

package main

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

func (a *App) loginSessionValid(hash, userID, ip string) bool {
	if !ipAllowed(a.loginPolicy().Allow, ip) || hash == "" {
		return false
	}
	var count int
	err := a.db.QueryRow("SELECT COUNT(*) FROM sessions s JOIN users u ON u.id=s.user_id WHERE s.token_hash=? AND s.user_id=? AND s.expires_at>? AND u.disabled=0", hash, userID, time.Now().Unix()).Scan(&count)
	return err == nil && count == 1
}

// Cancelling a browser request stops its stream, never the persistent shell.
func (a *App) watchRequestAccess(ctx context.Context, cancel context.CancelFunc, r *http.Request, u user) {
	permission, hostID := routePermission(r), ""
	if strings.HasPrefix(r.URL.Path, "/api/v1/hosts/") {
		hostID = r.PathValue("id")
	}
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if !a.loginSessionValid(u.LoginHash, u.ID, u.RequestIP) || permission != "" && !a.currentPermission(u.ID, hostID, permission) {
				cancel()
				return
			}
		}
	}
}

func (a *App) ticketAccessValid(t ticket) bool {
	if t.ShareID != "" {
		return ipAllowed(a.loginPolicy().Allow, t.RequestIP) && a.shareValid(t.ShareID, t.SessionID)
	}
	return a.loginSessionValid(t.LoginHash, t.UserID, t.RequestIP)
}

// Re-read account and ACL state, including changes made by another worker.
func (a *App) currentPermission(userID, hostID, permission string) bool {
	var u user
	if a.db.QueryRow("SELECT id,role FROM users WHERE id=? AND disabled=0", userID).Scan(&u.ID, &u.Role) != nil {
		return false
	}
	return a.can(u, hostID, permission)
}

func (a *App) watchTerminalPermission(ctx context.Context, cancel context.CancelFunc, term *terminalSession, writable *atomic.Bool, t ticket) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			writable.Store(a.currentPermission(term.UserID, term.HostID, "terminal.write") && (t.ShareID == "" || t.Writable))
			if !a.ticketAccessValid(t) || !a.currentPermission(term.UserID, term.HostID, "terminal.open") || t.ShareID != "" && !a.currentPermission(term.UserID, term.HostID, "terminal.share") {
				cancel()
				return
			}
		}
	}
}

package main

import (
	"crypto/sha256"
	"fmt"
	"sync"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// Keep a small number of authenticated SFTP sessions ready for directory navigation.
// A borrowed session belongs to one request, so a slow transfer cannot block a list.
type idleSFTP struct {
	client    *sftp.Client
	ssh       *ssh.Client
	version   [32]byte
	epoch     uint64
	lastUsed  time.Time
	closeOnce sync.Once
}

const sftpIdleTimeout = 10 * time.Minute

func sftpHostVersion(h host) [32]byte {
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "%s\x00%s\x00%d\x00%s\x00%s\x00%s\x00", h.ID, h.Address, h.Port, h.Username, h.AuthType, h.Fingerprint)
	_, _ = hash.Write(h.Secret)
	var version [32]byte
	copy(version[:], hash.Sum(nil))
	return version
}

func (entry *idleSFTP) close() {
	entry.closeOnce.Do(func() {
		_ = entry.client.Close()
		_ = entry.ssh.Close()
	})
}

func (a *App) sftpClient(h host) (*sftp.Client, func(), error) {
	version := sftpHostVersion(h)
	a.sftpMu.Lock()
	if a.sftpIdle == nil {
		a.sftpIdle = make(map[string][]*idleSFTP)
	}
	if a.sftpEpoch == nil {
		a.sftpEpoch = make(map[string]uint64)
	}
	epoch := a.sftpEpoch[h.ID]
	var entry *idleSFTP
	var stale []*idleSFTP
	pool := a.sftpIdle[h.ID]
	for len(pool) > 0 {
		candidate := pool[len(pool)-1]
		pool = pool[:len(pool)-1]
		if candidate.version == version && candidate.epoch == epoch && time.Since(candidate.lastUsed) < sftpIdleTimeout {
			entry = candidate
			break
		}
		stale = append(stale, candidate)
	}
	a.sftpIdle[h.ID] = pool
	a.sftpMu.Unlock()
	for _, old := range stale {
		old.close()
	}
	if entry != nil && time.Since(entry.lastUsed) > 30*time.Second {
		// Long-idle SSH sessions can be closed by the remote server. Check before
		// handing one to a request so navigation can reconnect automatically.
		timer := time.AfterFunc(5*time.Second, entry.close)
		_, err := entry.client.Stat("/")
		// Stop reports false once the timer has fired (or is firing). Treat that
		// connection as unusable even if the concurrent close raced with a
		// successful Stat result; otherwise a timed-out session could be returned
		// to the pool and make the next directory request fail intermittently.
		timedOut := !timer.Stop()
		if err != nil || timedOut {
			entry.close()
			entry = nil
		}
	}
	if entry == nil {
		sshClient, err := a.sshClient(h)
		if err != nil {
			return nil, nil, err
		}
		client, err := sftp.NewClient(sshClient)
		if err != nil {
			_ = sshClient.Close()
			return nil, nil, err
		}
		entry = &idleSFTP{client: client, ssh: sshClient, version: version, epoch: epoch}
	}
	var once sync.Once
	done := func() {
		once.Do(func() {
			a.sftpMu.Lock()
			if a.sftpEpoch[h.ID] == epoch && len(a.sftpIdle[h.ID]) < 2 {
				entry.lastUsed = time.Now()
				a.sftpIdle[h.ID] = append(a.sftpIdle[h.ID], entry)
				a.sftpMu.Unlock()
				return
			}
			a.sftpMu.Unlock()
			entry.close()
		})
	}
	return entry.client, done, nil
}

func (a *App) invalidateSFTP(hostID string) {
	a.sftpMu.Lock()
	if a.sftpEpoch == nil {
		a.sftpEpoch = make(map[string]uint64)
	}
	a.sftpEpoch[hostID]++
	old := a.sftpIdle[hostID]
	delete(a.sftpIdle, hostID)
	a.sftpMu.Unlock()
	for _, entry := range old {
		entry.close()
	}
}

func (a *App) pruneIdleSFTP() {
	a.sftpMu.Lock()
	var stale []*idleSFTP
	for hostID, pool := range a.sftpIdle {
		remaining := pool[:0]
		for _, entry := range pool {
			if time.Since(entry.lastUsed) >= sftpIdleTimeout {
				stale = append(stale, entry)
			} else {
				remaining = append(remaining, entry)
			}
		}
		if len(remaining) == 0 {
			delete(a.sftpIdle, hostID)
		} else {
			a.sftpIdle[hostID] = remaining
		}
	}
	a.sftpMu.Unlock()
	for _, entry := range stale {
		entry.close()
	}
}

func (a *App) closeIdleSFTP() {
	a.sftpMu.Lock()
	var all []*idleSFTP
	for hostID, pool := range a.sftpIdle {
		all = append(all, pool...)
		delete(a.sftpIdle, hostID)
	}
	a.sftpMu.Unlock()
	for _, entry := range all {
		entry.close()
	}
}

package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// Authenticated SSH clients are cheap to reuse and expensive to establish.
// Keep a very small per-host idle pool so metrics and terminal creation do not
// pay a full TCP, key exchange, and authentication round trip every time.
//
// 面板上同时存在指标 / 进程 / 网络三条 SSE 流，每条流每 1.5 秒各跑一次远端
// 命令。若连接池过小，三条流会不断互相顶掉刚归还的连接、反复做完整的 TCP +
// 密钥交换 + 认证，表现为数据时有时无。因此池容量必须覆盖并发流的数量。
type idleSSH struct {
	client    *ssh.Client
	dead      chan struct{}
	version   [32]byte
	epoch     uint64
	lastUsed  time.Time
	closeOnce sync.Once
}

const (
	sshIdleTimeout = 10 * time.Minute
	sshPoolLimit   = 8
)

func sshHostVersion(h host) [32]byte {
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "%s\x00%s\x00%d\x00%s\x00%s\x00%s\x00", h.ID, h.Address, h.Port, h.Username, h.AuthType, h.Fingerprint)
	_, _ = hash.Write(h.Secret)
	_, _ = hash.Write(h.CredentialCipher)
	_, _ = fmt.Fprintf(hash, "%s\x00%v\x00%t", h.Protocol, h.JumpHostIDs, h.ForwardAgent)
	var version [32]byte
	copy(version[:], hash.Sum(nil))
	return version
}

func (entry *idleSSH) close() {
	entry.closeOnce.Do(func() {
		_ = entry.client.Close()
	})
}

// sshClientLease returns a client and a release function. Pass true to release
// when the transport is known to be broken; healthy clients return to the pool.
func (a *App) sshClientLease(h host) (*ssh.Client, func(bool), error) {
	return a.sshClientLeaseContext(context.Background(), h)
}

func (a *App) sshClientLeaseContext(ctx context.Context, h host) (*ssh.Client, func(bool), error) {
	version := sshHostVersion(h)
	a.sshMu.Lock()
	if a.sshIdle == nil {
		a.sshIdle = make(map[string][]*idleSSH)
	}
	if a.sshEpoch == nil {
		a.sshEpoch = make(map[string]uint64)
	}
	epoch := a.sshEpoch[h.ID]
	pool := a.sshIdle[h.ID]
	var entry *idleSSH
	var stale []*idleSSH
	for len(pool) > 0 {
		candidate := pool[len(pool)-1]
		pool = pool[:len(pool)-1]
		alive := true
		select {
		case <-candidate.dead:
			alive = false
		default:
		}
		if alive && candidate.version == version && candidate.epoch == epoch && time.Since(candidate.lastUsed) < sshIdleTimeout {
			entry = candidate
			break
		}
		stale = append(stale, candidate)
	}
	a.sshIdle[h.ID] = pool
	a.sshMu.Unlock()
	for _, old := range stale {
		old.close()
	}

	if entry != nil && time.Since(entry.lastUsed) > 30*time.Second {
		// A remote SSH daemon may close an idle transport. Probe it before
		// handing it to a request so the first real operation can retry cleanly.
		timer := time.AfterFunc(3*time.Second, entry.close)
		session, err := entry.client.NewSession()
		timedOut := !timer.Stop()
		if session != nil {
			_ = session.Close()
		}
		if err != nil || timedOut {
			entry.close()
			entry = nil
		}
	}
	if entry == nil {
		client, err := a.sshClientContext(ctx, h)
		if err != nil {
			return nil, nil, err
		}
		entry = &idleSSH{client: client, version: version, epoch: epoch, dead: make(chan struct{})}
		observed := entry
		go func() {
			_ = observed.client.Wait()
			close(observed.dead)
		}()
	}

	var once sync.Once
	release := func(discard bool) {
		once.Do(func() {
			if discard {
				entry.close()
				return
			}
			a.sshMu.Lock()
			if a.sshEpoch[h.ID] == epoch && len(a.sshIdle[h.ID]) < sshPoolLimit {
				entry.lastUsed = time.Now()
				a.sshIdle[h.ID] = append(a.sshIdle[h.ID], entry)
				a.sshMu.Unlock()
				return
			}
			a.sshMu.Unlock()
			entry.close()
		})
	}
	return entry.client, release, nil
}

// Join the cancellation callback before releasing a lease, so cancellation
// cannot close a healthy connection after the next request has borrowed it.
func watchSSHContext(ctx context.Context, client *ssh.Client) func() {
	finished := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		_ = client.Close()
		close(finished)
	})
	return func() {
		if !stop() {
			<-finished
		}
	}
}

func (a *App) invalidateSSH(hostID string) {
	a.sshMu.Lock()
	if a.sshEpoch == nil {
		a.sshEpoch = make(map[string]uint64)
	}
	a.sshEpoch[hostID]++
	old := a.sshIdle[hostID]
	delete(a.sshIdle, hostID)
	a.sshMu.Unlock()
	for _, entry := range old {
		entry.close()
	}
}

func (a *App) pruneIdleSSH() {
	a.sshMu.Lock()
	var stale []*idleSSH
	for hostID, pool := range a.sshIdle {
		// 必须新建切片：在 pool 自身的内存上原地过滤，会让相邻池之间产生
		// 别名写入，导致仍在使用中的连接被错误覆盖或泄漏。
		remaining := make([]*idleSSH, 0, len(pool))
		for _, entry := range pool {
			if time.Since(entry.lastUsed) >= sshIdleTimeout {
				stale = append(stale, entry)
			} else {
				remaining = append(remaining, entry)
			}
		}
		if len(remaining) == 0 {
			delete(a.sshIdle, hostID)
		} else {
			a.sshIdle[hostID] = remaining
		}
	}
	a.sshMu.Unlock()
	for _, entry := range stale {
		entry.close()
	}
}

func (a *App) closeIdleSSH() {
	a.sshMu.Lock()
	var all []*idleSSH
	for hostID, pool := range a.sshIdle {
		all = append(all, pool...)
		delete(a.sshIdle, hostID)
	}
	a.sshMu.Unlock()
	for _, entry := range all {
		entry.close()
	}
}

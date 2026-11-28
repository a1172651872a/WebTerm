package main

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// sshOTPContextKey carries a one-time OTP supplied for the current terminal
// open request. It is deliberately kept in context rather than hostSecret so
// a just-in-time code can never be persisted with the host configuration.
type sshOTPContextKey struct{}

func withSSHOTP(ctx context.Context, otp string) context.Context {
	return context.WithValue(ctx, sshOTPContextKey{}, strings.TrimSpace(otp))
}

func sshOTPFromContext(ctx context.Context) string {
	value, _ := ctx.Value(sshOTPContextKey{}).(string)
	return strings.TrimSpace(value)
}

// sshOTPRequiredError is returned by keyboard-interactive authentication when
// the server asks for a one-time code and no saved code was configured.
// createTerminal turns it into a short-lived API challenge instead of hiding
// the prompt in a generic SSH authentication error.
type sshOTPRequiredError struct {
	Questions []string
	Echoes    []bool
}

func (e *sshOTPRequiredError) Error() string {
	if len(e.Questions) == 0 {
		return "SSH 服务器要求一次性验证码"
	}
	return fmt.Sprintf("SSH 服务器要求一次性验证码：%s", strings.Join(e.Questions, "；"))
}

type sshChallenge struct {
	ID        string
	HostID    string
	UserID    string
	Questions []string
	Echoes    []bool
	Expires   time.Time
}

func (a *App) issueSSHChallenge(hostID, userID string, err *sshOTPRequiredError) string {
	challenge := sshChallenge{
		ID:        randomToken(24),
		HostID:    hostID,
		UserID:    userID,
		Questions: append([]string(nil), err.Questions...),
		Echoes:    append([]bool(nil), err.Echoes...),
		Expires:   time.Now().Add(2 * time.Minute),
	}
	a.mu.Lock()
	if a.sshChallenges == nil {
		a.sshChallenges = make(map[string]sshChallenge)
	}
	a.sshChallenges[challenge.ID] = challenge
	a.mu.Unlock()
	return challenge.ID
}

func (a *App) consumeSSHChallenge(id, hostID, userID string) bool {
	if strings.TrimSpace(id) == "" {
		return true
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	challenge, ok := a.sshChallenges[id]
	if !ok || challenge.HostID != hostID || challenge.UserID != userID || challenge.Expires.Before(time.Now()) {
		if ok {
			delete(a.sshChallenges, id)
		}
		return false
	}
	delete(a.sshChallenges, id)
	return true
}

func (a *App) pruneSSHChallenges(now time.Time) {
	a.mu.Lock()
	for id, challenge := range a.sshChallenges {
		if challenge.Expires.Before(now) {
			delete(a.sshChallenges, id)
		}
	}
	a.mu.Unlock()
}

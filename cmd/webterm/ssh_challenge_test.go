package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"strconv"
	"testing"

	"golang.org/x/crypto/ssh"
)

func TestKeyboardInteractiveMissingOTPReturnsChallenge(t *testing.T) {
	a, _ := testApp(t)
	_, hostKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(hostKey)
	if err != nil {
		t.Fatal(err)
	}
	config := &ssh.ServerConfig{KeyboardInteractiveCallback: func(conn ssh.ConnMetadata, challenge ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error) {
		answers, err := challenge(conn.User(), "", []string{"Password: ", "Verification code: "}, []bool{false, false})
		if err != nil || len(answers) != 2 {
			return nil, fmt.Errorf("invalid challenge answer: %v", err)
		}
		return nil, nil
	}}
	config.AddHostKey(signer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_, channels, requests, _ := ssh.NewServerConn(conn, config)
				go ssh.DiscardRequests(requests)
				for channel := range channels {
					_ = channel.Reject(ssh.UnknownChannelType, "unsupported")
				}
			}()
		}
	}()
	hostname, portText, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(portText)
	secret, err := a.seal("host:challenge", hostSecret{Password: "interactive-password"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.sshClient(host{ID: "challenge", Address: hostname, Port: port, Username: "tester", AuthType: "password", Fingerprint: ssh.FingerprintSHA256(signer.PublicKey()), Secret: secret})
	var challengeErr *sshOTPRequiredError
	if !errors.As(err, &challengeErr) {
		t.Fatalf("expected SSH OTP challenge, got %v", err)
	}
	if len(challengeErr.Questions) != 2 || challengeErr.Questions[1] != "Verification code: " {
		t.Fatalf("unexpected challenge questions: %+v", challengeErr.Questions)
	}
}

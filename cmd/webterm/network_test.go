package main

import (
	"strings"
	"testing"
)

// 用真实的 ss + conntrack 采样片段验证：端口聚合、对端 IP/端口解析、
// 每条连接的字节数归属都必须正确。
func TestParseNetworkSocketsPeers(t *testing.T) {
	raw := strings.Join([]string{
		"tcp   LISTEN 0      128    0.0.0.0:22        0.0.0.0:*    users:((\"sshd\",pid=4745,fd=3))",
		"tcp   ESTAB  0      0      10.0.0.1:22       203.0.113.42:10852 users:((\"sshd\",pid=4745,fd=4))",
		"tcp   ESTAB  0      0      10.0.0.1:22       198.51.100.18:24958  users:((\"sshd\",pid=4745,fd=5))",
		"udp   UNCONN 0      0      0.0.0.0:111       0.0.0.0:*    users:((\"systemd\",pid=1,fd=5))",
		"tcp   LISTEN 0      511    0.0.0.0:80        0.0.0.0:*    users:((\"nginx\",pid=4955,fd=6))",
		"__CT__",
		"ipv4 2 tcp 6 431999 ESTABLISHED src=203.0.113.42 dst=10.0.0.1 sport=10852 dport=22 src=10.0.0.1 dst=203.0.113.42 sport=22 dport=10852 [ASSURED] mark=0 use=1 bytes=14848 reply_bytes=1638",
		"ipv4 2 tcp 6 431999 ESTABLISHED src=198.51.100.18 dst=10.0.0.1 sport=24958 dport=22 src=10.0.0.1 dst=198.51.100.18 sport=22 dport=24958 [ASSURED] mark=0 use=1 bytes=1638 reply_bytes=1228",
	}, "\n")

	result := parseNetworkSockets(raw)
	if result == nil {
		t.Fatal("parseNetworkSockets returned nil")
	}
	items := result["items"].([]map[string]any)

	var sshd map[string]any
	for _, item := range items {
		if item["port"].(int) == 22 && item["name"].(string) == "sshd" {
			sshd = item
		}
	}
	if sshd == nil {
		t.Fatalf("no sshd port 22 entry in %+v", items)
	}
	// 两条活跃连接聚合为一行，监听套接字不计作连接。
	if got := sshd["connections"].(int); got != 2 {
		t.Errorf("connections = %d, want 2", got)
	}
	if got := sshd["state"].(string); got != "LISTEN" {
		t.Errorf("state = %q, want LISTEN (监听状态优先)", got)
	}
	// 流量按端口汇总：download=入站 bytes, upload=出站 reply_bytes
	if got := sshd["download"].(uint64); got != 14848+1638 {
		t.Errorf("download = %d, want %d", got, 14848+1638)
	}
	if got := sshd["upload"].(uint64); got != 1638+1228 {
		t.Errorf("upload = %d, want %d", got, 1638+1228)
	}
	peers := sshd["peers"].([]map[string]any)
	if len(peers) != 2 {
		t.Fatalf("peer count = %d, want 2: %+v", len(peers), peers)
	}
	// The parser emits peers by stable connection ID. Verify each fixture by
	// address, independent of how the UI ranks peers by current transfer rate.
	wantPeers := map[string]struct {
		port     int
		download uint64
	}{"203.0.113.42": {10852, 14848}, "198.51.100.18": {24958, 1638}}
	for _, peer := range peers {
		address := peer["remote"].(string)
		want, ok := wantPeers[address]
		if !ok || peer["peer_port"] != want.port || peer["download"] != want.download {
			t.Errorf("unexpected peer: %+v", peer)
		}
		delete(wantPeers, address)
	}
	if len(wantPeers) != 0 {
		t.Errorf("missing peers: %+v", wantPeers)
	}
}

// 端口 0 / 无 users 字段的套接字不应导致崩溃，且不应产生空的 nil 结果。
func TestParseNetworkSocketsEmpty(t *testing.T) {
	if got := parseNetworkSockets(""); got != nil {
		t.Errorf("empty input should return nil, got %+v", got)
	}
	raw := "tcp LISTEN 0 128 0.0.0.0:0 0.0.0.0:*\n"
	if got := parseNetworkSockets(raw); got != nil {
		t.Errorf("port 0 should be skipped, got %+v", got)
	}
}

func TestDportOf(t *testing.T) {
	cases := map[string]string{"192.0.2.4:5678": "5678", "[::1]:80": "80", "nope": ""}
	for input, want := range cases {
		if got := dportOf(input); got != want {
			t.Errorf("dportOf(%q) = %q, want %q", input, got, want)
		}
	}
}

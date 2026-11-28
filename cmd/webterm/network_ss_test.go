package main

import (
	"strings"
	"testing"
)

// 用真实 `ss -tunapi` 输出片段验证：-i 续行里的 bytes_sent / bytes_received
// 必须正确归到上一个套接字，并且按端口汇总成上传/下载。
func TestParseNetworkSocketsSSDashI(t *testing.T) {
	raw := strings.Join([]string{
		`tcp   LISTEN 0      128    0.0.0.0:22        0.0.0.0:*    users:(("sshd",pid=4745,fd=3))`,
		`tcp   ESTAB  0      0      10.0.0.1:22       203.0.113.42:10842 users:(("sshd",pid=4745,fd=4))`,
		`	 cubic wscale:7,7 rto:204 rtt:0.5/0.2 ato:40 mss:1460 cwnd:10 bytes_sent:62 bytes_acked:63 bytes_received:1381 segs_out:6 segs_in:5`,
		`tcp   ESTAB  0      0      10.0.0.1:22       203.0.113.42:10852 users:(("sshd",pid=4745,fd=5))`,
		`	 cubic wscale:7,7 rto:216 rtt:1.2/0.4 mss:1460 cwnd:10 bytes_sent:2048 bytes_acked:2049 bytes_received:573440`,
		`tcp   LISTEN 0      511    0.0.0.0:80        0.0.0.0:*    users:(("nginx",pid=4955,fd=6))`,
		`__CT__`,
		"__DEV__",
		"__CONNTRACK_ON__",
		"no",
	}, "\n")

	result := parseNetworkSockets(raw)
	if result == nil {
		t.Fatal("parseNetworkSockets returned nil")
	}
	if got := result["conntrack"]; got != false {
		t.Errorf("conntrack = %v, want false", got)
	}
	items := result["items"].([]map[string]any)

	var sshd map[string]any
	for _, item := range items {
		if item["port"].(int) == 22 {
			sshd = item
		}
	}
	if sshd == nil {
		t.Fatal("no port 22 entry")
	}
	// 上传 = bytes_sent 合计 (62 + 2048)
	if got := sshd["upload"].(uint64); got != 62+2048 {
		t.Errorf("upload = %d, want %d", got, 62+2048)
	}
	// 下载 = bytes_received 合计 (1381 + 573440)
	if got := sshd["download"].(uint64); got != 1381+573440 {
		t.Errorf("download = %d, want %d", got, 1381+573440)
	}
	// 两条活跃连接，监听套接字不计作连接。
	if got := sshd["connections"].(int); got != 2 {
		t.Errorf("connections = %d, want 2", got)
	}
}

// 没有 -i 数据时不能把字节数算错，且上传/下载应为 0 而不是崩溃。
func TestParseNetworkSocketsWithoutDashI(t *testing.T) {
	raw := strings.Join([]string{
		`tcp   LISTEN 0      128    0.0.0.0:22        0.0.0.0:*    users:(("sshd",pid=4745,fd=3))`,
		"__CT__",
		"__DEV__",
		"__CONNTRACK_ON__",
		"no",
	}, "\n")
	result := parseNetworkSockets(raw)
	items := result["items"].([]map[string]any)
	if got := items[0]["upload"].(uint64); got != 0 {
		t.Errorf("upload = %d, want 0", got)
	}
	if got := items[0]["download"].(uint64); got != 0 {
		t.Errorf("download = %d, want 0", got)
	}
}

// /proc/net/dev 的网卡总量必须能解析出来（iface: rx ... tx），
// 用于 conntrack 不可用时展示整体吞吐。
func TestParseNetworkDeviceTotals(t *testing.T) {
	raw := strings.Join([]string{
		`tcp   LISTEN 0      128    0.0.0.0:22        0.0.0.0:*    users:(("sshd",pid=4745,fd=3))`,
		"__CT__",
		"__DEV__",
		"Inter-|   Receive                                                |  Transmit",
		" face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed",
		"    lo: 1000       10    0    0    0     0          0         0     1000       10    0    0    0     0       0          0",
		"  eth0: 5000000  4000    0    0    0     0          0         0  2000000     3000    0    0    0     0       0          0",
		"__CONNTRACK_ON__",
		"no",
	}, "\n")
	result := parseNetworkSockets(raw)
	if got := result["device_rx"].(uint64); got != 1000+5000000 {
		t.Errorf("device_rx = %d, want %d", got, 1000+5000000)
	}
	if got := result["device_tx"].(uint64); got != 1000+2000000 {
		t.Errorf("device_tx = %d, want %d", got, 1000+2000000)
	}
}

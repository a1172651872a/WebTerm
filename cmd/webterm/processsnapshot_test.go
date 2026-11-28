package main

import (
	"strings"
	"testing"
)

// 用真实 /proc 采样片段验证：位置列必须带前导斜杠，且按 PID 精确配对。
func TestParseProcessSnapshotExeMapping(t *testing.T) {
	raw := strings.Join([]string{
		"__CPU__", "cpu  100 0 100 800 0 0 0 0 0 0",
		"__NCPU__", "2",
		"__JIFF__", "/proc/19780/stat 500", "/proc/5613/stat 300",
		"__EXE__",
		"19780 /usr/sbin/sshd",
		"5613 /www/server/mysql/bin/mysqld",
		"29558 /usr/sbin/sshd (deleted)",
		"31540 ",
		"__PS__",
		"19780 1 root 0.5 0.0 5600 Ss sshd sshd: root [priv]",
		"5613 1 mysql 0.8 2.8 898000 Sl mysqld /www/server/mysql/bin/mysqld --basedir=/www/server/mysql",
		"29558 1 root 1.4 0.0 6200 Ss sshd sshd: root@notty",
		"31540 1 root 1.3 0.0 3300 S+ top top",
		"__END__",
	}, "\n")

	snapshot := parseProcessSnapshot(raw)
	if len(snapshot.items) != 4 {
		t.Fatalf("got %d processes, want 4", len(snapshot.items))
	}
	want := map[int]string{
		19780: "/usr/sbin/sshd",
		5613:  "/www/server/mysql/bin/mysqld",
		29558: "/usr/sbin/sshd",
	}
	for _, item := range snapshot.items {
		pid := item["pid"].(int)
		got, _ := item["exe"].(string)
		if expected, ok := want[pid]; ok {
			if got != expected {
				t.Errorf("pid %d exe = %q, want %q", pid, got, expected)
			}
			// 前导斜杠必须保留，否则前端会把目录和文件名拼错。
			if !strings.HasPrefix(got, "/") {
				t.Errorf("pid %d exe %q lost its leading slash", pid, got)
			}
		}
		// 没有可读 exe 的进程不应带 exe 字段。
		if pid == 31540 && got != "" {
			t.Errorf("pid 31540 should have no exe, got %q", got)
		}
	}
}

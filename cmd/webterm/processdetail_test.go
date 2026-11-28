package main

import (
	"strings"
	"testing"
)

func TestParseProcessDetailEnviron(t *testing.T) {
	raw := strings.Join([]string{
		"__EXE__", "/usr/local/erlang/lib/erlang/erts-11.2/bin/beam.smp",
		"__CWD__", "/data/server/game_s1/config",
		"__CMDLINE__", "/usr/local/erlang/bin/beam.smp -P 204800 -K true",
		"__ENVIRON__",
		"BINDIR=/usr/local/erlang/lib/erlang/erts-11.2/bin",
		"EMU=beam",
		"HOME=/root",
		"HOSTNAME=ECS37597884",
		"LANG=zh_CN.UTF-8",
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin",
		"__STATUS__", "Name:\tbeam.smp", "Pid:\t8302", "Threads:\t44",
		"__IO__", "read_bytes: 12345", "write_bytes: 6789",
		"__FDS__", "38",
		"__END__",
	}, "\n")

	detail := parseProcessDetail(8302, raw)

	env, ok := detail["environ"].([]map[string]string)
	if !ok {
		t.Fatalf("environ has wrong type: %T", detail["environ"])
	}
	if len(env) != 6 {
		t.Fatalf("got %d env vars, want 6: %+v", len(env), env)
	}
	if env[0]["key"] != "BINDIR" || env[0]["value"] != "/usr/local/erlang/lib/erlang/erts-11.2/bin" {
		t.Errorf("first env var wrong: %+v", env[0])
	}
	if detail["exe"] != "/usr/local/erlang/lib/erlang/erts-11.2/bin/beam.smp" {
		t.Errorf("exe = %q", detail["exe"])
	}
	if detail["cwd"] != "/data/server/game_s1/config" {
		t.Errorf("cwd = %q", detail["cwd"])
	}
	status := detail["status"].(map[string]string)
	if status["Name"] != "beam.smp" {
		t.Errorf("status.Name = %q", status["Name"])
	}
}

// 值里含 = 时只能按第一个 = 切分，否则值会被截断。
func TestParseProcessDetailEnvironValueWithEquals(t *testing.T) {
	raw := "__ENVIRON__\nOPTS=--flag=1 --other=2\n"
	detail := parseProcessDetail(1, raw)
	env := detail["environ"].([]map[string]string)
	if len(env) != 1 {
		t.Fatalf("got %d env vars, want 1", len(env))
	}
	if env[0]["key"] != "OPTS" || env[0]["value"] != "--flag=1 --other=2" {
		t.Errorf("got %+v", env[0])
	}
}

func TestParseProcessDetailThreadsFilesAndConnections(t *testing.T) {
	raw := "__THREADS__\n8302\n8303\n__FILES__\n0 -> /dev/null\n7 -> socket:[123]\n__CONNECTIONS__\ntcp 10.0.0.1:22 10.0.0.2:54321\n"
	detail := parseProcessDetail(8302, raw)
	threads, ok := detail["threads"].([]string)
	if !ok || len(threads) != 2 || threads[0] != "8302" || threads[1] != "8303" {
		t.Fatalf("threads = %#v", detail["threads"])
	}
	files, ok := detail["files"].([]string)
	if !ok || len(files) != 2 || files[0] != "0 -> /dev/null" {
		t.Fatalf("files = %#v", detail["files"])
	}
	connections, ok := detail["connections"].([]string)
	if !ok || len(connections) != 1 || connections[0] != "tcp 10.0.0.1:22 10.0.0.2:54321" {
		t.Fatalf("connections = %#v", detail["connections"])
	}
}

package main

import (
	"bytes"
	"testing"
)

func TestSerialConfigAndNetworkProcessAggregation(t *testing.T) {
	c := serialConfig{}
	if err := c.normalize(); err != nil || c.Target != "browser" || c.BaudRate != 115200 {
		t.Fatalf("default serial config: %+v %v", c, err)
	}
	for _, path := range []string{"/dev/ttyUSB0", "/dev/serial/by-id/usb-QA", "COM12"} {
		c := serialConfig{Target: "server", Device: path, BaudRate: 9600, DataBits: 8, StopBits: 1, Parity: "none"}
		if err := c.normalize(); err != nil {
			t.Fatal(path, err)
		}
	}
	for _, path := range []string{"../../tty", "/dev/serial/../passwd", "COM0"} {
		c := serialConfig{Target: "server", Device: path}
		if err := c.normalize(); err == nil {
			t.Fatal("invalid path accepted", path)
		}
	}
	items := []map[string]any{{"id": "listen", "pid": 12, "name": "nginx", "proto": "tcp", "port": 443, "peers": []map[string]any{{"id": "c1", "pid": 12, "name": "nginx", "remote": "198.51.100.10", "upload": uint64(9), "download": uint64(11), "upload_rate": float64(2), "download_rate": float64(3), "upload_available": true, "download_available": true}}}}
	grouped := networkProcesses(items)
	if len(grouped) != 1 || grouped[0]["pid"] != 12 || grouped[0]["connections"] != 1 || grouped[0]["upload_rate"] != float64(2) {
		t.Fatalf("process aggregation: %+v", grouped)
	}
}

func TestAgentCheckpointIsEncryptedAndSingleUse(t *testing.T) {
	a, u, h := operationsFixture(t)
	state := &agentTaskState{Input: agentTaskInput{Prompt: "private task"}, Initial: []map[string]any{{"role": "system", "content": "x"}}, Pending: &agentPendingRound{Calls: []agentToolCall{{ID: "1", Type: "function"}}}}
	token, err := a.saveAgentCheckpoint(u, h, state)
	if err != nil {
		t.Fatal(err)
	}
	var raw []byte
	if err := a.db.QueryRow("SELECT payload FROM ai_task_checkpoints WHERE token_hash=?", tokenHash(token)).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("private task")) {
		t.Fatal("checkpoint payload is not encrypted")
	}
	loaded, err := a.loadAgentCheckpoint(token, u, h)
	if err != nil || loaded.Input.Prompt != "private task" {
		t.Fatalf("load checkpoint: %+v %v", loaded, err)
	}
	if !a.claimAgentCheckpoint(token, u, h) || a.claimAgentCheckpoint(token, u, h) {
		t.Fatal("checkpoint was not single-use")
	}
	if _, err := a.loadAgentCheckpoint(token, u, h); err == nil {
		t.Fatal("claimed checkpoint remained usable")
	}
}

func TestClusterEventMappingAndHostVisibility(t *testing.T) {
	a, u, h := operationsFixture(t)
	if clusterChangeType("host.update") != "hosts.changed" || clusterChangeType("file.upload.complete") != "files.changed" {
		t.Fatal("cluster action mapping missing")
	}
	e := clusterEvent{Type: "hosts.changed", UserID: u.ID, HostID: h.ID}
	if !a.clusterEventVisible(u, e) {
		t.Fatal("owner should see a host event")
	}
	if a.clusterEventVisible(user{ID: "other"}, e) {
		t.Fatal("unrelated user saw host event")
	}
	if !a.clusterEventVisible(user{ID: "other"}, clusterEvent{Type: "ai.global.changed"}) {
		t.Fatal("global event missing")
	}
}

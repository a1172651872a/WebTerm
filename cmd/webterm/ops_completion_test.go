package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestTerminalGuardZmodemAndAlternateScreen(t *testing.T) {
	g := terminalLineGuard{rules: defaultDangerRules}
	header := []byte("**\x18B0100000000aa51\r\n\x11")
	for _, b := range header {
		g.observeOutput([]byte{b})
	}
	if !time.Now().Before(g.zmodemUntil) {
		t.Fatal("valid fragmented ZMODEM init was not recognized")
	}
	payload := []byte{0, 255, 24, 13, 10, 3}
	out, command, rule := g.input(payload)
	if !bytes.Equal(out, payload) || command != "" || rule != nil {
		t.Fatal("binary transfer bytes were modified")
	}
	fin := []byte{8, 0, 0, 0, 0}
	crc := zmodemCRC(fin)
	fin = append(fin, byte(crc>>8), byte(crc))
	g.observeOutput([]byte("**\x18B" + hex.EncodeToString(fin)))
	if time.Now().Before(g.zmodemUntil) {
		t.Fatal("transfer state did not end")
	}
	for _, s := range []string{"\x1b[?10", "49h"} {
		g.observeOutput([]byte(s))
	}
	if !g.alternate {
		t.Fatal("split alternate screen init not tracked")
	}
	out, _, rule = g.input([]byte("rm -rf /\r"))
	if !bytes.Equal(out, []byte("rm -rf /\r")) || rule != nil {
		t.Fatal("editor input was treated as a shell command")
	}
	g.observeOutput([]byte("\x1b[?1049l"))
	_, _, rule = g.input([]byte("rm -rf /\r"))
	if rule == nil {
		t.Fatal("shell guard was not restored")
	}
}

func TestRecordingResumeMarksGapAndTrimsPartialEvent(t *testing.T) {
	a, u, h := operationsFixture(t)
	term := &terminalSession{ID: uuid.NewString(), UserID: u.ID, HostID: h.ID, Persistent: true}
	_, err := a.db.Exec("INSERT INTO terminal_sessions(id,host_id,user_id,persistent,host_identity,created_at) VALUES(?,?,?,?,?,?)", term.ID, h.ID, u.ID, 1, "qa", time.Now().UnixNano())
	if err != nil {
		t.Fatal(err)
	}
	a.terms[term.ID] = term
	rec, err := a.startRecorder(term)
	if err != nil {
		t.Fatal(err)
	}
	rec.append("o", []byte("before"), 0, 0)
	rec.suspend()
	file, err := os.OpenFile(filepath.Join(a.dataDir, "recordings", rec.id+".jsonl"), os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = file.WriteString(`{"time":1`)
	file.Close()
	if err := a.resumeRecordings(); err != nil {
		t.Fatal(err)
	}
	term.recorder.append("o", []byte("after"), 0, 0)
	term.recorder.close()
	<-term.recorder.done
	file, err = os.Open(filepath.Join(a.dataDir, "recordings", rec.id+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	events, err := decodeRecording(file)
	if err != nil || len(events) != 3 || events[1].Type != "gap" {
		t.Fatalf("resume events %+v: %v", events, err)
	}
}

func TestPackageValidationAndAuditExportFiltering(t *testing.T) {
	for _, names := range [][]string{{"--help"}, {"foo;id"}, {"../evil"}, {"$(id)"}} {
		if _, err := packageCommand("install", names); err == nil {
			t.Fatal("unsafe package accepted", names)
		}
	}
	command, err := packageCommand("remove", []string{"nginx", "libc6:amd64"})
	if err != nil || !strings.Contains(command, "remove -- 'nginx'") {
		t.Fatalf("package command: %s %v", command, err)
	}
	a, u, h := operationsFixture(t)
	a.auditUser(user{ID: u.ID, RequestIP: "192.0.2.11"}, h.ID, "export.qa", "=SUM(1,2)", true)
	r := httptest.NewRequest("GET", "/?action=export.qa&format=csv", nil)
	w := httptest.NewRecorder()
	a.exportAudit(w, r, u)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "192.0.2.11") || !strings.Contains(w.Body.String(), "'=SUM") {
		t.Fatal(w.Body.String())
	}
	r = httptest.NewRequest("GET", "/?action=export.qa&format=jsonl", nil)
	w = httptest.NewRecorder()
	a.exportAudit(w, r, u)
	scanner := bufio.NewScanner(w.Body)
	count := 0
	for scanner.Scan() {
		var entry map[string]any
		if json.Unmarshal(scanner.Bytes(), &entry) != nil || entry["action"] != "export.qa" {
			t.Fatal(scanner.Text())
		}
		count++
	}
	if count != 1 {
		t.Fatal(count)
	}
}

func TestNativeLocalShellPTY(t *testing.T) {
	stream, err := startLocalShell(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	if sized, ok := stream.(interface{ resize(int, int) error }); !ok || sized.resize(40, 120) != nil {
		t.Fatal("local PTY resize failed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		var output strings.Builder
		buffer := make([]byte, 8192)
		for {
			n, err := stream.Read(buffer)
			output.Write(buffer[:n])
			if strings.Contains(output.String(), "WT_LOCAL_QA") {
				result <- nil
				return
			}
			if err != nil {
				result <- fmt.Errorf("PTY read: %w", err)
				return
			}
		}
	}()
	command := "printf 'WT_LOCAL_QA\\n'\r"
	if runtime.GOOS == "windows" {
		command = "Write-Output ('WT_LOCAL_' + 'QA')\r"
	}
	if _, err := stream.Write([]byte(command)); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("local shell did not execute")
	}
}

func TestBatchTaskRecoveryAndCrossWorkerCancel(t *testing.T) {
	a, u, _ := operationsFixture(t)
	taskID := uuid.NewString()
	items, _ := json.Marshal([]map[string]any{
		{"host_id": "one", "status": "complete", "result": map[string]any{"exit_code": 0}},
		{"host_id": "two", "status": "running"},
		{"host_id": "three", "status": "queued"},
	})
	stale := time.Now().Add(-time.Minute).Unix()
	if _, err := a.db.Exec("INSERT INTO batch_tasks(id,user_id,action,created_at,updated_at,status,cancel_requested,result) VALUES(?,?,?,?,?,?,?,?)", taskID, u.ID, "exec", stale, stale, "running", 0, items); err != nil {
		t.Fatal(err)
	}
	if err := a.recoverBatchTasks(); err != nil {
		t.Fatal(err)
	}
	var status string
	var raw []byte
	if err := a.db.QueryRow("SELECT status,result FROM batch_tasks WHERE id=?", taskID).Scan(&status, &raw); err != nil {
		t.Fatal(err)
	}
	if status != "interrupted" {
		t.Fatalf("recovered status %q", status)
	}
	var recovered []map[string]any
	if err := json.Unmarshal(raw, &recovered); err != nil || recovered[1]["status"] != "interrupted" || recovered[2]["status"] != "interrupted" || recovered[0]["status"] != "complete" {
		t.Fatalf("recovered items: %s", raw)
	}

	remoteID := uuid.NewString()
	if _, err := a.db.Exec("INSERT INTO batch_tasks(id,user_id,action,created_at,updated_at,status,cancel_requested,result) VALUES(?,?,?,?,?,?,?,?)", remoteID, u.ID, "exec", time.Now().Unix(), time.Now().Unix(), "running", 0, []byte("[]")); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("DELETE", "/api/v1/batch/tasks/"+remoteID, nil)
	r.SetPathValue("id", remoteID)
	w := httptest.NewRecorder()
	a.cancelBatch(w, r, u)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "cancelling") {
		t.Fatalf("cancel response %d %s", w.Code, w.Body.String())
	}
	var requested int
	if err := a.db.QueryRow("SELECT cancel_requested FROM batch_tasks WHERE id=?", remoteID).Scan(&requested); err != nil || requested != 1 {
		t.Fatalf("cancel flag %d %v", requested, err)
	}
}

package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

func operationSSH(t *testing.T) (string, string) {
	return operationSSHWithCounter(t, nil)
}

func operationSSHWithCounter(t *testing.T, count *atomic.Int64) (string, string) {
	t.Helper()
	_, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(privateKey)
	if err != nil {
		t.Fatal(err)
	}
	config := &ssh.ServerConfig{PasswordCallback: func(_ ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
		if string(password) != "test-password" {
			return nil, fmt.Errorf("invalid password")
		}
		return nil, nil
	}}
	config.AddHostKey(signer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	files := sftp.InMemHandler()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			if count != nil {
				count.Add(1)
			}
			go func() {
				defer conn.Close()
				_, channels, requests, err := ssh.NewServerConn(conn, config)
				if err != nil {
					return
				}
				go ssh.DiscardRequests(requests)
				for incoming := range channels {
					if incoming.ChannelType() != "session" {
						_ = incoming.Reject(ssh.UnknownChannelType, "unsupported")
						continue
					}
					channel, requests, err := incoming.Accept()
					if err != nil {
						continue
					}
					go func() {
						defer channel.Close()
						for request := range requests {
							switch request.Type {
							case "subsystem":
								var data struct{ Name string }
								_ = ssh.Unmarshal(request.Payload, &data)
								_ = request.Reply(data.Name == "sftp", nil)
								if data.Name == "sftp" {
									_ = sftp.NewRequestServer(channel, files).Serve()
								}
								return
							case "exec":
								var data struct{ Command string }
								_ = ssh.Unmarshal(request.Payload, &data)
								_ = request.Reply(true, nil)
								status := uint32(0)
								if data.Command == "false" {
									status = 7
									_, _ = channel.Stderr().Write([]byte("failed\n"))
								} else {
									_, _ = channel.Write([]byte("ran:" + data.Command + "\n"))
								}
								_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
								return
							default:
								_ = request.Reply(false, nil)
							}
						}
					}()
				}
			}()
		}
	}()
	return listener.Addr().String(), ssh.FingerprintSHA256(signer.PublicKey())
}

func TestSFTPReuseAndMove(t *testing.T) {
	a, password := testApp(t)
	var connections atomic.Int64
	address, fingerprint := operationSSHWithCounter(t, &connections)
	id := operationHost(t, a, address, fingerprint)
	server := testServer(t, a)
	admin := testLogin(t, server, "admin", password)
	bob := testRegister(t, server, "bob", "bob-password-123")
	base := server.URL + "/api/v1/hosts/" + id + "/files"
	for _, dir := range []string{"/source", "/target", "/source/nested", "/source/nested/child"} {
		response := requestJSON(t, server.Client(), "POST", base+"/mkdir", map[string]string{"path": dir}, admin)
		if response.StatusCode != http.StatusCreated {
			t.Fatalf("mkdir %s: %s %+v", dir, response.Status, decodeResponse(t, response))
		}
		_ = decodeResponse(t, response)
	}
	for _, file := range []string{"/source/one.txt", "/source/two.txt", "/target/two.txt"} {
		response := requestJSON(t, server.Client(), "POST", base+"/create", map[string]string{"path": file}, admin)
		if response.StatusCode != http.StatusCreated {
			t.Fatalf("create %s: %s %+v", file, response.Status, decodeResponse(t, response))
		}
		_ = decodeResponse(t, response)
	}
	a.invalidateSFTP(id)
	before := connections.Load()
	for _, dir := range []string{"/source", "/target", "/source"} {
		response := requestJSON(t, server.Client(), "GET", base+"?path="+dir, nil, admin)
		if response.StatusCode != http.StatusOK {
			t.Fatalf("list %s: %s %+v", dir, response.Status, decodeResponse(t, response))
		}
		_ = decodeResponse(t, response)
	}
	if got := connections.Load() - before; got != 1 {
		t.Fatalf("directory navigation opened %d SSH connections, want 1", got)
	}
	denied := requestJSON(t, server.Client(), "POST", base+"/move", map[string]any{"paths": []string{"/source/one.txt"}, "destination": "/target"}, bob)
	if denied.StatusCode != http.StatusNotFound {
		t.Fatalf("other user moved a file: %s", denied.Status)
	}
	_ = decodeResponse(t, denied)
	conflict := requestJSON(t, server.Client(), "POST", base+"/move", map[string]any{"paths": []string{"/source/one.txt", "/source/two.txt"}, "destination": "/target"}, admin)
	if conflict.StatusCode != http.StatusConflict {
		t.Fatalf("partial move on name conflict: %s %+v", conflict.Status, decodeResponse(t, conflict))
	}
	_ = decodeResponse(t, conflict)
	invalid := requestJSON(t, server.Client(), "POST", base+"/move", map[string]any{"paths": []string{"/source/nested"}, "destination": "/source/nested/child"}, admin)
	if invalid.StatusCode != http.StatusBadRequest {
		t.Fatalf("moved directory into itself: %s", invalid.Status)
	}
	_ = decodeResponse(t, invalid)
	moved := requestJSON(t, server.Client(), "POST", base+"/move", map[string]any{"paths": []string{"/source/one.txt"}, "destination": "/target"}, admin)
	if moved.StatusCode != http.StatusOK {
		t.Fatalf("move: %s %+v", moved.Status, decodeResponse(t, moved))
	}
	result := decodeResponse(t, moved)
	if len(result["moved"].([]any)) != 1 || len(result["errors"].(map[string]any)) != 0 {
		t.Fatalf("move result: %+v", result)
	}
	listing := requestJSON(t, server.Client(), "GET", base+"?path=%2Ftarget", nil, admin)
	items := decodeResponse(t, listing)["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("target files: %+v", items)
	}
}

func operationHost(t *testing.T, a *App, address, fingerprint string) string {
	t.Helper()
	name, portText, err := net.SplitHostPort(address)
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(portText)
	id := uuid.NewString()
	secret, err := a.seal("host:"+id, hostSecret{Password: "test-password"})
	if err != nil {
		t.Fatal(err)
	}
	var userID string
	if err := a.db.QueryRow("SELECT id FROM users WHERE username='admin'").Scan(&userID); err != nil {
		t.Fatal(err)
	}
	_, err = a.db.Exec("INSERT INTO hosts(id,name,address,port,username,auth_type,secret,fingerprint,created_at,owner_id) VALUES(?,?,?,?,?,?,?,?,?,?)", id, "test", name, port, "tester", "password", secret, fingerprint, time.Now().Unix(), userID)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestCommandAndFileOperations(t *testing.T) {
	a, password := testApp(t)
	address, fingerprint := operationSSH(t)
	id := operationHost(t, a, address, fingerprint)
	server := testServer(t, a)
	admin := testLogin(t, server, "admin", password)
	bob := testRegister(t, server, "bob", "bob-password-123")
	base := server.URL + "/api/v1/hosts/" + id

	denied := requestJSON(t, server.Client(), "POST", base+"/commands", map[string]string{"command": "pwd"}, bob)
	if denied.StatusCode != http.StatusNotFound {
		t.Fatalf("another user ran command: %s", denied.Status)
	}
	_ = decodeResponse(t, denied)
	for _, tc := range []struct {
		command string
		code    float64
		output  string
	}{
		{"printf test", 0, "ran:printf test"},
		{"false", 7, "failed"},
	} {
		response := requestJSON(t, server.Client(), "POST", base+"/commands", map[string]string{"command": tc.command}, admin)
		if response.StatusCode != http.StatusOK {
			t.Fatalf("command: %s %+v", response.Status, decodeResponse(t, response))
		}
		result := decodeResponse(t, response)
		if result["exit_code"] != tc.code || !strings.Contains(fmt.Sprint(result["stdout"])+fmt.Sprint(result["stderr"]), tc.output) {
			t.Fatalf("command result: %+v", result)
		}
	}
	tooLong := requestJSON(t, server.Client(), "POST", base+"/commands", map[string]string{"command": strings.Repeat("x", 4001)}, admin)
	if tooLong.StatusCode != http.StatusBadRequest {
		t.Fatalf("long command accepted: %s", tooLong.Status)
	}
	_ = decodeResponse(t, tooLong)

	mkdir := requestJSON(t, server.Client(), "POST", base+"/files/mkdir", map[string]string{"path": "/docs"}, admin)
	if mkdir.StatusCode != http.StatusCreated {
		t.Fatalf("mkdir: %s %+v", mkdir.Status, decodeResponse(t, mkdir))
	}
	_ = decodeResponse(t, mkdir)
	created := requestJSON(t, server.Client(), "POST", base+"/files/create", map[string]string{"path": "/docs/hello.txt"}, admin)
	if created.StatusCode != http.StatusCreated {
		t.Fatalf("create: %s %+v", created.Status, decodeResponse(t, created))
	}
	_ = decodeResponse(t, created)
	written := requestJSON(t, server.Client(), "PUT", base+"/files/text", map[string]any{"path": "/docs/hello.txt", "content": "hello world"}, admin)
	if written.StatusCode != http.StatusOK {
		t.Fatalf("write: %s %+v", written.Status, decodeResponse(t, written))
	}
	_ = decodeResponse(t, written)
	read := requestJSON(t, server.Client(), "GET", base+"/files/text?path=%2Fdocs%2Fhello.txt", nil, admin)
	if read.StatusCode != http.StatusOK || decodeResponse(t, read)["content"] != "hello world" {
		t.Fatal("text file content missing")
	}
	renamed := requestJSON(t, server.Client(), "PUT", base+"/files/rename", map[string]string{"path": "/docs/hello.txt", "name": "renamed.txt"}, admin)
	if renamed.StatusCode != http.StatusOK || decodeResponse(t, renamed)["path"] != "/docs/renamed.txt" {
		t.Fatal("rename failed")
	}
	deleted := requestJSON(t, server.Client(), "POST", base+"/files/batch-delete", map[string]any{"paths": []string{"/docs"}}, admin)
	if deleted.StatusCode != http.StatusOK {
		t.Fatalf("batch delete: %s %+v", deleted.Status, decodeResponse(t, deleted))
	}
	result := decodeResponse(t, deleted)
	if len(result["deleted"].([]any)) != 1 || len(result["errors"].(map[string]any)) != 0 {
		t.Fatalf("batch delete result: %+v", result)
	}
	root := requestJSON(t, server.Client(), "GET", base+"/files?path=%2F", nil, admin)
	if root.StatusCode != http.StatusOK || len(decodeResponse(t, root)["items"].([]any)) != 0 {
		t.Fatal("deleted directory remains")
	}
	invalid := requestJSON(t, server.Client(), "POST", base+"/files/batch-delete", map[string]any{"paths": []string{"/"}}, admin)
	if invalid.StatusCode != http.StatusBadRequest {
		t.Fatalf("root deletion accepted: %s", invalid.Status)
	}
	_ = decodeResponse(t, invalid)
}

func TestArchiveSafetyCommand(t *testing.T) {
	zipCommand := archiveSafetyCommand("zip", "/tmp/archive.zip")
	for _, part := range []string{"unzip -Z1", "unzip -Z -l", "mktemp", `\.\.`, "^[lh]"} {
		if !strings.Contains(zipCommand, part) {
			t.Fatalf("zip safety check missing %q: %s", part, zipCommand)
		}
	}
	tarCommand := archiveSafetyCommand("tar.gz", "/tmp/archive.tar.gz")
	for _, part := range []string{"tar -tf", "tar -tvf", "mktemp", "^[lh]"} {
		if !strings.Contains(tarCommand, part) {
			t.Fatalf("tar safety check missing %q: %s", part, tarCommand)
		}
	}
}

func TestAIModelAndReasoningSelection(t *testing.T) {
	a, password := testApp(t)
	var received map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
			t.Error(err)
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"next"}}]}`))
	}))
	defer upstream.Close()
	server := testServer(t, a)
	admin := testLogin(t, server, "admin", password)
	base := server.URL + "/api/v1/ai"
	configured := requestJSON(t, server.Client(), "PUT", base+"/config", map[string]string{"name": "GPT Mini", "url": upstream.URL, "model": "gpt-5-mini", "api_key": "key"}, admin)
	if configured.StatusCode != http.StatusOK {
		t.Fatalf("configure: %s %+v", configured.Status, decodeResponse(t, configured))
	}
	_ = decodeResponse(t, configured)
	second := requestJSON(t, server.Client(), "PUT", base+"/config", map[string]string{"name": "GPT 5", "url": upstream.URL, "model": "gpt-5", "api_key": "key"}, admin)
	if second.StatusCode != http.StatusOK {
		t.Fatalf("second configure: %s %+v", second.Status, decodeResponse(t, second))
	}
	secondData := decodeResponse(t, second)
	var secondID string
	for _, item := range secondData["personal_profiles"].([]any) {
		profile := item.(map[string]any)
		if profile["model"] == "gpt-5" {
			secondID = profile["id"].(string)
		}
	}
	if secondID == "" {
		t.Fatalf("second model profile missing: %+v", secondData)
	}
	response := requestJSON(t, server.Client(), "POST", base+"/chat", map[string]any{"prompt": "continue", "model": "gpt-5", "profile_id": secondID, "reasoning_effort": "high", "history": []map[string]string{{"role": "user", "content": "start"}, {"role": "assistant", "content": "first"}}}, admin)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("chat: %s %+v", response.Status, decodeResponse(t, response))
	}
	_ = decodeResponse(t, response)
	if received["model"] != "gpt-5" || received["reasoning_effort"] != "high" {
		t.Fatalf("model parameters: %+v", received)
	}
	messages := received["messages"].([]any)
	if len(messages) != 4 || messages[1].(map[string]any)["content"] != "start" || messages[3].(map[string]any)["content"] != "continue" {
		t.Fatalf("history: %+v", messages)
	}
	invalid := requestJSON(t, server.Client(), "POST", base+"/chat", map[string]string{"prompt": "hi", "model": "unknown-model", "reasoning_effort": "high"}, admin)
	if invalid.StatusCode != http.StatusBadRequest {
		t.Fatalf("unsupported reasoning accepted: %s", invalid.Status)
	}
	_ = decodeResponse(t, invalid)
	qwen := map[string]any{}
	if err := applyReasoning(qwen, "qwen3-235b", "medium"); err != nil || qwen["enable_thinking"] != true || qwen["thinking_budget"] != 4096 {
		t.Fatalf("qwen reasoning: %+v %v", qwen, err)
	}
}

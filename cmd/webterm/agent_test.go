package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func taskEvents(t *testing.T, response *http.Response) []map[string]any {
	t.Helper()
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("task status %s: %s", response.Status, data)
	}
	var events []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var event map[string]any
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatalf("invalid event %q: %v", line, err)
		}
		events = append(events, event)
	}
	return events
}

func TestAITaskRunsMultipleToolsAndKeepsReasoning(t *testing.T) {
	originalInterval := agentHeartbeatInterval
	agentHeartbeatInterval = 10 * time.Millisecond
	t.Cleanup(func() { agentHeartbeatInterval = originalInterval })
	a, password := testApp(t)
	address, fingerprint := operationSSH(t)
	hostID := operationHost(t, a, address, fingerprint)
	var requests []map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var input map[string]any
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			t.Errorf("decode AI request: %v", err)
			return
		}
		requests = append(requests, input)
		switch len(requests) {
		case 1:
			time.Sleep(50 * time.Millisecond)
			_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":null,"reasoning_content":"check host first","tool_calls":[{"id":"call_1","type":"function","function":{"name":"load_skill","arguments":"{\"name\":\"diagnose_service\"}"}},{"id":"call_2","type":"function","function":{"name":"run_command","arguments":"{\"command\":\"uname -a\"}"}}]}}]}`)
		case 2:
			_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"检查文件","tool_calls":[{"id":"call_3","type":"function","function":{"name":"write_file","arguments":"{\"path\":\"/note.txt\",\"content\":\"before\"}"}},{"id":"call_4","type":"function","function":{"name":"replace_in_file","arguments":"{\"path\":\"/note.txt\",\"old_text\":\"before\",\"new_text\":\"after\"}"}}]}}]}`)
		case 3:
			_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":null,"tool_calls":[{"id":"call_5","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"/note.txt\"}"}}]}}]}`)
		case 4:
			_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"已经执行并验证。"}}]}`)
		default:
			t.Errorf("unexpected AI round %d", len(requests))
		}
	}))
	defer upstream.Close()
	server := testServer(t, a)
	admin := testLogin(t, server, "admin", password)
	bob := testRegister(t, server, "bob", "bob-password-123")
	config := requestJSON(t, server.Client(), "PUT", server.URL+"/api/v1/ai/config", map[string]string{"source": "personal", "url": upstream.URL + "/v1", "model": "glm-5.3-flash", "api_key": "personal-key"}, admin)
	if config.StatusCode != http.StatusOK {
		t.Fatalf("configure: %s %+v", config.Status, decodeResponse(t, config))
	}
	_ = decodeResponse(t, config)
	taskURL := fmt.Sprintf("%s/api/v1/hosts/%s/ai/task", server.URL, hostID)
	denied := requestJSON(t, server.Client(), "POST", taskURL, map[string]string{"prompt": "inspect"}, bob)
	if denied.StatusCode != http.StatusNotFound {
		t.Fatalf("another user started host task: %s", denied.Status)
	}
	_ = decodeResponse(t, denied)
	response := requestJSON(t, server.Client(), "POST", taskURL, map[string]string{"prompt": "检查主机并更新文件", "reasoning_effort": "max"}, admin)
	events := taskEvents(t, response)
	if len(requests) != 4 {
		t.Fatalf("AI rounds: %d", len(requests))
	}
	for _, request := range requests {
		if request["reasoning_effort"] != "max" || request["tool_choice"] != "auto" {
			t.Fatalf("reasoning or tools missing: %+v", request)
		}
	}
	secondMessages := requests[1]["messages"].([]any)
	var reasoningPreserved, toolResult bool
	for _, raw := range secondMessages {
		message := raw.(map[string]any)
		if message["reasoning_content"] == "check host first" {
			reasoningPreserved = true
		}
		if message["role"] == "tool" && message["tool_call_id"] == "call_2" && strings.Contains(fmt.Sprint(message["content"]), "ran:uname -a") {
			toolResult = true
		}
	}
	if !reasoningPreserved || !toolResult {
		t.Fatalf("tool feedback missing: %+v", secondMessages)
	}
	counts := map[string]int{}
	for _, event := range events {
		counts[event["type"].(string)]++
	}
	if counts["tool_start"] != 5 || counts["tool_result"] != 5 || counts["heartbeat"] == 0 || counts["done"] != 1 || counts["error"] != 0 {
		t.Fatalf("events: %+v", counts)
	}
	read := requestJSON(t, server.Client(), "GET", server.URL+"/api/v1/hosts/"+hostID+"/files/text?path=%2Fnote.txt", nil, admin)
	if read.StatusCode != http.StatusOK || decodeResponse(t, read)["content"] != "after" {
		t.Fatal("agent did not update the remote file")
	}
}

func TestAITaskAdminIsIndependentOfUserQuota(t *testing.T) {
	a, password := testApp(t)
	address, fingerprint := operationSSH(t)
	hostID := operationHost(t, a, address, fingerprint)
	upstreamCalls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamCalls++
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"管理员任务已完成。"}}]}`)
	}))
	defer upstream.Close()
	server := testServer(t, a)
	admin := testLogin(t, server, "admin", password)
	config := requestJSON(t, server.Client(), "PUT", server.URL+"/api/v1/ai/global", map[string]string{"url": upstream.URL, "model": "test-model"}, admin)
	if config.StatusCode != http.StatusOK {
		t.Fatal(config.Status)
	}
	_ = decodeResponse(t, config)
	plan := requestJSON(t, server.Client(), "PUT", server.URL+"/api/v1/admin/ai/plans/free", map[string]any{"name": "免费用户", "quota": 0, "restrict_models": true}, admin)
	if plan.StatusCode != http.StatusOK {
		t.Fatal(plan.Status)
	}
	_ = decodeResponse(t, plan)
	response := requestJSON(t, server.Client(), "POST", fmt.Sprintf("%s/api/v1/hosts/%s/ai/task", server.URL, hostID), map[string]string{"prompt": "检查"}, admin)
	events := taskEvents(t, response)
	if upstreamCalls != 1 || events[len(events)-1]["type"] != "done" {
		t.Fatalf("admin task was blocked by the user quota policy: calls=%d events=%+v", upstreamCalls, events)
	}
	configRead := requestJSON(t, server.Client(), "GET", server.URL+"/api/v1/ai/config", nil, admin)
	if usage := decodeResponse(t, configRead)["usage"].(map[string]any); usage["used"] != float64(1) || usage["unlimited"] != true || usage["quota"] != float64(-1) || usage["source"] != "admin" {
		t.Fatalf("admin should be independent of the user policy: %+v", usage)
	}
}

func TestReasoningPayloads(t *testing.T) {
	for _, tc := range []struct {
		model  string
		effort string
		field  string
		value  any
	}{
		{"glm-5.3-flash", "max", "reasoning_effort", "max"},
		{"deepseek-chat", "high", "reasoning_effort", "high"},
		{"qwen3-235b", "medium", "thinking_budget", 4096},
		{"gpt-5.2", "xhigh", "reasoning_effort", "xhigh"},
	} {
		payload := map[string]any{}
		if err := applyReasoning(payload, tc.model, tc.effort); err != nil || payload[tc.field] != tc.value {
			t.Fatalf("%s %s: %+v %v", tc.model, tc.effort, payload, err)
		}
	}
	for _, tc := range []struct{ model, effort string }{{"glm-5.3-flash", "medium"}, {"claude-sonnet", "high"}, {"gpt-5", "max"}} {
		if err := applyReasoning(map[string]any{}, tc.model, tc.effort); err == nil {
			t.Fatalf("unsupported reasoning accepted: %+v", tc)
		}
	}
}

func TestAITaskCancellationStopsUpstream(t *testing.T) {
	a, password := testApp(t)
	address, fingerprint := operationSSH(t)
	hostID := operationHost(t, a, address, fingerprint)
	entered := make(chan struct{})
	stopped := make(chan struct{})
	originalTransport := aiHTTP.Transport
	aiHTTP.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		close(entered)
		<-r.Context().Done()
		close(stopped)
		return nil, r.Context().Err()
	})
	t.Cleanup(func() { aiHTTP.Transport = originalTransport })
	server := testServer(t, a)
	admin := testLogin(t, server, "admin", password)
	config := requestJSON(t, server.Client(), "PUT", server.URL+"/api/v1/ai/config", map[string]string{"source": "personal", "url": "http://example.invalid/v1", "model": "test-model"}, admin)
	if config.StatusCode != http.StatusOK {
		t.Fatal(config.Status)
	}
	_ = decodeResponse(t, config)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("%s/api/v1/hosts/%s/ai/task", server.URL, hostID), strings.NewReader(`{"prompt":"检查主机"}`))
	if err != nil {
		t.Fatal(err)
	}
	request.AddCookie(admin)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-WebTerm-Request", "1")
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bufio.NewReader(response.Body).ReadBytes('\n'); err != nil {
		t.Fatalf("task did not stream start event: %v", err)
	}
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("AI request did not start")
	}
	cancel()
	_ = response.Body.Close()
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("cancel did not stop upstream request")
	}
}

func TestAITaskDangerousCommandRequiresConfirmation(t *testing.T) {
	a, password := testApp(t)
	address, fingerprint := operationSSH(t)
	hostID := operationHost(t, a, address, fingerprint)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":null,"tool_calls":[{"id":"danger-1","type":"function","function":{"name":"run_command","arguments":"{\"command\":\"rm -rf /\"}"}}]}}]}`)
	}))
	defer upstream.Close()
	server := testServer(t, a)
	admin := testLogin(t, server, "admin", password)
	config := requestJSON(t, server.Client(), "PUT", server.URL+"/api/v1/ai/config", map[string]string{"source": "personal", "url": upstream.URL, "model": "test-model", "api_key": "personal-key"}, admin)
	if config.StatusCode != http.StatusOK {
		t.Fatalf("configure: %s", config.Status)
	}
	_ = decodeResponse(t, config)
	response := requestJSON(t, server.Client(), "POST", fmt.Sprintf("%s/api/v1/hosts/%s/ai/task", server.URL, hostID), map[string]string{"prompt": "清理系统"}, admin)
	events := taskEvents(t, response)
	var required, paused bool
	for _, event := range events {
		if event["type"] == "confirmation_required" {
			required = true
			data := event["data"].(map[string]any)
			if data["command"] != "rm -rf /" {
				t.Fatalf("confirmation command: %+v", data)
			}
		}
		if event["type"] == "done" && event["data"].(map[string]any)["waiting_for_confirmation"] == true {
			paused = true
		}
	}
	if !required || !paused {
		t.Fatalf("dangerous task events: %+v", events)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

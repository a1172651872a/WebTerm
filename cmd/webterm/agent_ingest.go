package main

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Agent metrics are deliberately a small HTTP contract. The target agent
// only needs a host-scoped bearer token and can send its native metric JSON;
// the normal dashboard and history code then consumes the same map as SSH.
func (a *App) agentMetrics(w http.ResponseWriter, r *http.Request) {
	hostID := r.PathValue("id")
	token := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	if token == "" || len(token) > 512 {
		apiError(w, 401, "AGENT_AUTH_FAILED", "Agent 令牌无效")
		return
	}
	var stored string
	if a.db.QueryRow("SELECT k.token_hash FROM agent_keys k JOIN hosts h ON h.id=k.host_id JOIN users u ON u.id=h.owner_id WHERE k.host_id=? AND u.disabled=0", hostID).Scan(&stored) != nil || subtle.ConstantTimeCompare([]byte(stored), []byte(tokenHash(token))) != 1 {
		apiError(w, 401, "AGENT_AUTH_FAILED", "Agent 令牌无效")
		return
	}
	var input struct {
		At      int64          `json:"at"`
		Metrics map[string]any `json:"metrics"`
	}
	if !decodeBody(w, r, &input) {
		return
	}
	if input.At == 0 {
		input.At = time.Now().Unix()
	}
	if input.At < time.Now().Add(-2*time.Minute).Unix() || input.At > time.Now().Add(2*time.Minute).Unix() || !metricsComplete(input.Metrics) {
		apiError(w, 400, "AGENT_SAMPLE_INVALID", "采样时间或指标内容无效")
		return
	}
	payload, err := json.Marshal(input.Metrics)
	if err != nil || len(payload) > 512<<10 {
		apiError(w, 400, "AGENT_SAMPLE_INVALID", "指标内容过大")
		return
	}
	if _, err = a.db.Exec("INSERT INTO agent_samples(host_id,at,payload) VALUES(?,?,?) ON CONFLICT(host_id) DO UPDATE SET at=excluded.at,payload=excluded.payload WHERE excluded.at>=agent_samples.at", hostID, input.At, payload); err != nil {
		apiError(w, 500, "DB_ERROR", "Agent 采样保存失败")
		return
	}
	jsonOut(w, 202, map[string]any{"accepted": true, "at": input.At})
}

func (a *App) agentKey(w http.ResponseWriter, r *http.Request, u user) {
	hostID := r.PathValue("id")
	h, err := a.loadUserHost(hostID, u.ID)
	if err != nil || h.OwnerID != u.ID {
		apiError(w, 404, "HOST_NOT_FOUND", "主机不存在")
		return
	}
	if r.Method == http.MethodDelete {
		_, _ = a.db.Exec("DELETE FROM agent_keys WHERE host_id=?", hostID)
		a.auditUser(u, hostID, "agent.key.revoke", "", true)
		w.WriteHeader(204)
		return
	}
	token := randomToken(32)
	if _, err := a.db.Exec("INSERT INTO agent_keys(host_id,token_hash,created_at) VALUES(?,?,?) ON CONFLICT(host_id) DO UPDATE SET token_hash=excluded.token_hash,created_at=excluded.created_at", hostID, tokenHash(token), time.Now().Unix()); err != nil {
		apiError(w, 500, "DB_ERROR", "Agent 令牌保存失败")
		return
	}
	a.auditUser(u, hostID, "agent.key.rotate", "", true)
	jsonOut(w, 201, map[string]string{"host_id": hostID, "token": token, "install_hint": fmt.Sprintf("webterm-agent --url %s/api/v1/agent/v1/hosts/%s/metrics --token-file /etc/webterm-agent.token", strings.TrimRight(r.Header.Get("Origin"), "/"), hostID)})
}

func (a *App) agentSampleStatus(w http.ResponseWriter, r *http.Request, u user) {
	h, err := a.loadUserHost(r.PathValue("id"), u.ID)
	if err != nil {
		apiError(w, 404, "HOST_NOT_FOUND", "主机不存在")
		return
	}
	var at int64
	var raw []byte
	var configured int
	_ = a.db.QueryRow("SELECT COUNT(*) FROM agent_keys WHERE host_id=?", h.ID).Scan(&configured)
	if a.db.QueryRow("SELECT at,payload FROM agent_samples WHERE host_id=?", h.ID).Scan(&at, &raw) != nil {
		jsonOut(w, 200, map[string]any{"configured": configured > 0, "online": false})
		return
	}
	var metrics map[string]any
	_ = json.Unmarshal(raw, &metrics)
	jsonOut(w, 200, map[string]any{"configured": configured > 0, "online": configured > 0 && time.Now().Unix()-at < 30, "at": at, "metrics": metrics})
}

func agentMetricResult(raw []byte, at int64) (map[string]any, cpuSample, error) {
	var result map[string]any
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, cpuSample{}, err
	}
	result["at"] = at
	if !metricsComplete(result) {
		return nil, cpuSample{}, fmt.Errorf("Agent 指标数据不完整")
	}
	return result, cpuSample{At: time.Unix(at, 0)}, nil
}

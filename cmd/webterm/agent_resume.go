package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

type agentTaskInput struct {
	Prompt          string `json:"prompt"`
	Context         string `json:"context"`
	Model           string `json:"model"`
	Source          string `json:"source"`
	ProfileID       string `json:"profile_id"`
	ReasoningEffort string `json:"reasoning_effort"`
	ResumeToken     string `json:"resume_token"`
	Accept          bool   `json:"accept"`
	History         []struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	} `json:"history"`
}

// Persist task data encrypted; bind each single-use continuation to its owner
// and the original host identity. No API keys are included in the checkpoint.
type agentTaskState struct {
	Input            agentTaskInput
	Initial          []map[string]any
	Rounds           [][]map[string]any
	Briefs           []string
	Journal          string
	Round, ToolCount int
	Elapsed          time.Duration
	Pending          *agentPendingRound
}
type agentPendingRound struct {
	Calls    []agentToolCall
	Next     int
	Messages []map[string]any
	Brief    []string
}

func (a *App) saveAgentCheckpoint(u user, h host, state *agentTaskState) (string, error) {
	token := randomToken(32)
	hash := tokenHash(token)
	payload, err := a.seal("ai-task:"+hash, state)
	if err != nil {
		return "", err
	}
	_, err = a.db.Exec("INSERT INTO ai_task_checkpoints(token_hash,user_id,host_id,host_identity,expires_at,payload) VALUES(?,?,?,?,?,?)", hash, u.ID, h.ID, terminalHostIdentity(h), time.Now().Add(30*time.Minute).Unix(), payload)
	return token, err
}
func (a *App) loadAgentCheckpoint(token string, u user, h host) (*agentTaskState, error) {
	var payload []byte
	var identity string
	err := a.db.QueryRow("SELECT payload,host_identity FROM ai_task_checkpoints WHERE token_hash=? AND user_id=? AND host_id=? AND expires_at>?", tokenHash(token), u.ID, h.ID, time.Now().Unix()).Scan(&payload, &identity)
	if err != nil || identity != terminalHostIdentity(h) {
		return nil, fmt.Errorf("原任务已取消、超过 30 分钟或主机身份已变化，请重新发起任务")
	}
	var state agentTaskState
	if err := a.open("ai-task:"+tokenHash(token), payload, &state); err != nil {
		return nil, fmt.Errorf("无法读取原任务")
	}
	if state.Pending == nil || state.Pending.Next >= len(state.Pending.Calls) || state.Round >= agentMaxRounds || state.ToolCount > agentMaxTools || state.Elapsed >= 12*time.Minute {
		return nil, fmt.Errorf("原任务状态无效或已达到执行上限")
	}
	return &state, nil
}
func (a *App) claimAgentCheckpoint(token string, u user, h host) bool {
	result, err := a.db.Exec("DELETE FROM ai_task_checkpoints WHERE token_hash=? AND user_id=? AND host_id=? AND host_identity=? AND expires_at>?", tokenHash(token), u.ID, h.ID, terminalHostIdentity(h), time.Now().Unix())
	if err != nil {
		return false
	}
	n, _ := result.RowsAffected()
	return n == 1
}
func (a *App) cancelAITask(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	var input struct {
		ResumeToken string `json:"resume_token"`
	}
	if !decodeBody(w, r, &input) {
		return
	}
	_, err := a.db.Exec("DELETE FROM ai_task_checkpoints WHERE token_hash=? AND user_id=? AND host_id=?", tokenHash(input.ResumeToken), u.ID, h.ID)
	if err != nil {
		apiError(w, 500, "DB_ERROR", "取消任务失败")
		return
	}
	w.WriteHeader(204)
}

func (a *App) continueAgentTask(ctx context.Context, u user, h host, source string, profile aiProfile, selectedModel aiModelConfig, basePayload map[string]any, state *agentTaskState, approved bool, emit func(string, any) error) {
	started := time.Now()
	for step := state.Round; step < agentMaxRounds; step++ {
		if ctx.Err() != nil {
			return
		}
		if state.Pending == nil {
			payload := make(map[string]any, len(basePayload)+1)
			for key, value := range basePayload {
				payload[key] = value
			}
			messages := []map[string]any{state.Initial[0]}
			if state.Journal != "" {
				messages = append(messages, map[string]any{"role": "system", "content": "此前已执行的步骤摘要：\n" + state.Journal})
			}
			messages = append(messages, state.Initial[1:]...)
			for _, round := range state.Rounds {
				messages = append(messages, round...)
			}
			payload["messages"] = messages
			completion, err := a.callAIWithFallback(ctx, u, source, profile, selectedModel, state.Input.ProfileID, state.Input.ReasoningEffort, payload, true)
			if err != nil {
				if ctx.Err() == nil {
					_ = emit("error", map[string]string{"message": err.Error()})
				}
				return
			}
			profile, selectedModel = completion.Profile, completion.Model
			answer := completion.Answer
			choice := answer.Choices[0].Message
			content := agentContent(choice.Content)
			if content != "" && emit("assistant", map[string]any{"text": content, "final": len(choice.ToolCalls) == 0}) != nil {
				return
			}
			if len(choice.ToolCalls) == 0 {
				a.auditUser(u, h.ID, "ai.task", fmt.Sprintf("rounds:%d tools:%d", step+1, state.ToolCount), true)
				usage, _ := a.modelUsage(u, source, profile, selectedModel)
				_ = emit("done", map[string]any{"rounds": step + 1, "tools": state.ToolCount, "profile_id": profile.ID, "profile_name": profile.Name, "model": selectedModel.ID, "usage": a.aiUsage(u), "selection_usage": usage})
				return
			}
			if state.ToolCount+len(choice.ToolCalls) > agentMaxTools {
				_ = emit("error", map[string]string{"message": "已达到单次任务的工具调用上限"})
				return
			}
			assistant := map[string]any{"role": "assistant", "content": content, "tool_calls": choice.ToolCalls}
			if len(choice.ReasoningContent) > 0 && string(choice.ReasoningContent) != "null" {
				assistant["reasoning_content"] = choice.ReasoningContent
			}
			state.Pending = &agentPendingRound{Calls: choice.ToolCalls, Messages: []map[string]any{assistant}}
		}
		pending := state.Pending
		for pending.Next < len(pending.Calls) {
			if ctx.Err() != nil {
				return
			}
			call := pending.Calls[pending.Next]
			if call.Type != "function" || call.ID == "" || call.Function.Name == "" {
				_ = emit("error", map[string]string{"message": "AI 服务返回了无效的工具调用"})
				return
			}
			// Resume reuses the paused step number; this command has not run yet.
			if !approved {
				state.ToolCount++
			}
			if emit("tool_start", map[string]any{"name": call.Function.Name, "arguments": agentDisplayArgs(call), "step": state.ToolCount}) != nil {
				return
			}
			result, toolErr := a.agentToolAuthorized(ctx, h, u, call, approved)
			approved = false
			if ctx.Err() != nil {
				return
			}
			if toolErr != nil {
				result = map[string]any{"error": toolErr.Error()}
			}
			if confirm, _ := result["requires_confirmation"].(bool); confirm {
				state.Round = step
				state.Elapsed += time.Since(started)
				token, err := a.saveAgentCheckpoint(u, h, state)
				if err != nil {
					_ = emit("error", map[string]string{"message": "保存任务确认状态失败"})
					return
				}
				_ = emit("confirmation_required", map[string]any{"command": result["command"], "description": result["description"], "step": state.ToolCount, "resume_token": token, "expires_in": 1800})
				usage, _ := a.modelUsage(u, source, profile, selectedModel)
				_ = emit("done", map[string]any{"rounds": step + 1, "tools": state.ToolCount, "waiting_for_confirmation": true, "profile_id": profile.ID, "profile_name": profile.Name, "model": selectedModel.ID, "selection_usage": usage})
				return
			}
			display := agentDisplayArgs(call)
			target := fmt.Sprint(display["command"], display["path"], display["name"])
			status := "ok"
			if toolErr != nil {
				status = toolErr.Error()
			} else if code, ok := result["exit_code"]; ok {
				status = fmt.Sprintf("exit %v, stdout %s", code, shortAgentOutput(fmt.Sprint(result["stdout"]), 160))
			}
			pending.Brief = append(pending.Brief, shortAgentOutput(fmt.Sprintf("%s(%s): %s", call.Function.Name, target, status), 300))
			encoded, _ := json.Marshal(result)
			if emit("tool_result", map[string]any{"name": call.Function.Name, "result": result, "step": state.ToolCount}) != nil {
				return
			}
			pending.Messages = append(pending.Messages, map[string]any{"role": "tool", "tool_call_id": call.ID, "content": shortAgentOutput(string(encoded), 10000)})
			pending.Next++
		}
		state.Rounds = append(state.Rounds, pending.Messages)
		state.Briefs = append(state.Briefs, strings.Join(pending.Brief, "; "))
		if len(state.Rounds) > 4 {
			state.Journal += state.Briefs[0] + "\n"
			if len(state.Journal) > 4000 {
				state.Journal = state.Journal[len(state.Journal)-4000:]
			}
			state.Rounds = state.Rounds[1:]
			state.Briefs = state.Briefs[1:]
		}
		state.Pending = nil
		state.Round = step + 1
	}
	a.auditUser(u, h.ID, "ai.task", fmt.Sprintf("rounds:%d tools:%d", agentMaxRounds, state.ToolCount), false)
	_ = emit("error", map[string]string{"message": "已达到单次任务的推理轮数上限，请检查结果后继续"})
}

package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

type aiConfig struct {
	URL       string          `json:"url"`
	Model     string          `json:"model"`
	APIKey    string          `json:"api_key"`
	Reasoning string          `json:"reasoning_effort,omitempty"`
	Models    []aiModelConfig `json:"models,omitempty"`
}

type aiConfigInput struct {
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	URL         string          `json:"url"`
	Model       string          `json:"model"`
	APIKey      string          `json:"api_key"`
	Reasoning   string          `json:"reasoning_effort"`
	GlobalLabel string          `json:"global_label"`
	Source      string          `json:"source"`
	ProfileID   string          `json:"profile_id"`
	Models      []aiModelConfig `json:"models"`
}

var aiHTTP = &http.Client{Timeout: 120 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}

func aiEndpoint(raw string) (string, string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u == nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.Fragment != "" {
		return "", "", fmt.Errorf("请输入有效的 HTTP 或 HTTPS API 地址")
	}
	path := strings.TrimRight(u.Path, "/")
	if !strings.HasSuffix(path, "/chat/completions") {
		if path == "" {
			path = "/v1"
		}
		path += "/chat/completions"
	}
	u.Path = path
	chatURL := u.String()
	u.Path = strings.TrimSuffix(path, "/chat/completions") + "/models"
	return chatURL, u.String(), nil
}

func maskedAIConfig(c aiConfig) map[string]any {
	return map[string]any{"url": c.URL, "model": c.Model, "has_key": c.APIKey != "", "reasoning_effort": c.Reasoning}
}

const defaultAIGlobalLabel = "全局"

func (a *App) aiGlobalLabel() string {
	var label string
	if err := a.db.QueryRow("SELECT value FROM settings WHERE key='ai_global_label'").Scan(&label); err != nil {
		return defaultAIGlobalLabel
	}
	label = strings.TrimSpace(label)
	if label == "" || len(label) > 40 || strings.ContainsAny(label, "\r\n\x00") {
		return defaultAIGlobalLabel
	}
	return label
}

func (a *App) setAIGlobalLabel(label string) error {
	label = strings.TrimSpace(label)
	if label == "" {
		label = defaultAIGlobalLabel
	}
	if len(label) > 40 || strings.ContainsAny(label, "\r\n\x00") {
		return fmt.Errorf("全局显示名称不能超过 40 个字符")
	}
	_, err := a.db.Exec("INSERT INTO settings(key,value) VALUES('ai_global_label',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", label)
	return err
}

func (a *App) loadAIConfig(scope, userID string) (aiConfig, error) {
	var data []byte
	var err error
	key := "ai:global"
	if scope == "global" {
		err = a.db.QueryRow("SELECT value FROM settings WHERE key='ai_global'").Scan(&data)
	} else {
		key = "ai:user:" + userID
		err = a.db.QueryRow("SELECT config FROM user_ai_configs WHERE user_id=?", userID).Scan(&data)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return aiConfig{}, nil
	}
	if err != nil {
		return aiConfig{}, err
	}
	var config aiConfig
	return config, a.open(key, data, &config)
}

func (a *App) storeAIConfig(scope, userID string, config aiConfig) error {
	key := "ai:global"
	if scope != "global" {
		key = "ai:user:" + userID
	}
	data, err := a.seal(key, config)
	if err != nil {
		return err
	}
	if scope == "global" {
		_, err = a.db.Exec("INSERT INTO settings(key,value) VALUES('ai_global',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", data)
	} else {
		_, err = a.db.Exec("INSERT INTO user_ai_configs(user_id,config,updated_at) VALUES(?,?,?) ON CONFLICT(user_id) DO UPDATE SET config=excluded.config,updated_at=excluded.updated_at", userID, data, time.Now().Unix())
	}
	return err
}

func (a *App) aiPreference(userID string) (string, string, error) {
	var source, profileID string
	err := a.db.QueryRow("SELECT source,config_id FROM ai_preferences WHERE user_id=?", userID).Scan(&source, &profileID)
	if errors.Is(err, sql.ErrNoRows) {
		return "global", "", nil
	}
	return source, profileID, err
}

func (a *App) aiSource(userID string) (string, error) {
	source, _, err := a.aiPreference(userID)
	return source, err
}

func (a *App) setAIPreference(userID, source, profileID string) error {
	return a.setAISelection(userID, source, profileID, "")
}

func (a *App) setAISelection(userID, source, profileID, model string) error {
	if source != "global" && source != "personal" {
		return fmt.Errorf("AI 配置范围无效")
	}
	_, err := a.db.Exec("INSERT INTO ai_preferences(user_id,source,config_id,model_id) VALUES(?,?,?,?) ON CONFLICT(user_id) DO UPDATE SET source=excluded.source,config_id=excluded.config_id,model_id=excluded.model_id", userID, source, profileID, model)
	return err
}

func (a *App) setAISource(userID, source string) error {
	return a.setAIPreference(userID, source, "")
}

func (a *App) aiUsage(u user) map[string]any {
	policy, err := quotaPolicy(a.db, u, aiProfile{}, aiModelConfig{})
	if err != nil {
		return map[string]any{"period": time.Now().UTC().Format("2006-01"), "used": 0, "quota": 0, "plan_name": "未分配"}
	}
	result := policy.view()
	result["used"] = policy.AccountUsed
	return result
}

func (a *App) getAIConfig(w http.ResponseWriter, _ *http.Request, u user) {
	personal, err := a.listAIProfiles("personal", u.ID)
	if err != nil {
		apiError(w, 500, "AI_CONFIG_ERROR", "读取个人 AI 配置失败")
		return
	}
	global, err := a.availableGlobalProfiles(u)
	if err != nil {
		apiError(w, 500, "AI_CONFIG_ERROR", "读取全局 AI 配置失败")
		return
	}
	source, _, err := a.aiPreference(u.ID)
	if err != nil {
		apiError(w, 500, "DB_ERROR", "读取 AI 设置失败")
		return
	}
	_, active, selectedModel, activeErr := a.selectedAIModel(u, source, "", "")
	if activeErr != nil {
		candidates := global
		if source == "personal" {
			candidates = personal
		}
		if len(candidates) > 0 {
			active = candidates[0]
			selectedModel = active.Models[0]
		}
	}
	result := maskedAIConfig(active.aiConfig)
	if source == "global" && u.Role != "admin" {
		result = maskedAIConfig(aiConfig{})
	}
	result["source"] = source
	result["global_label"] = a.aiGlobalLabel()
	membership, membershipErr := currentAIMembership(a.db, u.ID, time.Now())
	if membershipErr != nil {
		apiError(w, 500, "AI_MEMBERSHIP_ERROR", "读取用户等级失败")
		return
	}
	result["membership"] = membership
	result["global_available"] = len(global) > 0
	result["active_model"] = selectedModel.ID
	result["reasoning_effort"] = selectedModel.Reasoning
	result["active_config_id"] = active.ID
	result["active_config_name"] = active.Name
	personalViews, err := a.profileUsageViews(u, "personal", personal, false)
	if err != nil {
		apiError(w, 500, "AI_USAGE_ERROR", "读取模型用量失败")
		return
	}
	globalViews, err := a.profileUsageViews(u, "global", global, u.Role != "admin")
	if err != nil {
		apiError(w, 500, "AI_USAGE_ERROR", "读取模型用量失败")
		return
	}
	if source == "personal" {
		result["profiles"] = personalViews
	} else {
		result["profiles"] = globalViews
	}
	result["personal_profiles"], result["global_profiles"] = personalViews, globalViews
	result["usage"] = a.aiUsage(u)
	if active.ID != "" {
		result["active_usage"], err = a.modelUsage(u, source, active, selectedModel)
		if err != nil {
			apiError(w, 500, "AI_USAGE_ERROR", "读取当前用量失败")
			return
		}
	}
	jsonOut(w, 200, result)
}

func (a *App) saveAIConfig(w http.ResponseWriter, r *http.Request, u user) {
	var input aiConfigInput
	if !decodeBody(w, r, &input) {
		return
	}
	if input.Source != "" && input.Source != "global" && input.Source != "personal" {
		apiError(w, 400, "AI_SOURCE_INVALID", "请选择全局或个人配置")
		return
	}
	profileID := input.ProfileID
	if profileID == "" {
		profileID = input.ID
	}
	if input.Source != "" && input.URL == "" && input.APIKey == "" && input.Name == "" && input.Models == nil {
		source, profile, model, err := a.selectedAIModel(u, input.Source, profileID, input.Model)
		if err != nil {
			apiError(w, 400, "AI_CONFIG_INVALID", err.Error())
			return
		}
		if err := a.setAISelection(u.ID, source, profile.ID, model.ID); err != nil {
			apiError(w, 500, "DB_ERROR", "保存 AI 使用方式失败")
			return
		}
		a.getAIConfig(w, r, u)
		return
	}
	profile, err := a.saveAIProfile("personal", u.ID, aiProfileInput{ID: profileID, Name: input.Name, URL: input.URL, Model: input.Model, APIKey: input.APIKey, Reasoning: input.Reasoning, Models: input.Models, Source: "personal"})
	if err != nil {
		apiError(w, 400, "AI_CONFIG_INVALID", err.Error())
		return
	}
	if err := a.setAIPreference(u.ID, "personal", profile.ID); err != nil {
		apiError(w, 500, "DB_ERROR", "保存 AI 使用方式失败")
		return
	}
	a.auditUser(u, "", "ai.personal.update", profile.ID, true)
	a.getAIConfig(w, r, u)
}

func (a *App) getGlobalAIConfig(w http.ResponseWriter, _ *http.Request, _ user) {
	profiles, err := a.listAIProfiles("global", "")
	if err != nil {
		apiError(w, 500, "AI_CONFIG_ERROR", "读取全局 AI 配置失败")
		return
	}
	result := map[string]any{"profiles": profilesView(profiles), "global_label": a.aiGlobalLabel()}
	if len(profiles) > 0 {
		for key, value := range profileView(profiles[0]) {
			result[key] = value
		}
	}
	jsonOut(w, 200, result)
}

func (a *App) saveGlobalAIConfig(w http.ResponseWriter, r *http.Request, u user) {
	var input aiConfigInput
	if !decodeBody(w, r, &input) {
		return
	}
	if input.GlobalLabel != "" {
		if err := a.setAIGlobalLabel(input.GlobalLabel); err != nil {
			apiError(w, 400, "AI_LABEL_INVALID", err.Error())
			return
		}
	}
	if input.ID == "" && strings.TrimSpace(input.Name) == "" && strings.TrimSpace(input.URL) == "" && strings.TrimSpace(input.Model) == "" && input.APIKey == "" && input.Models == nil {
		profiles, err := a.listAIProfiles("global", "")
		if err != nil {
			apiError(w, 500, "AI_CONFIG_ERROR", "读取全局 AI 配置失败")
			return
		}
		result := map[string]any{"profiles": profilesView(profiles), "global_label": a.aiGlobalLabel()}
		if len(profiles) > 0 {
			for key, value := range profileView(profiles[0]) {
				result[key] = value
			}
		}
		jsonOut(w, 200, result)
		return
	}
	profile, err := a.saveAIProfile("global", "", aiProfileInput{ID: input.ID, Name: input.Name, URL: input.URL, Model: input.Model, APIKey: input.APIKey, Reasoning: input.Reasoning, Models: input.Models, Source: "global"})
	if err != nil {
		apiError(w, 400, "AI_CONFIG_INVALID", err.Error())
		return
	}
	profiles, err := a.listAIProfiles("global", "")
	if err != nil {
		apiError(w, 500, "AI_CONFIG_ERROR", "读取全局 AI 配置失败")
		return
	}
	a.auditUser(u, "", "ai.global.update", profile.ID, true)
	result := profileView(profile)
	result["profiles"] = profilesView(profiles)
	result["global_label"] = a.aiGlobalLabel()
	jsonOut(w, 200, result)
}

func (a *App) deletePersonalAIConfig(w http.ResponseWriter, r *http.Request, u user) {
	if err := a.deleteAIProfile("personal", u.ID, r.PathValue("id")); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			apiError(w, 404, "AI_CONFIG_NOT_FOUND", "个人 AI 配置不存在")
		} else {
			apiError(w, 500, "AI_CONFIG_ERROR", "删除个人 AI 配置失败")
		}
		return
	}
	a.auditUser(u, "", "ai.personal.delete", r.PathValue("id"), true)
	w.WriteHeader(http.StatusNoContent)
}

func (a *App) deleteGlobalAIConfig(w http.ResponseWriter, r *http.Request, u user) {
	if err := a.deleteAIProfile("global", "", r.PathValue("id")); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			apiError(w, 404, "AI_CONFIG_NOT_FOUND", "全局 AI 配置不存在")
		} else {
			apiError(w, 500, "AI_CONFIG_ERROR", "删除全局 AI 配置失败")
		}
		return
	}
	a.auditUser(u, "", "ai.global.delete", r.PathValue("id"), true)
	w.WriteHeader(http.StatusNoContent)
}

func aiRequest(ctx context.Context, method, endpoint, key string, body any) (*http.Response, error) {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	return aiHTTP.Do(req)
}

func aiResponse(resp *http.Response, dst any) error {
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var upstream struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.Unmarshal(data, &upstream)
		message := strings.TrimSpace(upstream.Error.Message)
		if len(message) > 300 {
			message = message[:300]
		}
		if message == "" {
			message = http.StatusText(resp.StatusCode)
		}
		return fmt.Errorf("AI 服务返回 %d：%s", resp.StatusCode, message)
	}
	if err := json.Unmarshal(data, dst); err != nil {
		return fmt.Errorf("AI 服务响应格式无效")
	}
	return nil
}

func (a *App) listAIModels(w http.ResponseWriter, r *http.Request, u user) {
	var input struct {
		Scope     string `json:"scope"`
		URL       string `json:"url"`
		APIKey    string `json:"api_key"`
		ProfileID string `json:"profile_id"`
	}
	if !decodeBody(w, r, &input) {
		return
	}
	if input.Scope == "" {
		input.Scope = "personal"
	}
	if input.Scope != "personal" && input.Scope != "global" && input.Scope != "active" {
		apiError(w, 400, "AI_SCOPE_INVALID", "AI 配置范围无效")
		return
	}
	if input.Scope == "global" && u.Role != "admin" {
		apiError(w, 403, "ADMIN_REQUIRED", "只有管理员可以测试全局配置")
		return
	}
	var config aiConfig
	if input.Scope == "active" {
		if u.Role != "admin" {
			_, profile, _, err := a.selectedAIModel(u, "", input.ProfileID, "")
			if err != nil {
				apiError(w, 400, "AI_CONFIG_INVALID", err.Error())
				return
			}
			models := []string{}
			for _, m := range profile.Models {
				models = append(models, m.ID)
			}
			jsonOut(w, 200, map[string]any{"models": models})
			return
		}
		var profile aiProfile
		var err error
		input.Scope, profile, err = a.activeAIProfile(u.ID, input.ProfileID)
		if err != nil {
			apiError(w, 500, "AI_CONFIG_ERROR", "读取当前 AI 配置失败")
			return
		}
		config = profile.aiConfig
		input.URL = ""
		input.APIKey = ""
	} else if input.ProfileID != "" {
		profile, err := a.loadAIProfile(input.Scope, u.ID, input.ProfileID)
		if err != nil {
			apiError(w, 400, "AI_CONFIG_INVALID", "AI 配置不存在")
			return
		}
		config = profile.aiConfig
	} else {
		profile, err := a.selectedAIProfile(u.ID, input.Scope, "")
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			apiError(w, 500, "AI_CONFIG_ERROR", "读取 AI 配置失败")
			return
		}
		config = profile.aiConfig
	}
	if input.URL != "" {
		config.URL = input.URL
	}
	if input.APIKey != "" {
		config.APIKey = input.APIKey
	}
	_, modelsURL, err := aiEndpoint(config.URL)
	if err != nil {
		apiError(w, 400, "AI_CONFIG_INVALID", err.Error())
		return
	}
	resp, err := aiRequest(r.Context(), http.MethodGet, modelsURL, config.APIKey, nil)
	if err != nil {
		apiError(w, 502, "AI_UPSTREAM_ERROR", "连接 AI 服务失败")
		return
	}
	var result struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := aiResponse(resp, &result); err != nil {
		apiError(w, 502, "AI_UPSTREAM_ERROR", err.Error())
		return
	}
	models := make([]string, 0, len(result.Data))
	for _, item := range result.Data {
		if item.ID != "" {
			models = append(models, item.ID)
		}
	}
	sort.Strings(models)
	jsonOut(w, 200, map[string]any{"models": models})
}

func (a *App) chatAI(w http.ResponseWriter, r *http.Request, u user) {
	var input struct {
		Prompt          string `json:"prompt"`
		Context         string `json:"context"`
		Model           string `json:"model"`
		Source          string `json:"source"`
		ProfileID       string `json:"profile_id"`
		ReasoningEffort string `json:"reasoning_effort"`
		History         []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"history"`
	}
	if !decodeBody(w, r, &input) {
		return
	}
	input.Prompt = strings.TrimSpace(input.Prompt)
	if input.Prompt == "" || len(input.Prompt) > 12000 || len(input.Context) > 16000 {
		apiError(w, 400, "AI_PROMPT_INVALID", "问题或上下文长度无效")
		return
	}
	if len(input.History) > 12 {
		apiError(w, 400, "AI_HISTORY_INVALID", "对话历史过长")
		return
	}
	historySize := 0
	for _, item := range input.History {
		historySize += len(item.Content)
		if (item.Role != "user" && item.Role != "assistant") || item.Content == "" || historySize > 12000 {
			apiError(w, 400, "AI_HISTORY_INVALID", "对话历史无效或过长")
			return
		}
	}
	source, profile, selectedModel, err := a.selectedAIModel(u, input.Source, input.ProfileID, input.Model)
	if err != nil {
		apiError(w, 400, "AI_MODEL_NOT_CONFIGURED", err.Error())
		return
	}
	model := selectedModel.ID
	payload := map[string]any{}
	if err := applyReasoning(map[string]any{}, model, input.ReasoningEffort); err != nil {
		apiError(w, 400, "AI_REASONING_INVALID", err.Error())
		return
	}
	messages := []map[string]string{{"role": "system", "content": "你是 Linux 运维助手。简洁回答，说明命令的潜在风险，不要假装已经执行命令。"}}
	if input.Context != "" {
		messages = append(messages, map[string]string{"role": "system", "content": "用户提供的终端上下文：\n" + input.Context})
	}
	for _, item := range input.History {
		messages = append(messages, map[string]string{"role": item.Role, "content": item.Content})
	}
	messages = append(messages, map[string]string{"role": "user", "content": input.Prompt})
	payload["messages"] = messages
	completion, err := a.callAIWithFallback(r.Context(), u, source, profile, selectedModel, input.ProfileID, input.ReasoningEffort, payload, false)
	if err != nil {
		status, code := 502, "AI_UPSTREAM_ERROR"
		var failure *aiCallError
		if errors.As(err, &failure) {
			if failure.Kind == "quota" {
				status, code = 429, "AI_QUOTA_EXCEEDED"
			}
			if failure.Kind == "selection" {
				status, code = 400, "AI_MODEL_NOT_CONFIGURED"
			}
		}
		apiError(w, status, code, err.Error())
		return
	}
	profile, selectedModel = completion.Profile, completion.Model
	a.auditUser(u, "", "ai.chat", source, true)
	selectionUsage, _ := a.modelUsage(u, source, profile, selectedModel)
	jsonOut(w, 200, map[string]any{"answer": agentContent(completion.Answer.Choices[0].Message.Content), "attempts": completion.Attempts, "source": source, "model": model, "profile_id": profile.ID, "profile_name": profile.Name, "usage": a.aiUsage(u), "selection_usage": selectionUsage})
}

func applyReasoning(payload map[string]any, model, effort string) error {
	if effort == "" || effort == "auto" {
		return nil
	}
	name := strings.ToLower(model)
	baseName := name[strings.LastIndex(name, "/")+1:]
	supported := func(values ...string) bool {
		for _, value := range values {
			if effort == value {
				return true
			}
		}
		return false
	}
	switch {
	case strings.Contains(name, "glm-5.3"):
		if supported("low", "high", "max") {
			payload["reasoning_effort"] = effort
			return nil
		}
	case strings.Contains(name, "glm-5.2"):
		if supported("low", "high", "max") {
			payload["reasoning_effort"] = effort
			return nil
		}
	case strings.Contains(name, "glm-4.5") || strings.Contains(name, "glm-4.6") || strings.Contains(name, "glm-4.7") || strings.Contains(name, "glm-5"):
		if supported("on", "off") {
			kind := "enabled"
			if effort == "off" {
				kind = "disabled"
			}
			payload["thinking"] = map[string]string{"type": kind}
			return nil
		}
	case strings.Contains(name, "deepseek"):
		if supported("low", "high", "max") {
			payload["reasoning_effort"] = effort
			payload["thinking"] = map[string]string{"type": "enabled"}
			return nil
		}
		if effort == "off" {
			payload["thinking"] = map[string]string{"type": "disabled"}
			return nil
		}
	case strings.Contains(name, "qwen3"):
		if effort == "off" {
			payload["enable_thinking"] = false
			return nil
		}
		if budget, ok := map[string]int{"low": 1024, "medium": 4096, "high": 8192, "max": 16384}[effort]; ok {
			payload["enable_thinking"] = true
			payload["thinking_budget"] = budget
			return nil
		}
	case strings.Contains(name, "gpt-5") || strings.HasPrefix(baseName, "o1") || strings.HasPrefix(baseName, "o3") || strings.HasPrefix(baseName, "o4"):
		if supported("low", "medium", "high") || (strings.Contains(name, "gpt-5.2") && effort == "xhigh") {
			payload["reasoning_effort"] = effort
			return nil
		}
	}
	return fmt.Errorf("当前模型不支持该推理强度，请选择自动或受支持的档位")
}

type aiPlan struct {
	ID             string       `json:"id"`
	Name           string       `json:"name"`
	Quota          *int         `json:"quota"`
	Enabled        bool         `json:"enabled"`
	RestrictModels bool         `json:"restrict_models"`
	Models         []aiModelRef `json:"models"`
}

func (a *App) listAIPlans(w http.ResponseWriter, _ *http.Request, _ user) {
	rows, err := a.db.Query("SELECT id,name,CASE WHEN inherit_quota=1 THEN NULL ELSE quota END,enabled,restrict_models FROM ai_plans WHERE id IN ('free','vip','svip','starlight') ORDER BY CASE id WHEN 'free' THEN 0 WHEN 'vip' THEN 1 WHEN 'svip' THEN 2 ELSE 3 END")
	if err != nil {
		apiError(w, 500, "DB_ERROR", "读取用户类型失败")
		return
	}
	items := []aiPlan{}
	for rows.Next() {
		var item aiPlan
		var quota sql.NullInt64
		if err := rows.Scan(&item.ID, &item.Name, &quota, &item.Enabled, &item.RestrictModels); err != nil {
			rows.Close()
			apiError(w, 500, "DB_ERROR", "读取用户类型失败")
			return
		}
		if quota.Valid {
			n := int(quota.Int64)
			item.Quota = &n
		}
		item.Models = []aiModelRef{}
		items = append(items, item)
	}
	rows.Close()
	for i := range items {
		refs, err := a.aiPlanModelRefs(items[i].ID)
		if err != nil {
			apiError(w, 500, "DB_ERROR", "读取用户类型模型失败")
			return
		}
		items[i].Models = refs
	}
	jsonOut(w, 200, map[string]any{"items": items, "policy": map[string]any{"per_account": true, "scope": "user_type", "admin_unlimited": true}})
}

func readAIPlan(w http.ResponseWriter, r *http.Request) (aiPlan, bool) {
	var item aiPlan
	if !decodeBody(w, r, &item) {
		return item, false
	}
	item.Name = strings.TrimSpace(item.Name)
	if item.Quota == nil || !validAIQuota(item.Quota) || len(item.Models) > 1000 {
		apiError(w, 400, "AI_PLAN_INVALID", "请设置月额度：-1 不限量，0 停用，最多 1000000 次")
		return item, false
	}
	return item, true
}

func (a *App) createAIPlan(w http.ResponseWriter, _ *http.Request, _ user) {
	apiError(w, 409, "AI_TYPES_FIXED", "用户类型固定为免费用户、VIP用户、SVIP用户和星耀用户，不能新增类型")
}

func (a *App) updateAIPlan(w http.ResponseWriter, r *http.Request, u user) {
	item, ok := readAIPlan(w, r)
	if !ok {
		return
	}
	item.ID = r.PathValue("id")
	item.Name = aiPlanName(item.ID)
	err := a.storeAIPlan(item, false)
	if err != nil {
		apiError(w, 400, "AI_PLAN_INVALID", err.Error())
		return
	}
	item.Enabled = true
	item.RestrictModels = true
	item.Models, _ = a.aiPlanModelRefs(item.ID)
	a.auditUser(u, "", "ai.plan.update", item.ID, true)
	jsonOut(w, 200, item)
}

func (a *App) deleteAIPlan(w http.ResponseWriter, _ *http.Request, _ user) {
	apiError(w, 409, "AI_TYPES_FIXED", "免费用户、VIP用户、SVIP用户和星耀用户是固定类型，不能删除")
}

func (a *App) setUserPlan(w http.ResponseWriter, r *http.Request, u user) {
	var input struct {
		PlanID string `json:"plan_id"`
	}
	if !decodeBody(w, r, &input) {
		return
	}
	if !validAIPlanID(input.PlanID) {
		apiError(w, 400, "AI_TYPE_INVALID", "请选择免费用户、VIP用户、SVIP用户或星耀用户")
		return
	}
	id := r.PathValue("id")
	var role string
	if err := a.db.QueryRow("SELECT role FROM users WHERE id=?", id).Scan(&role); err != nil {
		if err == sql.ErrNoRows {
			apiError(w, 404, "USER_NOT_FOUND", "用户不存在")
		} else {
			apiError(w, 500, "DB_ERROR", "读取用户失败")
		}
		return
	}
	if role == "admin" {
		apiError(w, 409, "ADMIN_TYPE_INDEPENDENT", "管理员独立于用户类型，始终不限额度")
		return
	}
	result, err := a.db.Exec("UPDATE users SET plan_id=?,permanent_plan_id=?,plan_expires_at=0 WHERE id=? AND role!='admin'", input.PlanID, input.PlanID, id)
	if err != nil {
		apiError(w, 500, "DB_ERROR", "保存用户类型失败")
		return
	}
	if count, _ := result.RowsAffected(); count == 0 {
		apiError(w, 409, "USER_CHANGED", "用户角色已变化，请刷新后重试")
		return
	}
	a.auditUser(u, "", "ai.plan.assign", id+":"+input.PlanID, true)
	w.WriteHeader(204)
}

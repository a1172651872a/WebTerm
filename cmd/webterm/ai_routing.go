package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strings"
)

type aiCallError struct {
	Kind string
	Err  error
}

func (e *aiCallError) Error() string { return e.Err.Error() }
func (e *aiCallError) Unwrap() error { return e.Err }

type aiCompletion struct {
	Profile  aiProfile
	Model    aiModelConfig
	Answer   agentAnswer
	Attempts int
}

type aiRoute struct {
	profile aiProfile
	model   aiModelConfig
}

func (a *App) aiModelRoutes(u user, source string, selected aiProfile, modelID, preferredID string) ([]aiRoute, error) {
	var profiles []aiProfile
	var err error
	if source == "global" {
		profiles, err = a.availableGlobalProfiles(u)
	} else {
		profiles, err = a.listAIProfiles("personal", u.ID)
	}
	if err != nil {
		return nil, err
	}
	routes := []aiRoute{}
	for _, p := range profiles {
		// Personal configurations remain explicitly selected and isolated.
		if source == "personal" && p.ID != selected.ID {
			continue
		}
		for _, m := range p.Models {
			if m.ID == modelID {
				routes = append(routes, aiRoute{p, m})
				break
			}
		}
	}
	for i := len(routes) - 1; i > 0; i-- {
		j := rand.IntN(i + 1)
		routes[i], routes[j] = routes[j], routes[i]
	}
	if preferredID != "" {
		for i := range routes {
			if routes[i].profile.ID == preferredID {
				routes[0], routes[i] = routes[i], routes[0]
				break
			}
		}
	}
	if len(routes) == 0 {
		return nil, fmt.Errorf("当前模型没有可用的 API 配置，请重新选择")
	}
	return routes, nil
}

func validAICompletion(answer agentAnswer, tools bool) error {
	if len(answer.Choices) == 0 {
		return fmt.Errorf("AI 服务未返回有效回复")
	}
	choice := answer.Choices[0].Message
	if tools && len(choice.ToolCalls) > 0 {
		seen := map[string]bool{}
		for _, call := range choice.ToolCalls {
			if call.Type != "function" || call.ID == "" || seen[call.ID] || call.Function.Name == "" || !json.Valid([]byte(call.Function.Arguments)) {
				return fmt.Errorf("AI 服务返回了无效的工具调用")
			}
			seen[call.ID] = true
		}
		return nil
	}
	if strings.TrimSpace(agentContent(choice.Content)) == "" {
		return fmt.Errorf("AI 服务未返回有效回复")
	}
	return nil
}

// Retry only the model request. A successful response's tools are executed by
// the caller exactly once, after routing has finished. One reservation covers
// all attempted endpoints; failed attempts never consume additional allowance.
func (a *App) callAIWithFallback(ctx context.Context, u user, source string, selected aiProfile, model aiModelConfig, preferredID, effort string, base map[string]any, tools bool) (result aiCompletion, err error) {
	routes, err := a.aiModelRoutes(u, source, selected, model.ID, preferredID)
	if err != nil {
		return result, &aiCallError{"selection", err}
	}
	if err = ctx.Err(); err != nil {
		return result, err
	}
	reservation, err := a.reserveAIModel(u, source, routes[0].profile, routes[0].model)
	if err != nil {
		return result, &aiCallError{"quota", err}
	}
	defer func() {
		if err != nil {
			a.refundAIModel(reservation)
		}
	}()
	var lastErr error
	for _, route := range routes {
		if err = ctx.Err(); err != nil {
			return result, err
		}
		// A preceding request can be slow. Reload each candidate so a removed
		// API is skipped and updated addresses/keys take effect before retrying.
		current, loadErr := a.loadAIProfile(source, u.ID, route.profile.ID)
		if loadErr != nil {
			lastErr = fmt.Errorf("API 配置已删除或停用")
			continue
		}
		found := false
		for _, configured := range current.Models {
			if configured.ID == model.ID {
				route.profile, route.model, found = current, configured, true
				break
			}
		}
		if !found {
			lastErr = fmt.Errorf("模型已从 API 配置中移除")
			continue
		}
		// Recheck before a fallback in case the account's authorization changed
		// while the preceding provider was responding.
		if source == "global" {
			allowed, checkErr := a.modelAllowed(u, route.profile.ID, route.model.ID)
			if checkErr != nil {
				return result, checkErr
			}
			if !allowed {
				return result, &aiCallError{"selection", fmt.Errorf("当前用户类型已不再授权模型 %s", model.ID)}
			}
		}
		payload := make(map[string]any, len(base)+4)
		for key, value := range base {
			payload[key] = value
		}
		payload["model"] = route.model.ID
		payload["stream"] = false
		thinking := effort
		if thinking == "" {
			thinking = route.model.Reasoning
		}
		if applyErr := applyReasoning(payload, route.model.ID, thinking); applyErr != nil {
			lastErr = applyErr
			continue
		}
		endpoint, _, endpointErr := aiEndpoint(route.profile.URL)
		if endpointErr != nil {
			lastErr = endpointErr
			continue
		}
		result.Attempts++
		response, requestErr := aiRequest(ctx, http.MethodPost, endpoint, route.profile.APIKey, payload)
		var answer agentAnswer
		if requestErr == nil {
			requestErr = aiResponse(response, &answer)
		}
		if requestErr == nil {
			requestErr = validAICompletion(answer, tools)
		}
		if ctx.Err() != nil {
			return result, ctx.Err()
		}
		if requestErr != nil {
			lastErr = requestErr
			continue
		}
		if err = a.moveAIReservation(reservation, route.profile.ID); err != nil {
			return result, err
		}
		result.Profile, result.Model, result.Answer = route.profile, route.model, answer
		return result, nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("没有可用的 AI 服务")
	}
	return result, &aiCallError{"upstream", fmt.Errorf("模型 %s 的可用 API 均未成功：%w", model.ID, lastErr)}
}

// Attribute the one successful request to its actual provider without
// releasing/reacquiring the account reservation in between retries.
func (a *App) moveAIReservation(r *aiReservation, profileID string) error {
	if r == nil || r.ProfileID == profileID {
		return nil
	}
	tx, err := a.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec("UPDATE ai_model_usage SET used=max(0,used-1) WHERE user_id=? AND profile_id=? AND model_id=? AND period=?", r.UserID, r.ProfileID, r.ModelID, r.Period); err != nil {
		return err
	}
	if _, err = tx.Exec("INSERT INTO ai_model_usage(user_id,profile_id,model_id,period,used) VALUES(?,?,?,?,1) ON CONFLICT(user_id,profile_id,model_id,period) DO UPDATE SET used=used+1", r.UserID, profileID, r.ModelID, r.Period); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	r.ProfileID = profileID
	return nil
}

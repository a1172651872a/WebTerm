package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func routingUser(t *testing.T, a *App, id string) user {
	t.Helper()
	if _, err := a.db.Exec("INSERT INTO users(id,username,password_hash,role,plan_id) VALUES(?,?,?,'user','free')", id, id, "unused"); err != nil {
		t.Fatal(err)
	}
	return user{ID: id, Username: id, Role: "user", PlanID: "free"}
}
func routingProfile(t *testing.T, a *App, name, address string, models ...string) aiProfile {
	t.Helper()
	items := []aiModelConfig{}
	for _, id := range models {
		items = append(items, aiModelConfig{ID: id, Reasoning: "auto"})
	}
	p, err := a.saveAIProfile("global", "", aiProfileInput{Name: name, URL: address, APIKey: name + "-key", Models: items})
	if err != nil {
		t.Fatal(err)
	}
	return p
}
func routingGrant(t *testing.T, a *App, quota int, profile aiProfile, models ...string) {
	t.Helper()
	refs := []aiModelRef{}
	for _, id := range models {
		refs = append(refs, aiModelRef{profile.ID, id})
	}
	if err := a.storeAIPlan(aiPlan{ID: "free", Quota: quotaNumber(quota), RestrictModels: true, Models: refs}, false); err != nil {
		t.Fatal(err)
	}
}
func routingPayload() map[string]any {
	return map[string]any{"messages": []map[string]string{{"role": "user", "content": "hello"}}}
}

func TestAIRoutingFailoverCountsOnceAndKeepsModelAuthorization(t *testing.T) {
	a, _ := testApp(t)
	u := routingUser(t, a, "routing-alice")
	other := routingUser(t, a, "routing-bob")
	var badCalls, goodCalls atomic.Int32
	var failGood atomic.Bool
	var invalidBad atomic.Bool
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		badCalls.Add(1)
		if r.Header.Get("Authorization") != "Bearer First-key" {
			t.Error("wrong first API key")
		}
		if invalidBad.Load() {
			io.WriteString(w, `{"choices":[]}`)
			return
		}
		w.WriteHeader(429)
		io.WriteString(w, `{"error":{"message":"insufficient quota"}}`)
	}))
	defer bad.Close()
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		goodCalls.Add(1)
		if r.Header.Get("Authorization") != "Bearer Second-key" {
			t.Error("wrong fallback API key")
		}
		if failGood.Load() {
			w.WriteHeader(503)
			return
		}
		io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}]}`)
	}))
	defer good.Close()
	first := routingProfile(t, a, "First", bad.URL, "same")
	routingGrant(t, a, 3, first, "same")
	// Same-ID APIs added after authorization are eligible, while new IDs are not.
	second := routingProfile(t, a, "Second", good.URL, "other", "same")
	if allowed, err := a.modelAllowed(u, second.ID, "same"); err != nil || !allowed {
		t.Fatal(allowed, err)
	}
	if allowed, err := a.modelAllowed(u, second.ID, "other"); err != nil || allowed {
		t.Fatal("new model was automatically authorized", allowed, err)
	}
	result, err := a.callAIWithFallback(context.Background(), u, "global", first, first.Models[0], first.ID, "", routingPayload(), false)
	if err != nil || result.Profile.ID != second.ID || result.Attempts != 2 || badCalls.Load() != 1 || goodCalls.Load() != 1 {
		t.Fatal(result, err, badCalls.Load(), goodCalls.Load())
	}
	usage, err := quotaPolicy(a.db, u, second, second.Models[1])
	if err != nil || usage.Used != 1 || usage.ModelUsed != 1 {
		t.Fatal(usage, err)
	}
	oldUsage, _ := quotaPolicy(a.db, u, first, first.Models[0])
	if oldUsage.ModelUsed != 0 {
		t.Fatal("failed endpoint consumed model usage", oldUsage)
	}
	otherUsage, _ := quotaPolicy(a.db, other, second, second.Models[1])
	if otherUsage.Used != 0 {
		t.Fatal("another account was charged", otherUsage)
	}
	failGood.Store(true)
	if _, err = a.callAIWithFallback(context.Background(), u, "global", first, first.Models[0], first.ID, "", routingPayload(), false); err == nil {
		t.Fatal("all failed APIs returned success")
	}
	usage, _ = quotaPolicy(a.db, u, second, second.Models[1])
	if usage.Used != 1 || usage.ModelUsed != 1 {
		t.Fatal("all-failure did not refund allowance", usage)
	}
	failGood.Store(false)
	invalidBad.Store(true)
	if _, err = a.callAIWithFallback(context.Background(), u, "global", first, first.Models[0], first.ID, "", routingPayload(), false); err != nil {
		t.Fatal("empty response did not fail over", err)
	}
	usage, _ = quotaPolicy(a.db, u, second, second.Models[1])
	if usage.Used != 2 || usage.ModelUsed != 2 {
		t.Fatal(usage)
	}
	if err = a.setAISelection(u.ID, "global", first.ID, "same"); err != nil {
		t.Fatal(err)
	}
	if err = a.deleteAIProfile("global", "", first.ID); err != nil {
		t.Fatal(err)
	}
	_, selected, model, err := a.selectedAIModel(u, "global", "", "")
	if err != nil || selected.ID != second.ID || model.ID != "same" {
		t.Fatal("deleting preferred API lost model selection/grant", selected, model, err)
	}
	refs, err := a.aiPlanModelRefs("free")
	if err != nil || len(refs) != 1 || refs[0].ProfileID != second.ID {
		t.Fatal(refs, err)
	}
}

func TestAIRoutingCancelDoesNotTryAnotherAPI(t *testing.T) {
	a, _ := testApp(t)
	u := routingUser(t, a, "routing-cancel")
	started := make(chan struct{})
	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer slow.Close()
	defer close(release)
	var fallbackCalls atomic.Int32
	fallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fallbackCalls.Add(1)
		io.WriteString(w, `{"choices":[{"message":{"content":"unexpected"}}]}`)
	}))
	defer fallback.Close()
	first := routingProfile(t, a, "Cancel first", slow.URL, "same")
	routingProfile(t, a, "Cancel fallback", fallback.URL, "same")
	routingGrant(t, a, 1, first, "same")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := a.callAIWithFallback(ctx, u, "global", first, first.Models[0], first.ID, "", routingPayload(), false)
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("first API was not called")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("canceled request did not stop")
	}
	if fallbackCalls.Load() != 0 {
		t.Fatal("cancellation triggered fallback")
	}
	usage, err := quotaPolicy(a.db, u, first, first.Models[0])
	if err != nil || usage.Used != 0 {
		t.Fatal("canceled request was charged", usage, err)
	}
}

func TestAIRoutingRevalidatesFallbackConfiguration(t *testing.T) {
	for _, change := range []string{"delete", "update"} {
		t.Run(change, func(t *testing.T) {
			a, _ := testApp(t)
			u := routingUser(t, a, "routing-revalidate")
			var staleCalls, currentCalls atomic.Int32
			stale := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				staleCalls.Add(1)
				io.WriteString(w, `{"choices":[{"message":{"content":"stale"}}]}`)
			}))
			defer stale.Close()
			current := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				currentCalls.Add(1)
				if r.Header.Get("Authorization") != "Bearer updated-key" {
					t.Error("fallback used stale key")
				}
				io.WriteString(w, `{"choices":[{"message":{"content":"current"}}]}`)
			}))
			defer current.Close()
			var second aiProfile
			firstServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if change == "delete" {
					if err := a.deleteAIProfile("global", "", second.ID); err != nil {
						t.Error(err)
					}
				} else {
					if _, err := a.saveAIProfile("global", "", aiProfileInput{ID: second.ID, URL: current.URL, APIKey: "updated-key"}); err != nil {
						t.Error(err)
					}
				}
				w.WriteHeader(503)
			}))
			defer firstServer.Close()
			first := routingProfile(t, a, "Revalidate first", firstServer.URL, "same")
			second = routingProfile(t, a, "Revalidate second", stale.URL, "same")
			routingGrant(t, a, 2, first, "same")
			result, err := a.callAIWithFallback(context.Background(), u, "global", first, first.Models[0], first.ID, "", routingPayload(), false)
			if staleCalls.Load() != 0 {
				t.Fatal("deleted/updated API was called with stale configuration")
			}
			if change == "delete" {
				if err == nil {
					t.Fatal("removed API was accepted")
				}
			} else if err != nil || result.Profile.ID != second.ID || currentCalls.Load() != 1 {
				t.Fatal(result, err, currentCalls.Load())
			}
		})
	}
}

func TestAIRoutingPersonalDefaultIsPreservedAndNeverCrossesOwnerOrScope(t *testing.T) {
	a, _ := testApp(t)
	u := routingUser(t, a, "personal-default")
	other := routingUser(t, a, "personal-other")
	save := func(owner, name string) aiProfile {
		p, err := a.saveAIProfile("personal", owner, aiProfileInput{Name: name, URL: "https://example.com/v1", Models: []aiModelConfig{{ID: "same"}}})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	first := save(u.ID, "First personal")
	second := save(u.ID, "Second personal")
	save(other.ID, "Other account")
	routingProfile(t, a, "Global same", "https://example.com/v1", "same")
	if err := a.setAISelection(u.ID, "personal", second.ID, "same"); err != nil {
		t.Fatal(err)
	}
	source, selected, model, err := a.selectedAIModel(u, "personal", "", "same")
	if err != nil || source != "personal" || selected.ID != second.ID || selected.ID == first.ID {
		t.Fatal("personal default changed", selected, err)
	}
	routes, err := a.aiModelRoutes(u, "personal", selected, model.ID, "")
	if err != nil || len(routes) != 1 || routes[0].profile.ID != second.ID {
		t.Fatal("personal request crossed owner/scope", routes, err)
	}
}

func TestAIRoutingAgentRetriesOnlyModelCallsAndRunsToolsOnce(t *testing.T) {
	a, _ := testApp(t)
	u := routingUser(t, a, "routing-tools")
	var failedCalls, successCalls atomic.Int32
	failed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { failedCalls.Add(1); w.WriteHeader(429) }))
	defer failed.Close()
	success := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		successCalls.Add(1)
		var body struct {
			Messages []struct {
				Role string `json:"role"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		hasTool := false
		for _, message := range body.Messages {
			hasTool = hasTool || message.Role == "tool"
		}
		if hasTool {
			io.WriteString(w, `{"choices":[{"message":{"content":"completed"}}]}`)
		} else {
			io.WriteString(w, `{"choices":[{"message":{"tool_calls":[{"id":"skill-once","type":"function","function":{"name":"load_skill","arguments":"{\"name\":\"diagnose_service\"}"}}]}}]}`)
		}
	}))
	defer success.Close()
	first := routingProfile(t, a, "Tools first", failed.URL, "same")
	second := routingProfile(t, a, "Tools second", success.URL, "same")
	routingGrant(t, a, 2, first, "same")
	state := &agentTaskState{Input: agentTaskInput{Source: "global", ProfileID: first.ID, Model: "same"}, Initial: []map[string]any{{"role": "system", "content": "test"}, {"role": "user", "content": "do task"}}}
	events := map[string]int{}
	a.continueAgentTask(context.Background(), u, host{}, "global", first, first.Models[0], map[string]any{"tools": agentTools()}, state, false, func(event string, data any) error { events[event]++; return nil })
	if failedCalls.Load() != 2 || successCalls.Load() != 2 || events["tool_start"] != 1 || events["tool_result"] != 1 || events["done"] != 1 || events["error"] != 0 {
		t.Fatal("fallback duplicated tools or lost rounds", failedCalls.Load(), successCalls.Load(), events)
	}
	usage, err := quotaPolicy(a.db, u, second, second.Models[0])
	if err != nil || usage.Used != 2 || usage.ModelUsed != 2 {
		t.Fatal("agent charged retries", usage, err)
	}
}

func TestAIModelAuthorizationMigratesAllModelsToSnapshot(t *testing.T) {
	a, _ := testApp(t)
	u := routingUser(t, a, "grant-migration")
	first := routingProfile(t, a, "Before migration", "https://example.com/v1", "existing")
	for _, query := range []string{"UPDATE ai_plans SET restrict_models=0 WHERE id='free'", "DELETE FROM settings WHERE key='ai_model_ids_migrated'"} {
		if _, err := a.db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.migrate(); err != nil {
		t.Fatal(err)
	}
	second := routingProfile(t, a, "After migration", "https://example.com/v1", "existing", "new-member-model")
	for model, want := range map[string]bool{"existing": true, "new-member-model": false} {
		allowed, err := a.modelAllowed(u, second.ID, model)
		if err != nil || allowed != want {
			t.Fatal(model, allowed, err)
		}
	}
	if err := a.deleteAIProfile("global", "", first.ID); err != nil {
		t.Fatal(err)
	}
	if err := a.deleteAIProfile("global", "", second.ID); err != nil {
		t.Fatal(err)
	}
	third := routingProfile(t, a, "Replacement", "https://example.com/v1", "existing", "new-member-model")
	if err := a.migrate(); err != nil {
		t.Fatal(err)
	}
	for model, want := range map[string]bool{"existing": true, "new-member-model": false} {
		allowed, err := a.modelAllowed(u, third.ID, model)
		if err != nil || allowed != want {
			t.Fatal("restart or replacement changed grants", model, allowed, err)
		}
	}
}

func TestAIRoutingUsesEachAPIsReasoningDefault(t *testing.T) {
	a, _ := testApp(t)
	u := routingUser(t, a, "route-reasoning")
	upstream := func(effort string, status int) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if body["reasoning_effort"] != effort {
				t.Errorf("reasoning=%v expected %s", body["reasoning_effort"], effort)
			}
			w.WriteHeader(status)
			io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}]}`)
		}))
	}
	firstServer := upstream("low", 503)
	defer firstServer.Close()
	secondServer := upstream("high", 200)
	defer secondServer.Close()
	first := routingProfile(t, a, "Low", firstServer.URL, "gpt-5-mini")
	second := routingProfile(t, a, "High", secondServer.URL, "gpt-5-mini")
	first.Models[0].Reasoning = "low"
	second.Models[0].Reasoning = "high"
	for _, profile := range []aiProfile{first, second} {
		if _, err := a.saveAIProfile("global", "", aiProfileInput{ID: profile.ID, Models: profile.Models}); err != nil {
			t.Fatal(err)
		}
	}
	routingGrant(t, a, 1, first, "gpt-5-mini")
	result, err := a.callAIWithFallback(context.Background(), u, "global", first, first.Models[0], first.ID, "", routingPayload(), false)
	if err != nil || result.Profile.ID != second.ID || result.Model.Reasoning != "high" {
		t.Fatal(result, err)
	}
}

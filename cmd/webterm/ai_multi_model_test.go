package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func quotaNumber(n int) *int { return &n }

func TestAIMembershipModelsPerUserQuotaAndPersonal(t *testing.T) {
	a, password := testApp(t)
	var failed atomic.Bool
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		model := payload["model"].(string)
		if model == "gpt-5-mini" && payload["reasoning_effort"] != "low" {
			t.Errorf("model default thinking was not applied: %+v", payload)
		}
		if model == "gpt-5.2" && payload["reasoning_effort"] != "high" {
			t.Errorf("second model default thinking was not applied: %+v", payload)
		}
		if failed.Load() {
			w.WriteHeader(502)
			_, _ = w.Write([]byte(`{"error":{"message":"test upstream failure"}}`))
			return
		}
		_, _ = fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, model)
	}))
	defer upstream.Close()
	server := testServer(t, a)
	admin := testLogin(t, server, "admin", password)
	bob := testRegister(t, server, "bob", "bob-password-123")
	cara := testRegister(t, server, "cara", "cara-password-123")
	base := server.URL + "/api/v1"
	models := []aiModelConfig{{ID: "gpt-5-mini", Name: "Fast", Reasoning: "low", Quota: quotaNumber(2)}, {ID: "gpt-5.2", Name: "Deep", Reasoning: "high"}, {ID: "qwen3", Reasoning: "auto"}}
	save := requestJSON(t, server.Client(), "PUT", base+"/ai/global", map[string]any{"name": "Multi", "url": upstream.URL, "api_key": "secret-global-key", "models": models}, admin)
	if save.StatusCode != 200 {
		t.Fatal(save.Status, decodeResponse(t, save))
	}
	id := decodeResponse(t, save)["id"].(string)
	if err := a.storeAIPlan(aiPlan{ID: "free", Quota: quotaNumber(100)}, false); err != nil {
		t.Fatal(err)
	}
	for _, cookie := range []*http.Cookie{bob, cara} {
		config := requestJSON(t, server.Client(), "GET", base+"/ai/config", nil, cookie)
		response := decodeResponse(t, config)
		if config.StatusCode != 200 {
			t.Fatalf("AI config: %s %+v", config.Status, response)
		}
		if len(response["global_profiles"].([]any)[0].(map[string]any)["models"].([]any)) != 3 {
			t.Fatal(response)
		}
	}
	plan := aiPlan{ID: "free", Name: "免费用户", Quota: quotaNumber(2), RestrictModels: true, Models: []aiModelRef{{id, "gpt-5-mini"}, {id, "gpt-5.2"}}}
	if err := a.storeAIPlan(plan, false); err != nil {
		t.Fatal(err)
	}
	var bobID string
	_ = a.db.QueryRow("SELECT id FROM users WHERE username='bob'").Scan(&bobID)
	retired := requestJSON(t, server.Client(), "PUT", base+"/admin/users/"+bobID+"/ai-quota", map[string]any{"quota": 3}, admin)
	if retired.StatusCode != http.StatusGone {
		t.Fatal("legacy quota mutation was accepted", retired.Status)
	}
	_ = decodeResponse(t, retired)
	config := decodeResponse(t, requestJSON(t, server.Client(), "GET", base+"/ai/config", nil, bob))
	global := config["global_profiles"].([]any)[0].(map[string]any)
	if _, exposed := global["url"]; exposed {
		t.Fatal("global endpoint leaked")
	}
	if len(global["models"].([]any)) != 2 {
		t.Fatal("unauthorized model was listed")
	}
	caraConfig := decodeResponse(t, requestJSON(t, server.Client(), "GET", base+"/ai/config", nil, cara))
	caraGlobal := caraConfig["global_profiles"].([]any)[0].(map[string]any)
	caraModel := caraGlobal["models"].([]any)[0].(map[string]any)
	if caraModel["usage"].(map[string]any)["plan_quota"] != float64(2) {
		t.Fatalf("type allowance was not applied to each account: %+v", caraModel["usage"])
	}
	chat := func(cookie *http.Cookie, source, profileID, model string, status int) map[string]any {
		t.Helper()
		response := requestJSON(t, server.Client(), "POST", base+"/ai/chat", map[string]string{"source": source, "profile_id": profileID, "model": model, "prompt": "hello"}, cookie)
		body := decodeResponse(t, response)
		if response.StatusCode != status {
			t.Fatalf("%s expected %d got %s %+v", model, status, response.Status, body)
		}
		return body
	}
	chat(bob, "global", id, "qwen3", 400)
	selection := requestJSON(t, server.Client(), "PUT", base+"/ai/config", map[string]string{"source": "global", "profile_id": id, "model": "qwen3"}, bob)
	if selection.StatusCode != 400 {
		t.Fatal("unauthorized selection accepted")
	}
	_ = decodeResponse(t, selection)
	for i := 0; i < 2; i++ {
		result := chat(bob, "global", id, "gpt-5-mini", 200)
		usage := result["selection_usage"].(map[string]any)
		if usage["source"] != "plan" || usage["used"] != float64(i+1) {
			t.Fatal(usage)
		}
	}
	chat(bob, "global", id, "gpt-5-mini", 429)
	chat(bob, "global", id, "gpt-5.2", 429)
	if usage := chat(cara, "global", id, "gpt-5-mini", 200)["selection_usage"].(map[string]any); usage["model_used"] != float64(1) {
		t.Fatal("another account consumed its allowance", usage)
	}
	plan.Quota = quotaNumber(3)
	if err := a.storeAIPlan(plan, false); err != nil {
		t.Fatal(err)
	}
	usage := chat(bob, "global", id, "gpt-5.2", 200)["selection_usage"].(map[string]any)
	if usage["source"] != "plan" || usage["used"] != float64(3) {
		t.Fatal("updated per-user type allowance failed", usage)
	}
	chat(bob, "global", id, "gpt-5.2", 429)
	plan.Quota = quotaNumber(-1)
	if err := a.storeAIPlan(plan, false); err != nil {
		t.Fatal(err)
	}
	models[1].Quota = quotaNumber(0) // Legacy model overrides no longer limit the account.
	profile, err := a.saveAIProfile("global", "", aiProfileInput{ID: id, Models: models})
	if err != nil {
		t.Fatal(err)
	}
	chat(bob, "global", id, "gpt-5.2", 200)
	failed.Store(true)
	chat(bob, "global", id, "gpt-5.2", 502)
	failed.Store(false)
	u := user{ID: bobID, Role: "user"}
	p, err := quotaPolicy(a.db, u, profile, models[1])
	if err != nil {
		t.Fatal(err)
	}
	if p.AccountUsed != 4 || p.PlanUsed != 4 || p.ModelUsed != 2 {
		t.Fatalf("failed upstream was not refunded: %+v", p)
	}
	personal := requestJSON(t, server.Client(), "PUT", base+"/ai/config", map[string]any{"source": "personal", "name": "Own", "url": upstream.URL, "api_key": "personal-secret", "models": models[:2]}, bob)
	if personal.StatusCode != 200 {
		t.Fatal(personal.Status, decodeResponse(t, personal))
	}
	personalID := decodeResponse(t, personal)["active_config_id"].(string)
	for _, model := range []string{"gpt-5-mini", "gpt-5.2"} {
		result := chat(bob, "personal", personalID, model, 200)
		if usage := result["selection_usage"].(map[string]any); usage["source"] != "personal" || usage["unlimited"] != true || result["usage"].(map[string]any)["used"] != float64(4) {
			t.Fatal("personal AI affected global allowance", result)
		}
	}
	address, fingerprint := mockSSH(t)
	hostID := operationHost(t, a, address, fingerprint)
	_, _ = a.db.Exec("UPDATE hosts SET owner_id=? WHERE id=?", bobID, hostID)
	denied := requestJSON(t, server.Client(), "POST", base+"/hosts/"+hostID+"/ai/task", map[string]string{"source": "global", "profile_id": id, "model": "qwen3", "prompt": "hello"}, bob)
	if denied.StatusCode != 400 {
		t.Fatal("task accepted unauthorized model")
	}
	_ = decodeResponse(t, denied)
	task := requestJSON(t, server.Client(), "POST", base+"/hosts/"+hostID+"/ai/task", map[string]string{"source": "global", "profile_id": id, "model": "gpt-5.2", "prompt": "hello"}, bob)
	events := taskEvents(t, task)
	if task.StatusCode != 200 || len(events) == 0 {
		t.Fatal(task.Status, events)
	}
	users := decodeResponse(t, requestJSON(t, server.Client(), "GET", base+"/admin/users", nil, admin))["items"].([]any)
	for _, entry := range users {
		if item := entry.(map[string]any); item["id"] == bobID {
			if len(item["model_usage"].([]any)) != 2 || item["used"] != float64(5) {
				t.Fatal(item)
			}
		}
	}
	models = models[:1]
	if _, err := a.saveAIProfile("global", "", aiProfileInput{ID: id, Models: models}); err != nil {
		t.Fatal(err)
	}
	var stale int
	_ = a.db.QueryRow("SELECT COUNT(*) FROM ai_plan_models WHERE profile_id=? AND model_id='gpt-5.2'", id).Scan(&stale)
	if stale != 0 {
		t.Fatal("removed model retained plan authorization")
	}
}

func TestAIQuotaConcurrentReservationsAcrossDatabaseConnections(t *testing.T) {
	a, _ := testApp(t)
	server := testServer(t, a)
	_ = testRegister(t, server, "bob", "bob-password-123")
	var id string
	_ = a.db.QueryRow("SELECT id FROM users WHERE username='bob'").Scan(&id)
	profile, err := a.saveAIProfile("global", "", aiProfileInput{Name: "One", URL: "http://127.0.0.1/v1", Models: []aiModelConfig{{ID: "one", Quota: quotaNumber(1)}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.storeAIPlan(aiPlan{ID: "free", Quota: quotaNumber(1)}, false); err != nil {
		t.Fatal(err)
	}
	var second *sql.DB
	if address := os.Getenv("WEBTERM_TEST_POSTGRES"); address != "" {
		var schema string
		if err := a.db.QueryRow("SELECT current_schema()").Scan(&schema); err != nil {
			t.Fatal(err)
		}
		u, err := url.Parse(address)
		if err != nil {
			t.Fatal(err)
		}
		query := u.Query()
		query.Set("search_path", schema)
		u.RawQuery = query.Encode()
		second, err = sql.Open("webterm-postgres", u.String())
		if err != nil {
			t.Fatal(err)
		}
	} else {
		second, err = sql.Open("sqlite", filepath.Join(a.dataDir, "test.db"))
		if err != nil {
			t.Fatal(err)
		}
	}
	defer second.Close()
	second.SetMaxOpenConns(1)
	for _, db := range []*sql.DB{a.db, second} {
		if isPostgres(db) {
			continue
		}
		if _, err := db.Exec("PRAGMA journal_mode=WAL; PRAGMA busy_timeout=5000"); err != nil {
			t.Fatal(err)
		}
	}
	other := &App{db: second, key: a.key}
	var wg sync.WaitGroup
	var accepted atomic.Int32
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			app := a
			if i%2 == 0 {
				app = other
			}
			_, err := app.reserveAIModel(user{ID: id, Role: "user"}, "global", profile, profile.Models[0])
			if err == nil {
				accepted.Add(1)
			} else if !strings.Contains(err.Error(), "已达上限") {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	if accepted.Load() != 1 {
		t.Fatalf("reserved %d of one remaining request", accepted.Load())
	}
	p, err := quotaPolicy(a.db, user{ID: id, Role: "user"}, profile, profile.Models[0])
	if err != nil || p.AccountUsed != 1 || p.PlanUsed != 1 || p.ModelUsed != 1 {
		t.Fatal(p, err)
	}
}

func TestAILegacyUsageMigrationPreservesAllowance(t *testing.T) {
	a, _ := testApp(t)
	server := testServer(t, a)
	_ = testRegister(t, server, "bob", "bob-password-123")
	var id string
	_ = a.db.QueryRow("SELECT id FROM users WHERE username='bob'").Scan(&id)
	_, _ = a.db.Exec("INSERT INTO ai_usage(user_id,period,used) VALUES(?,?,7)", id, time.Now().UTC().Format("2006-01"))
	_, _ = a.db.Exec("DELETE FROM settings WHERE key='ai_tier_usage_migrated'")
	if err := a.migrate(); err != nil {
		t.Fatal(err)
	}
	if err := a.migrate(); err != nil {
		t.Fatal(err)
	}
	p, err := quotaPolicy(a.db, user{ID: id, Role: "user"}, aiProfile{}, aiModelConfig{})
	if err != nil || p.AccountUsed != 7 || p.PlanUsed != 7 || p.Quota != 100 {
		t.Fatal(p, err)
	}
}

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAIProfilesUseOnlySelectedSavedConfiguration(t *testing.T) {
	a, password := testApp(t)
	upstream := func(label, key string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer "+key {
				t.Errorf("%s received wrong request: %s %s", label, r.URL.Path, r.Header.Get("Authorization"))
			}
			var payload map[string]any
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload["model"] != "shared-model" {
				t.Errorf("%s received wrong model: %+v %v", label, payload, err)
			}
			_, _ = fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, label)
		}))
	}
	first := upstream("first", "first-key")
	defer first.Close()
	second := upstream("second", "second-key")
	defer second.Close()
	server := testServer(t, a)
	admin := testLogin(t, server, "admin", password)
	bob := testRegister(t, server, "bob", "bob-password-123")
	base := server.URL + "/api/v1/ai"
	saveGlobal := func(name, url, key string) string {
		response := requestJSON(t, server.Client(), "PUT", base+"/global", map[string]string{"name": name, "url": url + "/v1", "model": "shared-model", "api_key": key}, admin)
		if response.StatusCode != http.StatusOK {
			t.Fatalf("save global %s: %s %+v", name, response.Status, decodeResponse(t, response))
		}
		return decodeResponse(t, response)["id"].(string)
	}
	firstID := saveGlobal("First global", first.URL, "first-key")
	secondID := saveGlobal("Second global", second.URL, "second-key")
	if err := a.storeAIPlan(aiPlan{ID: "free", Quota: quotaNumber(100)}, false); err != nil {
		t.Fatal(err)
	}
	config := requestJSON(t, server.Client(), "GET", base+"/config", nil, bob)
	initial := decodeResponse(t, config)
	if len(initial["global_profiles"].([]any)) != 2 || len(initial["profiles"].([]any)) != 2 {
		t.Fatalf("saved global profiles missing: %+v", initial)
	}
	selected := requestJSON(t, server.Client(), "PUT", base+"/config", map[string]string{"source": "global", "profile_id": secondID}, bob)
	if selected.StatusCode != http.StatusOK || decodeResponse(t, selected)["active_config_id"] != secondID {
		t.Fatal("could not select second global profile")
	}
	chat := requestJSON(t, server.Client(), "POST", base+"/chat", map[string]string{"prompt": "check", "profile_id": secondID, "model": "shared-model"}, bob)
	if chat.StatusCode != http.StatusOK || decodeResponse(t, chat)["answer"] != "second" {
		t.Fatal("chat did not use the selected profile endpoint and key")
	}
	badModel := requestJSON(t, server.Client(), "POST", base+"/chat", map[string]string{"prompt": "check", "profile_id": secondID, "model": "unconfigured-model"}, bob)
	if badModel.StatusCode != http.StatusBadRequest {
		t.Fatalf("unconfigured model accepted: %s", badModel.Status)
	}
	_ = decodeResponse(t, badModel)
	savePersonal := func(name, url, key string) string {
		response := requestJSON(t, server.Client(), "PUT", base+"/config", map[string]string{"source": "personal", "name": name, "url": url + "/v1", "model": "shared-model", "api_key": key}, bob)
		if response.StatusCode != http.StatusOK {
			t.Fatalf("save personal %s: %s %+v", name, response.Status, decodeResponse(t, response))
		}
		return decodeResponse(t, response)["active_config_id"].(string)
	}
	personalFirstID := savePersonal("First personal", first.URL, "first-key")
	_ = savePersonal("Second personal", second.URL, "second-key")
	personal := requestJSON(t, server.Client(), "GET", base+"/config", nil, bob)
	if items := decodeResponse(t, personal)["personal_profiles"].([]any); len(items) != 2 {
		t.Fatalf("saved personal profiles missing: %+v", items)
	}
	selected = requestJSON(t, server.Client(), "PUT", base+"/config", map[string]string{"source": "personal", "profile_id": personalFirstID}, bob)
	_ = decodeResponse(t, selected)
	chat = requestJSON(t, server.Client(), "POST", base+"/chat", map[string]string{"prompt": "check", "profile_id": personalFirstID, "model": "shared-model"}, bob)
	result := decodeResponse(t, chat)
	if chat.StatusCode != http.StatusOK || result["answer"] != "first" || result["usage"].(map[string]any)["used"] != float64(1) {
		t.Fatalf("personal profile did not use own endpoint or affected quota: %+v", result)
	}
	selected = requestJSON(t, server.Client(), "PUT", base+"/config", map[string]string{"source": "global", "profile_id": secondID}, bob)
	if selected.StatusCode != http.StatusOK {
		t.Fatalf("could not reselect global profile: %s", selected.Status)
	}
	_ = decodeResponse(t, selected)
	deleted := requestJSON(t, server.Client(), "DELETE", base+"/global/"+secondID, nil, admin)
	if deleted.StatusCode != http.StatusNoContent {
		t.Fatalf("delete global profile: %s", deleted.Status)
	}
	_ = decodeResponse(t, deleted)
	selected = requestJSON(t, server.Client(), "GET", base+"/config", nil, bob)
	if current := decodeResponse(t, selected); current["active_config_id"] != firstID || len(current["profiles"].([]any)) != 1 {
		t.Fatalf("deleted global profile remained active: %+v", current)
	}
	if err := a.storeAIConfig("global", "", aiConfig{URL: first.URL + "/v1", Model: "shared-model", APIKey: "first-key"}); err != nil {
		t.Fatal(err)
	}
	deleted = requestJSON(t, server.Client(), "DELETE", base+"/global/"+firstID, nil, admin)
	if deleted.StatusCode != http.StatusNoContent {
		t.Fatalf("delete last global profile: %s", deleted.Status)
	}
	_ = decodeResponse(t, deleted)
	if err := a.migrate(); err != nil {
		t.Fatal(err)
	}
	selected = requestJSON(t, server.Client(), "GET", base+"/config", nil, bob)
	if current := decodeResponse(t, selected); len(current["global_profiles"].([]any)) != 0 {
		t.Fatalf("deleted legacy profile was recreated: %+v", current)
	}
}

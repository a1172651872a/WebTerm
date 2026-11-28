package main

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

type aiProfile struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	aiConfig
}

type aiProfileInput struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	URL       string          `json:"url"`
	Model     string          `json:"model"`
	APIKey    string          `json:"api_key"`
	Reasoning string          `json:"reasoning_effort"`
	Source    string          `json:"source"`
	ProfileID string          `json:"profile_id"`
	Models    []aiModelConfig `json:"models"`
}

func profileOwner(scope, userID string) (string, error) {
	switch scope {
	case "global":
		return "", nil
	case "personal":
		if strings.TrimSpace(userID) == "" {
			return "", errors.New("个人 AI 配置缺少用户")
		}
		return userID, nil
	default:
		return "", fmt.Errorf("AI 配置范围无效")
	}
}

func (a *App) listAIProfiles(scope, userID string) ([]aiProfile, error) {
	owner, err := profileOwner(scope, userID)
	if err != nil {
		return nil, err
	}
	rows, err := a.db.Query("SELECT id,name,config FROM ai_profiles WHERE scope=? AND owner_id=? AND enabled=1 ORDER BY created_at,id", scope, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	profiles := []aiProfile{}
	for rows.Next() {
		var profile aiProfile
		var data []byte
		if err := rows.Scan(&profile.ID, &profile.Name, &data); err != nil {
			return nil, err
		}
		if err := a.open("ai:profile:"+profile.ID, data, &profile.aiConfig); err != nil {
			return nil, err
		}
		profile.normalizeModels()
		profiles = append(profiles, profile)
	}
	return profiles, rows.Err()
}

func (a *App) loadAIProfile(scope, userID, profileID string) (aiProfile, error) {
	owner, err := profileOwner(scope, userID)
	if err != nil {
		return aiProfile{}, err
	}
	var profile aiProfile
	var data []byte
	err = a.db.QueryRow("SELECT id,name,config FROM ai_profiles WHERE id=? AND scope=? AND owner_id=? AND enabled=1", profileID, scope, owner).Scan(&profile.ID, &profile.Name, &data)
	if err != nil {
		return aiProfile{}, err
	}
	if err := a.open("ai:profile:"+profile.ID, data, &profile.aiConfig); err != nil {
		return aiProfile{}, err
	}
	profile.normalizeModels()
	return profile, nil
}

func profileView(profile aiProfile) map[string]any {
	return map[string]any{
		"id":               profile.ID,
		"name":             profile.Name,
		"url":              profile.URL,
		"model":            profile.Model,
		"has_key":          profile.APIKey != "",
		"reasoning_effort": profile.Reasoning,
		"models":           profile.Models,
	}
}

func publicProfileView(profile aiProfile) map[string]any {
	return map[string]any{"id": profile.ID, "name": profile.Name, "model": profile.Model, "reasoning_effort": profile.Reasoning, "models": profile.Models}
}

func profilesView(profiles []aiProfile) []map[string]any {
	items := make([]map[string]any, 0, len(profiles))
	for _, profile := range profiles {
		items = append(items, profileView(profile))
	}
	return items
}

func publicProfilesView(profiles []aiProfile) []map[string]any {
	items := make([]map[string]any, 0, len(profiles))
	for _, profile := range profiles {
		items = append(items, publicProfileView(profile))
	}
	return items
}

func (a *App) selectedAIProfile(userID, source, profileID string) (aiProfile, error) {
	if profileID != "" {
		profile, err := a.loadAIProfile(source, userID, profileID)
		return profile, err
	}
	profiles, err := a.listAIProfiles(source, userID)
	if err != nil {
		return aiProfile{}, err
	}
	if len(profiles) > 0 {
		return profiles[0], nil
	}
	return aiProfile{}, sql.ErrNoRows
}

func (a *App) activeAIProfile(userID string, requestedID string) (string, aiProfile, error) {
	source, selectedID, err := a.aiPreference(userID)
	if err != nil {
		return "", aiProfile{}, err
	}
	if requestedID == "" {
		requestedID = selectedID
	}
	profile, err := a.selectedAIProfile(userID, source, requestedID)
	if errors.Is(err, sql.ErrNoRows) && selectedID != "" && requestedID == selectedID {
		profile, err = a.selectedAIProfile(userID, source, "")
	}
	return source, profile, err
}

func validateAIProfileInput(input aiProfileInput, existing aiProfile) (aiProfile, error) {
	profile := existing
	profile.Name = strings.TrimSpace(input.Name)
	if profile.Name == "" {
		if existing.Name != "" {
			profile.Name = existing.Name
		} else if input.Source == "global" {
			profile.Name = "全局配置"
		} else {
			profile.Name = "个人配置"
		}
	}
	profile.URL = strings.TrimSpace(input.URL)
	if profile.URL == "" {
		profile.URL = existing.URL
	}
	profile.Model = strings.TrimSpace(input.Model)
	if profile.Model == "" {
		profile.Model = existing.Model
	}
	if strings.TrimSpace(input.Reasoning) != "" {
		profile.Reasoning = strings.TrimSpace(input.Reasoning)
	}
	if input.APIKey != "" {
		profile.APIKey = input.APIKey
	}
	if input.Models != nil {
		profile.Models = input.Models
	} else if input.Model != "" {
		profile.Models = []aiModelConfig{{ID: profile.Model, Reasoning: profile.Reasoning}}
	}
	profile.normalizeModels()
	if err := validateAIModels(&profile, input.Source); err != nil {
		return aiProfile{}, err
	}
	if len(profile.Name) > 80 || profile.Name == "" || len(profile.Model) == 0 || len(profile.Model) > 200 || strings.ContainsAny(profile.Name+profile.Model+profile.Reasoning, "\r\n\x00") {
		return aiProfile{}, fmt.Errorf("配置名称和模型名称无效")
	}
	if _, _, err := aiEndpoint(profile.URL); err != nil {
		return aiProfile{}, err
	}
	return profile, nil
}

func (a *App) saveAIProfile(scope, userID string, input aiProfileInput) (aiProfile, error) {
	owner, err := profileOwner(scope, userID)
	if err != nil {
		return aiProfile{}, err
	}
	input.Source = scope
	var existing aiProfile
	if input.ID != "" {
		existing, err = a.loadAIProfile(scope, userID, input.ID)
		if err != nil {
			return aiProfile{}, err
		}
	} else if strings.TrimSpace(input.Name) == "" {
		// Preserve the old PUT behavior: an unnamed update edits the current
		// profile instead of creating an unexpected duplicate.
		_, selectedID, prefErr := a.aiPreference(userID)
		if prefErr == nil && selectedID != "" {
			existing, _ = a.loadAIProfile(scope, userID, selectedID)
		}
		if existing.ID == "" {
			profiles, listErr := a.listAIProfiles(scope, userID)
			if listErr != nil {
				return aiProfile{}, listErr
			}
			if len(profiles) > 0 {
				existing = profiles[0]
			}
		}
	}
	profile, err := validateAIProfileInput(input, existing)
	if err != nil {
		return aiProfile{}, err
	}
	if profile.ID == "" {
		profile.ID = uuid.NewString()
		data, err := a.seal("ai:profile:"+profile.ID, profile.aiConfig)
		if err != nil {
			return aiProfile{}, err
		}
		_, err = a.db.Exec("INSERT INTO ai_profiles(id,scope,owner_id,name,config,enabled,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?)", profile.ID, scope, owner, profile.Name, data, 1, time.Now().Unix(), time.Now().Unix())
		if err != nil {
			return aiProfile{}, err
		}
		return profile, nil
	}
	data, err := a.seal("ai:profile:"+profile.ID, profile.aiConfig)
	if err != nil {
		return aiProfile{}, err
	}
	tx, err := a.db.Begin()
	if err != nil {
		return aiProfile{}, err
	}
	defer tx.Rollback()
	result, err := tx.Exec("UPDATE ai_profiles SET name=?,config=?,updated_at=? WHERE id=? AND scope=? AND owner_id=?", profile.Name, data, time.Now().Unix(), profile.ID, scope, owner)
	if err != nil {
		return aiProfile{}, err
	}
	if count, _ := result.RowsAffected(); count == 0 {
		return aiProfile{}, sql.ErrNoRows
	}
	for _, old := range existing.Models {
		kept := false
		for _, m := range profile.Models {
			if old.ID == m.ID {
				kept = true
			}
		}
		if !kept {
			if _, err = tx.Exec("DELETE FROM ai_plan_models WHERE profile_id=? AND model_id=?", profile.ID, old.ID); err != nil {
				return aiProfile{}, err
			}
		}
	}
	if err = tx.Commit(); err != nil {
		return aiProfile{}, err
	}
	return profile, nil
}

func (a *App) deleteAIProfile(scope, userID, profileID string) error {
	owner, err := profileOwner(scope, userID)
	if err != nil {
		return err
	}
	result, err := a.db.Exec("DELETE FROM ai_profiles WHERE id=? AND scope=? AND owner_id=?", profileID, scope, owner)
	if err != nil {
		return err
	}
	if count, _ := result.RowsAffected(); count == 0 {
		return sql.ErrNoRows
	}
	if source, selectedID, prefErr := a.aiPreference(userID); prefErr == nil && source == scope && selectedID == profileID {
		_ = a.setAIPreference(userID, source, "")
	}
	return nil
}

func (a *App) migrateLegacyAIProfiles() error {
	var migrated int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM settings WHERE key='ai_profiles_migrated'").Scan(&migrated); err != nil {
		return err
	}
	if migrated > 0 {
		return nil
	}
	var count int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM ai_profiles WHERE scope='global'").Scan(&count); err != nil {
		return err
	}
	if count == 0 {
		var data []byte
		if err := a.db.QueryRow("SELECT value FROM settings WHERE key='ai_global'").Scan(&data); err == nil {
			var config aiConfig
			if a.open("ai:global", data, &config) == nil && config.URL != "" && config.Model != "" {
				profile := aiProfile{ID: uuid.NewString(), Name: "默认全局配置", aiConfig: config}
				encrypted, sealErr := a.seal("ai:profile:"+profile.ID, profile.aiConfig)
				if sealErr != nil {
					return sealErr
				}
				if _, err := a.db.Exec("INSERT INTO ai_profiles(id,scope,owner_id,name,config,enabled,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?)", profile.ID, "global", "", profile.Name, encrypted, 1, time.Now().Unix(), time.Now().Unix()); err != nil {
					return err
				}
			}
		}
	}
	rows, err := a.db.Query("SELECT user_id,config FROM user_ai_configs")
	if err != nil {
		return err
	}
	type legacyPersonal struct {
		userID string
		data   []byte
	}
	legacyItems := []legacyPersonal{}
	for rows.Next() {
		var item legacyPersonal
		if err := rows.Scan(&item.userID, &item.data); err != nil {
			_ = rows.Close()
			return err
		}
		legacyItems = append(legacyItems, item)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, item := range legacyItems {
		userID, data := item.userID, item.data
		var exists int
		if err := a.db.QueryRow("SELECT COUNT(*) FROM ai_profiles WHERE scope='personal' AND owner_id=?", userID).Scan(&exists); err != nil {
			return err
		}
		if exists > 0 {
			continue
		}
		var config aiConfig
		if a.open("ai:user:"+userID, data, &config) != nil || config.URL == "" || config.Model == "" {
			continue
		}
		profile := aiProfile{ID: uuid.NewString(), Name: "默认个人配置", aiConfig: config}
		encrypted, sealErr := a.seal("ai:profile:"+profile.ID, profile.aiConfig)
		if sealErr != nil {
			return sealErr
		}
		if _, err := a.db.Exec("INSERT INTO ai_profiles(id,scope,owner_id,name,config,enabled,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?)", profile.ID, "personal", userID, profile.Name, encrypted, 1, time.Now().Unix(), time.Now().Unix()); err != nil {
			return err
		}
	}
	_, err = a.db.Exec("INSERT OR IGNORE INTO settings(key,value) VALUES('ai_profiles_migrated',?)", []byte("1"))
	return err
}

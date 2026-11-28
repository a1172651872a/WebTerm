package main

import "database/sql"

// Authorize model IDs independently of any particular API configuration.
// Deleting or replacing one endpoint must not remove the user's model grant.
func (a *App) migrateAIModelAuthorization() error {
	var count int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM settings WHERE key='ai_model_ids_migrated'").Scan(&count); err != nil {
		return err
	}
	if count != 0 {
		return nil
	}
	profiles, err := a.listAIProfiles("global", "")
	if err != nil {
		return err
	}
	tx, err := a.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec("INSERT OR IGNORE INTO ai_plan_model_ids(plan_id,model_id) SELECT plan_id,model_id FROM ai_plan_models"); err != nil {
		return err
	}
	for _, id := range []string{"free", "member"} {
		var restricted int
		if err = tx.QueryRow("SELECT restrict_models FROM ai_plans WHERE id=?", id).Scan(&restricted); err != nil {
			return err
		}
		if restricted == 0 {
			for _, p := range profiles {
				for _, m := range p.Models {
					if _, err = tx.Exec("INSERT OR IGNORE INTO ai_plan_model_ids(plan_id,model_id) VALUES(?,?)", id, m.ID); err != nil {
						return err
					}
				}
			}
		}
	}
	if _, err = tx.Exec("UPDATE ai_plans SET restrict_models=1 WHERE id IN ('free','member')"); err != nil {
		return err
	}
	if _, err = tx.Exec("INSERT INTO settings(key,value) VALUES('ai_model_ids_migrated','1')"); err != nil {
		return err
	}
	return tx.Commit()
}

func (a *App) aiPlanModelRefs(planID string) ([]aiModelRef, error) {
	rows, err := a.db.Query("SELECT model_id FROM ai_plan_model_ids WHERE plan_id=?", planID)
	if err != nil {
		return nil, err
	}
	ids := map[string]bool{}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids[id] = true
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	profiles, err := a.listAIProfiles("global", "")
	if err != nil {
		return nil, err
	}
	refs := []aiModelRef{}
	for _, p := range profiles {
		for _, m := range p.Models {
			if ids[m.ID] {
				refs = append(refs, aiModelRef{p.ID, m.ID})
			}
		}
	}
	return refs, nil
}

func storeAIModelIDs(tx *sql.Tx, planID string, refs []aiModelRef) error {
	if _, err := tx.Exec("DELETE FROM ai_plan_model_ids WHERE plan_id=?", planID); err != nil {
		return err
	}
	for _, ref := range refs {
		if _, err := tx.Exec("INSERT OR IGNORE INTO ai_plan_model_ids(plan_id,model_id) VALUES(?,?)", planID, ref.ModelID); err != nil {
			return err
		}
	}
	return nil
}

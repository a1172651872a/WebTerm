package main

import (
	"database/sql"
	"net/http"
)

func (a *App) newRecoveryCodes(userID string) ([]string, error) {
	tx, err := a.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	codes, err := writeRecoveryCodes(tx, userID)
	if err != nil {
		return nil, err
	}
	return codes, tx.Commit()
}

func writeRecoveryCodes(tx *sql.Tx, userID string) ([]string, error) {
	if _, err := tx.Exec("DELETE FROM totp_recovery WHERE user_id=?", userID); err != nil {
		return nil, err
	}
	codes := []string{}
	for n := 0; n < 10; n++ {
		value := randomToken(12)
		if _, err := tx.Exec("INSERT INTO totp_recovery(user_id,code_hash) VALUES(?,?)", userID, tokenHash(value)); err != nil {
			return nil, err
		}
		codes = append(codes, value)
	}
	return codes, nil
}
func (a *App) consumeRecovery(userID, value string) bool {
	if len(value) < 12 || len(value) > 40 {
		return false
	}
	res, err := a.db.Exec("DELETE FROM totp_recovery WHERE user_id=? AND code_hash=? AND EXISTS(SELECT 1 FROM users WHERE id=? AND totp_enabled=1)", userID, tokenHash(value), userID)
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	return n == 1
}
func (a *App) recoveryCodes(w http.ResponseWriter, r *http.Request, u user) {
	var in struct {
		Password string `json:"password"`
		Code     string `json:"code"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	var hash string
	if a.db.QueryRow("SELECT password_hash FROM users WHERE id=?", u.ID).Scan(&hash) != nil || !verifyPassword(in.Password, hash) || !a.consumeTOTP(u.ID, in.Code) {
		apiError(w, 403, "TOTP_INVALID", "密码或验证码错误")
		return
	}
	codes, err := a.newRecoveryCodes(u.ID)
	if err != nil {
		apiError(w, 500, "DB_ERROR", err.Error())
		return
	}
	a.auditUser(u, "", "auth.recovery.rotate", "", true)
	jsonOut(w, 200, map[string]any{"recovery_codes": codes})
}

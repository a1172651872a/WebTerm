package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

func totpCode(secret string, counter int64) string {
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(secret)
	if err != nil {
		return ""
	}
	var raw [8]byte
	binary.BigEndian.PutUint64(raw[:], uint64(counter))
	h := hmac.New(sha1.New, key)
	_, _ = h.Write(raw[:])
	sum := h.Sum(nil)
	offset := sum[len(sum)-1] & 15
	value := binary.BigEndian.Uint32(sum[offset:offset+4]) & 0x7fffffff
	return fmt.Sprintf("%06d", value%1000000)
}
func totpCounter(secret, code string, at time.Time) int64 {
	if len(code) != 6 {
		return 0
	}
	if _, err := strconv.Atoi(code); err != nil {
		return 0
	}
	current := at.Unix() / 30
	for _, delta := range []int64{0, -1, 1} {
		if subtleEqual([]byte(totpCode(secret, current+delta)), []byte(code)) {
			return current + delta
		}
	}
	return 0
}
func (a *App) consumeTOTP(userID, code string) bool {
	var encrypted []byte
	var last int64
	if a.db.QueryRow("SELECT totp_secret,totp_last_counter FROM users WHERE id=? AND totp_enabled=1", userID).Scan(&encrypted, &last) != nil {
		return false
	}
	var secret string
	if a.open("totp:"+userID, encrypted, &secret) != nil {
		return false
	}
	counter := totpCounter(secret, code, time.Now())
	if counter == 0 || counter <= last {
		return false
	}
	result, err := a.db.Exec("UPDATE users SET totp_last_counter=? WHERE id=? AND totp_last_counter<?", counter, userID, counter)
	if err != nil {
		return false
	}
	n, _ := result.RowsAffected()
	return n == 1
}
func (a *App) setupTOTP(w http.ResponseWriter, r *http.Request, u user) {
	var input struct {
		Password string `json:"password"`
	}
	if !decodeBody(w, r, &input) {
		return
	}
	var hash string
	var enabled bool
	if a.db.QueryRow("SELECT password_hash,totp_enabled FROM users WHERE id=?", u.ID).Scan(&hash, &enabled) != nil || !verifyPassword(input.Password, hash) {
		apiError(w, 403, "PASSWORD_INCORRECT", "当前密码错误")
		return
	}
	if enabled {
		apiError(w, 409, "TOTP_ENABLED", "已启用两步验证，请先停用")
		return
	}
	key := make([]byte, 20)
	if _, err := rand.Read(key); err != nil {
		apiError(w, 500, "TOTP_FAILED", err.Error())
		return
	}
	secret := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(key)
	encrypted, err := a.seal("totp:"+u.ID, secret)
	if err == nil {
		_, err = a.db.Exec("UPDATE users SET totp_secret=?,totp_last_counter=0 WHERE id=? AND totp_enabled=0", encrypted, u.ID)
	}
	if err != nil {
		apiError(w, 500, "DB_ERROR", err.Error())
		return
	}
	link := url.URL{Scheme: "otpauth", Host: "totp", Path: "/WebTerm:" + u.Username}
	query := url.Values{"secret": {secret}, "issuer": {"WebTerm"}, "algorithm": {"SHA1"}, "digits": {"6"}, "period": {"30"}}
	link.RawQuery = query.Encode()
	jsonOut(w, 200, map[string]any{"secret": secret, "uri": link.String(), "message": "在认证器中添加密钥，然后输入六位验证码完成绑定"})
}
func (a *App) enableTOTP(w http.ResponseWriter, r *http.Request, u user) {
	var input struct {
		Code string `json:"code"`
	}
	if !decodeBody(w, r, &input) {
		return
	}
	var encrypted []byte
	var enabled bool
	if a.db.QueryRow("SELECT totp_secret,totp_enabled FROM users WHERE id=?", u.ID).Scan(&encrypted, &enabled) != nil || enabled {
		apiError(w, 409, "TOTP_SETUP_REQUIRED", "请先获取绑定密钥")
		return
	}
	var secret string
	if a.open("totp:"+u.ID, encrypted, &secret) != nil {
		apiError(w, 409, "TOTP_SETUP_REQUIRED", "请先获取绑定密钥")
		return
	}
	counter := totpCounter(secret, strings.TrimSpace(input.Code), time.Now())
	if counter == 0 {
		apiError(w, 400, "TOTP_INVALID", "验证码无效，请检查认证器和系统时间")
		return
	}
	tx, err := a.db.Begin()
	if err != nil {
		apiError(w, 500, "DB_ERROR", err.Error())
		return
	}
	defer tx.Rollback()
	res, err := tx.Exec("UPDATE users SET totp_enabled=1,totp_last_counter=? WHERE id=? AND totp_secret=? AND totp_enabled=0", counter, u.ID, encrypted)
	if err != nil {
		apiError(w, 500, "DB_ERROR", err.Error())
		return
	}
	if n, _ := res.RowsAffected(); n != 1 {
		apiError(w, 409, "TOTP_SETUP_CHANGED", "绑定密钥已变更，请重新获取密钥")
		return
	}
	codes, err := writeRecoveryCodes(tx, u.ID)
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		apiError(w, 500, "DB_ERROR", err.Error())
		return
	}
	a.auditUser(u, "", "auth.totp.enable", "", true)
	jsonOut(w, 200, map[string]any{"enabled": true, "recovery_codes": codes})
}
func (a *App) disableTOTP(w http.ResponseWriter, r *http.Request, u user) {
	var input struct {
		Password string `json:"password"`
		Code     string `json:"code"`
	}
	if !decodeBody(w, r, &input) {
		return
	}
	var hash string
	if a.db.QueryRow("SELECT password_hash FROM users WHERE id=?", u.ID).Scan(&hash) != nil || !verifyPassword(input.Password, hash) || !a.consumeTOTP(u.ID, input.Code) {
		apiError(w, 403, "TOTP_INVALID", "密码或验证码错误")
		return
	}
	_, err := a.db.Exec("UPDATE users SET totp_enabled=0,totp_secret=NULL,totp_last_counter=0 WHERE id=?", u.ID)
	if err != nil {
		apiError(w, 500, "DB_ERROR", err.Error())
		return
	}
	a.auditUser(u, "", "auth.totp.disable", "", true)
	_, _ = a.db.Exec("DELETE FROM totp_recovery WHERE user_id=?", u.ID)
	jsonOut(w, 200, map[string]any{"enabled": false})
}

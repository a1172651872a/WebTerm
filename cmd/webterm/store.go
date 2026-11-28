package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/argon2"
)

const schema = `
CREATE TABLE IF NOT EXISTS users (id TEXT PRIMARY KEY, username TEXT NOT NULL UNIQUE, password_hash TEXT NOT NULL, failed_attempts INTEGER NOT NULL DEFAULT 0, locked_until INTEGER NOT NULL DEFAULT 0, role TEXT NOT NULL DEFAULT 'user', plan_id TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS sessions (token_hash TEXT PRIMARY KEY, user_id TEXT NOT NULL, expires_at INTEGER NOT NULL, FOREIGN KEY(user_id) REFERENCES users(id));
CREATE TABLE IF NOT EXISTS terminal_sessions (id TEXT PRIMARY KEY, host_id TEXT NOT NULL, user_id TEXT NOT NULL, persistent INTEGER NOT NULL, host_identity TEXT NOT NULL, created_at INTEGER NOT NULL, ended INTEGER NOT NULL DEFAULT 0, end_reason TEXT NOT NULL DEFAULT '', FOREIGN KEY(user_id) REFERENCES users(id));
CREATE TABLE IF NOT EXISTS hosts (id TEXT PRIMARY KEY, name TEXT NOT NULL, address TEXT NOT NULL, port INTEGER NOT NULL, username TEXT NOT NULL, auth_type TEXT NOT NULL, secret BLOB NOT NULL, fingerprint TEXT NOT NULL DEFAULT '', group_name TEXT NOT NULL DEFAULT '', notes TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL, owner_id TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS settings (key TEXT PRIMARY KEY, value BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS announcement_dismissals (user_id TEXT PRIMARY KEY, dismissed_on TEXT NOT NULL, FOREIGN KEY(user_id) REFERENCES users(id) ON DELETE CASCADE);
CREATE TABLE IF NOT EXISTS audit (id TEXT PRIMARY KEY, at INTEGER NOT NULL, user_id TEXT NOT NULL, host_id TEXT NOT NULL, action TEXT NOT NULL, detail TEXT NOT NULL, success INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS user_ai_configs (user_id TEXT PRIMARY KEY, config BLOB NOT NULL, updated_at INTEGER NOT NULL, FOREIGN KEY(user_id) REFERENCES users(id) ON DELETE CASCADE);
CREATE TABLE IF NOT EXISTS ai_profiles (id TEXT PRIMARY KEY, scope TEXT NOT NULL, owner_id TEXT NOT NULL DEFAULT '', name TEXT NOT NULL, config BLOB NOT NULL, enabled INTEGER NOT NULL DEFAULT 1, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL);
CREATE UNIQUE INDEX IF NOT EXISTS ai_profiles_owner_name ON ai_profiles(scope,owner_id,name);
CREATE TABLE IF NOT EXISTS ai_plans (id TEXT PRIMARY KEY, name TEXT NOT NULL, quota INTEGER NOT NULL, enabled INTEGER NOT NULL DEFAULT 1, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS ai_usage (user_id TEXT NOT NULL, period TEXT NOT NULL, used INTEGER NOT NULL DEFAULT 0, PRIMARY KEY(user_id, period), FOREIGN KEY(user_id) REFERENCES users(id) ON DELETE CASCADE);
CREATE TABLE IF NOT EXISTS ai_model_usage (user_id TEXT NOT NULL, profile_id TEXT NOT NULL, model_id TEXT NOT NULL, period TEXT NOT NULL, used INTEGER NOT NULL DEFAULT 0, PRIMARY KEY(user_id,profile_id,model_id,period), FOREIGN KEY(user_id) REFERENCES users(id) ON DELETE CASCADE);
CREATE TABLE IF NOT EXISTS ai_tier_usage (user_id TEXT NOT NULL, plan_id TEXT NOT NULL, period TEXT NOT NULL, used INTEGER NOT NULL DEFAULT 0, PRIMARY KEY(user_id,plan_id,period), FOREIGN KEY(user_id) REFERENCES users(id) ON DELETE CASCADE);
CREATE TABLE IF NOT EXISTS ai_plan_models (plan_id TEXT NOT NULL, profile_id TEXT NOT NULL, model_id TEXT NOT NULL, PRIMARY KEY(plan_id,profile_id,model_id), FOREIGN KEY(plan_id) REFERENCES ai_plans(id) ON DELETE CASCADE, FOREIGN KEY(profile_id) REFERENCES ai_profiles(id) ON DELETE CASCADE);
CREATE TABLE IF NOT EXISTS ai_plan_model_ids (plan_id TEXT NOT NULL, model_id TEXT NOT NULL, PRIMARY KEY(plan_id,model_id), FOREIGN KEY(plan_id) REFERENCES ai_plans(id) ON DELETE CASCADE);
CREATE TABLE IF NOT EXISTS ai_preferences (user_id TEXT PRIMARY KEY, source TEXT NOT NULL DEFAULT 'global', FOREIGN KEY(user_id) REFERENCES users(id) ON DELETE CASCADE);
CREATE TABLE IF NOT EXISTS ai_redemption_codes (id TEXT PRIMARY KEY, code_hash TEXT NOT NULL UNIQUE, code_hint TEXT NOT NULL, plan_id TEXT NOT NULL, duration TEXT NOT NULL, created_at INTEGER NOT NULL, created_by TEXT NOT NULL, redeemed_at INTEGER NOT NULL DEFAULT 0, redeemed_by TEXT NOT NULL DEFAULT '', revoked_at INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS ai_redemption_codes_created ON ai_redemption_codes(created_at DESC,id);
CREATE TABLE IF NOT EXISTS ai_redemption_attempts (user_id TEXT PRIMARY KEY, window_start INTEGER NOT NULL, attempts INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS ai_usage_redemption_codes (id TEXT PRIMARY KEY, code_hash TEXT NOT NULL UNIQUE, code_hint TEXT NOT NULL, uses INTEGER NOT NULL, validity_days INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL, created_by TEXT NOT NULL, redeemed_at INTEGER NOT NULL DEFAULT 0, redeemed_by TEXT NOT NULL DEFAULT '', revoked_at INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS ai_usage_redemption_codes_created ON ai_usage_redemption_codes(created_at DESC,id);
CREATE TABLE IF NOT EXISTS ai_usage_grants (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, code_id TEXT NOT NULL UNIQUE, total INTEGER NOT NULL, remaining INTEGER NOT NULL, created_at INTEGER NOT NULL, expires_at INTEGER NOT NULL DEFAULT 0, FOREIGN KEY(user_id) REFERENCES users(id) ON DELETE CASCADE, FOREIGN KEY(code_id) REFERENCES ai_usage_redemption_codes(id) ON DELETE RESTRICT);
CREATE INDEX IF NOT EXISTS ai_usage_grants_active ON ai_usage_grants(user_id,expires_at,remaining);
CREATE TABLE IF NOT EXISTS snippets (id TEXT PRIMARY KEY, scope TEXT NOT NULL, owner_id TEXT NOT NULL DEFAULT '', name TEXT NOT NULL, command TEXT NOT NULL, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL);
CREATE UNIQUE INDEX IF NOT EXISTS snippets_owner_name ON snippets(scope,owner_id,name);
CREATE INDEX IF NOT EXISTS audit_at ON audit(at DESC);
`

func (a *App) migrate() error {
	unlock, err := databaseStartupLock(a.db)
	if err != nil {
		return err
	}
	defer unlock()
	return a.migrateSchema()
}

func (a *App) migrateSchema() error {
	if _, err := a.db.Exec(schema); err != nil {
		return err
	}
	if err := a.migrateAIModelUsage(); err != nil {
		return err
	}
	// terminal_sessions was introduced while the preview data directory could
	// already contain an earlier version of the table. CREATE TABLE IF NOT
	// EXISTS does not add newly introduced columns, so migrate it explicitly.
	var terminalReasonColumn int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM pragma_table_info('terminal_sessions') WHERE name='end_reason'").Scan(&terminalReasonColumn); err != nil {
		return err
	}
	if terminalReasonColumn == 0 {
		if _, err := a.db.Exec("ALTER TABLE terminal_sessions ADD COLUMN end_reason TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
	}
	// Older installations predate roles and plans. SQLite cannot add a column
	// with a foreign-key default, so keep these small migrations explicit.
	for _, column := range []struct{ name, definition string }{
		{"role", "TEXT NOT NULL DEFAULT 'user'"},
		{"plan_id", "TEXT NOT NULL DEFAULT ''"},
	} {
		var count int
		if err := a.db.QueryRow("SELECT COUNT(*) FROM pragma_table_info('users') WHERE name=?", column.name).Scan(&count); err != nil {
			return err
		}
		if count == 0 {
			if _, err := a.db.Exec("ALTER TABLE users ADD COLUMN " + column.name + " " + column.definition); err != nil {
				return err
			}
		}
	}
	var ownerColumn int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM pragma_table_info('hosts') WHERE name='owner_id'").Scan(&ownerColumn); err != nil {
		return err
	}
	if ownerColumn == 0 {
		if _, err := a.db.Exec("ALTER TABLE hosts ADD COLUMN owner_id TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
	}
	if _, err := a.db.Exec("UPDATE hosts SET owner_id=(SELECT id FROM users WHERE username='admin') WHERE owner_id='' AND EXISTS(SELECT 1 FROM users WHERE username='admin')"); err != nil {
		return err
	}
	if _, err := a.db.Exec("UPDATE users SET role='admin' WHERE username='admin' AND (role='' OR role='user')"); err != nil {
		return err
	}
	var preferenceColumn int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM pragma_table_info('ai_preferences') WHERE name='config_id'").Scan(&preferenceColumn); err != nil {
		return err
	}
	if preferenceColumn == 0 {
		if _, err := a.db.Exec("ALTER TABLE ai_preferences ADD COLUMN config_id TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
	}
	if err := a.migrateLegacyAIProfiles(); err != nil {
		return err
	}
	if _, err := a.db.Exec("INSERT OR IGNORE INTO ai_plans(id,name,quota,enabled,created_at,updated_at) VALUES('free','免费档位',100,1,?,?)", time.Now().Unix(), time.Now().Unix()); err != nil {
		return err
	}
	if _, err := a.db.Exec("UPDATE users SET plan_id='free' WHERE plan_id='' AND role!='admin'"); err != nil {
		return err
	}
	var usageMigrated int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM settings WHERE key='ai_tier_usage_migrated'").Scan(&usageMigrated); err != nil {
		return err
	}
	if usageMigrated == 0 {
		tx, err := a.db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err = tx.Exec("INSERT OR IGNORE INTO ai_tier_usage(user_id,plan_id,period,used) SELECT v.user_id,u.plan_id,v.period,v.used FROM ai_usage v JOIN users u ON u.id=v.user_id WHERE u.role!='admin'"); err != nil {
			return err
		}
		if _, err = tx.Exec("INSERT OR IGNORE INTO settings(key,value) VALUES('ai_tier_usage_migrated','1')"); err != nil {
			return err
		}
		if err = tx.Commit(); err != nil {
			return err
		}
	}
	if err := a.migrateGlobalAIQuotaPolicy(); err != nil {
		return err
	}
	if err := a.migrateAIModelAuthorization(); err != nil {
		return err
	}
	if err := a.migrateAIMembershipLevels(); err != nil {
		return err
	}
	if err := a.migrateOperations(); err != nil {
		return err
	}
	_, err := a.db.Exec("UPDATE users SET plan_id='' WHERE role='admin'")
	return err
}

func hashPassword(password string) string {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		panic(err)
	}
	hash := argon2.IDKey([]byte(password), salt, 3, 64*1024, 4, 32)
	return hex.EncodeToString(salt) + ":" + hex.EncodeToString(hash)
}

func verifyPassword(password, encoded string) bool {
	parts := strings.Split(encoded, ":")
	if len(parts) != 2 {
		return false
	}
	salt, err1 := hex.DecodeString(parts[0])
	expected, err2 := hex.DecodeString(parts[1])
	if err1 != nil || err2 != nil || len(salt) != 16 || len(expected) != 32 {
		return false
	}
	actual := argon2.IDKey([]byte(password), salt, 3, 64*1024, 4, 32)
	return subtleEqual(actual, expected)
}

func subtleEqual(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	var diff byte
	for i := range a {
		diff |= a[i] ^ b[i]
	}
	return diff == 0
}

func (a *App) initAdmin(dataDir string) error {
	unlock, err := databaseStartupLock(a.db)
	if err != nil {
		return err
	}
	defer unlock()
	return a.initAdminLocked(dataDir)
}

func (a *App) initAdminLocked(dataDir string) error {
	var count int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM users").Scan(&count); err != nil {
		return err
	}
	if count != 0 {
		return nil
	}
	password := os.Getenv("WEBTERM_ADMIN_PASSWORD")
	if password == "" {
		if encoded := os.Getenv("WEBTERM_ADMIN_PASSWORD_B64"); encoded != "" {
			decoded, err := base64.StdEncoding.DecodeString(encoded)
			if err != nil {
				return fmt.Errorf("WEBTERM_ADMIN_PASSWORD_B64 is invalid: %w", err)
			}
			password = string(decoded)
		}
	}
	customPassword := password != ""
	if customPassword {
		if len(password) < 10 {
			return fmt.Errorf("WEBTERM_ADMIN_PASSWORD must be at least 10 characters")
		}
		// A custom password is supplied out of band by the installer. Do not
		// write another copy of it to the data directory.
		_ = os.Remove(filepath.Join(dataDir, "initial-password"))
	} else {
		password = randomToken(18)
		path := filepath.Join(dataDir, "initial-password")
		if err := os.WriteFile(path, []byte(password+"\n"), 0600); err != nil {
			return err
		}
	}
	_, err := a.db.Exec("INSERT INTO users(id, username, password_hash, role, plan_id) VALUES(?,?,?,?,?)", uuid.NewString(), "admin", hashPassword(password), "admin", "")
	if err != nil {
		if !customPassword {
			_ = os.Remove(filepath.Join(dataDir, "initial-password"))
		}
		return err
	}
	if customPassword {
		log.Printf("Initial admin password was supplied by the installer environment")
	} else {
		log.Printf("Initial admin password written to %s (remove after first login)", filepath.Join(dataDir, "initial-password"))
	}
	return nil
}

func (a *App) seal(id string, value any) ([]byte, error) {
	plain, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(a.key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	return append(nonce, gcm.Seal(nil, nonce, plain, []byte(id))...), nil
}

func (a *App) open(id string, encrypted []byte, dst any) error {
	block, err := aes.NewCipher(a.key)
	if err != nil {
		return err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}
	if len(encrypted) < gcm.NonceSize() {
		return errors.New("invalid encrypted value")
	}
	plain, err := gcm.Open(nil, encrypted[:gcm.NonceSize()], encrypted[gcm.NonceSize():], []byte(id))
	if err != nil {
		return err
	}
	return json.Unmarshal(plain, dst)
}

func tokenHash(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

func (a *App) audit(userID, hostID, action, detail string, success bool) {
	ok := 0
	if success {
		ok = 1
	}
	if err := a.appendAudit(userID, hostID, action, detail, "", ok == 1); err != nil {
		log.Printf("audit write failed: %v", err)
	}
	if strings.Contains(action, "danger") || action == "command.confirm" {
		a.dangerousOperationAlert(hostID, action, detail)
	}
}

func (a *App) listAudit(w http.ResponseWriter, r *http.Request, _ user) {
	a.listOperationalAudit(w, r, user{})
}

func dbError(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("not found")
	}
	return err
}

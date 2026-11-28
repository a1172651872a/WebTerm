package main

import (
	"encoding/json"
	"fmt"
	"time"
)

const operationsSchema = `
CREATE TABLE IF NOT EXISTS totp_recovery (user_id TEXT NOT NULL, code_hash TEXT NOT NULL, PRIMARY KEY(user_id,code_hash), FOREIGN KEY(user_id) REFERENCES users(id) ON DELETE CASCADE);
CREATE TABLE IF NOT EXISTS metric_history (host_id TEXT NOT NULL, at INTEGER NOT NULL, step INTEGER NOT NULL, count INTEGER NOT NULL, cpu_sum REAL NOT NULL, cpu_min REAL NOT NULL, cpu_max REAL NOT NULL, memory_sum REAL NOT NULL, disk_sum REAL NOT NULL, rx_sum REAL NOT NULL, tx_sum REAL NOT NULL, payload BLOB NOT NULL, PRIMARY KEY(host_id,step,at));
CREATE TABLE IF NOT EXISTS recordings (id TEXT PRIMARY KEY, session_id TEXT NOT NULL, host_id TEXT NOT NULL, user_id TEXT NOT NULL, started_at INTEGER NOT NULL, ended_at INTEGER NOT NULL DEFAULT 0, bytes INTEGER NOT NULL DEFAULT 0, status TEXT NOT NULL DEFAULT 'recording', error TEXT NOT NULL DEFAULT '');
CREATE INDEX IF NOT EXISTS recordings_user_at ON recordings(user_id,started_at DESC);
CREATE TABLE IF NOT EXISTS roles (id TEXT PRIMARY KEY, name TEXT NOT NULL UNIQUE, description TEXT NOT NULL DEFAULT '', permissions TEXT NOT NULL, builtin INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS host_acl (host_id TEXT NOT NULL, user_id TEXT NOT NULL, permissions TEXT NOT NULL, created_at INTEGER NOT NULL, PRIMARY KEY(host_id,user_id), FOREIGN KEY(host_id) REFERENCES hosts(id) ON DELETE CASCADE, FOREIGN KEY(user_id) REFERENCES users(id) ON DELETE CASCADE);
CREATE TABLE IF NOT EXISTS dangerous_rules (id TEXT PRIMARY KEY, pattern TEXT NOT NULL, description TEXT NOT NULL, severity TEXT NOT NULL, enabled INTEGER NOT NULL DEFAULT 1);
CREATE TABLE IF NOT EXISTS command_confirmations (token_hash TEXT PRIMARY KEY, user_id TEXT NOT NULL, host_id TEXT NOT NULL, command_hash TEXT NOT NULL, expires_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS ai_task_checkpoints (token_hash TEXT PRIMARY KEY, user_id TEXT NOT NULL, host_id TEXT NOT NULL, host_identity TEXT NOT NULL, expires_at INTEGER NOT NULL, payload BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS cluster_events (seq INTEGER PRIMARY KEY AUTOINCREMENT, at INTEGER NOT NULL, type TEXT NOT NULL, user_id TEXT NOT NULL, host_id TEXT NOT NULL, origin TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS cluster_events_at ON cluster_events(at);
CREATE TABLE IF NOT EXISTS command_history (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, host_id TEXT NOT NULL, command TEXT NOT NULL, at INTEGER NOT NULL, exit_code INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS command_history_user_at ON command_history(user_id,at DESC);
CREATE TABLE IF NOT EXISTS audit_chain (seq INTEGER PRIMARY KEY AUTOINCREMENT, id TEXT NOT NULL UNIQUE, at INTEGER NOT NULL, user_id TEXT NOT NULL, host_id TEXT NOT NULL, action TEXT NOT NULL, detail TEXT NOT NULL, success INTEGER NOT NULL, ip TEXT NOT NULL DEFAULT '', prev_hash TEXT NOT NULL, hash TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS tunnels (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, host_id TEXT NOT NULL, kind TEXT NOT NULL, listen_address TEXT NOT NULL, target_address TEXT NOT NULL, created_at INTEGER NOT NULL, status TEXT NOT NULL DEFAULT 'stopped');
CREATE TABLE IF NOT EXISTS credentials (id TEXT PRIMARY KEY, owner_id TEXT NOT NULL, name TEXT NOT NULL, username TEXT NOT NULL, auth_type TEXT NOT NULL, secret BLOB NOT NULL, created_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS alert_rules (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, host_id TEXT NOT NULL DEFAULT '', name TEXT NOT NULL, metric TEXT NOT NULL, threshold REAL NOT NULL, cooldown INTEGER NOT NULL DEFAULT 300, enabled INTEGER NOT NULL DEFAULT 1, channel_id TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS alert_channels (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, name TEXT NOT NULL, kind TEXT NOT NULL, config BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS alert_events (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, rule_id TEXT NOT NULL, host_id TEXT NOT NULL, at INTEGER NOT NULL, value REAL NOT NULL, message TEXT NOT NULL, delivered INTEGER NOT NULL DEFAULT 0, error TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS alert_state (rule_id TEXT NOT NULL, host_id TEXT NOT NULL, since INTEGER NOT NULL DEFAULT 0, last_sent INTEGER NOT NULL DEFAULT 0, active INTEGER NOT NULL DEFAULT 0, PRIMARY KEY(rule_id,host_id));
CREATE INDEX IF NOT EXISTS alert_events_user_at ON alert_events(user_id,at DESC);
CREATE TABLE IF NOT EXISTS inspection_jobs (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, host_ids TEXT NOT NULL, name TEXT NOT NULL, interval_seconds INTEGER NOT NULL, next_at INTEGER NOT NULL, enabled INTEGER NOT NULL DEFAULT 1);
CREATE TABLE IF NOT EXISTS inspection_reports (id TEXT PRIMARY KEY, job_id TEXT NOT NULL DEFAULT '', user_id TEXT NOT NULL, at INTEGER NOT NULL, result BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS batch_tasks (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, action TEXT NOT NULL, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL DEFAULT 0, status TEXT NOT NULL, cancel_requested INTEGER NOT NULL DEFAULT 0, result BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS session_shares (id TEXT PRIMARY KEY, session_id TEXT NOT NULL, user_id TEXT NOT NULL, token_hash TEXT NOT NULL UNIQUE, writable INTEGER NOT NULL DEFAULT 0, expires_at INTEGER NOT NULL, revoked INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS agent_keys (host_id TEXT PRIMARY KEY, token_hash TEXT NOT NULL, created_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS agent_samples (host_id TEXT PRIMARY KEY, at INTEGER NOT NULL, payload BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS upload_sessions (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, host_id TEXT NOT NULL, path TEXT NOT NULL, size INTEGER NOT NULL, "offset" INTEGER NOT NULL DEFAULT 0, expires_at INTEGER NOT NULL, overwrite INTEGER NOT NULL DEFAULT 0);
`

func (a *App) migrateOperations() error {
	if _, err := a.db.Exec(operationsSchema); err != nil {
		return err
	}
	for _, column := range []struct{ table, name, definition string }{
		{"hosts", "protocol", "TEXT NOT NULL DEFAULT 'ssh'"},
		{"hosts", "jump_host_ids", "TEXT NOT NULL DEFAULT '[]'"},
		{"hosts", "credential_id", "TEXT NOT NULL DEFAULT ''"},
		{"hosts", "tags", "TEXT NOT NULL DEFAULT '[]'"},
		{"hosts", "favorite", "INTEGER NOT NULL DEFAULT 0"},
		{"hosts", "collect_mode", "TEXT NOT NULL DEFAULT 'ssh'"},
		{"hosts", "forward_agent", "INTEGER NOT NULL DEFAULT 0"},
		{"hosts", "serial_config", "TEXT NOT NULL DEFAULT '{}'"},
		{"users", "totp_secret", "BLOB"},
		{"users", "totp_enabled", "INTEGER NOT NULL DEFAULT 0"},
		{"users", "totp_last_counter", "INTEGER NOT NULL DEFAULT 0"},
		{"users", "disabled", "INTEGER NOT NULL DEFAULT 0"},
		{"sessions", "created_at", "INTEGER NOT NULL DEFAULT 0"},
		{"sessions", "ip", "TEXT NOT NULL DEFAULT ''"},
		{"sessions", "device", "TEXT NOT NULL DEFAULT ''"},
		{"terminal_sessions", "recording_id", "TEXT NOT NULL DEFAULT ''"},
		{"terminal_sessions", "start_command", "TEXT NOT NULL DEFAULT ''"},
		{"alert_rules", "duration", "INTEGER NOT NULL DEFAULT 0"},
		{"upload_sessions", "lock_until", "INTEGER NOT NULL DEFAULT 0"},
		{"upload_sessions", "lease_token", "TEXT NOT NULL DEFAULT ''"},
		{"upload_sessions", "status", "TEXT NOT NULL DEFAULT 'uploading'"},
		{"upload_sessions", "hash_state", "BLOB"},
		{"upload_sessions", "finalize_hash", "TEXT NOT NULL DEFAULT ''"},
		{"alert_events", "attempts", "INTEGER NOT NULL DEFAULT 0"},
		{"alert_events", "next_attempt", "INTEGER NOT NULL DEFAULT 0"},
		{"alert_events", "lease_until", "INTEGER NOT NULL DEFAULT 0"},
		{"batch_tasks", "updated_at", "INTEGER NOT NULL DEFAULT 0"},
		{"batch_tasks", "cancel_requested", "INTEGER NOT NULL DEFAULT 0"},
	} {
		var count int
		if err := a.db.QueryRow("SELECT COUNT(*) FROM pragma_table_info('"+column.table+"') WHERE name=?", column.name).Scan(&count); err != nil {
			return err
		}
		if count == 0 {
			if _, err := a.db.Exec("ALTER TABLE " + column.table + " ADD COLUMN " + column.name + " " + column.definition); err != nil {
				return err
			}
		}
	}
	roles := []struct {
		id, name, description string
		permissions           []string
	}{
		{"admin", "管理员", "全部权限", []string{"*"}},
		{"ops", "运维", "主机与系统运维", []string{"host.*", "terminal.*", "sftp.*", "process.*", "service.*", "log.*", "docker.*", "system.*", "diagnose.run", "batch.exec", "session.view", "tunnel.manage", "credential.manage", "alert.manage"}},
		{"readonly", "只读", "指标、进程、服务和日志只读", []string{"host.view", "process.view", "service.view", "log.view", "docker.view", "system.view", "session.view"}},
		{"auditor", "审计员", "审计日志和会话录制", []string{"audit.view", "session.view"}},
	}
	for _, role := range roles {
		encoded, _ := json.Marshal(role.permissions)
		if _, err := a.db.Exec("INSERT INTO roles(id,name,description,permissions,builtin) VALUES(?,?,?,?,1) ON CONFLICT(id) DO UPDATE SET permissions=excluded.permissions WHERE roles.builtin=1", role.id, role.name, role.description, string(encoded)); err != nil {
			return err
		}
	}
	for index, rule := range defaultDangerRules {
		if _, err := a.db.Exec("INSERT OR IGNORE INTO dangerous_rules(id,pattern,description,severity,enabled) VALUES(?,?,?,?,1)", fmt.Sprintf("builtin-%d", index), rule.Pattern, rule.Description, rule.Severity); err != nil {
			return err
		}
	}
	// Existing audit rows retain their UUIDs and receive a deterministic chain once.
	if err := a.migrateAuditChain(); err != nil {
		return err
	}
	_, err := a.db.Exec("DELETE FROM command_confirmations WHERE expires_at<?", time.Now().Unix())
	return err
}

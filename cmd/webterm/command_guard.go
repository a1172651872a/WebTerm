package main

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

type dangerRule struct {
	ID          string `json:"id"`
	Pattern     string `json:"pattern"`
	Description string `json:"description"`
	Severity    string `json:"severity"`
	Enabled     bool   `json:"enabled"`
}

var defaultDangerRules = []dangerRule{
	{Pattern: `(?i)\brm\s+-(?:[a-z]*r[a-z]*f|[a-z]*f[a-z]*r)[a-z]*\s+/(?:\*|\s|$)`, Description: "删除根目录", Severity: "block"},
	{Pattern: `(?i)\bmkfs(?:\.[a-z0-9]+)?\b|\bdd\b[^\n]*\bof=/dev/|>\s*/dev/(sd|hd|nvme)`, Description: "格式化或覆盖设备", Severity: "block"},
	{Pattern: `:\(\)\s*\{\s*:\|:&\s*\}\s*;:`, Description: "fork bomb", Severity: "block"},
	{Pattern: `(?i)\b(chmod|chown)\s+-[a-z]*R[^\n]*\s/(?:\s|$)`, Description: "递归修改根目录权限", Severity: "block"},
	{Pattern: `(?i)\b(shutdown|reboot|halt|poweroff)\b|\binit\s+[06]\b`, Description: "关机或重启", Severity: "warn"},
	{Pattern: `(?i)\biptables\s+-F\b|\b(nft\s+flush|ufw\s+disable)\b`, Description: "清空或关闭防火墙", Severity: "warn"},
	{Pattern: `(?i)\bgit\s+[^\n]*--force\b|\bdocker\s+(rm|rmi)\s+-f\b`, Description: "强制删除或覆盖", Severity: "warn"},
}

func (a *App) dangerRules() []dangerRule {
	rows, err := a.db.Query("SELECT id,pattern,description,severity,enabled FROM dangerous_rules ORDER BY id")
	if err != nil {
		return defaultDangerRules
	}
	defer rows.Close()
	rules := []dangerRule{}
	for rows.Next() {
		var rule dangerRule
		if rows.Scan(&rule.ID, &rule.Pattern, &rule.Description, &rule.Severity, &rule.Enabled) == nil {
			rules = append(rules, rule)
		}
	}
	return rules
}
func matchingDanger(rules []dangerRule, command string) *dangerRule {
	for _, rule := range rules {
		if !rule.Enabled && rule.ID != "" {
			continue
		}
		pattern, err := regexp.Compile(rule.Pattern)
		if err == nil && pattern.MatchString(command) {
			copy := rule
			return &copy
		}
	}
	return nil
}

func (a *App) checkCommand(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	var input struct {
		Command string `json:"command"`
	}
	if !decodeBody(w, r, &input) {
		return
	}
	if len(input.Command) > 4000 {
		apiError(w, 400, "COMMAND_INVALID", "命令太长")
		return
	}
	rule := matchingDanger(a.dangerRules(), input.Command)
	if rule == nil {
		jsonOut(w, 200, map[string]any{"danger": false})
		return
	}
	token := randomToken(32)
	_, err := a.db.Exec("INSERT INTO command_confirmations(token_hash,user_id,host_id,command_hash,expires_at) VALUES(?,?,?,?,?)", tokenHash(token), u.ID, h.ID, tokenHash(input.Command), time.Now().Add(60*time.Second).Unix())
	if err != nil {
		apiError(w, 500, "DB_ERROR", err.Error())
		return
	}
	jsonOut(w, 200, map[string]any{"danger": true, "rule": rule, "token": token, "expires_in": 60, "command": input.Command})
}
func (a *App) commandAllowed(w http.ResponseWriter, u user, h host, command, confirmation string) bool {
	rule := matchingDanger(a.dangerRules(), command)
	if rule == nil {
		return true
	}
	if confirmation != "" {
		result, err := a.db.Exec("DELETE FROM command_confirmations WHERE token_hash=? AND user_id=? AND host_id=? AND command_hash=? AND expires_at>?", tokenHash(confirmation), u.ID, h.ID, tokenHash(command), time.Now().Unix())
		if err == nil {
			n, _ := result.RowsAffected()
			if n == 1 {
				a.auditUser(u, h.ID, "command.confirm", rule.Description, true)
				return true
			}
		}
	}
	a.auditUser(u, h.ID, "command.blocked", rule.Description, false)
	jsonOut(w, 409, map[string]any{"error": map[string]any{"code": "DANGEROUS_COMMAND", "message": "危险命令需要确认：" + rule.Description, "rule": rule}})
	return false
}

func (a *App) manageDangerRules(w http.ResponseWriter, r *http.Request, u user) {
	if r.Method == http.MethodGet {
		jsonOut(w, 200, map[string]any{"items": a.dangerRules(), "boundary": "拦截直接输入的命令和运维执行请求；脚本内部、编码拼接或远端交互程序无法由正则规则覆盖。"})
		return
	}
	var input struct {
		Items []dangerRule `json:"items"`
	}
	if !decodeBody(w, r, &input) {
		return
	}
	if len(input.Items) > 100 {
		apiError(w, 400, "RULE_INVALID", "最多 100 条规则")
		return
	}
	for i := range input.Items {
		rule := &input.Items[i]
		if rule.ID == "" {
			rule.ID = uuid.NewString()
		}
		if len(rule.Pattern) > 2000 || rule.Description == "" || (rule.Severity != "block" && rule.Severity != "warn") {
			apiError(w, 400, "RULE_INVALID", "规则内容无效")
			return
		}
		if _, err := regexp.Compile(rule.Pattern); err != nil {
			apiError(w, 400, "REGEX_INVALID", err.Error())
			return
		}
	}
	tx, err := a.db.Begin()
	if err != nil {
		apiError(w, 500, "DB_ERROR", err.Error())
		return
	}
	defer tx.Rollback()
	_, err = tx.Exec("DELETE FROM dangerous_rules")
	if err == nil {
		for _, rule := range input.Items {
			_, err = tx.Exec("INSERT INTO dangerous_rules(id,pattern,description,severity,enabled) VALUES(?,?,?,?,?)", rule.ID, rule.Pattern, rule.Description, rule.Severity, rule.Enabled)
			if err != nil {
				break
			}
		}
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		apiError(w, 500, "DB_ERROR", err.Error())
		return
	}
	a.auditUser(u, "", "danger.rules", "规则更新", true)
	jsonOut(w, 200, map[string]any{"items": input.Items})
}

func (a *App) rememberCommand(userID, hostID, command string, code int) {
	command = strings.TrimSpace(command)
	if command == "" || len(command) > 4000 || !utf8.ValidString(command) {
		return
	}
	_, _ = a.db.Exec("INSERT INTO command_history(id,user_id,host_id,command,at,exit_code) VALUES(?,?,?,?,?,?)", uuid.NewString(), userID, hostID, command, time.Now().Unix(), code)
	_, _ = a.db.Exec("DELETE FROM command_history WHERE user_id=? AND id NOT IN (SELECT id FROM command_history WHERE user_id=? ORDER BY at DESC LIMIT 2000)", userID, userID)
}
func (a *App) listCommandHistory(w http.ResponseWriter, r *http.Request, u user) {
	rows, err := a.db.Query("SELECT id,host_id,command,at,exit_code FROM command_history WHERE user_id=? AND command LIKE ? ORDER BY at DESC LIMIT 200", u.ID, "%"+r.URL.Query().Get("q")+"%")
	if err != nil {
		apiError(w, 500, "DB_ERROR", err.Error())
		return
	}
	defer rows.Close()
	items := []map[string]any{}
	for rows.Next() {
		var id, hid, command string
		var at int64
		var code int
		_ = rows.Scan(&id, &hid, &command, &at, &code)
		items = append(items, map[string]any{"id": id, "host_id": hid, "command": command, "at": at, "exit_code": code})
	}
	jsonOut(w, 200, map[string]any{"items": items})
}

// Bytes still reach interactive applications immediately. Only a command's
// Enter is withheld; confirmation sends that Enter once, cancellation clears it.
type terminalLineGuard struct {
	line        []byte
	editing     bool
	cursor      int
	escape      []byte
	overflow    bool
	remainder   []byte
	pending     string
	enter       byte
	rule        *dangerRule
	rules       []dangerRule
	alternate   bool
	outputTail  string
	zmodemTail  string
	zmodemUntil time.Time
	zmodemKind  byte
}

func (g *terminalLineGuard) observeOutput(data []byte) {
	g.observeZmodem(data)
	value := g.outputTail + string(data)
	for len(value) > 0 {
		i := strings.Index(value, "\x1b[?")
		if i < 0 {
			break
		}
		value = value[i:]
		end := strings.IndexAny(value, "hl")
		if end < 0 {
			break
		}
		seq := value[:end+1]
		if seq == "\x1b[?1049h" || seq == "\x1b[?47h" || seq == "\x1b[?1047h" {
			g.alternate = true
			g.reset()
		}
		if seq == "\x1b[?1049l" || seq == "\x1b[?47l" || seq == "\x1b[?1047l" {
			g.alternate = false
			g.reset()
		}
		value = value[end+1:]
	}
	if len(value) > 32 {
		value = value[len(value)-32:]
	}
	g.outputTail = value
}

func (g *terminalLineGuard) input(data []byte) (out []byte, command string, rule *dangerRule) {
	if g.alternate || time.Now().Before(g.zmodemUntil) {
		return data, "", nil
	}
	if g.pending != "" {
		for _, b := range data {
			if b == 3 {
				g.reset()
				return []byte{21, 3}, "", nil
			}
		}
		return nil, "", nil
	}
	for i, b := range data {
		if len(g.escape) != 0 {
			g.escape = append(g.escape, b)
			out = append(out, b)
			if len(g.escape) == 2 && b == '[' {
				continue
			}
			if len(g.escape) >= 3 && (b >= '@' && b <= '~') {
				switch string(g.escape) {
				case "\x1b[D":
					if g.cursor > 0 {
						_, n := utf8.DecodeLastRune(g.line[:g.cursor])
						g.cursor -= n
					}
				case "\x1b[C":
					if g.cursor < len(g.line) {
						_, n := utf8.DecodeRune(g.line[g.cursor:])
						g.cursor += n
					}
				case "\x1b[H", "\x1b[1~":
					g.cursor = 0
				case "\x1b[F", "\x1b[4~":
					g.cursor = len(g.line)
				case "\x1b[3~":
					if g.cursor < len(g.line) {
						_, n := utf8.DecodeRune(g.line[g.cursor:])
						g.line = append(g.line[:g.cursor], g.line[g.cursor+n:]...)
					}
				default:
					g.editing = true
				}
				g.escape = nil
			} else if len(g.escape) == 2 && b != '[' || len(g.escape) > 32 {
				g.editing = true
				g.escape = nil
			}
			continue
		}
		switch b {
		case 3, 21:
			g.reset()
			out = append(out, b)
		case 8, 127:
			if g.cursor > 0 {
				_, n := utf8.DecodeLastRune(g.line[:g.cursor])
				g.line = append(g.line[:g.cursor-n], g.line[g.cursor:]...)
				g.cursor -= n
			}
			out = append(out, b)
		case 1:
			g.cursor = 0
			out = append(out, b)
		case 5:
			g.cursor = len(g.line)
			out = append(out, b)
		case 11:
			g.line = g.line[:g.cursor]
			out = append(out, b)
		case 23:
			start := g.cursor
			for start > 0 && g.line[start-1] == ' ' {
				start--
			}
			for start > 0 && g.line[start-1] != ' ' {
				start--
			}
			g.line = append(g.line[:start], g.line[g.cursor:]...)
			g.cursor = start
			out = append(out, b)
		case 27:
			g.escape = []byte{27}
			out = append(out, b)
		case '\r', '\n':
			hit := matchingDanger(g.rules, string(g.line))
			if g.overflow {
				hit = &dangerRule{Description: "输入超过检测长度，请检查完整命令", Severity: "warn"}
			}
			if hit != nil {
				g.pending = randomToken(24)
				g.enter = b
				g.rule = hit
				g.remainder = append([]byte(nil), data[i+1:]...)
				return out, string(g.line), hit
			}
			command = string(g.line)
			g.reset()
			out = append(out, b)
		default:
			if b >= 32 && len(g.line) < 4096 {
				g.line = append(g.line, 0)
				copy(g.line[g.cursor+1:], g.line[g.cursor:])
				g.line[g.cursor] = b
				g.cursor++
			} else if b >= 32 {
				g.overflow = true
			}
			out = append(out, b)
		}
	}
	return out, command, nil
}

func (g *terminalLineGuard) reset() {
	g.line = nil
	g.cursor = 0
	g.escape = nil
	g.editing = false
	g.overflow = false
	g.pending = ""
	g.rule = nil
	g.remainder = nil
}

// Confirmation consumes exactly one held Enter. The rest of the paste goes
// back through the same checker and can require its own confirmation.
func (g *terminalLineGuard) resolve(accept bool) ([]byte, string, *dangerRule) {
	enter, rest := g.enter, g.remainder
	g.reset()
	if !accept {
		return []byte{21, 3}, "", nil
	}
	out, command, hit := g.input(rest)
	return append([]byte{enter}, out...), command, hit
}

func jsonControl(kind string, value any) []byte {
	raw, _ := json.Marshal(map[string]any{"type": kind, "value": value})
	return raw
}

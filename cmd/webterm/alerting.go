package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/mail"
	"net/smtp"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

type alertRule struct {
	ID        string  `json:"id"`
	HostID    string  `json:"host_id"`
	Name      string  `json:"name"`
	Metric    string  `json:"metric"`
	Threshold float64 `json:"threshold"`
	Cooldown  int     `json:"cooldown"`
	Duration  int     `json:"duration"`
	Enabled   bool    `json:"enabled"`
	ChannelID string  `json:"channel_id"`
	UserID    string  `json:"-"`
}
type alertChannel struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Kind     string   `json:"kind"`
	URL      string   `json:"url"`
	SMTPHost string   `json:"smtp_host"`
	SMTPPort int      `json:"smtp_port"`
	Username string   `json:"username"`
	Password string   `json:"password"`
	From     string   `json:"from"`
	To       []string `json:"to"`
}

var alertMetricNames = map[string]bool{"cpu": true, "memory_percent": true, "disk_percent": true, "network_rx": true, "network_tx": true, "load1": true, "offline": true, "dangerous_operation": true}

func (a *App) alertRules(w http.ResponseWriter, r *http.Request, u user) {
	if r.Method == http.MethodGet {
		rows, err := a.db.Query("SELECT id,host_id,name,metric,threshold,cooldown,duration,enabled,channel_id FROM alert_rules WHERE user_id=? ORDER BY name", u.ID)
		if err != nil {
			apiError(w, 500, "DB_ERROR", err.Error())
			return
		}
		defer rows.Close()
		items := []alertRule{}
		for rows.Next() {
			var x alertRule
			if rows.Scan(&x.ID, &x.HostID, &x.Name, &x.Metric, &x.Threshold, &x.Cooldown, &x.Duration, &x.Enabled, &x.ChannelID) == nil {
				items = append(items, x)
			}
		}
		jsonOut(w, 200, map[string]any{"items": items})
		return
	}
	var x alertRule
	if !decodeBody(w, r, &x) {
		return
	}
	x.Name = strings.TrimSpace(x.Name)
	if r.PathValue("id") != "" {
		x.ID = r.PathValue("id")
	}
	if x.ID == "" {
		x.ID = uuid.NewString()
	}
	if x.Name == "" || len(x.Name) > 100 || !alertMetricNames[x.Metric] || x.Threshold < 0 || x.Cooldown < 10 || x.Cooldown > 86400 || x.Duration < 0 || x.Duration > 86400 {
		apiError(w, 400, "ALERT_INVALID", "请填写有效规则；冷却 10~86400 秒，持续 0~86400 秒")
		return
	}
	if x.HostID != "" && !a.can(u, x.HostID, "host.view") {
		apiError(w, 403, "PERMISSION_DENIED", "没有主机查看权限")
		return
	}
	if x.ChannelID != "" {
		var owner string
		if a.db.QueryRow("SELECT user_id FROM alert_channels WHERE id=?", x.ChannelID).Scan(&owner) != nil || owner != u.ID {
			apiError(w, 400, "CHANNEL_INVALID", "通知渠道不存在")
			return
		}
	}
	res, err := a.db.Exec(`INSERT INTO alert_rules(id,user_id,host_id,name,metric,threshold,cooldown,duration,enabled,channel_id) VALUES(?,?,?,?,?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET host_id=excluded.host_id,name=excluded.name,metric=excluded.metric,threshold=excluded.threshold,cooldown=excluded.cooldown,duration=excluded.duration,enabled=excluded.enabled,channel_id=excluded.channel_id WHERE alert_rules.user_id=excluded.user_id`, x.ID, u.ID, x.HostID, x.Name, x.Metric, x.Threshold, x.Cooldown, x.Duration, x.Enabled, x.ChannelID)
	if err != nil {
		apiError(w, 500, "DB_ERROR", err.Error())
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		apiError(w, 404, "ALERT_NOT_FOUND", "告警规则不存在")
		return
	}
	a.auditUser(u, x.HostID, "alert.rule.save", x.Name, true)
	jsonOut(w, 200, map[string]any{"id": x.ID})
}

func (a *App) deleteAlertRule(w http.ResponseWriter, r *http.Request, u user) {
	_, err := a.db.Exec("DELETE FROM alert_rules WHERE id=? AND user_id=?", r.PathValue("id"), u.ID)
	if err != nil {
		apiError(w, 500, "DB_ERROR", err.Error())
		return
	}
	w.WriteHeader(204)
}

func validateAlertChannel(c alertChannel) error {
	if strings.TrimSpace(c.Name) == "" || len(c.Name) > 100 {
		return fmt.Errorf("请输入渠道名称")
	}
	switch c.Kind {
	case "webhook", "wecom":
		p, err := url.Parse(c.URL)
		if err != nil || p.User != nil || (p.Scheme != "https" && p.Scheme != "http") || p.Hostname() == "" || len(c.URL) > 3000 {
			return fmt.Errorf("Webhook 地址必须是有效 HTTP/HTTPS URL")
		}
	case "email":
		if !hostnamePattern.MatchString(c.SMTPHost) || c.SMTPPort < 1 || c.SMTPPort > 65535 || len(c.To) < 1 || len(c.To) > 20 {
			return fmt.Errorf("SMTP 主机、端口或收件人无效")
		}
		for _, value := range append(append([]string{}, c.To...), c.From) {
			if strings.ContainsAny(value, "\r\n") {
				return fmt.Errorf("邮箱格式无效")
			}
			if _, err := mail.ParseAddress(value); err != nil {
				return fmt.Errorf("邮箱格式无效")
			}
		}
	case "console":
	default:
		return fmt.Errorf("请选择 Webhook、企业微信、邮件或站内通知")
	}
	return nil
}

func (a *App) loadAlertChannel(id, userID string) (alertChannel, error) {
	var c alertChannel
	var raw []byte
	if err := a.db.QueryRow("SELECT config FROM alert_channels WHERE id=? AND user_id=?", id, userID).Scan(&raw); err != nil {
		return c, err
	}
	err := a.open("alert:"+id, raw, &c)
	return c, err
}

func (a *App) alertChannels(w http.ResponseWriter, r *http.Request, u user) {
	if r.Method == http.MethodGet {
		rows, err := a.db.Query("SELECT id,name,kind FROM alert_channels WHERE user_id=? ORDER BY name", u.ID)
		if err != nil {
			apiError(w, 500, "DB_ERROR", err.Error())
			return
		}
		items := []alertChannel{}
		for rows.Next() {
			var c alertChannel
			if rows.Scan(&c.ID, &c.Name, &c.Kind) == nil {
				items = append(items, c)
			}
		}
		rows.Close()
		views := []map[string]any{}
		for _, c := range items {
			full, err := a.loadAlertChannel(c.ID, u.ID)
			if err != nil {
				continue
			}
			views = append(views, map[string]any{"id": c.ID, "name": c.Name, "kind": c.Kind, "url": "", "smtp_host": full.SMTPHost, "smtp_port": full.SMTPPort, "username": full.Username, "from": full.From, "to": full.To, "has_password": full.Password != "", "has_url": full.URL != ""})
		}
		jsonOut(w, 200, map[string]any{"items": views})
		return
	}
	var c alertChannel
	if !decodeBody(w, r, &c) {
		return
	}
	if r.PathValue("id") != "" {
		c.ID = r.PathValue("id")
	}
	if c.ID != "" {
		old, err := a.loadAlertChannel(c.ID, u.ID)
		if err != nil {
			apiError(w, 404, "CHANNEL_NOT_FOUND", "通知渠道不存在")
			return
		}
		if c.Password == "" {
			c.Password = old.Password
		}
		if c.URL == "" {
			c.URL = old.URL
		}
	} else {
		c.ID = uuid.NewString()
	}
	if err := validateAlertChannel(c); err != nil {
		apiError(w, 400, "CHANNEL_INVALID", err.Error())
		return
	}
	raw, err := a.seal("alert:"+c.ID, c)
	if err == nil {
		_, err = a.db.Exec("INSERT INTO alert_channels(id,user_id,name,kind,config) VALUES(?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET name=excluded.name,kind=excluded.kind,config=excluded.config WHERE alert_channels.user_id=excluded.user_id", c.ID, u.ID, c.Name, c.Kind, raw)
	}
	if err != nil {
		apiError(w, 500, "DB_ERROR", err.Error())
		return
	}
	a.auditUser(u, "", "alert.channel.save", c.Name, true)
	jsonOut(w, 200, map[string]string{"id": c.ID})
}

func (a *App) deleteAlertChannel(w http.ResponseWriter, r *http.Request, u user) {
	var count int
	_ = a.db.QueryRow("SELECT COUNT(*) FROM alert_rules WHERE user_id=? AND channel_id=?", u.ID, r.PathValue("id")).Scan(&count)
	if count > 0 {
		apiError(w, 409, "CHANNEL_IN_USE", "仍有告警规则使用此渠道")
		return
	}
	_, err := a.db.Exec("DELETE FROM alert_channels WHERE id=? AND user_id=?", r.PathValue("id"), u.ID)
	if err != nil {
		apiError(w, 500, "DB_ERROR", err.Error())
		return
	}
	w.WriteHeader(204)
}

func (a *App) alertEvents(w http.ResponseWriter, r *http.Request, u user) {
	rows, err := a.db.Query("SELECT id,rule_id,host_id,at,value,message,delivered,error FROM alert_events WHERE user_id=? ORDER BY at DESC LIMIT 300", u.ID)
	if err != nil {
		apiError(w, 500, "DB_ERROR", err.Error())
		return
	}
	defer rows.Close()
	items := []map[string]any{}
	for rows.Next() {
		var id, rid, hid, msg, e string
		var at int64
		var v float64
		var delivered bool
		if rows.Scan(&id, &rid, &hid, &at, &v, &msg, &delivered, &e) == nil {
			items = append(items, map[string]any{"id": id, "rule_id": rid, "host_id": hid, "at": at, "value": v, "message": msg, "delivered": delivered, "error": e})
		}
	}
	jsonOut(w, 200, map[string]any{"items": items})
}

func (a *App) evaluateAlert(x alertRule, hostID string, result map[string]any, online bool, now int64) {
	if !a.currentPermission(x.UserID, hostID, "host.view") || !a.currentPermission(x.UserID, "", "alert.manage") {
		return
	}
	v := metricNumber(result, x.Metric)
	if x.Metric == "offline" {
		v = 0
		if !online {
			v = 1
		}
	} else if !online {
		return
	}
	var since, last int64
	var active bool
	_ = a.db.QueryRow("SELECT since,last_sent,active FROM alert_state WHERE rule_id=? AND host_id=?", x.ID, hostID).Scan(&since, &last, &active)
	breached := v >= x.Threshold
	message := ""
	if breached {
		if since == 0 {
			since = now
		}
		if now-since >= int64(x.Duration) && (last == 0 || now-last >= int64(x.Cooldown)) {
			message = fmt.Sprintf("%s：%s=%.2f，阈值 %.2f", x.Name, x.Metric, v, x.Threshold)
			active = true
			last = now
		}
	}
	if !breached {
		since = 0
		if active {
			message = x.Name + "：指标已恢复"
			active = false
			last = now
		}
	}
	_, _ = a.db.Exec("INSERT INTO alert_state(rule_id,host_id,since,last_sent,active) VALUES(?,?,?,?,?) ON CONFLICT(rule_id,host_id) DO UPDATE SET since=excluded.since,last_sent=excluded.last_sent,active=excluded.active", x.ID, hostID, since, last, active)
	if message == "" {
		return
	}
	eventID := uuid.NewString()
	if _, err := a.db.Exec("INSERT INTO alert_events(id,user_id,rule_id,host_id,at,value,message) VALUES(?,?,?,?,?,?,?)", eventID, x.UserID, x.ID, hostID, now, v, message); err == nil {
		// Delivery workers consume persisted events; remote notification latency
		// must never delay metric evaluations or a user's terminal input.
	}
}

func (a *App) evaluateAlertRules() {
	rows, err := a.db.Query("SELECT id,user_id,host_id,name,metric,threshold,cooldown,duration,channel_id FROM alert_rules WHERE enabled=1 AND metric<>'dangerous_operation'")
	if err != nil {
		return
	}
	rules := []alertRule{}
	for rows.Next() {
		var x alertRule
		if rows.Scan(&x.ID, &x.UserID, &x.HostID, &x.Name, &x.Metric, &x.Threshold, &x.Cooldown, &x.Duration, &x.ChannelID) == nil {
			rules = append(rules, x)
		}
	}
	rows.Close()
	for _, x := range rules {
		hostIDs := []string{x.HostID}
		if x.HostID == "" {
			hostIDs = nil
			rows, err := a.db.Query("SELECT id FROM hosts WHERE owner_id=? OR EXISTS(SELECT 1 FROM host_acl WHERE host_id=hosts.id AND user_id=?)", x.UserID, x.UserID)
			if err != nil {
				continue
			}
			for rows.Next() {
				var id string
				if rows.Scan(&id) == nil {
					hostIDs = append(hostIDs, id)
				}
			}
			rows.Close()
		}
		for _, id := range hostIDs {
			var at int64
			var raw []byte
			_ = a.db.QueryRow("SELECT payload,at FROM metric_history WHERE host_id=? AND step=10 ORDER BY at DESC LIMIT 1", id).Scan(&raw, &at)
			var sample map[string]any
			_ = json.Unmarshal(raw, &sample)
			a.evaluateAlert(x, id, sample, time.Now().Unix()-at < 45, time.Now().Unix())
		}
	}
}

func (a *App) alertLoop(ctx context.Context) {
	for n := 0; n < 2; n++ {
		go a.alertDeliveryLoop(ctx)
	}
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			a.evaluateAlertRules()
		}
	}
}

func sendAlert(c alertChannel, message, eventID string) error {
	if c.Kind == "console" {
		return nil
	}
	if c.Kind == "email" {
		return sendAlertMail(c, message)
	}
	payload := map[string]any{"event_id": eventID, "message": message, "at": time.Now().Unix()}
	if c.Kind == "wecom" {
		payload = map[string]any{"msgtype": "text", "text": map[string]string{"content": message}}
	}
	raw, _ := json.Marshal(payload)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 65536))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("通知 HTTP 状态 %d", resp.StatusCode)
	}
	if c.Kind == "wecom" {
		var reply struct {
			Code    int    `json:"errcode"`
			Message string `json:"errmsg"`
		}
		if json.Unmarshal(body, &reply) != nil {
			return fmt.Errorf("企业微信返回内容无效")
		}
		if reply.Code != 0 {
			return fmt.Errorf("企业微信错误 %d: %s", reply.Code, reply.Message)
		}
	}
	return nil
}

func sendAlertMail(c alertChannel, message string) error {
	address := net.JoinHostPort(c.SMTPHost, strconv.Itoa(c.SMTPPort))
	conn, err := net.DialTimeout("tcp", address, 8*time.Second)
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(12 * time.Second))
	if c.SMTPPort == 465 {
		secured := tls.Client(conn, &tls.Config{ServerName: c.SMTPHost, MinVersion: tls.VersionTLS12})
		if err := secured.Handshake(); err != nil {
			return err
		}
		conn = secured
	}
	client, err := smtp.NewClient(conn, c.SMTPHost)
	if err != nil {
		return err
	}
	defer client.Close()
	if c.SMTPPort != 465 {
		if ok, _ := client.Extension("STARTTLS"); ok {
			if err := client.StartTLS(&tls.Config{ServerName: c.SMTPHost, MinVersion: tls.VersionTLS12}); err != nil {
				return err
			}
		} else if c.Username != "" {
			return fmt.Errorf("SMTP 服务器未提供加密认证")
		}
	}
	if c.Username != "" {
		if err := client.Auth(smtp.PlainAuth("", c.Username, c.Password, c.SMTPHost)); err != nil {
			return err
		}
	}
	from, _ := mail.ParseAddress(c.From)
	if err := client.Mail(from.Address); err != nil {
		return err
	}
	for _, value := range c.To {
		to, _ := mail.ParseAddress(value)
		if err := client.Rcpt(to.Address); err != nil {
			return err
		}
	}
	writer, err := client.Data()
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(writer, "From: %s\r\nTo: %s\r\nSubject: WebTerm alert\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\n\r\n%s\r\n", c.From, strings.Join(c.To, ","), message)
	closeErr := writer.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return client.Quit()
}

func (a *App) deliverAlert(eventID, userID, channelID, message string) {
	var hostID string
	var enabled bool
	err := a.db.QueryRow("SELECT e.host_id,r.enabled FROM alert_events e JOIN alert_rules r ON r.id=e.rule_id AND r.user_id=e.user_id WHERE e.id=? AND e.user_id=?", eventID, userID).Scan(&hostID, &enabled)
	if err != nil || !enabled || !a.currentPermission(userID, "", "alert.manage") || !a.currentPermission(userID, hostID, "host.view") {
		_, _ = a.db.Exec("UPDATE alert_events SET attempts=3,error='规则已删除、停用或访问权限已撤销',lease_until=0 WHERE id=?", eventID)
		return
	}
	err = nil
	if channelID != "" {
		var c alertChannel
		c, err = a.loadAlertChannel(channelID, userID)
		if err == nil {
			err = sendAlert(c, message, eventID)
		}
	}
	if err == nil {
		_, _ = a.db.Exec("UPDATE alert_events SET delivered=1,error='',lease_until=0 WHERE id=?", eventID)
	} else {
		_, _ = a.db.Exec("UPDATE alert_events SET error=?,lease_until=0,next_attempt=? WHERE id=?", err.Error(), time.Now().Add(30*time.Second).Unix(), eventID)
	}
}

// The DB lease permits several workers without duplicate deliveries. Event
// IDs remain stable across retries so webhook consumers can deduplicate.
func (a *App) alertDeliveryLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		var id, uid, cid, message string
		now := time.Now().Unix()
		err := a.db.QueryRow("SELECT e.id,e.user_id,COALESCE(r.channel_id,''),e.message FROM alert_events e LEFT JOIN alert_rules r ON r.id=e.rule_id WHERE e.delivered=0 AND e.attempts<3 AND e.next_attempt<=? AND e.lease_until<? ORDER BY e.at LIMIT 1", now, now).Scan(&id, &uid, &cid, &message)
		if err == nil {
			res, err := a.db.Exec("UPDATE alert_events SET attempts=attempts+1,lease_until=? WHERE id=? AND delivered=0 AND attempts<3 AND lease_until<?", now+30, id, now)
			if err == nil {
				if n, _ := res.RowsAffected(); n == 1 {
					a.deliverAlert(id, uid, cid, message)
					continue
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

func (a *App) dangerousOperationAlert(hostID, action, detail string) {
	rows, err := a.db.Query("SELECT id,user_id,name,cooldown,channel_id FROM alert_rules WHERE enabled=1 AND metric='dangerous_operation' AND (host_id='' OR host_id=?)", hostID)
	if err != nil {
		return
	}
	rules := []alertRule{}
	for rows.Next() {
		var x alertRule
		if rows.Scan(&x.ID, &x.UserID, &x.Name, &x.Cooldown, &x.ChannelID) == nil {
			rules = append(rules, x)
		}
	}
	rows.Close()
	for _, x := range rules {
		if !a.currentPermission(x.UserID, hostID, "host.view") || !a.currentPermission(x.UserID, "", "alert.manage") {
			continue
		}
		now := time.Now().Unix()
		_, _ = a.db.Exec("INSERT INTO alert_events(id,user_id,rule_id,host_id,at,value,message) SELECT ?,?,?,?,?,1,? WHERE NOT EXISTS(SELECT 1 FROM alert_events WHERE rule_id=? AND host_id=? AND at>?)", uuid.NewString(), x.UserID, x.ID, hostID, now, x.Name+"："+action+" · "+detail, x.ID, hostID, now-int64(x.Cooldown))
	}
}

func (a *App) testAlertChannel(w http.ResponseWriter, r *http.Request, u user) {
	c, err := a.loadAlertChannel(r.PathValue("id"), u.ID)
	if err == nil {
		err = sendAlert(c, "WebTerm 通知渠道测试", uuid.NewString())
	}
	if err != nil {
		apiError(w, 502, "NOTIFICATION_FAILED", err.Error())
		return
	}
	jsonOut(w, 200, map[string]bool{"ok": true})
}

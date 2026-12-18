// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/notify"
)

// Outgoing alarm e-mail: the SMTP server in the Settings > Notifications > "Outgoing mail server (SMTP)" card (smtp_settings.mail_*) is the server of alarm e-mails.
// Mail to the recipients set in the alarm rule (alert_rules.mail_recipients) goes through this server, through a single
// system channel in the notification queue (RuleMailChannelID): retry, dead letter, delivery attempts, rate limit, the "Notification channel problem" alarm and
// the action links in the e-mail (EE-13 ignore suggestion) all pass through the same machinery as every channel; there is no separate send path.
// E-mail channels whose own SMTP server is left empty also use this server when sending (channels that have their own server work as before).

const (
	// RuleMailChannelID is the queue channel of the e-mails that go to rule recipients. It is created automatically on first use; it does not
	// appear in the channel list and cannot be edited or deleted (the delivery statistics and queue records are visible).
	RuleMailChannelID   = "ch-rule-mail"
	ruleMailChannelName = "Kural e-posta alıcıları (Ayarlar → Bildirimler → Giden e-posta sunucusu)"
	// ruleMailChannelCode is the language-independent code of the rule recipients channel ("channel_code" in responses); the UI translates the name from this code.
	ruleMailChannelCode = "rule_mail"
	// maxRuleRecipients is the maximum number of recipients that can be written to a rule (a single address is recommended for a distribution list).
	maxRuleRecipients = 20
)

var errMailServerNotConfigured = errL("giden e-posta sunucusu yapılandırılmamış: Ayarlar → Bildirimler → Giden e-posta sunucusu (SMTP) kartında SMTP sunucusunu ve gönderen adresini girin",
	"the outgoing mail server is not configured: enter the SMTP server and sender address in Settings → Notifications → Outgoing mail server (SMTP)")

// generalMailSettings are the outgoing e-mail fields in the smtp_settings table. The password stays only in memory, decrypted; it is returned in no response.
type generalMailSettings struct {
	Host     string
	Port     int
	Username string
	Password string
	From     string
	Starttls string // UI value: NONE | TLS | SSL
	CAPEM    string // in-house CA (PEM); if empty, the system trust store
}

// mailSecurityMode converts the connection security choice in the Notifications tab to the sender mode. UI labels: NONE = unencrypted,
// TLS = STARTTLS (connects plain, then encrypts, usually 587), SSL = TLS from the start (SMTPS, usually 465). The empty value is what the UI
// shows when empty (TLS = STARTTLS); so that what is seen on screen and what is used when sending are the same.
func mailSecurityMode(v string) (string, error) {
	switch strings.ToUpper(strings.TrimSpace(v)) {
	case "NONE":
		return "none", nil
	case "", "TLS", "STARTTLS":
		return "starttls", nil
	case "SSL", "SMTPS", "IMPLICIT":
		return "tls", nil
	}
	return "", errLf("bağlantı güvenliği NONE, TLS (STARTTLS) ya da SSL (baştan TLS) olmalı: %q", "connection security must be NONE, TLS (STARTTLS) or SSL (TLS from the start): %q", v)
}

// defaultMailPort is the usual port of the security mode when no port is entered.
func defaultMailPort(security string) int {
	switch security {
	case "starttls":
		return 587
	case "tls":
		return 465
	}
	return 25
}

// hasControlChar tells whether the value has a line break or another control character (for values written to an e-mail header).
func hasControlChar(s string) bool {
	return strings.IndexFunc(s, unicode.IsControl) >= 0
}

// smtpConfig produces the sender setting from the values in the Notifications tab; returns a clear error for a missing or inconsistent value.
func (g generalMailSettings) smtpConfig() (notify.SMTPConfig, error) {
	host := strings.TrimSpace(g.Host)
	if host == "" {
		return notify.SMTPConfig{}, errMailServerNotConfigured
	}
	sec, err := mailSecurityMode(g.Starttls)
	if err != nil {
		return notify.SMTPConfig{}, err
	}
	port := g.Port
	if port <= 0 {
		port = defaultMailPort(sec)
	}
	if port > 65535 {
		return notify.SMTPConfig{}, errLf("SMTP portu geçersiz: %d", "invalid SMTP port: %d", port)
	}
	from := strings.TrimSpace(g.From)
	user := strings.TrimSpace(g.Username)
	if from == "" {
		// If the sender address is empty and the user name is an e-mail address (as on most corporate servers) that is used.
		if a, perr := mail.ParseAddress(user); perr == nil && a.Name == "" {
			from = a.Address
		}
	}
	if from == "" {
		return notify.SMTPConfig{}, errL("gönderen adresi boş: Ayarlar → Bildirimler → Giden e-posta sunucusu (SMTP) kartında gönderen adresini girin", "the sender address is empty: enter it in Settings → Notifications → Outgoing mail server (SMTP)")
	}
	if hasControlChar(from) || hasControlChar(host) || hasControlChar(user) {
		return notify.SMTPConfig{}, errL("giden e-posta ayarında geçersiz (denetim) karakter var", "the outgoing mail setting contains an invalid (control) character")
	}
	if user != "" && g.Password == "" {
		return notify.SMTPConfig{}, errL("SMTP kullanıcı adı girilmiş ama parola kayıtlı değil: Ayarlar → Bildirimler → Giden e-posta sunucusu kartında parolayı girin ya da kullanıcı adını boşaltın", "an SMTP user name is set but no password is saved: enter the password in Settings → Notifications → Outgoing mail server or clear the user name")
	}
	if err := notify.ValidateCAPEM(g.CAPEM); err != nil {
		return notify.SMTPConfig{}, errLf("giden e-posta CA sertifikası: %w", "outgoing mail CA certificate: %w", err)
	}
	cfg := notify.SMTPConfig{Host: host, Port: port, Security: sec, Username: user, Password: g.Password, From: from, SubjectPrefix: "[QubeSight]", TimeoutSeconds: 15, CAPEM: g.CAPEM}
	if err := cfg.Validate(); err != nil {
		return notify.SMTPConfig{}, err
	}
	return cfg, nil
}

// loadGeneralMail reads the outgoing mail server in the Notifications tab from PostgreSQL and decrypts the password. If there is no row it returns empty (not configured).
func loadGeneralMail(ctx context.Context, db *sql.DB) (generalMailSettings, error) {
	var g generalMailSettings
	if db == nil {
		return g, errNoDB
	}
	var enc string
	err := db.QueryRowContext(ctx, `SELECT mail_host, mail_port, mail_username, mail_password_enc, mail_from, mail_starttls, mail_ca_pem FROM smtp_settings WHERE id = 0`).
		Scan(&g.Host, &g.Port, &g.Username, &enc, &g.From, &g.Starttls, &g.CAPEM)
	if errors.Is(err, sql.ErrNoRows) {
		return g, nil
	}
	if err != nil {
		return g, errLf("giden e-posta ayarı okunamadı: %w", "could not read the outgoing mail setting: %w", err)
	}
	if enc != "" {
		pw, derr := decryptPassword(enc)
		if derr != nil {
			return g, errL("kayıtlı SMTP parolası çözülemedi (şifreleme anahtarı değişmiş olabilir): parolayı Ayarlar → Bildirimler → Giden e-posta sunucusu kartında yeniden girin", "the saved SMTP password could not be decrypted (the encryption key may have changed): re-enter it in Settings → Notifications → Outgoing mail server")
		}
		g.Password = pw
	}
	return g, nil
}

// generalSMTP produces the sender setting from the outgoing mail server in the Notifications tab.
func (s *NotifyService) generalSMTP(ctx context.Context) (notify.SMTPConfig, error) {
	g, err := loadGeneralMail(ctx, s.db())
	if err != nil {
		return notify.SMTPConfig{}, err
	}
	return g.smtpConfig()
}

// smtpConfigFor is the setting an e-mail channel (or the rule recipients channel) will use when sending. If the channel has no SMTP server of its own,
// the server in the Notifications tab is used (if the channel's sender address and subject prefix are entered they are kept). If the queue row carries its own
// recipients (rule recipients) the mail goes only to them.
func (s *NotifyService) smtpConfigFor(ctx context.Context, ch channelRuntime) (notify.SMTPConfig, error) {
	c := smtpConfigOf(ch)
	if c.Host == "" {
		g, err := s.generalSMTP(ctx)
		if err != nil {
			return c, err
		}
		g.To = c.To
		if c.From != "" {
			g.From = c.From
		}
		if c.SubjectPrefix != "" {
			g.SubjectPrefix = c.SubjectPrefix
		}
		c = g
	}
	if len(ch.Recipients) > 0 {
		c.To = append([]string(nil), ch.Recipients...)
	}
	return c, nil
}

// normalizeMailRecipients validates the rule's e-mail recipients and reduces them to the plain address form (name@domain). Display name, comment, quotes,
// comma/semicolon and line breaks are not accepted: the addresses are written to the e-mail header (To) and the SMTP RCPT command, so no room is left
// for header injection. An address duplicated by letter case is kept once. At most maxRuleRecipients addresses.
func normalizeMailRecipients(in []string) ([]string, error) {
	out := []string{}
	seen := map[string]bool{}
	for _, raw := range in {
		a := strings.TrimSpace(raw)
		if a == "" {
			continue
		}
		if len(a) > 254 {
			return nil, errLf("alıcı adresi çok uzun (en çok 254 karakter): %.40q…", "recipient address is too long (at most 254 characters): %.40q…", a)
		}
		if hasControlChar(a) || strings.ContainsAny(a, " ,;<>\"()[]\\") {
			return nil, errLf("alıcı adresi geçersiz: %q (yalnız ad@alan.adı biçiminde, her satıra bir adres)", "invalid recipient address: %q (only name@domain.tld, one address per line)", a)
		}
		pa, err := mail.ParseAddress(a)
		if err != nil || pa.Name != "" || pa.Address != a || strings.Count(a, "@") != 1 {
			return nil, errLf("alıcı adresi geçersiz: %q (yalnız ad@alan.adı biçiminde)", "invalid recipient address: %q (only name@domain.tld)", a)
		}
		key := strings.ToLower(a)
		if seen[key] {
			continue
		}
		seen[key] = true
		if len(out) >= maxRuleRecipients {
			return nil, errLf("bir kurala en çok %d e-posta alıcısı yazılabilir (çok kişiye göndermek için bir dağıtım listesi adresi kullanın)", "a rule can have at most %d e-mail recipients (use a distribution list address to send to many people)", maxRuleRecipients)
		}
		out = append(out, a)
	}
	return out, nil
}

// ruleMailChannelLabel is the bilingual display name of the rule recipients channel. Responses give this, not the stored name: in old installations the
// stored name carries the old menu path ("Notification > SMTP server").
var ruleMailChannelLabel = L(ruleMailChannelName, "Rule e-mail recipients (Settings → Notifications → Outgoing mail server)")

// systemChannelLabel gives the code and bilingual name of the system channel; ok=false for user channels.
func systemChannelLabel(channelID string) (code string, name Loc, ok bool) {
	if channelID == RuleMailChannelID {
		return ruleMailChannelCode, ruleMailChannelLabel, true
	}
	return "", Loc{}, false
}

// ensureRuleMailChannel creates the rule recipients channel (if absent). If a user channel with the same name exists the name is disambiguated by id.
func ensureRuleMailChannel(ctx context.Context, db *sql.DB) error {
	for _, name := range []string{ruleMailChannelName, ruleMailChannelName + " · " + RuleMailChannelID} {
		if _, err := db.ExecContext(ctx, `INSERT INTO notification_channels (id, name, type, enabled, config, min_severity, rate_limit_per_min, created_by)
			VALUES ($1, $2, 'smtp', TRUE, '{}'::jsonb, 'info', 120, 'system') ON CONFLICT DO NOTHING`, RuleMailChannelID, name); err != nil {
			return fmt.Errorf("kural e-posta kanalı oluşturulamadı: %w", err)
		}
		var ok bool
		if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM notification_channels WHERE id = $1)`, RuleMailChannelID).Scan(&ok); err != nil {
			return err
		}
		if ok {
			return nil
		}
	}
	return errors.New("kural e-posta kanalı oluşturulamadı (aynı adlı kanallar var)")
}

// rulesWithRecipients is the number of enabled rules that have e-mail recipients written.
func rulesWithRecipients(ctx context.Context, db *sql.DB) int {
	if db == nil {
		return 0
	}
	var n int
	_ = db.QueryRowContext(ctx, `SELECT count(*) FROM alert_rules WHERE enabled AND jsonb_array_length(mail_recipients) > 0`).Scan(&n)
	return n
}

// ruleMailInUse: can e-mail really go to the rule recipients: the outgoing mail server is usable and at least one enabled rule has recipients.
// The "no active notification channel" health rule, the coverage matrix and the overview also count this path as an e-mail delivery path.
func (s *NotifyService) ruleMailInUse(ctx context.Context) bool {
	if _, err := s.generalSMTP(ctx); err != nil {
		return false
	}
	return rulesWithRecipients(ctx, s.db()) > 0
}

// ---- HTTP: status and test e-mail ----

// roleIn tells whether the user has one of the roles (writes no response).
func roleIn(u *auth.User, roles []auth.Role) bool {
	if u == nil {
		return false
	}
	for _, role := range roles {
		if auth.NormalizeRole(role) == auth.NormalizeRole(u.Role) {
			return true
		}
	}
	return false
}

// MailServerStatus is the state of the outgoing mail server in the Notifications tab (the password is never returned).
type MailServerStatus struct {
	Configured          bool   `json:"configured"` // a server name has been entered
	Ready               bool   `json:"ready"`      // complete for sending (server, sender, password if needed)
	Problem             string `json:"problem,omitempty"`
	ProblemEN           string `json:"problem_en,omitempty"` // English of Problem (EN UI)
	Host                string `json:"host,omitempty"`
	Port                int    `json:"port,omitempty"`
	Security            string `json:"security,omitempty"` // none | starttls | tls
	From                string `json:"from,omitempty"`
	PasswordSet         bool   `json:"password_set"`
	RulesWithRecipients int    `json:"rules_with_recipients"`
	ChannelID           string `json:"channel_id"`
}

func (s *NotifyService) mailServerStatus(ctx context.Context) MailServerStatus {
	st := MailServerStatus{ChannelID: RuleMailChannelID}
	g, err := loadGeneralMail(ctx, s.db())
	if err != nil {
		st.Problem, st.ProblemEN = err.Error(), errTextEN(err)
		return st
	}
	st.Configured = strings.TrimSpace(g.Host) != ""
	st.PasswordSet = g.Password != ""
	st.RulesWithRecipients = rulesWithRecipients(ctx, s.db())
	cfg, cerr := g.smtpConfig()
	if cerr != nil {
		st.Problem, st.ProblemEN = cerr.Error(), errTextEN(cerr)
		st.Host, st.Port, st.From = strings.TrimSpace(g.Host), g.Port, strings.TrimSpace(g.From)
		return st
	}
	st.Ready = true
	st.Host, st.Port, st.Security, st.From = cfg.Host, cfg.Port, cfg.Security, cfg.From
	return st
}

func (a *Assurance) handleMailServerStatus(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, alertReaderRoles...); !ok {
		return
	}
	writeJSON(w, http.StatusOK, a.Notify.mailServerStatus(r.Context()))
}

// MailTestRequest is the test e-mail request. If Settings is given (values entered on screen, not yet saved) the test is made with them; if the password is empty
// the saved password is used - but only if the server and user name are the same as the saved ones (the saved password is not sent to another server).
type MailTestRequest struct {
	To       string `json:"to"`
	Settings *struct {
		MailHost     string `json:"mail_host"`
		MailPort     int    `json:"mail_port"`
		MailUsername string `json:"mail_username"`
		MailPassword string `json:"mail_password"`
		MailFrom     string `json:"mail_from"`
		MailStarttls string `json:"mail_starttls"`
		MailCAPEM    string `json:"mail_ca_pem"`
	} `json:"settings,omitempty"`
}

// MailTestResult is the result of the test e-mail; the error text carries the server's response as it is.
type MailTestResult struct {
	OK         bool      `json:"ok"`
	Error      string    `json:"error,omitempty"`
	ErrorEN    string    `json:"error_en,omitempty"` // English of Error; the server's response stays verbatim
	To         string    `json:"to"`
	Server     string    `json:"server,omitempty"`
	Security   string    `json:"security,omitempty"`
	DurationMS int64     `json:"duration_ms"`
	TestedAt   time.Time `json:"tested_at"`
}

// mailTestSettings applies the values in the test request over the saved setting.
func mailTestSettings(stored generalMailSettings, req MailTestRequest) (generalMailSettings, error) {
	if req.Settings == nil {
		return stored, nil
	}
	in := req.Settings
	g := generalMailSettings{Host: strings.TrimSpace(in.MailHost), Port: in.MailPort, Username: strings.TrimSpace(in.MailUsername), From: in.MailFrom, Starttls: in.MailStarttls, CAPEM: in.MailCAPEM}
	switch pw := in.MailPassword; {
	case pw != "" && pw != "********":
		g.Password = pw
	case g.Username == "":
		// sending without authentication: no password needed
	case strings.EqualFold(g.Host, strings.TrimSpace(stored.Host)) && g.Username == strings.TrimSpace(stored.Username):
		g.Password = stored.Password
	default:
		return g, errL("sunucu ya da kullanıcı adı kayıtlı olandan farklı: kayıtlı parola başka bir sunucuya gönderilmez, sınama için parolayı girin", "the server or user name differs from the saved one: the saved password is not sent to another server, enter the password to test")
	}
	return g, nil
}

// SendTestMail sends a test e-mail to a single address from the outgoing mail server (does not enter the queue, synchronous).
func (s *NotifyService) SendTestMail(ctx context.Context, req MailTestRequest, actor string) (MailTestResult, error) {
	rcpts, err := normalizeMailRecipients([]string{req.To})
	if err != nil {
		return MailTestResult{}, err
	}
	if len(rcpts) != 1 {
		return MailTestResult{}, errL("sınama e-postası için bir alıcı adresi girin", "enter a recipient address for the test e-mail")
	}
	res := MailTestResult{To: rcpts[0], TestedAt: time.Now().UTC()}
	stored, err := loadGeneralMail(ctx, s.db())
	if err != nil && req.Settings == nil {
		res.Error, res.ErrorEN = err.Error(), errTextEN(err)
		return res, nil
	}
	g, err := mailTestSettings(stored, req)
	if err != nil {
		res.Error, res.ErrorEN = err.Error(), errTextEN(err)
		return res, nil
	}
	cfg, err := g.smtpConfig()
	if err != nil {
		res.Error, res.ErrorEN = err.Error(), errTextEN(err)
		return res, nil
	}
	res.Server, res.Security = cfg.Host+":"+strconv.Itoa(cfg.Port), cfg.Security
	n := notify.Notification{Kind: "test", Severity: notify.SeverityInfo, Test: true, Time: time.Now(), RuleID: "mail-server-test", MsgID: "MAIL_SERVER_TEST",
		Title:     "QubeSight giden e-posta testi",
		Summary:   "Bu bir sınama e-postasıdır. Ayarlar → Bildirimler → Giden e-posta sunucusu çalışıyor; alarm kurallarında belirlenen alıcılara posta bu sunucuyla gider.",
		TitleEN:   "QubeSight outgoing mail test",
		SummaryEN: "This is a test e-mail. The outgoing mail server in Alerts & Notification → Notification works; mail to the recipients set in alert rules goes through this server.",
		Fields:    []notify.Field{{Name: "Sunucu", Value: res.Server}, {Name: "Güvenlik", Value: cfg.Security}, {Name: "Gönderen", Value: cfg.From}, {Name: "Tetikleyen", Value: actor}}}
	fillNotifyEN(&n)
	n.Lang = s.language(ctx)
	mp := s.mailParts(ctx, n)
	started := time.Now()
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	sendErr := notify.SendEmail(cctx, cfg, notify.EmailMessage{Subject: mp.Subject, Text: mp.Text, HTML: mp.HTML, To: rcpts})
	res.DurationMS = time.Since(started).Milliseconds()
	res.OK = sendErr == nil
	if sendErr != nil {
		res.Error, res.ErrorEN = sendErr.Error(), errTextEN(sendErr)
	}
	return res, nil
}

func (a *Assurance) handleMailServerTest(w http.ResponseWriter, r *http.Request) {
	u, ok := requireRole(w, r, auth.RoleAdmin)
	if !ok {
		return
	}
	var req MailTestRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	res, err := a.Notify.SendTestMail(r.Context(), req, u.Username)
	if err != nil {
		writeJSONErrorFrom(w, http.StatusBadRequest, err)
		return
	}
	outcome := "success"
	if !res.OK {
		outcome = "failure"
	}
	a.auditReq(r, AuditCatNotify, "mail_server_tested", outcome, "mail_server", res.Server, map[string]any{"to": res.To, "ok": res.OK, "error": res.Error, "duration_ms": res.DurationMS})
	writeJSON(w, http.StatusOK, res)
}

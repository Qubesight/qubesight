// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/rand"
	"net/mail"
	"net/textproto"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/qubesight/control-plane/internal/notify"
	"github.com/qubesight/control-plane/internal/secrets"
)

// Notification subsystem: channels (SMTP, syslog, webhook, Slack, Teams, PagerDuty), the persistent send
// queue (outbox: retry/back off/dead letter), rate limiting and the forwarding of the self-audit stream to an external system with syslog/webhook.
// Secret values (password, webhook URL, routing key) are stored encrypted with AES-GCM
// and are never returned from the API.

// Channel kinds.
const (
	ChanSMTP      = "smtp"
	ChanSyslog    = "syslog"
	ChanWebhook   = "webhook"
	ChanSlack     = "slack"
	ChanTeams     = "teams"
	ChanPagerDuty = "pagerduty"
)

var channelTypes = map[string][]string{ // kind -> secret fields
	ChanSMTP:      {"password"},
	ChanSyslog:    {},
	ChanWebhook:   {"secret", "auth_header"},
	ChanSlack:     {"url"},
	ChanTeams:     {"url"},
	ChanPagerDuty: {"routing_key"},
}

// NotifyChannel is a notification channel (excluding secret values).
type NotifyChannel struct {
	ID              string          `json:"id"`
	Name            string          `json:"name"`
	Type            string          `json:"type"`
	Enabled         bool            `json:"enabled"`
	Config          map[string]any  `json:"config"`
	SecretsSet      map[string]bool `json:"secrets_set"`
	MinSeverity     string          `json:"min_severity"`
	Categories      []string        `json:"categories"`
	AuditForward    bool            `json:"audit_forward"`
	AuditCategories []string        `json:"audit_categories"`
	IncludeSQL      bool            `json:"include_sql"`
	RateLimitPerMin int             `json:"rate_limit_per_min"`
	LastTestAt      *time.Time      `json:"last_test_at"`
	LastTestOK      *bool           `json:"last_test_ok"`
	LastTestError   string          `json:"last_test_error"`
	LastTestErrorEN string          `json:"last_test_error_en,omitempty"` // the English of the saved Turkish text, translated when read
	CreatedBy       string          `json:"created_by"`
	CreatedAt       time.Time       `json:"created_at"`
	UpdatedAt       time.Time       `json:"updated_at"`
}

// ChannelInput is the create/update request. A field left empty in Secrets keeps the existing value.
type ChannelInput struct {
	Name            string            `json:"name"`
	Type            string            `json:"type"`
	Enabled         *bool             `json:"enabled"`
	Config          map[string]any    `json:"config"`
	Secrets         map[string]string `json:"secrets"`
	ClearSecrets    []string          `json:"clear_secrets"`
	MinSeverity     string            `json:"min_severity"`
	Categories      []string          `json:"categories"`
	AuditForward    *bool             `json:"audit_forward"`
	AuditCategories []string          `json:"audit_categories"`
	IncludeSQL      *bool             `json:"include_sql"`
	RateLimitPerMin int               `json:"rate_limit_per_min"`
}

type channelRuntime struct {
	NotifyChannel
	Secrets map[string]string
	// Recipients are the e-mail recipients specific to a queue row (the rule recipients); if filled they replace the channel's own recipients.
	Recipients []string
}

// NotifyService manages the channels and the send queue.
type NotifyService struct {
	db    func() *sql.DB
	audit *AuditService

	// Sender can be replaced for tests; the default is the real send.
	Sender func(ctx context.Context, ch channelRuntime, n notify.Notification) error
	// ActionResolver produces the notification's action links (with one-time tokens) at send time. Only the Ref of the actions is written to the queue:
	// the tokens are not visible in the queue (and in the Queue tab).
	ActionResolver func(ctx context.Context, ch channelRuntime, outboxID int64, n *notify.Notification)

	langCache notifyLangCache
	tplCache  notifyTplCache

	mu       sync.Mutex
	limiters map[string][]time.Time
	started  bool
	// MaxAttempts is the number of attempts of a notification before it falls into the dead letter.
	MaxAttempts int
	// BackoffBase is the delay of the first retry (can be shortened in tests).
	BackoffBase time.Duration
}

// NewNotifyService creates the service.
func NewNotifyService(db func() *sql.DB, audit *AuditService) *NotifyService {
	s := &NotifyService{db: db, audit: audit, limiters: map[string][]time.Time{}, MaxAttempts: 8, BackoffBase: 30 * time.Second}
	s.Sender = s.realSend
	return s
}

var errNoDB = errors.New("bildirim servisi için PostgreSQL bağlantısı gerekli")

func jsonOrEmpty(v any, empty string) []byte {
	b, err := json.Marshal(v)
	if err != nil || string(b) == "null" {
		return []byte(empty)
	}
	return b
}

func (s *NotifyService) newID() string {
	return "ch-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
}

// ---- validation ----

func cfgString(m map[string]any, k string) string {
	if v, ok := m[k]; ok {
		return strings.TrimSpace(fmt.Sprint(v))
	}
	return ""
}

// cfgBool reads a setting value as a boolean (true/"true"/1); false if absent or not recognised.
func cfgBool(m map[string]any, k string) bool {
	switch v := m[k].(type) {
	case bool:
		return v
	case string:
		return strings.EqualFold(strings.TrimSpace(v), "true")
	case float64:
		return v != 0
	}
	return false
}

func cfgInt(m map[string]any, k string, def int) int {
	switch v := m[k].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case int64:
		return int(v)
	case json.Number:
		n, _ := v.Int64()
		return int(n)
	case string:
		var n int
		if _, err := fmt.Sscan(v, &n); err == nil {
			return n
		}
	}
	return def
}

func cfgStrings(m map[string]any, k string) []string {
	var out []string
	switch v := m[k].(type) {
	case []any:
		for _, e := range v {
			if s := strings.TrimSpace(fmt.Sprint(e)); s != "" {
				out = append(out, s)
			}
		}
	case []string:
		for _, e := range v {
			if e = strings.TrimSpace(e); e != "" {
				out = append(out, e)
			}
		}
	case string:
		for _, e := range strings.Split(v, ",") {
			if e = strings.TrimSpace(e); e != "" {
				out = append(out, e)
			}
		}
	}
	return out
}

// buildSenders produces and validates the relevant sender settings from the runtime configuration.
func smtpConfigOf(ch channelRuntime) notify.SMTPConfig {
	return notify.SMTPConfig{Host: cfgString(ch.Config, "host"), Port: cfgInt(ch.Config, "port", 25), Security: cfgString(ch.Config, "security"),
		Username: cfgString(ch.Config, "username"), Password: ch.Secrets["password"], From: cfgString(ch.Config, "from"), To: cfgStrings(ch.Config, "to"),
		SubjectPrefix: cfgString(ch.Config, "subject_prefix"), CAFile: cfgString(ch.Config, "ca_file"), CAPEM: cfgString(ch.Config, "ca_pem"),
		InsecureSkipVerify: cfgBool(ch.Config, "insecure_skip_verify"), TimeoutSeconds: cfgInt(ch.Config, "timeout_seconds", 10)}
}

// maxSMTPChannelCAPEM is the upper bound of the CA PEM text per channel (more than enough for an in-house CA chain).
const maxSMTPChannelCAPEM = 64 << 10

func syslogConfigOf(ch channelRuntime) notify.SyslogConfig {
	return notify.SyslogConfig{Network: cfgString(ch.Config, "network"), Address: cfgString(ch.Config, "address"), Facility: cfgString(ch.Config, "facility"),
		AppName: cfgString(ch.Config, "app_name"), Hostname: cfgString(ch.Config, "hostname"), Format: cfgString(ch.Config, "format"),
		CAFile: cfgString(ch.Config, "ca_file"), CAPEM: cfgString(ch.Config, "ca_pem"), ServerName: cfgString(ch.Config, "server_name"),
		TimeoutSeconds: cfgInt(ch.Config, "timeout_seconds", 5)}
}

func webhookConfigOf(ch channelRuntime) notify.WebhookConfig {
	h := map[string]string{}
	if a := ch.Secrets["auth_header"]; a != "" {
		if i := strings.Index(a, ":"); i > 0 {
			h[strings.TrimSpace(a[:i])] = strings.TrimSpace(a[i+1:])
		} else {
			h["Authorization"] = a
		}
	}
	return notify.WebhookConfig{URL: cfgString(ch.Config, "url"), Secret: ch.Secrets["secret"], Headers: h, CAFile: cfgString(ch.Config, "ca_file"), TimeoutSeconds: cfgInt(ch.Config, "timeout_seconds", 10)}
}

// validateSMTPChannelTLS checks the certificate options for the channel's own SMTP server: the CA (PEM) must be valid and of reasonable size;
// the CA or the "verify" option is meaningless on an unencrypted (none) connection and is not silently stored.
func validateSMTPChannelTLS(c notify.SMTPConfig) error {
	if len(c.CAPEM) > maxSMTPChannelCAPEM {
		return errLf("CA sertifikası (PEM) çok büyük (en çok 64 KiB)", "the CA certificate (PEM) is too large (at most 64 KiB)")
	}
	if err := notify.ValidateCAPEM(c.CAPEM); err != nil {
		return errLf("CA sertifikası PEM biçiminde değil ya da geçerli sertifika içermiyor", "the CA certificate is not PEM or contains no valid certificate")
	}
	if c.Security == "none" && (c.CAPEM != "" || c.InsecureSkipVerify) {
		return errLf("CA sertifikası ve sertifika doğrulamasını atlama yalnız STARTTLS ya da TLS (SMTPS) ile kullanılır; güvenlik kipi 'Yok' iken boş bırakın",
			"the CA certificate and skipping certificate verification apply only with STARTTLS or TLS (SMTPS); leave them off when security is 'None'")
	}
	return nil
}

func validateChannel(ch *channelRuntime) error {
	if strings.TrimSpace(ch.Name) == "" {
		return errors.New("kanal adı zorunlu")
	}
	if _, ok := channelTypes[ch.Type]; !ok {
		return fmt.Errorf("bilinmeyen kanal türü: %s", ch.Type)
	}
	if ch.Config == nil {
		ch.Config = map[string]any{}
	}
	switch ch.Type {
	case ChanSMTP:
		c := smtpConfigOf(*ch)
		if c.Host == "" {
			// A channel with its own SMTP server left empty uses the outgoing e-mail server in Settings > General at send time (with the user/password
			// saved there); no credentials are written to the channel separately.
			if c.From != "" {
				if _, err := mail.ParseAddress(c.From); err != nil {
					return fmt.Errorf("gönderen adresi geçersiz: %w", err)
				}
			}
			if c.Username != "" {
				return errors.New("kendi SMTP sunucusu olmayan kanala kullanıcı adı girilmez: Bildirim sekmesindeki giden e-posta sunucusunun bilgileri kullanılır")
			}
		} else if err := c.Validate(); err != nil {
			return err
		} else if err := validateSMTPChannelTLS(c); err != nil {
			return err
		}
		if c.Host == "" && (c.CAPEM != "" || c.InsecureSkipVerify) {
			return errLf("kendi SMTP sunucusu olmayan kanala sertifika ayarı girilmez: Bildirim sekmesindeki giden e-posta sunucusunun CA sertifikası kullanılır",
				"a channel without its own SMTP server takes no certificate setting: the CA certificate of the outgoing mail server on the Notifications tab is used")
		}
		if len(c.To) == 0 {
			return errors.New("en az bir alıcı (to) zorunlu")
		}
		for _, a := range c.To {
			if _, err := mail.ParseAddress(a); err != nil || hasControlChar(a) {
				return fmt.Errorf("alıcı adresi geçersiz: %q", a)
			}
		}
		if c.Username != "" && c.Password == "" {
			return errors.New("kullanıcı adı verildiğinde parola zorunlu")
		}
	case ChanWebhook:
		c := webhookConfigOf(*ch)
		if err := c.Validate(); err != nil {
			return err
		}
	case ChanSyslog, ChanSlack, ChanTeams, ChanPagerDuty:
		if err := advChannelValidate(ch); err != nil {
			return err
		}
	}
	switch ch.MinSeverity {
	case "", "info", "low", "medium", "high", "critical":
	default:
		return errors.New("min_severity info|low|medium|high|critical olmalı")
	}
	if ch.AuditForward && ch.Type != ChanSyslog && ch.Type != ChanWebhook {
		return errors.New("denetim akışı yalnız syslog veya webhook kanalına iletilebilir")
	}
	return nil
}

// ---- CRUD ----

const channelColumns = `id, name, type, enabled, config, secret_enc, min_severity, categories, audit_forward, audit_categories, include_sql,
	rate_limit_per_min, last_test_at, last_test_ok, last_test_error, created_by, created_at, updated_at`

func scanChannel(sc interface{ Scan(...any) error }) (channelRuntime, error) {
	var ch channelRuntime
	var cfgRaw, catRaw, auditCatRaw []byte
	var secEnc string
	var testAt sql.NullTime
	var testOK sql.NullBool
	if err := sc.Scan(&ch.ID, &ch.Name, &ch.Type, &ch.Enabled, &cfgRaw, &secEnc, &ch.MinSeverity, &catRaw, &ch.AuditForward, &auditCatRaw, &ch.IncludeSQL,
		&ch.RateLimitPerMin, &testAt, &testOK, &ch.LastTestError, &ch.CreatedBy, &ch.CreatedAt, &ch.UpdatedAt); err != nil {
		return ch, err
	}
	if en := textEN(ch.LastTestError); en != ch.LastTestError {
		ch.LastTestErrorEN = en
	}
	ch.Config = map[string]any{}
	_ = json.Unmarshal(cfgRaw, &ch.Config)
	_ = json.Unmarshal(catRaw, &ch.Categories)
	_ = json.Unmarshal(auditCatRaw, &ch.AuditCategories)
	if ch.Categories == nil {
		ch.Categories = []string{}
	}
	if ch.AuditCategories == nil {
		ch.AuditCategories = []string{}
	}
	ch.Secrets = map[string]string{}
	if secEnc != "" {
		if plain, err := secrets.Decrypt(secEnc); err == nil {
			_ = json.Unmarshal([]byte(plain), &ch.Secrets)
		}
	}
	ch.SecretsSet = map[string]bool{}
	for _, k := range channelTypes[ch.Type] {
		ch.SecretsSet[k] = ch.Secrets[k] != ""
	}
	if testAt.Valid {
		t := testAt.Time.UTC()
		ch.LastTestAt = &t
	}
	if testOK.Valid {
		v := testOK.Bool
		ch.LastTestOK = &v
	}
	ch.CreatedAt, ch.UpdatedAt = ch.CreatedAt.UTC(), ch.UpdatedAt.UTC()
	return ch, nil
}

// ListChannels returns all the channels (without secret values).
func (s *NotifyService) ListChannels(ctx context.Context) ([]NotifyChannel, error) {
	rts, err := s.listRuntime(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]NotifyChannel, 0, len(rts))
	for _, r := range rts {
		if r.ID == RuleMailChannelID {
			continue // the rule recipients channel is not a user channel (the delivery summary is in Stats, its records are visible in the queue)
		}
		out = append(out, r.NotifyChannel)
	}
	return out, nil
}

func (s *NotifyService) listRuntime(ctx context.Context) ([]channelRuntime, error) {
	db := s.db()
	if db == nil {
		return nil, errNoDB
	}
	rows, err := db.QueryContext(ctx, `SELECT `+channelColumns+` FROM notification_channels ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []channelRuntime
	for rows.Next() {
		ch, err := scanChannel(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, ch)
	}
	return out, rows.Err()
}

func (s *NotifyService) getRuntime(ctx context.Context, id string) (channelRuntime, error) {
	db := s.db()
	if db == nil {
		return channelRuntime{}, errNoDB
	}
	return scanChannel(db.QueryRowContext(ctx, `SELECT `+channelColumns+` FROM notification_channels WHERE id = $1`, id))
}

// GetChannel returns a single channel.
func (s *NotifyService) GetChannel(ctx context.Context, id string) (NotifyChannel, error) {
	r, err := s.getRuntime(ctx, id)
	return r.NotifyChannel, err
}

func mergeSecrets(existing map[string]string, in map[string]string, clear []string, typ string) map[string]string {
	out := map[string]string{}
	allowed := map[string]bool{}
	for _, k := range channelTypes[typ] {
		allowed[k] = true
	}
	for k, v := range existing {
		if allowed[k] {
			out[k] = v
		}
	}
	for k, v := range in {
		if allowed[k] && v != "" {
			out[k] = v
		}
	}
	for _, k := range clear {
		delete(out, k)
	}
	return out
}

// channelSecretEndpoint is the endpoint identity the channel's saved secret values are sent to (see secret_endpoint.go): for e-mail the server, port,
// user and security mode; for webhook and PagerDuty the address. For Slack/Teams the secret value is the address itself, for syslog there is no secret value ("").
func channelSecretEndpoint(typ string, cfg map[string]any) string {
	rt := channelRuntime{NotifyChannel: NotifyChannel{Type: typ, Config: cfg}}
	switch typ {
	case ChanSMTP:
		c := smtpConfigOf(rt)
		// Certificate trust also enters the endpoint identity: changing the CA or turning off verification could cause the saved password to go
		// to a server in the middle; so the password is not sent to the new trust context without being re-entered.
		caSum := sha256.Sum256([]byte(strings.TrimSpace(c.CAPEM)))
		return strings.Join([]string{strings.ToLower(c.Host), fmt.Sprint(c.Port), strings.ToLower(c.Username), strings.ToLower(c.Security), hex.EncodeToString(caSum[:8]), fmt.Sprint(c.InsecureSkipVerify)}, "\x00")
	case ChanWebhook, ChanPagerDuty:
		return strings.TrimSpace(cfgString(cfg, "url"))
	}
	return ""
}

// keptSecretsForNewEndpoint returns the names of the saved secret values that would be kept without being re-entered (and without being deleted) although the endpoint identity changed.
// These are not sent to the new target: the administrator could capture the saved password/header by making it be sent to a server of their choice.
func keptSecretsForNewEndpoint(typ string, prevCfg, nextCfg map[string]any, existing, in map[string]string, clear []string) []string {
	if channelSecretEndpoint(typ, prevCfg) == channelSecretEndpoint(typ, nextCfg) {
		return nil
	}
	cleared := map[string]bool{}
	for _, k := range clear {
		cleared[k] = true
	}
	var kept []string
	for _, k := range channelTypes[typ] {
		if existing[k] != "" && in[k] == "" && !cleared[k] {
			kept = append(kept, k)
		}
	}
	return kept
}

// SaveChannel creates (if the id is empty) or updates the channel.
func (s *NotifyService) SaveChannel(ctx context.Context, id string, in ChannelInput, actor string) (NotifyChannel, error) {
	db := s.db()
	if db == nil {
		return NotifyChannel{}, errNoDB
	}
	if id == RuleMailChannelID {
		return NotifyChannel{}, errRuleMailChannelFixed
	}
	var cur channelRuntime
	creating := id == ""
	if !creating {
		var err error
		if cur, err = s.getRuntime(ctx, id); err != nil {
			return NotifyChannel{}, &locErr{tr: "kanal bulunamadı", en: "channel not found", cause: err}
		}
	} else {
		cur = channelRuntime{NotifyChannel: NotifyChannel{ID: s.newID(), Enabled: true, MinSeverity: "info", RateLimitPerMin: 60, CreatedBy: actor}, Secrets: map[string]string{}}
		cur.Type = in.Type
	}
	if !creating && in.Type != "" && in.Type != cur.Type {
		return NotifyChannel{}, errors.New("kanal türü değiştirilemez; yeni kanal oluşturun")
	}
	if in.Name != "" {
		cur.Name = strings.TrimSpace(in.Name)
	}
	prevConfig := cur.Config
	if in.Config != nil {
		cur.Config = in.Config
	}
	if in.Enabled != nil {
		cur.Enabled = *in.Enabled
	}
	if in.MinSeverity != "" {
		cur.MinSeverity = in.MinSeverity
	}
	if in.Categories != nil {
		cur.Categories = in.Categories
	}
	if in.AuditForward != nil {
		cur.AuditForward = *in.AuditForward
	}
	if in.AuditCategories != nil {
		cur.AuditCategories = in.AuditCategories
	}
	if in.IncludeSQL != nil {
		cur.IncludeSQL = *in.IncludeSQL
	}
	if in.RateLimitPerMin > 0 {
		cur.RateLimitPerMin = in.RateLimitPerMin
	}
	if !creating {
		clear := in.ClearSecrets
		if cur.Type == ChanSMTP && (cfgString(cur.Config, "host") == "" || cfgString(cur.Config, "username") == "") {
			// An e-mail channel whose own server is emptied uses the server in Settings > General with its own identity; a channel whose user name is emptied
			// sends without authentication (the password is sent only with a user name). In both the channel's old password is sent nowhere,
			// it is silently deleted; the save does not ask for re-entry (SEC-02 review).
			clear = append(append([]string{}, clear...), "password")
		}
		if kept := keptSecretsForNewEndpoint(cur.Type, prevConfig, cur.Config, cur.Secrets, in.Secrets, clear); len(kept) > 0 {
			return NotifyChannel{}, fmt.Errorf("kanalın sunucusu, adresi, kullanıcısı ya da sertifika ayarı değişti: kayıtlı gizli değer (%s) yeni hedefe gönderilmez; yeniden girin ya da silin", strings.Join(kept, ", "))
		}
		in.ClearSecrets = clear
	}
	cur.Secrets = mergeSecrets(cur.Secrets, in.Secrets, in.ClearSecrets, cur.Type)
	if err := validateChannel(&cur); err != nil {
		return NotifyChannel{}, err
	}
	secPlain, _ := json.Marshal(cur.Secrets)
	secEnc, err := secrets.Encrypt(string(secPlain))
	if err != nil {
		return NotifyChannel{}, err
	}
	if cur.Categories == nil {
		cur.Categories = []string{}
	}
	if cur.AuditCategories == nil {
		cur.AuditCategories = []string{}
	}
	if creating {
		_, err = db.ExecContext(ctx, `INSERT INTO notification_channels (id, name, type, enabled, config, secret_enc, min_severity, categories, audit_forward,
			audit_categories, include_sql, rate_limit_per_min, created_by) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)`,
			cur.ID, cur.Name, cur.Type, cur.Enabled, string(jsonOrEmpty(cur.Config, "{}")), secEnc, cur.MinSeverity, string(jsonOrEmpty(cur.Categories, "[]")),
			cur.AuditForward, string(jsonOrEmpty(cur.AuditCategories, "[]")), cur.IncludeSQL, cur.RateLimitPerMin, actor)
	} else {
		_, err = db.ExecContext(ctx, `UPDATE notification_channels SET name=$2, enabled=$3, config=$4, secret_enc=$5, min_severity=$6, categories=$7,
			audit_forward=$8, audit_categories=$9, include_sql=$10, rate_limit_per_min=$11, updated_at=NOW() WHERE id=$1`,
			cur.ID, cur.Name, cur.Enabled, string(jsonOrEmpty(cur.Config, "{}")), secEnc, cur.MinSeverity, string(jsonOrEmpty(cur.Categories, "[]")),
			cur.AuditForward, string(jsonOrEmpty(cur.AuditCategories, "[]")), cur.IncludeSQL, cur.RateLimitPerMin)
	}
	if err != nil {
		if strings.Contains(err.Error(), "notification_channels_name_key") {
			return NotifyChannel{}, errors.New("bu adla bir kanal zaten var")
		}
		return NotifyChannel{}, err
	}
	if cur.AuditForward {
		// A newly opened stream forwards only the events from now on (it does not carry the history and fill the SIEM).
		_, _ = db.ExecContext(ctx, `INSERT INTO notification_forward_state (channel_id, last_seq) VALUES ($1, COALESCE((SELECT max(seq) FROM audit_events), 0)) ON CONFLICT (channel_id) DO NOTHING`, cur.ID)
	}
	return s.GetChannel(ctx, cur.ID)
}

// errRuleMailChannelFixed: the rule recipients channel is not changed by the user; its server is set in Settings > General, its recipients in the rule.
var errRuleMailChannelFixed = errors.New("kural e-posta alıcıları kanalı sistem kanalıdır: sunucusu Ayarlar → Bildirimler → Giden e-posta sunucusu (SMTP) kartında, alıcıları alarm kuralında belirlenir")

// DeleteChannel deletes the channel (and its queue).
func (s *NotifyService) DeleteChannel(ctx context.Context, id string) error {
	db := s.db()
	if db == nil {
		return errNoDB
	}
	if id == RuleMailChannelID {
		return errRuleMailChannelFixed
	}
	res, err := db.ExecContext(ctx, `DELETE FROM notification_channels WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// ---- sending ----

func (s *NotifyService) realSend(ctx context.Context, ch channelRuntime, n notify.Notification) error {
	// Channels read by machines (syslog, webhook, PagerDuty) go with language-independent keys: the syslog/CEF and PagerDuty field keys
	// are Turkish field names, the text and values in the selected language; the webhook body carries both languages (*_en) and the selected language (lang). So when the language
	// changes SIEM parsers, automations and PagerDuty rules do not break. Channels read by humans (e-mail, Slack, Teams) are written in the selected
	// language.
	lang := s.language(ctx)
	n.Lang = lang
	switch ch.Type {
	case ChanSyslog, ChanPagerDuty:
		return s.advSendMachine(ctx, ch, n)
	case ChanWebhook:
		body, _ := json.Marshal(n)
		return notify.SendWebhook(ctx, webhookConfigOf(ch), body)
	}
	raw := n
	n = n.Localize(lang)
	switch ch.Type {
	case ChanSMTP:
		cfg, cerr := s.smtpConfigFor(ctx, ch)
		if cerr != nil {
			// The outgoing e-mail server is not configured/incomplete: retrying does not fix it; the record falls into the dead letter, the error is visible in the queue and in the
			// "Notification channel has a problem" alarm. When the setting is fixed it can be retried from the Queue tab.
			return &notify.PermanentError{Err: cerr}
		}
		mp := s.mailParts(ctx, raw)
		err := notify.SendEmail(ctx, cfg, notify.EmailMessage{Subject: mp.Subject, Text: mp.Text, HTML: mp.HTML})
		var te *textproto.Error
		if errors.As(err, &te) && te.Code >= 500 {
			return &notify.PermanentError{Err: err}
		}
		return err
	case ChanSlack, ChanTeams:
		return s.advSendChat(ctx, ch, n)
	}
	return &notify.PermanentError{Err: fmt.Errorf("bilinmeyen kanal türü: %s", ch.Type)}
}

// TestResult, kanal testinin sonucudur.
type TestResult struct {
	OK         bool      `json:"ok"`
	Error      string    `json:"error,omitempty"`
	ErrorEN    string    `json:"error_en,omitempty"` // the English of Error (EN UI); the server's response stays as it is
	DurationMS int64     `json:"duration_ms"`
	TestedAt   time.Time `json:"tested_at"`
	OutboxID   int64     `json:"outbox_id"`
}

// TestChannel sends a synchronous test notification to the channel and records the result.
func (s *NotifyService) TestChannel(ctx context.Context, id, actor string) (TestResult, error) {
	if id == RuleMailChannelID {
		return TestResult{}, errors.New("kural alıcıları kanalı Bildirim sekmesindeki SMTP kartının 'Sınama e-postası gönder' düğmesiyle sınanır")
	}
	ch, err := s.getRuntime(ctx, id)
	if err != nil {
		return TestResult{}, err
	}
	n := notify.Notification{Kind: "test", Severity: notify.SeverityInfo, Test: true, Time: time.Now(),
		Title: "QubeSight kanal testi", Summary: "Bu bir sınama bildirimidir. Kanal yapılandırması çalışıyor.",
		TitleEN: "QubeSight channel test", SummaryEN: "This is a test notification. The channel configuration works.",
		Fields: []notify.Field{{Name: "Kanal", NameEN: "Channel", Value: ch.Name}, {Name: "Tür", NameEN: "Type", Value: ch.Type}, {Name: "Tetikleyen", NameEN: "Triggered by", Value: actor}},
		RuleID: "channel-test", MsgID: "CHANNEL_TEST"}
	started := time.Now()
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	sendErr := s.Sender(cctx, ch, n)
	res := TestResult{OK: sendErr == nil, DurationMS: time.Since(started).Milliseconds(), TestedAt: time.Now().UTC()}
	if sendErr != nil {
		res.Error, res.ErrorEN = sendErr.Error(), errTextEN(sendErr)
	}
	db := s.db()
	payload, _ := json.Marshal(n)
	status := "sent"
	if sendErr != nil {
		status = "dead"
	}
	var outboxID int64
	if err := db.QueryRowContext(ctx, `INSERT INTO notification_outbox (channel_id, kind, ref, severity, payload, status, attempts, last_error, payload_sha256, sent_at)
		VALUES ($1,'test','channel-test','info',$2,$3,1,$4,$5, CASE WHEN $6::text = 'sent' THEN NOW() END) RETURNING id`,
		id, string(payload), status, res.Error, sha256hex(payload), status).Scan(&outboxID); err != nil {
		log.Printf("[notify] could not write the test record: %v", err)
	}
	res.OutboxID = outboxID
	if outboxID != 0 {
		_, _ = db.ExecContext(ctx, `INSERT INTO notification_attempts (outbox_id, channel_id, ok, error, duration_ms) VALUES ($1,$2,$3,$4,$5)`, outboxID, id, res.OK, res.Error, res.DurationMS)
	}
	_, _ = db.ExecContext(ctx, `UPDATE notification_channels SET last_test_at = NOW(), last_test_ok = $2, last_test_error = $3 WHERE id = $1`, id, res.OK, trunc(res.Error, 500))
	return res, nil
}

func sha256hex(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// DispatchOptions determines which channels the notification goes to.
type DispatchOptions struct {
	ChannelIDs []string // if empty all suitable channels
	Category   string   // for the channel category filter
	// Recipients are the e-mail recipients set in the alarm rule: if filled the notification also goes to these addresses, with the outgoing e-mail server in Settings > General,
	// through the queue of the rule recipients channel (independent of the channel selection).
	Recipients []string
	// MailIncludeSQL: the SQL text that triggered the alarm is added to the e-mail going to the rule recipients (the rule's mail_include_sql parameter;
	// off by default: SQL may carry sensitive values). For channels a separate setting: the channel's include_sql.
	MailIncludeSQL bool
}

func containsStr(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// Dispatch adds the notification to the persistent queue of the suitable channels (the sending is done in the background).
func (s *NotifyService) Dispatch(ctx context.Context, n notify.Notification, opt DispatchOptions) ([]int64, error) {
	db := s.db()
	if db == nil {
		return nil, errNoDB
	}
	chans, err := s.listRuntime(ctx)
	if err != nil {
		return nil, err
	}
	if n.Time.IsZero() {
		n.Time = time.Now().UTC()
	}
	fillNotifyEN(&n)
	var ids []int64
	for _, ch := range chans {
		if !ch.Enabled || ch.ID == RuleMailChannelID {
			continue
		}
		if len(opt.ChannelIDs) > 0 && !containsStr(opt.ChannelIDs, ch.ID) {
			continue
		}
		if notify.SeverityRank(n.Severity) < notify.SeverityRank(ch.MinSeverity) {
			continue
		}
		if opt.Category != "" && len(ch.Categories) > 0 && !containsStr(ch.Categories, opt.Category) {
			continue
		}
		p := n
		if !ch.IncludeSQL {
			p.RawSQL = "" // sensitive raw SQL is not sent by default
		}
		body, _ := json.Marshal(p)
		var id int64
		if err := db.QueryRowContext(ctx, `INSERT INTO notification_outbox (channel_id, kind, ref, dedupe_key, severity, payload, payload_sha256)
			VALUES ($1,$2,$3,$4,$5,$6,$7) RETURNING id`, ch.ID, firstNonEmpty(n.Kind, "alert"), n.RuleID, n.DedupKey, n.Severity, string(body), sha256hex(body)).Scan(&id); err != nil {
			return ids, err
		}
		ids = append(ids, id)
	}
	if len(opt.Recipients) > 0 {
		id, err := s.enqueueRuleMail(ctx, db, n, opt.Recipients, opt.MailIncludeSQL)
		if err != nil {
			return ids, err
		}
		if id != 0 {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// enqueueRuleMail writes the notification as a single queue row that will go to the rule recipients (the recipients stay on the row).
func (s *NotifyService) enqueueRuleMail(ctx context.Context, db *sql.DB, n notify.Notification, recipients []string, includeSQL bool) (int64, error) {
	rcpts, err := normalizeMailRecipients(recipients)
	if err != nil {
		return 0, err
	}
	if len(rcpts) == 0 {
		return 0, nil
	}
	if err := ensureRuleMailChannel(ctx, db); err != nil {
		return 0, err
	}
	p := n
	if !includeSQL {
		p.RawSQL = "" // sensitive raw SQL is not sent to e-mail recipients by default (turned on with mail_include_sql in the rule)
	}
	body, _ := json.Marshal(p)
	var id int64
	err = db.QueryRowContext(ctx, `INSERT INTO notification_outbox (channel_id, kind, ref, dedupe_key, severity, payload, payload_sha256, recipients)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8) RETURNING id`, RuleMailChannelID, firstNonEmpty(n.Kind, "alert"), n.RuleID, n.DedupKey, n.Severity, string(body), sha256hex(body),
		string(jsonOrEmpty(rcpts, "[]"))).Scan(&id)
	return id, err
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func (s *NotifyService) allow(chID string, perMin int) bool {
	if perMin <= 0 {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	cut := now.Add(-time.Minute)
	w := s.limiters[chID]
	i := 0
	for i < len(w) && w[i].Before(cut) {
		i++
	}
	w = w[i:]
	if len(w) >= perMin {
		s.limiters[chID] = w
		return false
	}
	s.limiters[chID] = append(w, now)
	return true
}

func (s *NotifyService) backoff(attempt int) time.Duration {
	d := s.BackoffBase
	for i := 1; i < attempt; i++ {
		d *= 2
		if d > 30*time.Minute {
			d = 30 * time.Minute
			break
		}
	}
	return d + time.Duration(rand.Int63n(int64(d)/10+1))
}

// ProcessDue sends the queue records that are due; returns the number of records processed.
func (s *NotifyService) ProcessDue(ctx context.Context) (int, error) {
	db := s.db()
	if db == nil {
		return 0, errNoDB
	}
	// While a disaster recovery is in progress the queue is not sent (it waits, goes when the recovery ends).
	if restoreHold(ctx, db, "notification sending") {
		return 0, nil
	}
	rows, err := db.QueryContext(ctx, `UPDATE notification_outbox SET status = 'sending', claimed_at = NOW() WHERE id IN (
		SELECT id FROM notification_outbox WHERE status = 'pending' AND next_attempt_at <= NOW() ORDER BY id LIMIT 25 FOR UPDATE SKIP LOCKED)
		RETURNING id, channel_id, kind, payload, attempts, recipients`)
	if err != nil {
		return 0, err
	}
	type job struct {
		id         int64
		chID       string
		kind       string
		payload    []byte
		attempts   int
		recipients []byte
	}
	var jobs []job
	for rows.Next() {
		var j job
		if rows.Scan(&j.id, &j.chID, &j.kind, &j.payload, &j.attempts, &j.recipients) == nil {
			jobs = append(jobs, j)
		}
	}
	rows.Close()
	cache := map[string]*channelRuntime{}
	for _, j := range jobs {
		ch := cache[j.chID]
		if ch == nil {
			c, err := s.getRuntime(ctx, j.chID)
			if err != nil {
				_, _ = db.ExecContext(ctx, `UPDATE notification_outbox SET status='dead', last_error=$2 WHERE id=$1`, j.id, "kanal bulunamadı")
				continue
			}
			cache[j.chID] = &c
			ch = &c
		}
		if !ch.Enabled {
			_, _ = db.ExecContext(ctx, `UPDATE notification_outbox SET status='pending', next_attempt_at = NOW() + interval '1 minute' WHERE id=$1`, j.id)
			continue
		}
		if !s.allow(ch.ID, ch.RateLimitPerMin) {
			// Rate limit: postpone for a minute without counting as an attempt.
			_, _ = db.ExecContext(ctx, `UPDATE notification_outbox SET status='pending', next_attempt_at = NOW() + interval '1 minute', last_error='hız sınırı' WHERE id=$1`, j.id)
			continue
		}
		var n notify.Notification
		if err := json.Unmarshal(j.payload, &n); err != nil {
			_, _ = db.ExecContext(ctx, `UPDATE notification_outbox SET status='dead', last_error=$2 WHERE id=$1`, j.id, "yük çözülemedi: "+err.Error())
			continue
		}
		run := *ch
		run.Recipients = nil
		_ = json.Unmarshal(j.recipients, &run.Recipients) // rule recipients (the channel's own recipients if empty)
		started := time.Now()
		cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		if s.ActionResolver != nil && len(n.Actions) > 0 {
			s.ActionResolver(cctx, run, j.id, &n)
		}
		sendErr := s.Sender(cctx, run, n)
		cancel()
		dur := time.Since(started).Milliseconds()
		attempts := j.attempts + 1
		errText := ""
		if sendErr != nil {
			errText = trunc(sendErr.Error(), 1000)
		}
		_, _ = db.ExecContext(ctx, `INSERT INTO notification_attempts (outbox_id, channel_id, ok, error, duration_ms) VALUES ($1,$2,$3,$4,$5)`, j.id, ch.ID, sendErr == nil, errText, dur)
		switch {
		case sendErr == nil:
			_, _ = db.ExecContext(ctx, `UPDATE notification_outbox SET status='sent', attempts=$2, sent_at=NOW(), last_error='' WHERE id=$1`, j.id, attempts)
		case !notify.IsRetryable(sendErr) || attempts >= s.MaxAttempts:
			_, _ = db.ExecContext(ctx, `UPDATE notification_outbox SET status='dead', attempts=$2, last_error=$3 WHERE id=$1`, j.id, attempts, errText)
		default:
			// Scheduling is done with the database clock (not affected by the client/server clock difference).
			_, _ = db.ExecContext(ctx, `UPDATE notification_outbox SET status='pending', attempts=$2, last_error=$3, next_attempt_at = NOW() + ($4::float8 * interval '1 second') WHERE id=$1`,
				j.id, attempts, errText, s.backoff(attempts).Seconds())
		}
	}
	return len(jobs), nil
}

// RetryOutbox puts a dead letter (or a pending one) back into the queue.
func (s *NotifyService) RetryOutbox(ctx context.Context, id int64) error {
	db := s.db()
	if db == nil {
		return errNoDB
	}
	res, err := db.ExecContext(ctx, `UPDATE notification_outbox SET status='pending', attempts=0, next_attempt_at=NOW(), last_error='' WHERE id=$1 AND status IN ('dead','pending')`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// OutboxItem is the queue record.
type OutboxItem struct {
	ID        int64  `json:"id"`
	ChannelID string `json:"channel_id"`
	Channel   string `json:"channel"`
	// ChannelCode / ChannelEN: for system channels (rule recipients) the language-independent code and the English name; "channel" is the stored (Turkish) name.
	// For user channels both are empty (the channel name is what the user wrote).
	ChannelCode string    `json:"channel_code,omitempty"`
	ChannelEN   string    `json:"channel_en,omitempty"`
	Kind        string    `json:"kind"`
	Ref         string    `json:"ref"`
	Severity    string    `json:"severity"`
	Status      string    `json:"status"`
	Attempts    int       `json:"attempts"`
	NextAt      time.Time `json:"next_attempt_at"`
	LastError   string    `json:"last_error"`
	Title       string    `json:"title"`
	// TitleEN / LastErrorEN: English counterparts (the title from the notification's title_en field, the error text from the translation of package phrases);
	// since the title is stored in the installation language the English UI uses these. If absent the Turkish field is shown.
	TitleEN     string     `json:"title_en,omitempty"`
	LastErrorEN string     `json:"last_error_en,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	SentAt      *time.Time `json:"sent_at"`
	// Recipients are the e-mail recipients specific to the row (the rule recipients); empty in rows that go with the channel's own recipients.
	Recipients []string `json:"recipients,omitempty"`
}

// ListOutbox returns the queue/delivery history.
func (s *NotifyService) ListOutbox(ctx context.Context, channelID, status string, limit int) ([]OutboxItem, error) {
	db := s.db()
	if db == nil {
		return nil, errNoDB
	}
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	q := `SELECT o.id, o.channel_id, coalesce(c.name,''), o.kind, o.ref, o.severity, o.status, o.attempts, o.next_attempt_at, o.last_error,
		coalesce(o.payload->>'title',''), coalesce(o.payload->>'title_en',''), o.created_at, o.sent_at, o.recipients FROM notification_outbox o LEFT JOIN notification_channels c ON c.id = o.channel_id WHERE 1=1`
	var args []any
	if channelID != "" {
		args = append(args, channelID)
		q += fmt.Sprintf(" AND o.channel_id = $%d", len(args))
	}
	if status != "" {
		args = append(args, status)
		q += fmt.Sprintf(" AND o.status = $%d", len(args))
	}
	q += fmt.Sprintf(" ORDER BY o.id DESC LIMIT %d", limit)
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OutboxItem
	for rows.Next() {
		var it OutboxItem
		var sent sql.NullTime
		var rcpts []byte
		if err := rows.Scan(&it.ID, &it.ChannelID, &it.Channel, &it.Kind, &it.Ref, &it.Severity, &it.Status, &it.Attempts, &it.NextAt, &it.LastError, &it.Title, &it.TitleEN, &it.CreatedAt, &sent, &rcpts); err != nil {
			return nil, err
		}
		it.fillEN()
		_ = json.Unmarshal(rcpts, &it.Recipients)
		if sent.Valid {
			t := sent.Time.UTC()
			it.SentAt = &t
		}
		it.NextAt, it.CreatedAt = it.NextAt.UTC(), it.CreatedAt.UTC()
		out = append(out, it)
	}
	return out, rows.Err()
}

// ChannelStats is the delivery summary of a channel (evidence: "are problems being reported?").
type ChannelStats struct {
	ChannelID string `json:"channel_id"`
	Name      string `json:"name"`
	// Code / NameEN: for system channels (rule recipients) the language-independent code and the English name; empty for user channels.
	Code          string        `json:"code,omitempty"`
	NameEN        string        `json:"name_en,omitempty"`
	Type          string        `json:"type"`
	Enabled       bool          `json:"enabled"`
	Pending       int64         `json:"pending"`
	Sent24h       int64         `json:"sent_24h"`
	Dead24h       int64         `json:"dead_24h"`
	SentTotal     int64         `json:"sent_total"`
	LastSuccessAt *time.Time    `json:"last_success_at"`
	LastError     string        `json:"last_error"`
	LastTestOK    *bool         `json:"last_test_ok"`
	LastTestAt    *time.Time    `json:"last_test_at"`
	Forward       *ForwardStats `json:"forward,omitempty"`
}

// ForwardStats is the state of the self-audit stream.
type ForwardStats struct {
	Enabled    bool       `json:"enabled"`
	Categories []string   `json:"categories"`
	LastSeq    int64      `json:"last_seq"`
	HeadSeq    int64      `json:"head_seq"`
	Backlog    int64      `json:"backlog"`
	Sent       int64      `json:"sent_count"`
	Failed     int64      `json:"failed_count"`
	LastSentAt *time.Time `json:"last_sent_at"`
	LastError  string     `json:"last_error"`
}

// Stats computes the delivery and stream summaries of all channels.
func (s *NotifyService) Stats(ctx context.Context) ([]ChannelStats, error) {
	db := s.db()
	if db == nil {
		return nil, errNoDB
	}
	chans, err := s.listRuntime(ctx)
	if err != nil {
		return nil, err
	}
	var head int64
	_ = db.QueryRowContext(ctx, `SELECT COALESCE(max(seq), 0) FROM audit_events`).Scan(&head)
	out := make([]ChannelStats, 0, len(chans))
	for _, ch := range chans {
		st := ChannelStats{ChannelID: ch.ID, Name: ch.Name, Type: ch.Type, Enabled: ch.Enabled, LastTestOK: ch.LastTestOK, LastTestAt: ch.LastTestAt}
		if code, name, ok := systemChannelLabel(ch.ID); ok {
			st.Name, st.Code, st.NameEN = name.TR, code, name.EN
		}
		var lastOK sql.NullTime
		_ = db.QueryRowContext(ctx, `SELECT
			count(*) FILTER (WHERE status IN ('pending','sending')),
			count(*) FILTER (WHERE status = 'sent' AND created_at > NOW() - interval '24 hours'),
			count(*) FILTER (WHERE status = 'dead' AND created_at > NOW() - interval '24 hours'),
			count(*) FILTER (WHERE status = 'sent'),
			max(sent_at) FILTER (WHERE status = 'sent'),
			COALESCE((SELECT last_error FROM notification_outbox WHERE channel_id = $1 AND last_error <> '' ORDER BY id DESC LIMIT 1), '')
			FROM notification_outbox WHERE channel_id = $1`, ch.ID).Scan(&st.Pending, &st.Sent24h, &st.Dead24h, &st.SentTotal, &lastOK, &st.LastError)
		if lastOK.Valid {
			t := lastOK.Time.UTC()
			st.LastSuccessAt = &t
		}
		if ch.AuditForward {
			fs := &ForwardStats{Enabled: ch.Enabled, Categories: ch.AuditCategories, HeadSeq: head}
			var sent sql.NullTime
			_ = db.QueryRowContext(ctx, `SELECT last_seq, sent_count, failed_count, last_sent_at, last_error FROM notification_forward_state WHERE channel_id = $1`, ch.ID).Scan(&fs.LastSeq, &fs.Sent, &fs.Failed, &sent, &fs.LastError)
			if sent.Valid {
				t := sent.Time.UTC()
				fs.LastSentAt = &t
			}
			fs.Backlog = head - fs.LastSeq
			if fs.Backlog < 0 {
				fs.Backlog = 0
			}
			st.Forward = fs
		}
		out = append(out, st)
	}
	return out, nil
}

// ---- self-audit stream ----

func auditToNotification(ev AuditEvent) notify.Notification {
	sev := notify.SeverityInfo
	switch ev.Severity {
	case "warning", "medium":
		sev = notify.SeverityMedium
	case "high":
		sev = notify.SeverityHigh
	case "critical":
		sev = notify.SeverityCritical
	case "low", "notice":
		sev = notify.SeverityLow
	}
	title := fmt.Sprintf("%s %s", ev.Category, ev.Action)
	text := strings.TrimSpace(fmt.Sprintf("%s (%s) %s %s %s", ev.Actor, ev.ActorRole, ev.Action, ev.TargetType, ev.TargetID))
	fields := []notify.Field{
		{Name: "seq", Value: fmt.Sprint(ev.Seq)}, {Name: "hash", Value: ev.RowHash}, {Name: "actor", Value: ev.Actor}, {Name: "role", Value: ev.ActorRole},
		{Name: "outcome", Value: ev.Outcome}, {Name: "src", Value: ev.SourceIP}, {Name: "target", Value: strings.TrimSpace(ev.TargetType + " " + ev.TargetID)},
	}
	if ev.HTTPPath != "" {
		fields = append(fields, notify.Field{Name: "request", Value: fmt.Sprintf("%s %s %d", ev.HTTPMethod, ev.HTTPPath, ev.HTTPStatus)})
	}
	return notify.Notification{Kind: "audit", Severity: sev, Title: title, Summary: text, Fields: fields, Time: ev.OccurredAt,
		MsgID: strings.ToUpper(ev.Category + "_" + ev.Action), RuleID: ev.Category + "." + ev.Action}
}

// ForwardAudit forwards the new self-audit events to all stream channels. Each channel continues from its own cursor
// (last_seq); on error the cursor does not advance and it is retried in the next round.
func (s *NotifyService) ForwardAudit(ctx context.Context) (int, error) {
	db := s.db()
	if db == nil || s.audit == nil {
		return 0, errNoDB
	}
	// The steps read the cursor -> send -> advance the cursor are on a single replica: otherwise the same records would go to the SIEM twice.
	release, ok, err := clusterTryLock(ctx, db, lockAuditForward)
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, nil
	}
	defer release()
	chans, err := s.listRuntime(ctx)
	if err != nil {
		return 0, err
	}
	total := 0
	for _, ch := range chans {
		if !ch.Enabled || !ch.AuditForward {
			continue
		}
		var last int64
		err := db.QueryRowContext(ctx, `SELECT last_seq FROM notification_forward_state WHERE channel_id = $1`, ch.ID).Scan(&last)
		if errors.Is(err, sql.ErrNoRows) {
			_ = db.QueryRowContext(ctx, `SELECT COALESCE(max(seq), 0) FROM audit_events`).Scan(&last)
			_, _ = db.ExecContext(ctx, `INSERT INTO notification_forward_state (channel_id, last_seq) VALUES ($1, $2) ON CONFLICT DO NOTHING`, ch.ID, last)
		} else if err != nil {
			return total, err
		}
		evs, _, err := s.audit.List(ctx, AuditFilter{AfterSeq: last, Limit: 200})
		if err != nil {
			return total, err
		}
		if len(evs) == 0 {
			continue
		}
		var send []AuditEvent
		maxSeq := last
		for _, ev := range evs {
			if ev.Seq > maxSeq {
				maxSeq = ev.Seq
			}
			if len(ch.AuditCategories) == 0 || containsStr(ch.AuditCategories, ev.Category) {
				send = append(send, ev)
			}
		}
		sort.Slice(send, func(i, j int) bool { return send[i].Seq < send[j].Seq })
		sentN, sendErr := s.forwardBatch(ctx, ch, send)
		if sendErr != nil && sentN < len(send) {
			// Advance the cursor only up to the last event sent successfully.
			if sentN > 0 {
				maxSeq = send[sentN-1].Seq
			} else {
				maxSeq = last
			}
		}
		if maxSeq > last || sentN > 0 || sendErr != nil {
			errText := ""
			if sendErr != nil {
				errText = trunc(sendErr.Error(), 500)
			}
			failed := 0
			if sendErr != nil {
				failed = 1
			}
			_, _ = db.ExecContext(ctx, `UPDATE notification_forward_state SET last_seq = $2, sent_count = sent_count + $3, failed_count = failed_count + $4,
				last_sent_at = CASE WHEN $3 > 0 THEN NOW() ELSE last_sent_at END, last_error = $5, updated_at = NOW() WHERE channel_id = $1`, ch.ID, maxSeq, sentN, failed, errText)
		}
		total += sentN
	}
	return total, nil
}

func (s *NotifyService) forwardBatch(ctx context.Context, ch channelRuntime, evs []AuditEvent) (int, error) {
	if len(evs) == 0 {
		return 0, nil
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	switch ch.Type {
	case ChanSyslog:
		return s.advForwardSyslog(cctx, ch, evs)
	case ChanWebhook:
		body, _ := json.Marshal(map[string]any{"source": "qubesight", "type": "audit", "events": evs})
		if err := notify.SendWebhook(cctx, webhookConfigOf(ch), body); err != nil {
			return 0, err
		}
		return len(evs), nil
	}
	return 0, fmt.Errorf("kanal türü akış desteklemiyor: %s", ch.Type)
}

// notification_attempts is the detail of each send attempt (the delivery record is in notification_outbox and is not touched). No screen
// reads it and it used to be cleaned only when a channel was deleted: rows older than attemptRetention are deleted hourly, the table does not grow without bound.
const (
	attemptRetention  = 90 * 24 * time.Hour
	attemptPruneEvery = time.Hour
)

// PruneAttempts deletes the send attempt rows exceeding the retention period; returns the number of rows deleted.
func (s *NotifyService) PruneAttempts(ctx context.Context) (int64, error) {
	db := s.db()
	if db == nil {
		return 0, nil
	}
	pctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	res, err := db.ExecContext(pctx, `DELETE FROM notification_attempts WHERE attempted_at < $1`, time.Now().Add(-attemptRetention))
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// Start starts the sending and stream loops.
func (s *NotifyService) Start(ctx context.Context) {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return
	}
	s.started = true
	s.mu.Unlock()
	if db := s.db(); db != nil {
		// Take back the 'sending' records left over from a crashed process. The records another instance (e.g. the previous version running side by side
		// during an update) is sending right now are not touched: those whose claimed_at stamp is within the last 2 minutes tell them apart.
		_, _ = db.ExecContext(ctx, `UPDATE notification_outbox SET status='pending' WHERE status='sending' AND (claimed_at IS NULL OR claimed_at < NOW() - interval '2 minutes')`)
	}
	go func() {
		t := time.NewTicker(2 * time.Second)
		defer t.Stop()
		var lastPrune time.Time
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if _, err := s.ProcessDue(ctx); err != nil && ctx.Err() == nil {
					log.Printf("[notify] could not process the queue: %v", err)
				}
				if time.Since(lastPrune) >= attemptPruneEvery {
					lastPrune = time.Now()
					if n, err := s.PruneAttempts(ctx); err != nil && ctx.Err() == nil {
						log.Printf("[notify] could not delete the old delivery attempts: %v", err)
					} else if n > 0 {
						log.Printf("[notify] %d old delivery attempt records deleted", n)
					}
					// Send queue: FINISHED rows (sent/dead) exceeding the retention period are deleted in batches; a pending one is never deleted.
					if n, err := s.PruneOutbox(ctx, time.Now().Add(-outboxRetention)); err != nil && ctx.Err() == nil {
						log.Printf("[notify] could not delete the old queue records: %v", err)
					} else if n > 0 {
						log.Printf("[notify] %d old queue records (sent/abandoned, older than %d days) deleted", n, outboxRetentionDays())
					}
				}
			}
		}
	}()
	go func() {
		t := time.NewTicker(3 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if _, err := s.ForwardAudit(ctx); err != nil && ctx.Err() == nil {
					log.Printf("[notify] self-audit stream: %v", err)
				}
			}
		}
	}()
}

// ListOutboxByAlert returns the notification deliveries of an alarm.
func (s *NotifyService) ListOutboxByAlert(ctx context.Context, alertID int64, limit int) ([]OutboxItem, error) {
	db := s.db()
	if db == nil {
		return nil, errNoDB
	}
	rows, err := db.QueryContext(ctx, `SELECT o.id, o.channel_id, coalesce(c.name,''), o.kind, o.ref, o.severity, o.status, o.attempts, o.next_attempt_at, o.last_error,
		coalesce(o.payload->>'title',''), coalesce(o.payload->>'title_en',''), o.created_at, o.sent_at, o.recipients FROM notification_outbox o LEFT JOIN notification_channels c ON c.id = o.channel_id
		WHERE (o.payload->>'alert_id')::bigint = $1 ORDER BY o.id DESC LIMIT $2`, alertID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OutboxItem
	for rows.Next() {
		var it OutboxItem
		var sent sql.NullTime
		var rcpts []byte
		if err := rows.Scan(&it.ID, &it.ChannelID, &it.Channel, &it.Kind, &it.Ref, &it.Severity, &it.Status, &it.Attempts, &it.NextAt, &it.LastError, &it.Title, &it.TitleEN, &it.CreatedAt, &sent, &rcpts); err != nil {
			return nil, err
		}
		it.fillEN()
		_ = json.Unmarshal(rcpts, &it.Recipients)
		if sent.Valid {
			t := sent.Time.UTC()
			it.SentAt = &t
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// fillEN completes the row's English counterparts: the error text is translated from Turkish package phrases; if it is not different from the Turkish the field stays empty.
func (it *OutboxItem) fillEN() {
	if code, name, ok := systemChannelLabel(it.ChannelID); ok {
		it.Channel, it.ChannelCode, it.ChannelEN = name.TR, code, name.EN
	}
	if it.LastError != "" {
		if en := textEN(it.LastError); en != it.LastError {
			it.LastErrorEN = en
		}
	}
	if it.TitleEN == it.Title {
		it.TitleEN = ""
	}
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/notify"
)

// Notification templates (Settings -> Notifications -> Notification templates): the subject of the alarm e-mail, the HTML and plain-text bodies, and the MSG part of the outgoing syslog
// message. Applied to all e-mail sends (channel, rule recipients, SMTP test e-mail) and all syslog sends (alarm,
// test, self-audit stream). A template error does not stop the send: that part goes in the built-in form and the error is written to the log. Read: alarm
// reader roles; change: admin. A change is written to the self-audit (notify) with the length and SHA-256 digest of each part.

// NotifyTemplates are the saved templates and the last-change information.
type NotifyTemplates struct {
	notify.TemplateSet
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
	UpdatedBy string     `json:"updated_by,omitempty"`
}

type notifyTplCache struct {
	mu  sync.Mutex
	set *notify.TemplateSet
	at  time.Time
}

func loadNotifyTemplates(ctx context.Context, db *sql.DB) (NotifyTemplates, error) {
	var out NotifyTemplates
	if db == nil {
		return out, errNoDB
	}
	var at sql.NullTime
	err := db.QueryRowContext(ctx, `SELECT tpl_mail_subject, tpl_mail_html, tpl_mail_text, tpl_syslog, tpl_syslog_no_sd, tpl_updated_at, tpl_updated_by
		FROM notification_settings WHERE id = 0`).Scan(&out.MailSubject, &out.MailHTML, &out.MailText, &out.Syslog, &out.SyslogNoSD, &at, &out.UpdatedBy)
	if errors.Is(err, sql.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	if at.Valid {
		t := at.Time.UTC()
		out.UpdatedAt = &t
	}
	return out, nil
}

// templates are the templates used when sending (the same short cache as the language setting). If they cannot be read the last known, and if there are none the built-in form.
func (s *NotifyService) templates(ctx context.Context) notify.TemplateSet {
	s.tplCache.mu.Lock()
	defer s.tplCache.mu.Unlock()
	if s.tplCache.set != nil && time.Since(s.tplCache.at) < notifyLangCacheTTL {
		return *s.tplCache.set
	}
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	t, err := loadNotifyTemplates(cctx, s.db())
	if err != nil {
		if s.tplCache.set != nil {
			return *s.tplCache.set
		}
		return notify.TemplateSet{}
	}
	set := t.TemplateSet.Normalize()
	s.tplCache.set, s.tplCache.at = &set, time.Now()
	return set
}

// mailParts are the subject and bodies of the e-mail (n is not localized, Lang is filled). Template errors are written to the log, the part stays built-in.
func (s *NotifyService) mailParts(ctx context.Context, n notify.Notification) notify.MailParts {
	mp := s.templates(ctx).RenderMail(n)
	for _, err := range mp.Errors {
		log.Printf("notify: e-mail template error (the built-in format was used): %v", err)
	}
	return mp
}

// syslogMessage is the notification's syslog message (template applied; an error is written to the log, the built-in MSG stays).
func (s *NotifyService) syslogMessage(ctx context.Context, n notify.Notification, cfg notify.SyslogConfig) notify.SyslogMessage {
	m, err := s.templates(ctx).RenderSyslog(n, cfg)
	if err != nil {
		log.Printf("notify: syslog template error (the built-in format was used): %v", err)
	}
	return m
}

func (s *NotifyService) saveTemplates(ctx context.Context, t notify.TemplateSet, actor string) (NotifyTemplates, error) {
	db := s.db()
	if db == nil {
		return NotifyTemplates{}, errNoDB
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO notification_settings (id, tpl_mail_subject, tpl_mail_html, tpl_mail_text, tpl_syslog, tpl_syslog_no_sd, tpl_updated_at, tpl_updated_by)
		VALUES (0, $1, $2, $3, $4, $5, NOW(), $6)
		ON CONFLICT (id) DO UPDATE SET tpl_mail_subject = EXCLUDED.tpl_mail_subject, tpl_mail_html = EXCLUDED.tpl_mail_html,
			tpl_mail_text = EXCLUDED.tpl_mail_text, tpl_syslog = EXCLUDED.tpl_syslog, tpl_syslog_no_sd = EXCLUDED.tpl_syslog_no_sd,
			tpl_updated_at = NOW(), tpl_updated_by = EXCLUDED.tpl_updated_by`,
		t.MailSubject, t.MailHTML, t.MailText, t.Syslog, t.SyslogNoSD, actor); err != nil {
		return NotifyTemplates{}, err
	}
	s.tplCache.mu.Lock()
	set := t
	s.tplCache.set, s.tplCache.at = &set, time.Now()
	s.tplCache.mu.Unlock()
	return loadNotifyTemplates(ctx, db)
}

func tplDigest(src string) map[string]any {
	if src == "" {
		return map[string]any{"custom": false}
	}
	h := sha256.Sum256([]byte(src))
	return map[string]any{"custom": true, "length": len(src), "sha256": hex.EncodeToString(h[:])}
}

func (a *Assurance) handleNotifyTemplatesGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, alertReaderRoles...); !ok {
		return
	}
	t, err := loadNotifyTemplates(r.Context(), a.Notify.db())
	if err != nil {
		writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("bildirim şablonları okunamadı: ", "the notification templates could not be read: ", err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"templates": t, "examples": notify.ExampleTemplates(), "variables": notify.TemplateVariables()})
}

func (a *Assurance) handleNotifyTemplatesPut(w http.ResponseWriter, r *http.Request) {
	u, ok := requireRole(w, r, auth.RoleAdmin)
	if !ok {
		return
	}
	var req notify.TemplateSet
	if !decodeJSON(w, r, &req) {
		return
	}
	req = req.Normalize()
	if errs := req.Validate(); len(errs) > 0 {
		msg := L("şablon hatalı; düzeltip yeniden kaydedin (önceki şablonlar geçerli kalır)", "a template is invalid; fix it and save again (the previous templates stay in effect)")
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "failed", "error": msg.TR, "detail": msg.TR, "error_en": msg.EN, "detail_en": msg.EN, "errors": errs})
		return
	}
	before, _ := loadNotifyTemplates(r.Context(), a.Notify.db())
	t, err := a.Notify.saveTemplates(r.Context(), req, u.Username)
	detail := map[string]any{
		"mail_subject": tplDigest(req.MailSubject), "mail_html": tplDigest(req.MailHTML), "mail_text": tplDigest(req.MailText),
		"syslog": tplDigest(req.Syslog), "syslog_no_sd": req.SyslogNoSD,
		"changed": changedTemplateParts(before.TemplateSet.Normalize(), req),
	}
	if err != nil {
		detail["error"] = err.Error()
		a.auditReq(r, AuditCatNotify, "notification_templates_changed", "failure", "notification_settings", "templates", detail)
		writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("bildirim şablonları kaydedilemedi: ", "the notification templates could not be saved: ", err))
		return
	}
	a.auditReq(r, AuditCatNotify, "notification_templates_changed", "success", "notification_settings", "templates", detail)
	writeJSON(w, http.StatusOK, map[string]any{"templates": t})
}

func changedTemplateParts(a, b notify.TemplateSet) []string {
	var out []string
	if a.MailSubject != b.MailSubject {
		out = append(out, notify.TplMailSubject)
	}
	if a.MailHTML != b.MailHTML {
		out = append(out, notify.TplMailHTML)
	}
	if a.MailText != b.MailText {
		out = append(out, notify.TplMailText)
	}
	if a.Syslog != b.Syslog || a.SyslogNoSD != b.SyslogNoSD {
		out = append(out, notify.TplSyslog)
	}
	return out
}

// handleNotifyTemplatesPreview renders the given (possibly unsaved) templates with a sample alarm: subject, HTML, text and the syslog
// line in two formats; a faulty part comes with the built-in output and is listed by name in errors. Nothing is sent, nothing is saved.
func (a *Assurance) handleNotifyTemplatesPreview(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, alertReaderRoles...); !ok {
		return
	}
	var req struct {
		notify.TemplateSet
		Lang     string `json:"lang"`
		Format   string `json:"format"`
		Resolved bool   `json:"resolved"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	set := req.TemplateSet.Normalize()
	errs := set.Validate()
	n := notify.SampleNotification()
	n.Resolved = req.Resolved
	n.Lang = notify.NormalizeLang(req.Lang)
	if strings.TrimSpace(req.Lang) == "" {
		n.Lang = a.Notify.language(r.Context())
	}
	format := "rfc5424"
	if req.Format == "cef" {
		format = "cef"
	}
	cfg := notify.SyslogConfig{Format: format, AppName: "qubesight", Hostname: "qubesight-lab"}
	mp := set.RenderMail(n)
	m, _ := set.RenderSyslog(n, cfg)
	m.Timestamp = n.Time
	if errs == nil {
		errs = []notify.TemplateError{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"subject": mp.Subject, "html": mp.HTML, "text": mp.Text, "syslog": notify.FormatSyslog(cfg, m), "format": format, "lang": n.Lang, "errors": errs,
	})
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/notify"
)

// Notification language (Alarms and Notification -> Notification -> Notification language): alarm and test notifications (e-mail, Slack, Teams, PagerDuty, webhook,
// syslog text) and the report delivery e-mail and PDF are written in this language. A record that enters the queue carries both languages; the language is
// chosen at send time, when the setting changes pending records also go in the new language. Syslog/CEF keys are independent of the language (SIEM parsers are not broken).

// NotifyLanguage is the notification language setting.
type NotifyLanguage struct {
	Language  string     `json:"language"` // tr | en
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
	UpdatedBy string     `json:"updated_by,omitempty"`
}

// notifyLangCacheTTL: the language is read at every send; a short cache so as not to go to PostgreSQL for every record on a busy queue. When the setting
// is saved this node's cache is refreshed immediately, the other nodes' at the latest after this time.
const notifyLangCacheTTL = 15 * time.Second

type notifyLangCache struct {
	mu   sync.Mutex
	lang string
	at   time.Time
}

func loadNotifyLanguage(ctx context.Context, db *sql.DB) (NotifyLanguage, error) {
	// If the setting is not saved, the installation's language (QUBESIGHT_DEFAULT_LANGUAGE), and if that is missing too, Turkish.
	out := NotifyLanguage{Language: notify.LangTR}
	if d := notify.DefaultLang(); d != "" {
		out.Language = d
	}
	if db == nil {
		return out, errNoDB
	}
	var lang, by string
	var at time.Time
	err := db.QueryRowContext(ctx, `SELECT language, updated_at, updated_by FROM notification_settings WHERE id = 0`).Scan(&lang, &at, &by)
	if errors.Is(err, sql.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	at = at.UTC()
	out.Language, out.UpdatedAt, out.UpdatedBy = notify.NormalizeLang(lang), &at, by
	return out, nil
}

// language is the send language of the notifications. If it cannot be read (the database is temporarily unavailable) the last known language, and if there is none Turkish, is used:
// a notification is not held up because of the language.
func (s *NotifyService) language(ctx context.Context) string {
	s.langCache.mu.Lock()
	defer s.langCache.mu.Unlock()
	if s.langCache.lang != "" && time.Since(s.langCache.at) < notifyLangCacheTTL {
		return s.langCache.lang
	}
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	l, err := loadNotifyLanguage(cctx, s.db())
	if err != nil {
		if s.langCache.lang != "" {
			return s.langCache.lang
		}
		return notify.LangTR
	}
	s.langCache.lang, s.langCache.at = l.Language, time.Now()
	return l.Language
}

func (s *NotifyService) saveLanguage(ctx context.Context, lang, actor string) (NotifyLanguage, error) {
	db := s.db()
	if db == nil {
		return NotifyLanguage{}, errNoDB
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO notification_settings (id, language, updated_at, updated_by) VALUES (0, $1, NOW(), $2)
		ON CONFLICT (id) DO UPDATE SET language = EXCLUDED.language, updated_at = NOW(), updated_by = EXCLUDED.updated_by`, lang, actor); err != nil {
		return NotifyLanguage{}, err
	}
	s.langCache.mu.Lock()
	s.langCache.lang, s.langCache.at = lang, time.Now()
	s.langCache.mu.Unlock()
	return loadNotifyLanguage(ctx, db)
}

func (a *Assurance) handleNotifyLanguageGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, alertReaderRoles...); !ok {
		return
	}
	l, err := loadNotifyLanguage(r.Context(), a.Notify.db())
	if err != nil {
		writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("bildirim dili okunamadı: ", "the notification language could not be read: ", err))
		return
	}
	writeJSON(w, http.StatusOK, l)
}

func (a *Assurance) handleNotifyLanguagePut(w http.ResponseWriter, r *http.Request) {
	u, ok := requireRole(w, r, auth.RoleAdmin)
	if !ok {
		return
	}
	var req struct {
		Language string `json:"language"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	lang := strings.ToLower(strings.TrimSpace(req.Language))
	if lang != notify.LangTR && lang != notify.LangEN {
		writeJSONErrorLoc(w, http.StatusBadRequest, Lf("bildirim dili tr ya da en olmalı: %q", "the notification language must be tr or en: %q", req.Language))
		return
	}
	before, _ := loadNotifyLanguage(r.Context(), a.Notify.db())
	l, err := a.Notify.saveLanguage(r.Context(), lang, u.Username)
	if err != nil {
		a.auditReq(r, AuditCatNotify, "notification_language_changed", "failure", "notification_settings", "language", map[string]any{"language": lang, "error": err.Error()})
		writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("bildirim dili kaydedilemedi: ", "the notification language could not be saved: ", err))
		return
	}
	a.auditReq(r, AuditCatNotify, "notification_language_changed", "success", "notification_settings", "language", map[string]any{"from": before.Language, "to": l.Language})
	writeJSON(w, http.StatusOK, l)
}

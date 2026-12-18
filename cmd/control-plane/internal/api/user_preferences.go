// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
)

// Personal UI preferences (migration 099): GET/PUT/DELETE /api/v1/me/preferences/{key}. The identity comes ONLY from the session (not from the request); every role
// (auditor included) reads/writes its own rows. It is not a product setting, so no audit event is written.
const (
	userPrefMaxBytes = 32 * 1024
	userPrefMaxKeys  = 50
)

var (
	userPrefKeyRe    = regexp.MustCompile(`^[a-z0-9._-]{1,80}$`)
	userPrefPrefixes = []string{"dashboard.layout."} // allowed key prefixes
)

func userPrefKeyOK(k string) bool {
	if !userPrefKeyRe.MatchString(k) {
		return false
	}
	for _, p := range userPrefPrefixes {
		if strings.HasPrefix(k, p) && len(k) > len(p) {
			return true
		}
	}
	return false
}

var userPrefRoles = []auth.Role{auth.RoleAdmin, auth.RoleAnalyst, auth.RoleDBA, auth.RoleAuditor, auth.RoleAccessManager}

// RegisterUserPreferenceRoutes: /api/v1/me/preferences/{key}.
func (a *Assurance) RegisterUserPreferenceRoutes(mux *http.ServeMux) {
	guard := func(h func(w http.ResponseWriter, r *http.Request, u *auth.User, key string)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			u, ok := requireRole(w, r, userPrefRoles...)
			if !ok {
				return
			}
			if strings.TrimSpace(u.Username) == "" {
				writeJSONErrorLoc(w, http.StatusUnauthorized, L("kimlik doğrulaması gerekli", "authentication required"))
				return
			}
			key := r.PathValue("key")
			if !userPrefKeyOK(key) {
				writeJSONErrorLoc(w, http.StatusBadRequest, L("tercih anahtarı geçersiz (izinli önek: dashboard.layout., en çok 80 karakter: a-z 0-9 . _ -)", "invalid preference key (allowed prefix: dashboard.layout., at most 80 characters: a-z 0-9 . _ -)"))
				return
			}
			db := a.pg()
			if db == nil {
				writeJSONErrorLoc(w, http.StatusServiceUnavailable, L("veritabanı kullanılamıyor", "database unavailable"))
				return
			}
			h(w, r, u, key)
		}
	}
	mux.HandleFunc("GET /api/v1/me/preferences/{key}", guard(func(w http.ResponseWriter, r *http.Request, u *auth.User, key string) {
		var raw []byte
		var at time.Time
		err := a.pg().QueryRowContext(r.Context(), `SELECT value, updated_at FROM user_preferences WHERE username = $1 AND pref_key = $2`, u.Username, key).Scan(&raw, &at)
		if errors.Is(err, sql.ErrNoRows) {
			// No record: not an error (the UI reads on every open; a 404 would be a red error in the console).
			writeJSON(w, http.StatusOK, map[string]any{"key": key, "value": nil, "updated_at": nil})
			return
		}
		if err != nil {
			writeJSONErrorLoc(w, http.StatusInternalServerError, L("tercih okunamadı", "the preference could not be read"))
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"key": key, "value": json.RawMessage(raw), "updated_at": at.UTC()})
	}))
	mux.HandleFunc("PUT /api/v1/me/preferences/{key}", guard(func(w http.ResponseWriter, r *http.Request, u *auth.User, key string) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, userPrefMaxBytes+4096))
		if err != nil {
			writeJSONErrorLoc(w, http.StatusRequestEntityTooLarge, L("tercih değeri en çok 32 KB olabilir", "the preference value can be 32 KB at most"))
			return
		}
		var in struct {
			Value json.RawMessage `json:"value"`
		}
		if err := json.Unmarshal(body, &in); err != nil || len(in.Value) == 0 {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("gövde {\"value\": <JSON>} biçiminde olmalı", "the body must be {\"value\": <JSON>}"))
			return
		}
		var compact bytes.Buffer
		if err := json.Compact(&compact, in.Value); err != nil {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("değer geçerli JSON olmalı", "the value must be valid JSON"))
			return
		}
		if compact.Len() > userPrefMaxBytes {
			writeJSONErrorLoc(w, http.StatusRequestEntityTooLarge, L("tercih değeri en çok 32 KB olabilir", "the preference value can be 32 KB at most"))
			return
		}
		// Key upper limit: counted when adding a new key; updating an existing one is always allowed.
		tx, err := a.pg().BeginTx(r.Context(), nil)
		if err != nil {
			writeJSONErrorLoc(w, http.StatusInternalServerError, L("tercih kaydedilemedi", "the preference could not be saved"))
			return
		}
		defer tx.Rollback()
		if _, err := tx.ExecContext(r.Context(), `SELECT pg_advisory_xact_lock(hashtext($1))`, "user_preferences:"+u.Username); err != nil {
			writeJSONErrorLoc(w, http.StatusInternalServerError, L("tercih kaydedilemedi", "the preference could not be saved"))
			return
		}
		var exists bool
		var n int
		if err := tx.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM user_preferences WHERE username = $1 AND pref_key = $2), (SELECT COUNT(*) FROM user_preferences WHERE username = $1)`, u.Username, key).Scan(&exists, &n); err != nil {
			writeJSONErrorLoc(w, http.StatusInternalServerError, L("tercih kaydedilemedi", "the preference could not be saved"))
			return
		}
		if !exists && n >= userPrefMaxKeys {
			writeJSONErrorLoc(w, http.StatusConflict, L("en çok 50 tercih saklanabilir; birini silin", "at most 50 preferences can be stored; delete one first"))
			return
		}
		var at time.Time
		if err := tx.QueryRowContext(r.Context(), `INSERT INTO user_preferences (username, pref_key, value, updated_at) VALUES ($1, $2, $3::jsonb, NOW())
			ON CONFLICT (username, pref_key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW() RETURNING updated_at`, u.Username, key, compact.String()).Scan(&at); err != nil {
			writeJSONErrorLoc(w, http.StatusInternalServerError, L("tercih kaydedilemedi", "the preference could not be saved"))
			return
		}
		if err := tx.Commit(); err != nil {
			writeJSONErrorLoc(w, http.StatusInternalServerError, L("tercih kaydedilemedi", "the preference could not be saved"))
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"key": key, "value": json.RawMessage(compact.String()), "updated_at": at.UTC()})
	}))
	mux.HandleFunc("DELETE /api/v1/me/preferences/{key}", guard(func(w http.ResponseWriter, r *http.Request, u *auth.User, key string) {
		if _, err := a.pg().ExecContext(r.Context(), `DELETE FROM user_preferences WHERE username = $1 AND pref_key = $2`, u.Username, key); err != nil {
			writeJSONErrorLoc(w, http.StatusInternalServerError, L("tercih silinemedi", "the preference could not be deleted"))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
}

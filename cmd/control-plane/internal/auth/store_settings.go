// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"
)

// A small, cached settings store based on system_settings (password policy, separation of duties, LDAP).
// If there is no database (tests) it works in memory.

const settingsCacheTTL = 10 * time.Second

// settingsRetryAfterError is how long after an unreadable setting (while continuing with the last known value) it is read again.
const settingsRetryAfterError = 2 * time.Second

type settingEntry struct {
	raw []byte
	at  time.Time
	ok  bool
}

type settingsCache struct {
	mu  sync.Mutex
	m   map[string]settingEntry
	mem map[string][]byte // persistent place when there is no database
}

func (s *SessionStore) loadSettingRaw(key string) ([]byte, bool) {
	s.settings.mu.Lock()
	cached, haveCached := s.settings.m[key]
	if haveCached && time.Since(cached.at) < settingsCacheTTL {
		s.settings.mu.Unlock()
		return cached.raw, cached.ok
	}
	s.settings.mu.Unlock()
	var raw []byte
	found := false
	if db := s.getDB(); db != nil {
		var v string
		switch err := db.QueryRow(`SELECT value::text FROM system_settings WHERE key = $1`, key).Scan(&v); {
		case err == nil:
			raw, found = []byte(v), true
		case errors.Is(err, sql.ErrNoRows):
			// the setting is not saved: a persistent answer, cached
		default:
			// Could not be read (transient database error). It is NOT CACHED as "no setting": so that policy values (MFA requirement, lock threshold, password rules) do not fall
			// to the default and loosen because of a failure. The last known value (even if stale) stays valid and is retried after a few seconds; if there is no known value at all
			// "none" is returned for this call but the next call tries to read again.
			if haveCached {
				s.settings.mu.Lock()
				s.settings.m[key] = settingEntry{raw: cached.raw, at: time.Now().Add(-settingsCacheTTL + settingsRetryAfterError), ok: cached.ok}
				s.settings.mu.Unlock()
				return cached.raw, cached.ok
			}
			return nil, false
		}
	} else {
		s.settings.mu.Lock()
		raw, found = s.settings.mem[key]
		s.settings.mu.Unlock()
	}
	s.settings.mu.Lock()
	if s.settings.m == nil {
		s.settings.m = map[string]settingEntry{}
	}
	s.settings.m[key] = settingEntry{raw: raw, at: time.Now(), ok: found}
	s.settings.mu.Unlock()
	return raw, found
}

// LoadSetting resolves a setting; it returns false if there is none.
func (s *SessionStore) LoadSetting(key string, dst any) bool {
	raw, ok := s.loadSettingRaw(key)
	if !ok {
		return false
	}
	return json.Unmarshal(raw, dst) == nil
}

// SaveSetting persists a setting and refreshes the cache.
func (s *SessionStore) SaveSetting(key string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if db := s.getDB(); db != nil {
		if _, err := db.Exec(`INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, key, string(raw)); err != nil {
			return err
		}
	}
	s.settings.mu.Lock()
	if s.settings.m == nil {
		s.settings.m = map[string]settingEntry{}
	}
	if s.settings.mem == nil {
		s.settings.mem = map[string][]byte{}
	}
	s.settings.mem[key] = raw
	s.settings.m[key] = settingEntry{raw: raw, at: time.Now(), ok: true}
	s.settings.mu.Unlock()
	return nil
}

const (
	settingPasswordPolicy = "password_policy"
	settingSoDPolicy      = "sod_policy"
	settingLDAP           = "ldap_config"
)

// Policy returns the current password policy (the default if there is no record).
func (s *SessionStore) Policy() PasswordPolicy {
	p := DefaultPasswordPolicy()
	if s.LoadSetting(settingPasswordPolicy, &p) && p.Check() != nil {
		return DefaultPasswordPolicy()
	}
	return p
}

// PolicyConfigured says whether the policy was explicitly saved.
func (s *SessionStore) PolicyConfigured() bool {
	_, ok := s.loadSettingRaw(settingPasswordPolicy)
	return ok
}

// SavePolicy validates and saves the policy.
func (s *SessionStore) SavePolicy(p PasswordPolicy) error {
	if err := p.Check(); err != nil {
		return err
	}
	return s.SaveSetting(settingPasswordPolicy, p)
}

// PolicyVersion is the version label derived from the content of the policy. The client sends back the version it read when writing; if another
// screen changed the policy in the meantime the write is rejected (ErrPolicyConflict) and nobody's change is silently reverted.
func PolicyVersion(p PasswordPolicy) string {
	raw, _ := json.Marshal(p)
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:8])
}

// ErrPolicyConflict reports that the policy changed after the version the client read.
var ErrPolicyConflict = lerr("parola politikası siz düzenlerken başka bir yerden değiştirildi; güncel değerleri yükleyip yeniden deneyin", "the password policy was changed elsewhere while you were editing; load the current values and try again")

// UnknownPolicyFieldError reports that a field that is not in the policy was sent.
type UnknownPolicyFieldError struct{ Field string }

func (e *UnknownPolicyFieldError) Error() string { return "bilinmeyen politika alanı: " + e.Field }

// policyUpdateMu queues the concurrent policy writes on the same replica (an advisory lock is also taken in the database).
var policyUpdateMu sync.Mutex

// UpdatePolicy changes only the fields of the policy that were sent: the current record is re-read under the lock, the fields are overwritten,
// validated and saved. When two screens (Settings -> General session durations, Identity -> Password policy) wrote the same record
// in full with their own stale copies, one's change silently reverted the other's. If expectVersion is not empty and does not match the current version
// ErrPolicyConflict is returned (nothing is written). The previous and next policy are returned.
func (s *SessionStore) UpdatePolicy(patch map[string]json.RawMessage, expectVersion string) (before, after PasswordPolicy, err error) {
	policyUpdateMu.Lock()
	defer policyUpdateMu.Unlock()

	apply := func(cur PasswordPolicy) (PasswordPolicy, error) {
		if expectVersion != "" && expectVersion != PolicyVersion(cur) {
			return cur, ErrPolicyConflict
		}
		curRaw, _ := json.Marshal(cur)
		merged := map[string]json.RawMessage{}
		_ = json.Unmarshal(curRaw, &merged)
		for k, v := range patch {
			if _, known := merged[k]; !known {
				return cur, &UnknownPolicyFieldError{Field: k}
			}
			merged[k] = v
		}
		raw, _ := json.Marshal(merged)
		next := cur
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&next); err != nil {
			return cur, fmt.Errorf("geçersiz politika değeri: %w", err)
		}
		if err := next.Check(); err != nil {
			return cur, err
		}
		return next, nil
	}

	db := s.getDB()
	if db == nil {
		before = s.Policy()
		after, err = apply(before)
		if err != nil {
			return before, before, err
		}
		return before, after, s.SaveSetting(settingPasswordPolicy, after)
	}
	tx, err := db.Begin()
	if err != nil {
		return before, before, err
	}
	defer tx.Rollback()
	// Ordering across replicas: while the row does not yet exist (the default policy) FOR UPDATE finds no row to lock; the advisory lock holds in every case.
	if _, err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtext('qubesight.password_policy'))`); err != nil {
		return before, before, err
	}
	before = DefaultPasswordPolicy()
	var v string
	switch qerr := tx.QueryRow(`SELECT value::text FROM system_settings WHERE key = $1`, settingPasswordPolicy).Scan(&v); {
	case qerr == nil:
		if json.Unmarshal([]byte(v), &before) != nil || before.Check() != nil {
			before = DefaultPasswordPolicy()
		}
	case errors.Is(qerr, sql.ErrNoRows):
	default:
		return before, before, qerr
	}
	after, err = apply(before)
	if err != nil {
		return before, before, err
	}
	raw, err := json.Marshal(after)
	if err != nil {
		return before, before, err
	}
	if _, err := tx.Exec(`INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, settingPasswordPolicy, string(raw)); err != nil {
		return before, before, err
	}
	if err := tx.Commit(); err != nil {
		return before, before, err
	}
	s.cacheSetting(settingPasswordPolicy, raw)
	return before, after, nil
}

// cacheSetting puts a written setting in the cache.
func (s *SessionStore) cacheSetting(key string, raw []byte) {
	s.settings.mu.Lock()
	defer s.settings.mu.Unlock()
	if s.settings.m == nil {
		s.settings.m = map[string]settingEntry{}
	}
	s.settings.m[key] = settingEntry{raw: raw, at: time.Now(), ok: true}
}

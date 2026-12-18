// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"time"
)

// MFA data layer: if PostgreSQL exists it is the source (the control-plane runs in several copies; the reuse protection and single use must be ATOMIC ACROSS COPIES),
// otherwise it is in memory (tests/single process). `userColumns` on the hot path was DELIBERATELY not changed: the MFA fields are read only in MFA flows
// with a separate query; so on a database where 024 has not been applied the user list/login does not break.

// mfaDDL is the same as 024_mfa.sql (an error is ignored for an unprivileged runtime user; the schema comes with the migration).
const mfaDDL = `
ALTER TABLE auth_users ADD COLUMN IF NOT EXISTS mfa_enrolled_at TIMESTAMPTZ;
ALTER TABLE auth_users ADD COLUMN IF NOT EXISTS mfa_last_step BIGINT NOT NULL DEFAULT 0;
CREATE TABLE IF NOT EXISTS auth_mfa_recovery_codes (
    user_id    VARCHAR(64) NOT NULL REFERENCES auth_users(id) ON DELETE CASCADE,
    code_hash  CHAR(64)    NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    used_at    TIMESTAMPTZ,
    PRIMARY KEY (user_id, code_hash)
);
CREATE TABLE IF NOT EXISTS auth_mfa_challenges (
    id_hash     CHAR(64)     PRIMARY KEY,
    user_id     VARCHAR(64)  NOT NULL REFERENCES auth_users(id) ON DELETE CASCADE,
    auth_method VARCHAR(16)  NOT NULL,
    groups      JSONB        NOT NULL DEFAULT '[]'::jsonb,
    must_change BOOLEAN      NOT NULL DEFAULT FALSE,
    policy_ok   BOOLEAN,
    client_ip   VARCHAR(64)  NOT NULL DEFAULT '',
    user_agent  VARCHAR(255) NOT NULL DEFAULT '',
    attempts    INT          NOT NULL DEFAULT 0,
    created_at  TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    expires_at  TIMESTAMPTZ  NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_auth_mfa_challenges_expires ON auth_mfa_challenges (expires_at);
CREATE INDEX IF NOT EXISTS idx_auth_mfa_challenges_user ON auth_mfa_challenges (user_id, created_at);`

const (
	mfaChallengeTTL         = 5 * time.Minute
	mfaChallengeMaxAttempts = 5 // wrong-code attempts in a single challenge (a second brake independent of the account lock)
	mfaChallengesPerUser    = 3 // number of challenges pending at the same time (as new ones arrive the oldest are deleted)
)

var (
	// ErrMFAEnrollmentStale: the enrolment token no longer corresponds to a valid enrolment state (confirmed a second time, another enrolment intervened).
	ErrMFAEnrollmentStale = errors.New("mfa: the enrollment is stale")
	// ErrMFAUnavailable: the MFA state could not be read/resolved; login is rejected in the safe direction.
	ErrMFAUnavailable = errors.New("two-step verification is temporarily unavailable")
)

// mfaRecord is the MFA state of an account (from the database or from memory).
type mfaRecord struct {
	Enabled    bool
	SecretEnc  string
	EnrolledAt time.Time
	LastStep   int64
}

// mfaChallenge is the state of a login whose password has been verified and that awaits the second step.
type mfaChallenge struct {
	UserID     string
	Method     string // local | ldap
	Groups     []string
	MustChange bool
	PolicyOK   *bool
	IP         string
	UserAgent  string
	Attempts   int
}

type memMFAState struct {
	secretEnc  string
	enrolledAt time.Time
	lastStep   int64
	recovery   map[string]bool // digest -> used?
}

type memMFAChallenge struct {
	mfaChallenge
	created time.Time
	expires time.Time
}

type memMFA struct {
	mu         sync.Mutex
	state      map[string]*memMFAState     // user id -> state
	challenges map[string]*memMFAChallenge // token digest -> challenge
}

// ---- enrolment state ----

// mfaLoad reads the account's MFA state from its source.
func (s *SessionStore) mfaLoad(userID string) (mfaRecord, error) {
	if db := s.getDB(); db != nil {
		var rec mfaRecord
		var enrolled sql.NullTime
		err := db.QueryRow(`SELECT mfa_enabled, mfa_secret_enc, mfa_enrolled_at, mfa_last_step FROM auth_users WHERE id = $1`, userID).
			Scan(&rec.Enabled, &rec.SecretEnc, &enrolled, &rec.LastStep)
		if errors.Is(err, sql.ErrNoRows) {
			return mfaRecord{}, ErrNotFound
		}
		if err != nil {
			return mfaRecord{}, err
		}
		if enrolled.Valid {
			rec.EnrolledAt = enrolled.Time
		}
		return rec, nil
	}
	if s.lookupUserByID(userID) == nil {
		return mfaRecord{}, ErrNotFound
	}
	s.mfa.mu.Lock()
	defer s.mfa.mu.Unlock()
	st := s.mfa.state[userID]
	if st == nil {
		return mfaRecord{}, nil
	}
	return mfaRecord{Enabled: true, SecretEnc: st.secretEnc, EnrolledAt: st.enrolledAt, LastStep: st.lastStep}, nil
}

// mfaEnabledSource says from its SOURCE whether the account has MFA. In the database it reads only the `mfa_enabled` column that has existed since 014:
// even on a database where 024 has not yet been applied (no one can be enrolled) login does not break; any other error is returned to the caller and the login is rejected (the safe direction).
func (s *SessionStore) mfaEnabledSource(userID string) (bool, error) {
	if db := s.getDB(); db != nil {
		var enabled bool
		err := db.QueryRow(`SELECT mfa_enabled FROM auth_users WHERE id = $1`, userID).Scan(&enabled)
		if errors.Is(err, sql.ErrNoRows) {
			return false, ErrNotFound
		}
		return enabled, err
	}
	if s.lookupUserByID(userID) == nil {
		return false, ErrNotFound
	}
	s.mfa.mu.Lock()
	defer s.mfa.mu.Unlock()
	return s.mfa.state[userID] != nil, nil
}

// mfaEnrolledNow says from its source whether the account has MFA and fixes the stale cache. When enrolment/reset is done on one copy the others'
// cache stays stale; so the login decision and the enrolment gate trust this, not the cache (otherwise a stale "no MFA" would bypass the second step).
func (s *SessionStore) mfaEnrolledNow(u *User) (bool, error) {
	enabled, err := s.mfaEnabledSource(u.ID)
	if err != nil {
		return false, err
	}
	if enabled != u.MFAEnabled {
		s.mutateUser(u.ID, func(x *User) { x.MFAEnabled = enabled })
	}
	return enabled, nil
}

// mfaWriteEnabled completes the enrolment: the secret key, the first accepted step and the new recovery code digests are written in one operation. gen is the "enrolment generation"
// the enrolment token took (the previous mfa_enrolled_at; zero if none): if it does not match the present state (confirmed a second time, another enrolment intervened)
// it returns ErrMFAEnrollmentStale.
func (s *SessionStore) mfaWriteEnabled(userID, secretEnc string, lastStep int64, gen time.Time, hashes []string) error {
	if db := s.getDB(); db != nil {
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		res, err := tx.Exec(`UPDATE auth_users SET mfa_enabled = TRUE, mfa_secret_enc = $2, mfa_enrolled_at = NOW(), mfa_last_step = $3, updated_at = NOW()
			WHERE id = $1 AND mfa_enrolled_at IS NOT DISTINCT FROM $4::timestamptz`, userID, secretEnc, lastStep, nullTime(gen))
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrMFAEnrollmentStale
		}
		if _, err := tx.Exec(`DELETE FROM auth_mfa_recovery_codes WHERE user_id = $1`, userID); err != nil {
			return err
		}
		for _, h := range hashes {
			if _, err := tx.Exec(`INSERT INTO auth_mfa_recovery_codes (user_id, code_hash) VALUES ($1, $2)`, userID, h); err != nil {
				return err
			}
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	} else {
		s.mfa.mu.Lock()
		cur := s.mfa.state[userID]
		curGen := time.Time{}
		if cur != nil {
			curGen = cur.enrolledAt
		}
		if curGen.UnixMicro() != gen.UnixMicro() && !(curGen.IsZero() && gen.IsZero()) {
			s.mfa.mu.Unlock()
			return ErrMFAEnrollmentStale
		}
		if s.mfa.state == nil {
			s.mfa.state = map[string]*memMFAState{}
		}
		st := &memMFAState{secretEnc: secretEnc, enrolledAt: time.Now().Truncate(time.Microsecond), lastStep: lastStep, recovery: map[string]bool{}}
		for _, h := range hashes {
			st.recovery[h] = false
		}
		s.mfa.state[userID] = st
		s.mfa.mu.Unlock()
	}
	s.mutateUser(userID, func(u *User) { u.MFAEnabled = true })
	return nil
}

// mfaWriteDisabled deletes the account's MFA entirely (secret key, recovery codes, pending challenges).
func (s *SessionStore) mfaWriteDisabled(userID string) error {
	if db := s.getDB(); db != nil {
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err := tx.Exec(`UPDATE auth_users SET mfa_enabled = FALSE, mfa_secret_enc = '', mfa_enrolled_at = NULL, mfa_last_step = 0, updated_at = NOW() WHERE id = $1`, userID); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM auth_mfa_recovery_codes WHERE user_id = $1`, userID); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM auth_mfa_challenges WHERE user_id = $1`, userID); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	} else {
		s.mfa.mu.Lock()
		delete(s.mfa.state, userID)
		for k, c := range s.mfa.challenges {
			if c.UserID == userID {
				delete(s.mfa.challenges, k)
			}
		}
		s.mfa.mu.Unlock()
	}
	s.mutateUser(userID, func(u *User) { u.MFAEnabled = false })
	return nil
}

// mfaAdvanceStep atomically writes the accepted TOTP step: true only if it is STRICTLY GREATER than the recorded step. Of two requests (or two copies) sending the same code
// at the same time exactly one wins.
func (s *SessionStore) mfaAdvanceStep(userID string, step int64) (bool, error) {
	if db := s.getDB(); db != nil {
		res, err := db.Exec(`UPDATE auth_users SET mfa_last_step = $2 WHERE id = $1 AND mfa_enabled AND mfa_last_step < $2`, userID, step)
		if err != nil {
			return false, err
		}
		n, _ := res.RowsAffected()
		return n == 1, nil
	}
	s.mfa.mu.Lock()
	defer s.mfa.mu.Unlock()
	st := s.mfa.state[userID]
	if st == nil || step <= st.lastStep {
		return false, nil
	}
	st.lastStep = step
	return true, nil
}

// ---- recovery codes ----

// mfaUseRecoveryCode atomically consumes a recovery code (single use): true if it was not used.
func (s *SessionStore) mfaUseRecoveryCode(userID, hash string) (bool, error) {
	if db := s.getDB(); db != nil {
		res, err := db.Exec(`UPDATE auth_mfa_recovery_codes SET used_at = NOW() WHERE user_id = $1 AND code_hash = $2 AND used_at IS NULL`, userID, hash)
		if err != nil {
			return false, err
		}
		n, _ := res.RowsAffected()
		return n == 1, nil
	}
	s.mfa.mu.Lock()
	defer s.mfa.mu.Unlock()
	st := s.mfa.state[userID]
	if st == nil {
		return false, nil
	}
	used, known := st.recovery[hash]
	if !known || used {
		return false, nil
	}
	st.recovery[hash] = true
	return true, nil
}

// mfaRecoveryRemaining is the number of unused recovery codes.
func (s *SessionStore) mfaRecoveryRemaining(userID string) (int, error) {
	if db := s.getDB(); db != nil {
		var n int
		err := db.QueryRow(`SELECT COUNT(*) FROM auth_mfa_recovery_codes WHERE user_id = $1 AND used_at IS NULL`, userID).Scan(&n)
		return n, err
	}
	s.mfa.mu.Lock()
	defer s.mfa.mu.Unlock()
	n := 0
	if st := s.mfa.state[userID]; st != nil {
		for _, used := range st.recovery {
			if !used {
				n++
			}
		}
	}
	return n, nil
}

// mfaReplaceRecovery replaces all of the account's recovery codes (the used ones included) with new ones.
func (s *SessionStore) mfaReplaceRecovery(userID string, hashes []string) error {
	if db := s.getDB(); db != nil {
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err := tx.Exec(`DELETE FROM auth_mfa_recovery_codes WHERE user_id = $1`, userID); err != nil {
			return err
		}
		for _, h := range hashes {
			if _, err := tx.Exec(`INSERT INTO auth_mfa_recovery_codes (user_id, code_hash) VALUES ($1, $2)`, userID, h); err != nil {
				return err
			}
		}
		return tx.Commit()
	}
	s.mfa.mu.Lock()
	defer s.mfa.mu.Unlock()
	st := s.mfa.state[userID]
	if st == nil {
		return ErrNotFound
	}
	st.recovery = map[string]bool{}
	for _, h := range hashes {
		st.recovery[h] = false
	}
	return nil
}

// ---- challenge (a login awaiting the second step) ----

func newMFAChallengeToken() (string, error) {
	b := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, b); err != nil {
		return "", err
	}
	return "mc_" + hex.EncodeToString(b), nil
}

// mfaChallengeCreate opens the second step record of a login whose password has been verified and returns the token that goes to the client (only its digest is stored).
func (s *SessionStore) mfaChallengeCreate(c mfaChallenge) (string, time.Time, error) {
	token, err := newMFAChallengeToken()
	if err != nil {
		return "", time.Time{}, err
	}
	hash := sha256Hex(token)
	exp := time.Now().Add(mfaChallengeTTL)
	if db := s.getDB(); db != nil {
		_, _ = db.Exec(`DELETE FROM auth_mfa_challenges WHERE expires_at < NOW()`)
		// this user's newest (limit-1) records are kept; room is made for the new one
		if _, err := db.Exec(`DELETE FROM auth_mfa_challenges WHERE id_hash IN (
				SELECT id_hash FROM auth_mfa_challenges WHERE user_id = $1 ORDER BY created_at DESC OFFSET $2::bigint)`, c.UserID, mfaChallengesPerUser-1); err != nil {
			return "", time.Time{}, err
		}
		groups, _ := json.Marshal(append([]string{}, c.Groups...))
		if _, err := db.Exec(`INSERT INTO auth_mfa_challenges (id_hash, user_id, auth_method, groups, must_change, policy_ok, client_ip, user_agent, expires_at)
			VALUES ($1, $2, $3, $4::jsonb, $5, $6, $7, $8, NOW() + ($9::float8 * interval '1 second'))`,
			hash, c.UserID, c.Method, string(groups), c.MustChange, nullBool(c.PolicyOK), truncate(c.IP, 60), truncate(c.UserAgent, 250), mfaChallengeTTL.Seconds()); err != nil {
			return "", time.Time{}, err
		}
		return token, exp, nil
	}
	s.mfa.mu.Lock()
	defer s.mfa.mu.Unlock()
	if s.mfa.challenges == nil {
		s.mfa.challenges = map[string]*memMFAChallenge{}
	}
	now := time.Now()
	var mine []string
	for k, v := range s.mfa.challenges {
		if now.After(v.expires) {
			delete(s.mfa.challenges, k)
		} else if v.UserID == c.UserID {
			mine = append(mine, k)
		}
	}
	for len(mine) >= mfaChallengesPerUser { // en eskiyi at
		oldest := 0
		for i, k := range mine {
			if s.mfa.challenges[k].created.Before(s.mfa.challenges[mine[oldest]].created) {
				oldest = i
			}
		}
		delete(s.mfa.challenges, mine[oldest])
		mine = append(mine[:oldest], mine[oldest+1:]...)
	}
	c.Groups = append([]string(nil), c.Groups...)
	s.mfa.challenges[hash] = &memMFAChallenge{mfaChallenge: c, created: now, expires: exp}
	return token, exp, nil
}

// mfaChallengeReserve ATOMICALLY reserves one attempt of the challenge and (if an attempt is available) returns the challenge; otherwise (missing, expired, no attempts left) nil.
// The attempt is reserved BEFORE the code is evaluated: with "check, then count" hundreds of concurrent requests would all see "attempt available". The Attempts returned is the number AFTER the reservation.
func (s *SessionStore) mfaChallengeReserve(token string) (*mfaChallenge, error) {
	if !strings.HasPrefix(token, "mc_") || len(token) > 80 {
		return nil, nil
	}
	hash := sha256Hex(token)
	if db := s.getDB(); db != nil {
		var c mfaChallenge
		var groups string
		var policyOK sql.NullBool
		err := db.QueryRow(`UPDATE auth_mfa_challenges SET attempts = attempts + 1
			WHERE id_hash = $1 AND expires_at > NOW() AND attempts < $2::int
			RETURNING user_id, auth_method, groups::text, must_change, policy_ok, client_ip, user_agent, attempts`, hash, mfaChallengeMaxAttempts).
			Scan(&c.UserID, &c.Method, &groups, &c.MustChange, &policyOK, &c.IP, &c.UserAgent, &c.Attempts)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if policyOK.Valid {
			b := policyOK.Bool
			c.PolicyOK = &b
		}
		_ = json.Unmarshal([]byte(groups), &c.Groups)
		return &c, nil
	}
	s.mfa.mu.Lock()
	defer s.mfa.mu.Unlock()
	v := s.mfa.challenges[hash]
	if v == nil || time.Now().After(v.expires) || v.Attempts >= mfaChallengeMaxAttempts {
		return nil, nil
	}
	v.Attempts++
	c := v.mfaChallenge
	c.Groups = append([]string(nil), c.Groups...)
	return &c, nil
}

// mfaChallengeRefund gives back a reserved attempt: verification could not be done on the server side (database/key) or the code was correct but a concurrent
// request consumed the challenge; the user does not burn an attempt because of a server failure.
func (s *SessionStore) mfaChallengeRefund(token string) {
	hash := sha256Hex(token)
	if db := s.getDB(); db != nil {
		_, _ = db.Exec(`UPDATE auth_mfa_challenges SET attempts = GREATEST(attempts - 1, 0) WHERE id_hash = $1`, hash)
		return
	}
	s.mfa.mu.Lock()
	defer s.mfa.mu.Unlock()
	if v := s.mfa.challenges[hash]; v != nil && v.Attempts > 0 {
		v.Attempts--
	}
}

// mfaChallengeConsume atomically consumes the challenge (single use): true if this call deleted it; a concurrent second call gets false.
func (s *SessionStore) mfaChallengeConsume(token string) (bool, error) {
	hash := sha256Hex(token)
	if db := s.getDB(); db != nil {
		res, err := db.Exec(`DELETE FROM auth_mfa_challenges WHERE id_hash = $1 AND expires_at > NOW()`, hash)
		if err != nil {
			return false, err
		}
		n, _ := res.RowsAffected()
		return n == 1, nil
	}
	s.mfa.mu.Lock()
	defer s.mfa.mu.Unlock()
	v := s.mfa.challenges[hash]
	if v == nil || time.Now().After(v.expires) {
		delete(s.mfa.challenges, hash)
		return false, nil
	}
	delete(s.mfa.challenges, hash)
	return true, nil
}

// mfaChallengesDelete deletes all of a user's pending challenges (disable/delete/reset).
func (s *SessionStore) mfaChallengesDelete(userID string) {
	if db := s.getDB(); db != nil {
		_, _ = db.Exec(`DELETE FROM auth_mfa_challenges WHERE user_id = $1`, userID)
		return
	}
	s.mfa.mu.Lock()
	defer s.mfa.mu.Unlock()
	for k, c := range s.mfa.challenges {
		if c.UserID == userID {
			delete(s.mfa.challenges, k)
		}
	}
}

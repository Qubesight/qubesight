// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"time"
)

// ATOMIC accounting of password and second step attempts.
//
// SECOND STEP. In the previous version an attempt was first checked (is the account locked? does the challenge have attempts left?), the code was evaluated and the failure recorded AFTER
// ("check, then count"): someone sending hundreds of requests in parallel with the same token would make all of them see "attempts left" before the first failure was recorded, and all of them
// would be evaluated; the attempt limit would be useless for a six-digit code. Now the attempt is reserved BEFORE the code is evaluated with a single atomic operation (a single
// UPDATE in the database, a single lock in memory): the number of guesses evaluated cannot exceed the attempt count regardless of the number of concurrent requests. A correct code gives the attempt back
// (a success is not counted as a failure); a state that cannot be read/resolved also gives it back (the user does not burn an attempt because of a server failure).
//
// PASSWORD. The same window existed in the password step. There "reserve up front + give back" cannot be used: every in-flight attempt holds an attempt, and
// several CORRECT sessions entering the same account at the same time (automation, health check) would hit the threshold (at least 3) and lock the account. Instead password verification is SERIALISED per account (accountLocks):
// the lock state is re-checked in the critical section right before verification, the failure is incremented atomically (no lost update). Different accounts do not wait for each other;
// parallel correct logins to the same account complete in turn (~ one bcrypt duration).

// mfaLockoutCap is the upper limit applied to second step attempts no matter how high the threshold in the password policy is: for a six-digit code
// at most this many guesses are evaluated per lockout (the password policy allows up to 50).
const mfaLockoutCap = 10

// mfaCharge is the state of an attempt recorded on the counter.
type mfaCharge struct {
	Count  int       // counter after the operation
	Locked bool      // this attempt raised the counter to the threshold: the account is now locked
	Until  time.Time // the end of the lock this attempt set (truncated to us; if Locked)
	thr    int
	mins   int
}

// mfaChargeAttempt records a second step attempt on the account's shared failure counter BEFORE the code is evaluated (the attempt is still evaluated; if the code
// is correct mfaRefundAttempt gives it back). If the account is already locked nothing is counted and *LockedError is returned; if there is no account ErrNotFound.
func (s *SessionStore) mfaChargeAttempt(u *User) (mfaCharge, error) {
	thr, mins := mfaLockoutParams(s.Policy())
	return s.bumpAttempts(u, thr, mins, true)
}

// recordPasswordFailure atomically records an EVALUATED wrong password on the counter (it counts while locked too: a failure is a failure). If the threshold is 0 (lockout
// off) the counter increases but no lock is set.
func (s *SessionStore) recordPasswordFailure(u *User, pol PasswordPolicy) mfaCharge {
	c, _ := s.bumpAttempts(u, pol.LockoutThreshold, pol.LockoutMinutes, false)
	return c
}

// recordLoginPasswordFailure: a wrong password at the unauthenticated LOGIN endpoint. The role's last active administrator is not locked here (SEC-05 #14):
// anyone from outside could trigger the lock. Re-authentication inside a session (reauthenticate) uses recordPasswordFailure and also locks the last administrator:
// there the caller is already the session owner (password guessing with a stolen session must stay limited).
func (s *SessionStore) recordLoginPasswordFailure(u *User, pol PasswordPolicy) mfaCharge {
	if s.lockoutExempt(u) {
		pol.LockoutThreshold = 0 // counted but not locked
	}
	return s.recordPasswordFailure(u, pol)
}

// lockoutExempt (SEC-05 #14): wrong passwords do not lock the role's last active administrator (admin or access manager). Since the lock could be triggered by someone
// unauthenticated, locking the last administrator meant shutting administration down from outside. The guess count on this account is
// bounded by a per-source-IP limit (loginIPLimiter). If it cannot be read it is not treated as exempt (old behaviour).
func (s *SessionStore) lockoutExempt(u *User) bool {
	if u == nil || (u.Role != RoleAdmin && u.Role != RoleAccessManager) || u.Disabled {
		return false
	}
	if db := s.getDB(); db != nil {
		var others int
		if err := db.QueryRow(`SELECT count(*) FROM auth_users WHERE role = $1 AND NOT disabled AND id <> $2 AND auth_source <> 'oidc'`,
			string(u.Role), u.ID).Scan(&others); err != nil {
			return false
		}
		return others == 0
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, x := range s.users {
		if x.ID != u.ID && x.Role == u.Role && !x.Disabled && x.AuthSource != "oidc" {
			return false
		}
	}
	return true
}

// bumpAttempts atomically increments the account's failure counter by one; if the threshold is reached it sets the lock. If requireUnlocked is set it does nothing on a locked account
// and returns *LockedError (reservation up front); otherwise it counts in every case (recording afterwards).
func (s *SessionStore) bumpAttempts(u *User, thr, mins int, requireUnlocked bool) (mfaCharge, error) {
	c := mfaCharge{thr: thr, mins: mins}
	now := time.Now()
	until := now.Add(time.Duration(mins) * time.Minute).Truncate(time.Microsecond)

	if db := s.getDB(); db != nil {
		// If the threshold is reached with this attempt the lock is set IMMEDIATELY: concurrent later attempts see this decision before the real result is known. If the code is correct the lock is undone.
		for i := 0; i < 2; i++ {
			var count int
			var lockedUntil sql.NullTime
			err := db.QueryRow(`UPDATE auth_users
					SET failed_attempts = failed_attempts + 1,
					    locked_until = CASE WHEN $3::int > 0 AND failed_attempts + 1 >= $3::int THEN $4::timestamptz ELSE locked_until END
					WHERE id = $1 AND (NOT $5::boolean OR locked_until IS NULL OR locked_until <= $2::timestamptz)
					RETURNING failed_attempts, locked_until`, u.ID, now, thr, until, requireUnlocked).Scan(&count, &lockedUntil)
			if err == nil {
				c.Count = count
				if lockedUntil.Valid && lockedUntil.Time.Equal(until) {
					c.Locked, c.Until = true, until
				}
				s.mutateUser(u.ID, func(x *User) {
					x.FailedAttempts = count
					if lockedUntil.Valid {
						x.LockedUntil = lockedUntil.Time
					}
				})
				return c, nil
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return c, err
			}
			// it returned no row: the account is locked or does not exist
			var cur sql.NullTime
			qerr := db.QueryRow(`SELECT locked_until FROM auth_users WHERE id = $1`, u.ID).Scan(&cur)
			if errors.Is(qerr, sql.ErrNoRows) {
				return c, ErrNotFound
			}
			if qerr != nil {
				return c, qerr
			}
			if cur.Valid && cur.Time.After(time.Now()) {
				s.mutateUser(u.ID, func(x *User) { x.LockedUntil = cur.Time })
				return c, &LockedError{Until: cur.Time}
			}
			// the lock expired between the reservation and the query: try once more
		}
		return c, errors.New("auth: attempt accounting did not settle")
	}

	var lockedUntil time.Time
	after := s.mutateUser(u.ID, func(x *User) {
		if requireUnlocked && x.IsLocked(now) {
			lockedUntil = x.LockedUntil
			return
		}
		x.FailedAttempts++
		if thr > 0 && x.FailedAttempts >= thr {
			x.LockedUntil = until
			c.Locked, c.Until = true, until
		}
		c.Count = x.FailedAttempts
	})
	if after == nil {
		return c, ErrNotFound
	}
	if !lockedUntil.IsZero() {
		return c, &LockedError{Until: lockedUntil}
	}
	return c, nil
}

// mfaRefundAttempt gives back the reserved attempt: the code was correct (a success is not counted as a failure) or verification could not be done on the server side. The counter decreases by one;
// the lock this attempt itself set (and only that) is removed.
func (s *SessionStore) mfaRefundAttempt(u *User, c mfaCharge) {
	if db := s.getDB(); db != nil {
		var count int
		var lockedUntil sql.NullTime
		err := db.QueryRow(`UPDATE auth_users
				SET failed_attempts = GREATEST(failed_attempts - 1, 0),
				    locked_until = CASE WHEN locked_until IS NOT DISTINCT FROM $2::timestamptz THEN NULL ELSE locked_until END
				WHERE id = $1
				RETURNING failed_attempts, locked_until`, u.ID, nullTime(c.Until)).Scan(&count, &lockedUntil)
		if err != nil {
			return
		}
		s.mutateUser(u.ID, func(x *User) {
			x.FailedAttempts = count
			x.LockedUntil = time.Time{}
			if lockedUntil.Valid {
				x.LockedUntil = lockedUntil.Time
			}
		})
		return
	}
	s.mutateUser(u.ID, func(x *User) {
		if x.FailedAttempts > 0 {
			x.FailedAttempts--
		}
		if c.Locked && x.LockedUntil.Equal(c.Until) {
			x.LockedUntil = time.Time{}
		}
	})
}

// mfaFailureOutcome is the error returned to the client for an evaluated wrong code: *LockedError (and the lock audit record) if this attempt locked the account, otherwise
// ErrMFAInvalidCode. The counter was already recorded at reservation.
func (s *SessionStore) mfaFailureOutcome(u *User, c mfaCharge, meta LoginMeta) error {
	if err := s.failureOutcome(u, c, meta, "second_step"); err != nil {
		return err
	}
	return ErrMFAInvalidCode
}

// failureOutcome is the result of an evaluated wrong attempt: *LockedError (and the lock audit record) if this attempt locked the account; if it did not lock, ErrInvalidCredentials if factor
// is "password", otherwise nil (the caller gives its own error). The counter has already been recorded.
func (s *SessionStore) failureOutcome(u *User, c mfaCharge, meta LoginMeta, factor string) error {
	// The "last failed attempt" time is written only for an attempt that really failed (the reservation is given back on a correct code and must not change this field).
	now := time.Now()
	s.mutateUser(u.ID, func(x *User) { x.LastFailedAt = now })
	_ = s.exec(`UPDATE auth_users SET last_failed_at = $2 WHERE id = $1`, u.ID, now)
	if !c.Locked {
		if factor == "password" {
			return ErrInvalidCredentials
		}
		return nil
	}
	emit(context.Background(), Event{Category: "account", Action: "account_locked", Outcome: "success", Severity: "warning", Actor: u.Username, ActorRole: string(u.Role), AuthMethod: "local", IP: meta.IP,
		TargetType: "user", TargetID: u.ID, Details: map[string]any{"failed_attempts": c.Count, "locked_until": c.Until.UTC().Format(time.RFC3339), "lockout_minutes": c.mins, "factor": factor}})
	return &LockedError{Until: c.Until}
}

// accountLocks serialises password verification per account (the PASSWORD note above). The key is the account id; unused entries are deleted.
type accountLocks struct {
	mu sync.Mutex
	m  map[string]*accountLock
}

type accountLock struct {
	mu   sync.Mutex
	refs int
}

// lock takes the account's lock and returns the release function.
func (a *accountLocks) lock(id string) func() {
	a.mu.Lock()
	if a.m == nil {
		a.m = map[string]*accountLock{}
	}
	e := a.m[id]
	if e == nil {
		e = &accountLock{}
		a.m[id] = e
	}
	e.refs++
	a.mu.Unlock()
	e.mu.Lock()
	return func() {
		e.mu.Unlock()
		a.mu.Lock()
		e.refs--
		if e.refs == 0 {
			delete(a.m, id)
		}
		a.mu.Unlock()
	}
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Own-password re-authentication for critical admin actions (cluster operations, archive move). Shared: the archive move routes are
// Community in the edition manifest and ask for the password before anything else.

package api

import (
	"context"
	"errors"
	"github.com/qubesight/control-plane/internal/auth"
	"sync"
	"time"
)

type reauthLimiter struct {
	mu   sync.Mutex
	fail map[string][]time.Time
}

var clusterReauth = &reauthLimiter{fail: map[string][]time.Time{}}

func (l *reauthLimiter) blocked(user string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	cut := time.Now().Add(-15 * time.Minute)
	var keep []time.Time
	for _, t := range l.fail[user] {
		if t.After(cut) {
			keep = append(keep, t)
		}
	}
	l.fail[user] = keep
	return len(keep) >= 5
}

func (l *reauthLimiter) record(user string) {
	l.mu.Lock()
	l.fail[user] = append(l.fail[user], time.Now())
	l.mu.Unlock()
}

var errReauth = errL("parola doğrulanamadı", "the password could not be verified")

// verifyOwnPassword verifies the local password of the signed-in user (for critical cluster operations); SSO/LDAP accounts cannot perform
// these operations since they have no local password. Verification goes through the session store's re-verification path (SEC-02 R2): a wrong password is counted in the login lock counter (in the database,
// shared by all nodes), and no password is tried on a locked account. The in-memory limit (5 failures in 15 minutes) is only an additional limit.
func (a *Assurance) verifyOwnPassword(_ context.Context, u *auth.User, password string) error {
	if u == nil || password == "" {
		return errReauth
	}
	if clusterReauth.blocked(u.ID) {
		return errL("çok fazla hatalı parola denemesi; 15 dakika sonra yeniden deneyin", "too many wrong password attempts; try again in 15 minutes")
	}
	if a.Identity == nil || a.Identity.store == nil {
		return errReauth // if there is no session store verification cannot be done: it stays closed
	}
	err := a.Identity.store.ReauthenticateLocal(u.ID, password, auth.LoginMeta{})
	var locked *auth.LockedError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &locked):
		return errL("hesap çok fazla hatalı parola denemesi nedeniyle geçici olarak kilitli; daha sonra yeniden deneyin", "the account is temporarily locked after too many wrong password attempts; try again later")
	case errors.Is(err, auth.ErrLocalPasswordRequired):
		return err
	default:
		clusterReauth.record(u.ID)
		return errReauth
	}
}

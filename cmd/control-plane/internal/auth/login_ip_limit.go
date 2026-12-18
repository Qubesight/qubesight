// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"sync"
	"time"
)

// SEC-05 #14: failed attempt limit per source IP on the login endpoint. The account lock protects a single account but does not stop trying passwords against many accounts
// from a single source (or against the directory when LDAP auto account creation is on); since the last administrator is exempt from the lock (lockoutExempt) this limit also bounds
// its guess count. The count is in memory per node (in a cluster every node counts separately); only failed attempts are counted.
const (
	loginIPMaxFailures = 20
	loginIPWindow      = 10 * time.Minute
	loginIPMaxTracked  = 100000
)

type ipWindow struct {
	failures int
	reset    time.Time
}

type loginIPLimiter struct {
	mu  sync.Mutex
	m   map[string]*ipWindow
	now func() time.Time
}

func newLoginIPLimiter() *loginIPLimiter {
	return &loginIPLimiter{m: map[string]*ipWindow{}, now: time.Now}
}

// blocked: the remaining time if this IP's window is full.
func (l *loginIPLimiter) blocked(ip string) (time.Duration, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	w := l.m[ip]
	now := l.now()
	if w == nil || !now.Before(w.reset) {
		return 0, false
	}
	if w.failures >= loginIPMaxFailures {
		return w.reset.Sub(now), true
	}
	return 0, false
}

func (l *loginIPLimiter) fail(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	w := l.m[ip]
	if w == nil || !now.Before(w.reset) {
		if len(l.m) >= loginIPMaxTracked {
			for k, v := range l.m {
				if !now.Before(v.reset) {
					delete(l.m, k)
				}
			}
			if len(l.m) >= loginIPMaxTracked {
				return // full: it is not counted as a new source (memory limit), the account lock still applies
			}
		}
		w = &ipWindow{reset: now.Add(loginIPWindow)}
		l.m[ip] = w
	}
	w.failures++
}

func (l *loginIPLimiter) success(ip string) {
	l.mu.Lock()
	delete(l.m, ip)
	l.mu.Unlock()
}

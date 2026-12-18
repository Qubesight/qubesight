// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"testing"
	"time"
)

// Two control-plane replicas (lab .10 + .183 behind the VIP) share sessions through PostgreSQL. A session that one replica loaded
// into memory keeps that replica's own last-activity value; while the user works only on the other replica, that copy grows old.
// The next request that lands on the stale replica (VIP move, a direct node URL) must not end the session as idle: the shared
// last_seen in the database shows the user was active. Negative control: before the fix the stale replica revoked the session
// (DELETE + revoked list), logging the user out everywhere ~15 minutes after it last saw a request, while they were working.
func TestActiveSessionSurvivesARequestOnAReplicaThatSawItLongAgo(t *testing.T) {
	a, b, db, _ := newMFAReplicas(t)
	u := newSettledMFAUser(t, a, "idle.cross", RoleAnalyst)
	sess, err := a.AuthenticateMeta(u.Username, mfaPass, mfaMeta0)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := b.ValidateToken(sess.Token); !ok { // B loads the session into its memory
		t.Fatal("precondition: session valid on B")
	}
	// 16 minutes pass; the user works on A only (A's memory and the shared row are fresh), B's copy is 16 minutes old.
	b.mu.RLock()
	bCopy := b.sessions[sess.Token]
	b.mu.RUnlock()
	age(b, bCopy, 16*time.Minute, 17*time.Minute)
	age(a, sess, 0, 17*time.Minute)
	if _, err := db.Exec(`UPDATE auth_sessions SET last_seen = NOW() - INTERVAL '20 seconds' WHERE token_hash = $1`, hashToken(sess.Token)); err != nil {
		t.Fatal(err)
	}
	if _, ok := b.ValidateToken(sess.Token); !ok {
		t.Fatal("B ended a session that was active on A (stale per-replica last activity)")
	}
	if _, ok := a.ValidateToken(sess.Token); !ok {
		t.Fatal("session must stay valid on A")
	}

	// Truly idle (shared row older than the limit plus the persist slack, too): B still ends it.
	age(b, bCopy, 16*time.Minute, 17*time.Minute)
	if _, err := db.Exec(`UPDATE auth_sessions SET last_seen = NOW() - INTERVAL '17 minutes' WHERE token_hash = $1`, hashToken(sess.Token)); err != nil {
		t.Fatal(err)
	}
	if _, ok := b.ValidateToken(sess.Token); ok {
		t.Fatal("a session idle everywhere must end")
	}
	var n int
	_ = db.QueryRow(`SELECT count(*) FROM auth_sessions WHERE token_hash = $1`, hashToken(sess.Token)).Scan(&n)
	if n != 0 {
		t.Fatal("idle session row must be deleted")
	}
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"
)

// age moves the last activity and the opening time of an in-memory session back.
func age(s *SessionStore, sess *Session, idle, created time.Duration) {
	s.mu.Lock()
	sess.LastSeen = time.Now().Add(-idle)
	sess.CreatedAt = time.Now().Add(-created)
	s.mu.Unlock()
}

// A session that exceeded the idle time does not appear in the "Active sessions" list and the sweeper closes it (even if its owner sends no further request) and
// writes it to the audit. Negative control: without the list filter or the sweep, a session idle for hours stayed in the list (UI round, Oct 27).
func TestIdleSessionsAreHiddenAndSwept(t *testing.T) {
	store := setupTestStore(t)
	admin, _ := store.GetUser("admin")
	active, err := store.CreateSessionForUser(admin, 12*time.Hour, "")
	if err != nil {
		t.Fatal(err)
	}
	idle, _ := store.CreateSessionForUser(admin, 12*time.Hour, "")
	old, _ := store.CreateSessionForUser(admin, 48*time.Hour, "")
	age(store, active, time.Minute, time.Hour)
	age(store, idle, 4*time.Hour, 5*time.Hour) // default idle time: 15 min
	age(store, old, time.Minute, 13*time.Hour) // default maximum duration: 12 h
	ids := map[string]bool{}
	for _, si := range store.ListSessions() {
		ids[si.ID] = true
	}
	if !ids[SessionID(active)] || ids[SessionID(idle)] || ids[SessionID(old)] {
		t.Fatalf("liste yalnız etkin oturumu göstermeli: %v", ids)
	}

	var mu sync.Mutex
	var actions []string
	SetAuditSink(func(_ context.Context, e Event) {
		mu.Lock()
		actions = append(actions, e.Action)
		mu.Unlock()
	})
	t.Cleanup(func() { SetAuditSink(nil) })
	if n := store.PruneExpiredSessions(); n != 2 {
		t.Fatalf("iki oturum süpürülmeli, %d", n)
	}
	mu.Lock()
	got := map[string]int{}
	for _, a := range actions {
		got[a]++
	}
	mu.Unlock()
	if got["session_idle_timeout"] != 1 || got["session_max_age"] != 1 {
		t.Fatalf("süpürme denetimi: %v", got)
	}
	if _, ok := store.ValidateToken(idle.Token); ok {
		t.Fatal("süpürülen oturum geçersiz olmalı")
	}
	if _, ok := store.ValidateToken(active.Token); !ok {
		t.Fatal("etkin oturum sürmeli")
	}
	// If the limits are off, no session is swept.
	pol := store.Policy()
	pol.IdleTimeoutMinutes, pol.SessionMaxHours = 0, 0
	if err := store.SavePolicy(pol); err != nil {
		t.Fatal(err)
	}
	age(store, active, 10*time.Hour, 20*time.Hour)
	if n := store.PruneExpiredSessions(); n != 0 {
		t.Fatalf("sınırsız politikada süpürme olmamalı: %d", n)
	}
}

// Audit on request: a request that arrives with a session past its idle time is rejected.
func TestIdleSessionRejectedOnUse(t *testing.T) {
	store := setupTestStore(t)
	admin, _ := store.GetUser("admin")
	sess, _ := store.CreateSessionForUser(admin, 12*time.Hour, "")
	age(store, sess, 16*time.Minute, time.Hour)
	if _, ok := store.ValidateToken(sess.Token); ok {
		t.Fatal("15 dakikadan uzun boşta kalan oturum kabul edildi")
	}
}

func policyPatch(m map[string]any) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	for k, v := range m {
		b, _ := json.Marshal(v)
		out[k] = b
	}
	return out
}

// The policy is updated at field level and a write with an old version is rejected. Negative control: in the old behavior (writing the whole object) the stale copy
// of the second screen reverted the change of the first screen.
func TestUpdatePolicyPartialAndVersioned(t *testing.T) {
	store := setupTestStore(t)
	v0 := PolicyVersion(store.Policy())

	// Settings -> General: only the session durations.
	_, after, err := store.UpdatePolicy(policyPatch(map[string]any{"idle_timeout_minutes": 30, "session_max_hours": 24}), v0)
	if err != nil || after.IdleTimeoutMinutes != 30 || after.SessionMaxHours != 24 || after.MinLength != 12 {
		t.Fatalf("kısmi güncelleme: %+v %v", after, err)
	}
	// Identity -> Password policy, with an old version: rejected, nothing is written.
	if _, _, err := store.UpdatePolicy(policyPatch(map[string]any{"min_length": 16, "idle_timeout_minutes": 15}), v0); !errors.Is(err, ErrPolicyConflict) {
		t.Fatalf("eski sürüm reddedilmeli: %v", err)
	}
	if p := store.Policy(); p.MinLength != 12 || p.IdleTimeoutMinutes != 30 {
		t.Fatalf("çakışmada politika değişmemeli: %+v", p)
	}
	// A partial write without a version does not touch the other fields.
	if _, after, err = store.UpdatePolicy(policyPatch(map[string]any{"min_length": 16}), ""); err != nil || after.MinLength != 16 || after.IdleTimeoutMinutes != 30 {
		t.Fatalf("sürümsüz kısmi güncelleme: %+v %v", after, err)
	}
	// An unknown field and an invalid value are rejected.
	var uf *UnknownPolicyFieldError
	if _, _, err := store.UpdatePolicy(policyPatch(map[string]any{"idle_timeout": 5}), ""); !errors.As(err, &uf) {
		t.Fatalf("bilinmeyen alan: %v", err)
	}
	if _, _, err := store.UpdatePolicy(policyPatch(map[string]any{"min_length": 3}), ""); err == nil {
		t.Fatal("geçersiz değer kabul edildi")
	}
	if _, _, err := store.UpdatePolicy(policyPatch(map[string]any{"min_length": "x"}), ""); err == nil {
		t.Fatal("yanlış türde değer kabul edildi")
	}
}

// A running stream of the signed-in user (a slow local-model chat answer) counts as activity: the session that would have been swept as idle at 15 minutes stays
// open while the stream keeps touching it, and it dies 15 minutes after the stream ended. Negative control: without the touch the sweeper closed the session at the
// 15th minute and the answer died with "context canceled" (F14a, lab Dec 2026).
func TestTouchActiveSessionKeepsALiveStreamFromIdleSweep(t *testing.T) {
	store := setupTestStore(t)
	admin, _ := store.GetUser("admin")
	sess, err := store.CreateSessionForUser(admin, 12*time.Hour, "")
	if err != nil {
		t.Fatal(err)
	}
	age(store, sess, 14*time.Minute, time.Hour) // default idle time: 15 min
	if !store.TouchActiveSession(sess) {
		t.Fatal("a live session must accept the stream's touch")
	}
	store.mu.RLock()
	fresh := time.Since(sess.LastSeen) < time.Minute
	store.mu.RUnlock()
	if !fresh {
		t.Fatal("the touch must refresh the last activity")
	}
	// 14 minutes of stream later (simulated by ageing 14 minutes again) the sweeper still keeps it, because the touch reset the clock.
	age(store, sess, 14*time.Minute, time.Hour)
	store.TouchActiveSession(sess)
	if n := store.PruneExpiredSessions(); n != 0 {
		t.Fatalf("a session with a live stream must not be swept: %d", n)
	}
	if _, ok := store.ValidateToken(sess.Token); !ok {
		t.Fatal("the session must still be valid")
	}
	// The stream is over and nobody touches it any more: it is idle like before.
	age(store, sess, 16*time.Minute, time.Hour)
	if n := store.PruneExpiredSessions(); n != 1 {
		t.Fatalf("a closed browser must still time out: %d", n)
	}
}

// The touch never revives a session past the idle limit, never lengthens the absolute lifetime and does nothing for API keys or empty input.
func TestTouchActiveSessionNeverWeakensOtherLimits(t *testing.T) {
	store := setupTestStore(t)
	admin, _ := store.GetUser("admin")

	idle, _ := store.CreateSessionForUser(admin, 12*time.Hour, "")
	age(store, idle, 16*time.Minute, time.Hour)
	if store.TouchActiveSession(idle) {
		t.Fatal("a session already past the idle limit must not be revived by a touch")
	}
	if _, ok := store.ValidateToken(idle.Token); ok {
		t.Fatal("the idle session must be closed")
	}

	old, _ := store.CreateSessionForUser(admin, 48*time.Hour, "")
	age(store, old, time.Second, 13*time.Hour) // default maximum duration: 12 h; very recent activity
	if store.TouchActiveSession(old) {
		t.Fatal("a touch must not extend the absolute session lifetime")
	}
	if _, ok := store.ValidateToken(old.Token); ok {
		t.Fatal("the session past its absolute lifetime must be closed")
	}

	var nilStore *SessionStore
	if nilStore.TouchActiveSession(idle) || store.TouchActiveSession(nil) || store.TouchActiveSession(&Session{}) {
		t.Fatal("nothing to touch")
	}
	if store.TouchActiveSession(&Session{Token: "x", AuthMethod: "api_key"}) {
		t.Fatal("API-key sessions have no idle timeout and are not touched")
	}
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"testing"
)

// insertDBSession writes a session that exists only in the database (a session left over from a previous control-plane process whose browser has closed).
func (e *identityEnv) insertDBSession(token, username string, createdAgo, idleAgo string) string {
	e.t.Helper()
	sum := sha256.Sum256([]byte(token))
	h := hex.EncodeToString(sum[:])
	u, ok := e.store.GetUser(username)
	if !ok {
		e.t.Fatalf("kullanıcı yok: %s", username)
	}
	if _, err := e.pg.Exec(`INSERT INTO auth_sessions (token_hash, token, user_id, username, role, created_at, expires_at, last_seen, ip, user_agent, auth_method)
		VALUES ($1, '', $2, $3, 'admin', NOW() - $4::interval, NOW() + INTERVAL '6 hours', NOW() - $5::interval, '192.0.2.23', 'test', 'local')`,
		h, u.ID, username, createdAgo, idleAgo); err != nil {
		e.t.Fatal(err)
	}
	return h
}

func (e *identityEnv) sessionIDs(token string) (map[string]map[string]any, float64) {
	e.t.Helper()
	code, b, _ := e.call(token, "GET", "/api/v1/assurance/sessions", nil)
	if code != 200 {
		e.t.Fatalf("oturum listesi: %d %v", code, b)
	}
	out := map[string]map[string]any{}
	for _, x := range b["sessions"].([]any) {
		m := x.(map[string]any)
		out[fmt.Sprint(m["id"])] = m
	}
	idle, _ := b["idle_timeout_minutes"].(float64)
	return out, idle
}

// "Active sessions" does not show sessions that have exceeded the idle / maximum duration limit, marks the session making the request with "current"; the sweeper
// deletes from the database a session whose owner never came back and writes it to the audit; a request arriving with an expired session is rejected.
// Negative check: before the fix a session idle for 4 hours appeared "active" in the list (UI round, October 27).
func TestSessionsListHidesExpiredAndMarksCurrent(t *testing.T) {
	e := newIdentityEnv(t)
	admin, code, _ := e.login("admin", "SecretAdminPass123!")
	if code != 200 {
		t.Fatalf("giriş: %d", code)
	}
	stale := e.insertDBSession("stale-token-1", "admin", "5 hours", "4 hours")
	tooOld := e.insertDBSession("old-token-1", "admin", "13 hours", "1 minute")
	fresh := e.insertDBSession("fresh-token-1", "admin", "1 hour", "5 minutes")

	list, idle := e.sessionIDs(admin)
	if idle != 15 {
		t.Fatalf("boşta kalma süresi: %v", idle)
	}
	if _, ok := list[stale]; ok {
		t.Fatal("4 saat boşta kalan oturum listede görünmemeli")
	}
	if _, ok := list[tooOld]; ok {
		t.Fatal("azami süreyi aşmış oturum listede görünmemeli")
	}
	if m, ok := list[fresh]; !ok || m["current"] == true {
		t.Fatalf("etkin oturum listede olmalı ve 'current' olmamalı: %v", m)
	}
	current := 0
	for _, m := range list {
		if m["current"] == true {
			current++
		}
	}
	if current != 1 {
		t.Fatalf("tam bir oturum 'current' olmalı: %d %v", current, list)
	}

	// Sweeper: two sessions are deleted from the database, enter the revocation list and are written to the audit.
	if n := e.store.PruneExpiredSessions(); n != 2 {
		t.Fatalf("süpürülen oturum sayısı: %d", n)
	}
	var left, revoked int
	_ = e.pg.QueryRow(`SELECT COUNT(*) FROM auth_sessions WHERE token_hash IN ($1, $2)`, stale, tooOld).Scan(&left)
	_ = e.pg.QueryRow(`SELECT COUNT(*) FROM auth_revoked_tokens WHERE token_hash IN ($1, $2)`, stale, tooOld).Scan(&revoked)
	if left != 0 || revoked != 2 {
		t.Fatalf("süpürme: kalan %d, iptal %d", left, revoked)
	}
	var freshLeft int
	_ = e.pg.QueryRow(`SELECT COUNT(*) FROM auth_sessions WHERE token_hash = $1`, fresh).Scan(&freshLeft)
	if freshLeft != 1 {
		t.Fatal("etkin oturum süpürülmemeli")
	}
	acts := e.auditActions(AuditFilter{})
	if acts["session_idle_timeout/success"] < 1 || acts["session_max_age/success"] < 1 {
		t.Fatalf("süpürme denetimi: %v", acts)
	}

	// Audit on the request: a request arriving with a session that exists in the database and has exceeded the idle time is rejected.
	e.insertDBSession("stale-token-2", "admin", "2 hours", "1 hour")
	if code, _, _ := e.call("stale-token-2", "GET", "/api/v1/assurance/sessions", nil); code != 401 {
		t.Fatalf("boşta kalma süresini aşmış oturum kabul edildi: %d", code)
	}
	// A request arriving with a fresh session is accepted.
	if code, _, _ := e.call("fresh-token-1", "GET", "/api/v1/assurance/sessions", nil); code != 200 {
		t.Fatalf("etkin oturum reddedildi: %d", code)
	}
}

// Two screens (Settings > General session durations, Identity > Password policy) write the same policy. PUT changes only the fields sent
// and returns 409 if the version read is stale. Negative check: in the old behaviour the second screen's whole object undid the first change.
func TestPasswordPolicyPartialUpdateAndConflict(t *testing.T) {
	e := newIdentityEnv(t)
	admin, _, _ := e.login("admin", "SecretAdminPass123!")
	const path = "/api/v1/assurance/identity/password-policy"
	_, b, _ := e.call(admin, "GET", path, nil)
	v0, _ := b["version"].(string)
	if v0 == "" {
		t.Fatalf("GET sürüm döndürmeli: %v", b)
	}
	staleCopy := b["policy"].(map[string]any) // the copy the second screen read

	// Screen 1: only the session durations.
	code, b, _ := e.call(admin, "PUT", path, map[string]any{"idle_timeout_minutes": 30, "version": v0})
	if code != 200 {
		t.Fatalf("kısmi güncelleme: %d %v", code, b)
	}
	pol := b["policy"].(map[string]any)
	if pol["idle_timeout_minutes"] != float64(30) || pol["min_length"] != float64(12) || b["version"] == v0 {
		t.Fatalf("kısmi güncelleme sonucu: %v", b)
	}
	// Screen 2: the whole object with the old copy + old version -> 409, the policy does not change, the current values in the response.
	staleCopy["min_length"] = 16
	staleCopy["version"] = v0
	code, b, _ = e.call(admin, "PUT", path, staleCopy)
	if code != 409 || b["code"] != "policy_version_conflict" {
		t.Fatalf("eski sürüm 409 almalı: %d %v", code, b)
	}
	if cur := b["policy"].(map[string]any); cur["idle_timeout_minutes"] != float64(30) {
		t.Fatalf("409 yanıtı güncel politikayı taşımalı: %v", cur)
	}
	_, b, _ = e.call(admin, "GET", path, nil)
	if p := b["policy"].(map[string]any); p["idle_timeout_minutes"] != float64(30) || p["min_length"] != float64(12) {
		t.Fatalf("çakışmadan sonra politika değişmemeli: %v", p)
	}
	// Screen 2 reloads and sends only the field it changed with the current version: both changes remain.
	code, b, _ = e.call(admin, "PUT", path, map[string]any{"min_length": 16, "version": b["version"]})
	if code != 200 {
		t.Fatalf("güncel sürümle yazma: %d %v", code, b)
	}
	if p := b["policy"].(map[string]any); p["idle_timeout_minutes"] != float64(30) || p["min_length"] != float64(16) {
		t.Fatalf("iki değişiklik de kalmalı: %v", p)
	}
	// Unknown field and empty body 400.
	if code, _, _ = e.call(admin, "PUT", path, map[string]any{"idle_minutes": 5}); code != 400 {
		t.Fatalf("bilinmeyen alan: %d", code)
	}
	if code, _, _ = e.call(admin, "PUT", path, map[string]any{}); code != 400 {
		t.Fatalf("boş gövde: %d", code)
	}
}

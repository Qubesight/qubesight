// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/testutil"
)

func TestAPIKeyFormat(t *testing.T) {
	tok, prefix, hash, err := NewAPIKey()
	if err != nil || !IsAPIKeyToken(tok) || apiKeyPrefixOf(tok) != prefix || HashAPIKey(tok) != hash || len(hash) != 64 {
		t.Fatalf("tok=%q prefix=%q err=%v", tok, prefix, err)
	}
	for _, bad := range []string{"qsk_", "qsk_zzzzzzzzzzzz_" + strings.Repeat("a", 43), "qsk_abc_def", "Bearer x"} {
		if apiKeyPrefixOf(bad) != "" {
			t.Errorf("%q parsed", bad)
		}
	}
	if !APIKeyPathAllowed(MCPPath) || APIKeyPathAllowed("/api/v1/analytics/dash") || APIKeyPathAllowed(MCPKeysPath) {
		t.Fatal("API keys must work on the MCP endpoint only")
	}
}

// Real PostgreSQL + middleware: the key works only on the MCP endpoint, with its owner's current account.
func TestAPIKeyMiddlewareEndToEnd(t *testing.T) {
	db := testutil.Postgres(t)
	store := setupTestStore(t)
	if err := store.SetDB(db); err != nil {
		t.Fatal(err)
	}
	u, _, err := store.CreateManagedUser(NewUserSpec{Username: "mcp.analyst", Role: RoleAnalyst, Password: "Tr0ub4dor&3-Kv7x-mcp", CreatedBy: "test"})
	if err != nil {
		t.Fatal(err)
	}
	aud, _, err := store.CreateManagedUser(NewUserSpec{Username: "mcp.auditor", Role: RoleAuditor, Password: "Tr0ub4dor&3-Kv7x-aud", CreatedBy: "test"})
	if err != nil {
		t.Fatal(err)
	}
	// New accounts must change their password at first login (tested separately below); it is lifted here.
	if _, err := db.Exec(`UPDATE auth_users SET must_change_password = FALSE WHERE id IN ($1, $2)`, u.ID, aud.ID); err != nil {
		t.Fatal(err)
	}
	mk := func(userID, username string, expires time.Time) string {
		tok, prefix, hash, err := NewAPIKey()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO api_keys (user_id, username, name, prefix, hash, expires_at) VALUES ($1,$2,'t',$3,$4,$5)`, userID, username, prefix, hash, expires); err != nil {
			t.Fatal(err)
		}
		return tok
	}
	key := mk(u.ID, u.Username, time.Now().Add(time.Hour))
	audKey := mk(aud.ID, aud.Username, time.Now().Add(time.Hour))
	expired := mk(u.ID, u.Username, time.Now().Add(-time.Minute))

	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/mcp", func(w http.ResponseWriter, r *http.Request) {
		cu, _ := UserFromContext(r.Context())
		sess, _ := SessionFromContext(r.Context())
		_, _ = w.Write([]byte(cu.Username + "|" + string(cu.Role) + "|" + sess.AuthMethod))
	})
	mux.HandleFunc("/api/v1/analytics/dash", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("dash")) })
	h := AuthMiddleware(store)(mux)
	do := func(method, path, tok string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(`{}`))
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	if rec := do("POST", MCPPath, key); rec.Code != 200 || rec.Body.String() != "mcp.analyst|analyst|api_key" {
		t.Fatalf("valid key = %d %q", rec.Code, rec.Body.String())
	}
	if rec := do("GET", "/api/v1/analytics/dash", key); rec.Code != http.StatusUnauthorized {
		t.Fatalf("key on another path = %d", rec.Code)
	}
	// The auditor can use read-only MCP with POST.
	if rec := do("POST", MCPPath, audKey); rec.Code != 200 || !strings.HasPrefix(rec.Body.String(), "mcp.auditor|auditor") {
		t.Fatalf("auditor = %d %q", rec.Code, rec.Body.String())
	}
	if rec := do("POST", MCPPath, expired); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expired = %d", rec.Code)
	}
	forged := key[:len(key)-4] + "AAAA"
	if rec := do("POST", MCPPath, forged); rec.Code != http.StatusUnauthorized {
		t.Fatalf("forged = %d", rec.Code)
	}
	// A role change takes effect immediately; a disabled account and a revoked key are rejected.
	if _, err := db.Exec(`UPDATE auth_users SET role = 'dba' WHERE id = $1`, u.ID); err != nil {
		t.Fatal(err)
	}
	if rec := do("POST", MCPPath, key); rec.Code != 200 || !strings.HasPrefix(rec.Body.String(), "mcp.analyst|dba") {
		t.Fatalf("role change = %d %q", rec.Code, rec.Body.String())
	}
	if _, err := db.Exec(`UPDATE auth_users SET must_change_password = TRUE WHERE id = $1`, u.ID); err != nil {
		t.Fatal(err)
	}
	if rec := do("POST", MCPPath, key); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "password_change_required") {
		t.Fatalf("must change password = %d %q", rec.Code, rec.Body.String())
	}
	if _, err := db.Exec(`UPDATE auth_users SET must_change_password = FALSE, disabled = TRUE WHERE id = $1`, u.ID); err != nil {
		t.Fatal(err)
	}
	if rec := do("POST", MCPPath, key); rec.Code != http.StatusUnauthorized {
		t.Fatalf("disabled = %d", rec.Code)
	}
	if _, err := db.Exec(`UPDATE auth_users SET disabled = FALSE WHERE id = $1`, u.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE api_keys SET revoked_at = NOW() WHERE prefix = $1`, apiKeyPrefixOf(key)); err != nil {
		t.Fatal(err)
	}
	if rec := do("POST", MCPPath, key); rec.Code != http.StatusUnauthorized {
		t.Fatalf("revoked = %d", rec.Code)
	}
	// The last-use record is written (asynchronously).
	time.Sleep(300 * time.Millisecond)
	var used int
	if err := db.QueryRow(`SELECT use_count FROM api_keys WHERE prefix = $1`, apiKeyPrefixOf(audKey)).Scan(&used); err != nil || used < 1 {
		t.Fatalf("use_count = %d %v", used, err)
	}
}

// SEC-05 #2: events that recover the account (password change, reset, deletion, disable) revoke the keys too.
func TestAPIKeysRevokedOnAccountRecovery(t *testing.T) {
	db := testutil.Postgres(t)
	store := setupTestStore(t)
	if err := store.SetDB(db); err != nil {
		t.Fatal(err)
	}
	u, _, err := store.CreateManagedUser(NewUserSpec{Username: "mcp.victim", Role: RoleAnalyst, Password: "Tr0ub4dor&3-Kv7x-vic", CreatedBy: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE auth_users SET must_change_password = FALSE WHERE id = $1`, u.ID); err != nil {
		t.Fatal(err)
	}
	mk := func() string {
		tok, prefix, hash, err := NewAPIKey()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO api_keys (user_id, username, name, prefix, hash, expires_at) VALUES ($1,$2,'t',$3,$4,$5)`, u.ID, u.Username, prefix, hash, time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return tok
	}
	valid := func(tok string) bool { _, err := store.ValidateAPIKey(tok, "127.0.0.1"); return err == nil }

	k := mk()
	if !valid(k) {
		t.Fatal("yeni anahtar geçerli olmalı")
	}
	if _, err := store.ResetPassword(u.ID, ""); err != nil {
		t.Fatal(err)
	}
	if valid(k) {
		t.Fatal("parola sıfırlanınca anahtar geri alınmalı")
	}
	if n := store.RevokeUserAPIKeys(u.ID, "test"); n != 0 {
		t.Fatalf("geri alınmış anahtar yeniden sayılmamalı: %d", n)
	}

	k2 := mk()
	if n := store.RevokeUserAPIKeys(u.ID, "test"); n != 1 || valid(k2) {
		t.Fatalf("etkin anahtar geri alınmalı: n=%d", n)
	}

	k3 := mk()
	if _, err := store.DeleteUser(u.ID); err != nil {
		t.Fatal(err)
	}
	if valid(k3) {
		t.Fatal("hesap silinince anahtar geri alınmalı")
	}
}

// When the account is deleted the personal preference rows are deleted too; another account's remain (migration 099).
func TestDeleteUserRemovesPreferences(t *testing.T) {
	db := testutil.Postgres(t)
	store := setupTestStore(t)
	if err := store.SetDB(db); err != nil {
		t.Fatal(err)
	}
	a, _, err := store.CreateManagedUser(NewUserSpec{Username: "pref.a", Role: RoleAnalyst, Password: "Tr0ub4dor&3-Kv7x-pa", CreatedBy: "test"})
	if err != nil {
		t.Fatal(err)
	}
	b, _, err := store.CreateManagedUser(NewUserSpec{Username: "pref.b", Role: RoleAnalyst, Password: "Tr0ub4dor&3-Kv7x-pb", CreatedBy: "test"})
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range []string{a.Username, b.Username} {
		if _, err := db.Exec(`INSERT INTO user_preferences (username, pref_key, value) VALUES ($1, 'dashboard.layout.home', '{}'::jsonb)`, u); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.DeleteUser(a.ID); err != nil {
		t.Fatal(err)
	}
	var na, nb int
	_ = db.QueryRow(`SELECT COUNT(*) FROM user_preferences WHERE username = $1`, a.Username).Scan(&na)
	_ = db.QueryRow(`SELECT COUNT(*) FROM user_preferences WHERE username = $1`, b.Username).Scan(&nb)
	if na != 0 || nb != 1 {
		t.Fatalf("preferences after delete: deleted=%d other=%d", na, nb)
	}
}

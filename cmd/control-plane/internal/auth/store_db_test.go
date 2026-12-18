// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"database/sql"
	"os"
	"testing"
	"time"

	_ "github.com/lib/pq"
)

func TestSessionStore_DatabasePersistenceAcrossRestarts(t *testing.T) {
	dsn := os.Getenv("POSTGRES_METADATA_DSN")
	if dsn == "" {
		t.Skip("Skipping TestSessionStore_DatabasePersistenceAcrossRestarts; POSTGRES_METADATA_DSN not set")
	}

	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatalf("Failed to open postgres: %v", err)
	}
	defer db.Close()

	if err := db.Ping(); err != nil {
		t.Skipf("Postgres unreachable (%v); skipping test", err)
	}

	// 1. Initialize Store 1 with DB
	store1, err := NewSessionStore()
	if err != nil {
		t.Fatalf("Failed to create store1: %v", err)
	}
	if err := store1.SetDB(db); err != nil {
		t.Fatalf("store1.SetDB failed: %v", err)
	}

	testUser := "db_persist_user"
	testPass := "SecurePass123!"

	// Cleanup old test data
	_, _ = db.Exec("DELETE FROM auth_users WHERE LOWER(username) = LOWER($1)", testUser)

	_, err = store1.CreateUserWithScopes(testUser, testPass, RoleAnalyst, []string{"analytics"})
	if err != nil {
		t.Fatalf("CreateUserWithScopes failed: %v", err)
	}

	// Authenticate and obtain session
	session1, err := store1.Authenticate(testUser, testPass)
	if err != nil {
		t.Fatalf("Authenticate failed: %v", err)
	}
	if session1.Token == "" {
		t.Fatal("Expected non-empty session token")
	}

	// 2. Simulate Process Restart: instantiate completely new SessionStore2
	store2, err := NewSessionStore()
	if err != nil {
		t.Fatalf("Failed to create store2: %v", err)
	}
	if err := store2.SetDB(db); err != nil {
		t.Fatalf("store2.SetDB failed: %v", err)
	}

	// Verify user persisted across restarts
	persistedUser, ok := store2.GetUser(testUser)
	if !ok || persistedUser == nil {
		t.Fatalf("User %s did not persist across store restarts", testUser)
	}
	if persistedUser.Role != RoleAnalyst {
		t.Errorf("Expected role %s, got %s", RoleAnalyst, persistedUser.Role)
	}

	// Verify session token persisted and is valid in the new store
	validatedSess, valid := store2.ValidateToken(session1.Token)
	if !valid || validatedSess == nil {
		t.Fatalf("Session token failed validation on new store after restart")
	}
	if validatedSess.Username != testUser || validatedSess.Role != RoleAnalyst {
		t.Errorf("Restored session state mismatch: %+v", validatedSess)
	}

	// 3. Revoke token on store2
	if err := store2.RevokeToken(session1.Token); err != nil {
		t.Fatalf("RevokeToken failed: %v", err)
	}

	// 4. Simulate second restart: store3
	store3, err := NewSessionStore()
	if err != nil {
		t.Fatalf("Failed to create store3: %v", err)
	}
	if err := store3.SetDB(db); err != nil {
		t.Fatalf("store3.SetDB failed: %v", err)
	}

	// Revoked token must be rejected even after another restart!
	_, validAfterRevoke := store3.ValidateToken(session1.Token)
	if validAfterRevoke {
		t.Errorf("Revoked token was erroneously accepted after store restart!")
	}

	// Cleanup
	_, _ = db.Exec("DELETE FROM auth_users WHERE LOWER(username) = LOWER($1)", testUser)
}

func TestSessionStore_DatabaseWriteFailuresAndRecovery(t *testing.T) {
	dsn := os.Getenv("POSTGRES_METADATA_DSN")
	if dsn == "" {
		t.Skip("Skipping TestSessionStore_DatabaseWriteFailuresAndRecovery; POSTGRES_METADATA_DSN not set")
	}

	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatalf("Failed to open postgres: %v", err)
	}
	defer db.Close()

	if err := db.Ping(); err != nil {
		t.Skipf("Postgres unreachable (%v); skipping test", err)
	}

	store, err := NewSessionStore()
	if err != nil {
		t.Fatalf("NewSessionStore failed: %v", err)
	}
	if err := store.SetDB(db); err != nil {
		t.Fatalf("SetDB failed: %v", err)
	}

	// 1. Simulate DB outage by closing db connection on store
	failDB, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatalf("failDB open failed: %v", err)
	}
	_ = failDB.Close() // closed immediately to produce sql: database is closed errors

	failStore, err := NewSessionStore()
	if err != nil {
		t.Fatalf("NewSessionStore failed: %v", err)
	}
	failStore.db = failDB // direct assignment of closed connection

	// 1.1 CreateUserWithScopes must fail and NOT persist to memory
	_, createErr := failStore.CreateUserWithScopes("fail_user", "password123", RoleAnalyst, nil)
	if createErr == nil {
		t.Fatal("Expected CreateUserWithScopes to fail when DB write fails, got nil")
	}
	if _, exists := failStore.GetUser("fail_user"); exists {
		t.Fatal("Expected fail_user NOT to be retained in memory when DB write fails")
	}

	// 1.2 Authenticate must fail and NOT issue a valid memory session
	// First add a user only in memory on failStore
	failStore.mu.Lock()
	failStore.users["valid_mem_user"] = &User{
		ID:           "u-mem-1",
		Username:     "valid_mem_user",
		Role:         RoleAnalyst,
		PasswordHash: "plaintext-test-pw",
	}
	failStore.mu.Unlock()

	sess, authErr := failStore.Authenticate("valid_mem_user", "plaintext-test-pw")
	if authErr == nil {
		t.Fatal("Expected Authenticate to fail when DB session insert fails, got nil")
	}
	if sess != nil {
		t.Fatal("Expected Authenticate to return nil session on DB failure")
	}

	// 1.3 CreateSessionForUser must fail on DB failure
	_, createSessErr := failStore.CreateSessionForUser(&User{
		ID:       "u-mem-2",
		Username: "user2",
		Role:     RoleAdmin,
	}, 1*time.Hour, "")
	if createSessErr == nil {
		t.Fatal("Expected CreateSessionForUser to fail on closed DB, got nil")
	}

	// 1.4 RevokeToken must fail on DB failure
	revokeErr := failStore.RevokeToken("any-token-to-revoke")
	if revokeErr == nil {
		t.Fatal("Expected RevokeToken to fail on closed DB, got nil")
	}

	// 2. Recovery: with valid healthy DB, all operations succeed
	recoverStore, err := NewSessionStore()
	if err != nil {
		t.Fatalf("NewSessionStore failed: %v", err)
	}
	if err := recoverStore.SetDB(db); err != nil {
		t.Fatalf("SetDB failed: %v", err)
	}

	recoveredUser := "recovered_user"
	_, _ = db.Exec("DELETE FROM auth_users WHERE LOWER(username) = LOWER($1)", recoveredUser)
	u, err := recoverStore.CreateUserWithScopes(recoveredUser, "ValidPass123!", RoleDBA, []string{"audit"})
	if err != nil {
		t.Fatalf("Expected CreateUserWithScopes to succeed on healthy DB, got %v", err)
	}
	if u == nil {
		t.Fatal("Expected created user, got nil")
	}

	s, err := recoverStore.Authenticate(recoveredUser, "ValidPass123!")
	if err != nil {
		t.Fatalf("Expected Authenticate to succeed on healthy DB, got %v", err)
	}
	if s == nil || s.Token == "" {
		t.Fatal("Expected valid session token")
	}

	if err := recoverStore.RevokeToken(s.Token); err != nil {
		t.Fatalf("Expected RevokeToken to succeed on healthy DB, got %v", err)
	}
	if _, valid := recoverStore.ValidateToken(s.Token); valid {
		t.Fatal("Expected token to be invalid after revocation")
	}

	// Cleanup
	_, _ = db.Exec("DELETE FROM auth_users WHERE LOWER(username) = LOWER($1)", recoveredUser)
}

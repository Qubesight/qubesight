// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"database/sql"
	"testing"
	"time"

	_ "github.com/lib/pq"
)

// The PostgreSQL step of session revocation is done outside s.mu and the in-memory session is deleted even if it fails (the error is still returned). Previously the lock
// was held during the PG operation (a stuck PG froze all requests) and on a PG error the session stayed valid in memory.
func TestRevokeTokenDropsTheInMemorySessionEvenWhenPostgresFails(t *testing.T) {
	failDB, err := sql.Open("postgres", "postgres://u:p@127.0.0.1:1/x?sslmode=disable&connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	_ = failDB.Close() // "sql: database is closed"
	s, err := NewSessionStore()
	if err != nil {
		t.Fatal(err)
	}
	s.db = failDB
	tok := "tok-revoke-1"
	s.mu.Lock()
	s.sessions[tok] = &Session{Token: tok, Username: "u", ExpiresAt: time.Now().Add(time.Hour)}
	s.mu.Unlock()

	done := make(chan error, 1)
	go func() { done <- s.RevokeToken(tok) }()
	select {
	case err = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("RevokeToken süre sınırı olmadan takıldı")
	}
	if err == nil {
		t.Fatal("PG hatası dönmeli")
	}
	s.mu.RLock()
	_, still := s.sessions[tok]
	s.mu.RUnlock()
	if still {
		t.Fatal("PG adımı başarısız olsa da oturum bellekten silinmeli")
	}
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	_ "github.com/lib/pq"
	"github.com/qubesight/control-plane/internal/testutil"
)

// 2.0.115 N1: while the PostgreSQL primary was changing (connection down or read-only) a valid session got 401, a correct password got 401 "Invalid username or password"
// and it was counted against the IP limit. Now: 503 + Retry-After, it is not counted as a failed login, the session is not treated as invalid.
func TestSessionValidationDuringDatabaseOutageIsUnavailableNotUnauthorized(t *testing.T) {
	db := testutil.Postgres(t)
	a := newDBStore(t, db)
	u := newSettledMFAUser(t, a, "fo.user", RoleAdmin)
	sess, err := a.AuthenticateMeta(u.Username, mfaPass, mfaMeta0)
	if err != nil {
		t.Fatal(err)
	}
	// another copy (this session is not in memory) and the database is down
	b := newDBStore(t, db)
	dead, _ := sql.Open("postgres", "postgres://nobody:x@127.0.0.1:1/none?sslmode=disable&connect_timeout=1")
	t.Cleanup(func() { dead.Close() })
	b.setDBForTest(dead)
	if got, err := b.ValidateTokenErr(sess.Token); got != nil || !errors.Is(err, ErrSessionStoreUnavailable) {
		t.Fatalf("doğrulanamadı = 503 sınıfı olmalı: %v %v", got, err)
	}
	if _, ok := b.ValidateToken(sess.Token); ok {
		t.Fatal("sarmalayıcı doğrulanamayanı geçerli saymamalı")
	}
	// when the database returns the same session is valid; a really unknown token is invalid (not an error)
	b.setDBForTest(db)
	if got, err := b.ValidateTokenErr(sess.Token); err != nil || got == nil {
		t.Fatalf("oturum dönüşte geçerli olmalı: %v %v", got, err)
	}
	if got, err := b.ValidateTokenErr("bilinmeyen-jeton"); got != nil || err != nil {
		t.Fatalf("bilinmeyen jeton geçersizdir (hata değil): %v %v", got, err)
	}
}

func TestMiddlewareAnswers503NotUnauthorizedWhenTheSessionStoreIsDown(t *testing.T) {
	db := testutil.Postgres(t)
	a := newDBStore(t, db)
	u := newSettledMFAUser(t, a, "fo.mw", RoleAdmin)
	sess, _ := a.AuthenticateMeta(u.Username, mfaPass, mfaMeta0)
	b := newDBStore(t, db)
	dead, _ := sql.Open("postgres", "postgres://nobody:x@127.0.0.1:1/none?sslmode=disable&connect_timeout=1")
	t.Cleanup(func() { dead.Close() })
	b.setDBForTest(dead)
	h := AuthMiddleware(b)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	req := httptest.NewRequest("GET", "/api/v1/auth/me", nil)
	req.Header.Set("Authorization", "Bearer "+sess.Token)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("503 + Retry-After beklenirdi: %d %q", rec.Code, rec.Body.String())
	}
}

func TestLoginDuringReadOnlyDatabaseIsUnavailableAndNotCounted(t *testing.T) {
	db := testutil.Postgres(t)
	s := newDBStore(t, db)
	u := newSettledMFAUser(t, s, "fo.login", RoleAdmin)
	var name string
	if err := db.QueryRow(`SELECT current_database()`).Scan(&name); err != nil {
		t.Fatal(err)
	}
	// like a copy that stayed up from before the promotion: reads work, writes are rejected with "read-only transaction"
	if _, err := db.Exec(`ALTER DATABASE "` + name + `" SET default_transaction_read_only = on`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = db.Exec(`ALTER DATABASE "` + name + `" RESET default_transaction_read_only`) })
	db.SetMaxIdleConns(0) // so the connections are renewed
	h := NewAuthHandler(s)
	body := `{"username":"` + u.Username + `","password":"` + mfaPass + `"}`
	for i := 0; i < 12; i++ { // even if the limit (a few attempts by default) is exceeded it must stay 503, it must not be 429
		req := httptest.NewRequest("POST", "/api/v1/auth/login", strings.NewReader(body))
		req.RemoteAddr = "10.1.2.3:5555"
		rec := httptest.NewRecorder()
		h.LoginHandler(rec, req)
		if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" {
			t.Fatalf("deneme %d: 503 beklenirdi, geldi %d %s", i, rec.Code, rec.Body.String())
		}
		var out struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		if strings.Contains(rec.Body.String(), "Invalid username or password") {
			t.Fatalf("yanlış kimlik bilgisi diye bildirilmemeli: %s", rec.Body.String())
		}
	}
	if loginFailureCounts(ErrLoginUnavailable) || loginFailureCounts(errors.New("herhangi bir veritabanı hatası")) || !loginFailureCounts(ErrInvalidCredentials) {
		t.Fatal("sayım sınıfı yanlış")
	}
}

// setDBForTest: changes the copy's database and empties the sessions in memory (like a session opened on another copy).
func (s *SessionStore) setDBForTest(db *sql.DB) {
	s.dbMu.Lock()
	s.db, s.dbProvider = db, nil
	s.dbMu.Unlock()
	s.mu.Lock()
	s.sessions = map[string]*Session{}
	s.mu.Unlock()
}

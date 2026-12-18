// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// issueSetupSession models the operator's out-of-band exchange and returns
// only the server-issued session cookie for later API calls.
func issueSetupSession(t *testing.T, server *SetupServer, router http.Handler) *http.Cookie {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/setup/session", nil)
	req.Header.Set("X-Setup-Token", server.Token)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("bootstrap token exchange failed: %d %s", rec.Code, rec.Body.String())
	}
	for _, cookie := range rec.Result().Cookies() {
		if cookie.Name == SetupSessionCookieName {
			if !cookie.HttpOnly || cookie.Secure {
				t.Fatalf("unexpected setup session cookie flags: %+v", cookie)
			}
			return cookie
		}
	}
	t.Fatal("setup session exchange did not issue an HttpOnly session cookie")
	return nil
}

func TestSETUP02A_CorrectToken(t *testing.T) {
	server, err := NewSetupServer("", "", t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	router := server.Router()

	cookie := issueSetupSession(t, server, router)
	req := httptest.NewRequest(http.MethodGet, "/api/status", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected authenticated setup status, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestSETUP02A_WrongToken(t *testing.T) {
	server, err := NewSetupServer("", "", t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/setup/session", nil)
	req.Header.Set("X-Setup-Token", "definitely-not-the-bootstrap-token")
	rec := httptest.NewRecorder()
	server.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected wrong token to return 401, got %d", rec.Code)
	}
	if len(rec.Result().Cookies()) != 0 {
		t.Fatal("wrong token must not issue a session cookie")
	}
	if strings.Contains(rec.Body.String(), server.Token) {
		t.Fatal("wrong-token response leaked the valid bootstrap token")
	}
}

func TestSETUP02A_Replay(t *testing.T) {
	server, err := NewSetupServer("", "", t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	router := server.Router()
	_ = issueSetupSession(t, server, router)

	replay := httptest.NewRequest(http.MethodPost, "/api/setup/session", nil)
	replay.Header.Set("X-Setup-Token", server.Token)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, replay)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected replayed bootstrap token to return 401, got %d", rec.Code)
	}
}

func TestSETUP02A_ConcurrentExchange(t *testing.T) {
	server, err := NewSetupServer("", "", t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	router := server.Router()

	const requestCount = 16
	start := make(chan struct{})
	results := make(chan int, requestCount)
	var wg sync.WaitGroup
	for i := 0; i < requestCount; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			req := httptest.NewRequest(http.MethodPost, "/api/setup/session", nil)
			req.Header.Set("X-Setup-Token", server.Token)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			results <- rec.Code
		}()
	}
	close(start)
	wg.Wait()
	close(results)

	var success, unauthorized int
	for code := range results {
		switch code {
		case http.StatusOK:
			success++
		case http.StatusUnauthorized:
			unauthorized++
		default:
			t.Fatalf("concurrent exchange returned unexpected status %d", code)
		}
	}
	if success != 1 || unauthorized != requestCount-1 {
		t.Fatalf("concurrent exchange statuses: got %d successful and %d unauthorized, want 1 successful and %d unauthorized", success, unauthorized, requestCount-1)
	}
}

func TestSETUP02A_Expiry(t *testing.T) {
	clock := time.Date(2026, 9, 20, 12, 0, 0, 0, time.UTC)
	server, err := NewSetupServerWithOptions("", "", t.TempDir(), nil, SetupServerOptions{
		TokenTTL: time.Minute,
		Now:      func() time.Time { return clock },
	})
	if err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(time.Minute + time.Nanosecond)
	req := httptest.NewRequest(http.MethodPost, "/api/setup/session", nil)
	req.Header.Set("X-Setup-Token", server.Token)
	rec := httptest.NewRecorder()
	server.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected expired bootstrap token to return 401, got %d", rec.Code)
	}
}

func TestSETUP02A_Restart(t *testing.T) {
	secretsDir := t.TempDir()
	clock := time.Date(2026, 9, 20, 12, 0, 0, 0, time.UTC)
	options := SetupServerOptions{TokenTTL: time.Hour, Now: func() time.Time { return clock }}
	first, err := NewSetupServerWithOptions("", "", secretsDir, nil, options)
	if err != nil {
		t.Fatal(err)
	}
	token := first.Token

	// Restart before exchange must preserve the still-unconsumed token and its
	// original expiry window.
	restartedBeforeUse, err := NewSetupServerWithOptions("", "", secretsDir, nil, options)
	if err != nil {
		t.Fatal(err)
	}
	if restartedBeforeUse.Token != token {
		t.Fatal("restart rotated an unexpired bootstrap token")
	}
	sessionCookie := issueSetupSession(t, restartedBeforeUse, restartedBeforeUse.Router())

	restarted, err := NewSetupServerWithOptions("", "", secretsDir, nil, options)
	if err != nil {
		t.Fatal(err)
	}

	// The consumed bootstrap token remains consumed after restart, while the
	// derived owner session remains usable until its persisted expiry.
	replay := httptest.NewRequest(http.MethodPost, "/api/setup/session", nil)
	replay.Header.Set("X-Setup-Token", token)
	replayRec := httptest.NewRecorder()
	restarted.Router().ServeHTTP(replayRec, replay)
	if replayRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected consumed token to stay invalid after restart, got %d", replayRec.Code)
	}
	status := httptest.NewRequest(http.MethodGet, "/api/status", nil)
	status.AddCookie(sessionCookie)
	statusRec := httptest.NewRecorder()
	restarted.Router().ServeHTTP(statusRec, status)
	if statusRec.Code != http.StatusOK {
		t.Fatalf("expected persisted session to survive restart, got %d: %s", statusRec.Code, statusRec.Body.String())
	}
}

func TestSETUP02A_MissingStateFailsClosed(t *testing.T) {
	secretsDir := t.TempDir()
	server, err := NewSetupServer("", "", secretsDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = issueSetupSession(t, server, server.Router())

	statePath := filepath.Join(secretsDir, BootstrapStateFileName)
	if err := os.Remove(statePath); err != nil {
		t.Fatalf("remove bootstrap state: %v", err)
	}

	if _, err := NewSetupServer("", "", secretsDir, nil); err == nil {
		t.Fatal("restart must fail closed when bootstrap state is missing for an existing token")
	} else if !strings.Contains(err.Error(), "state is missing") {
		t.Fatalf("unexpected missing-state error: %v", err)
	}
}

func TestSETUP02A_RestartRepairsPermissions(t *testing.T) {
	secretsDir := t.TempDir()
	if _, err := NewSetupServer("", "", secretsDir, nil); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{BootstrapTokenFileName, BootstrapStateFileName} {
		path := filepath.Join(secretsDir, name)
		if err := os.Chmod(path, 0644); err != nil {
			t.Fatalf("relaxing %s permissions: %v", name, err)
		}
	}

	if _, err := NewSetupServer("", "", secretsDir, nil); err != nil {
		t.Fatalf("restart should repair existing secret permissions: %v", err)
	}
	for _, name := range []string{BootstrapTokenFileName, BootstrapStateFileName} {
		info, err := os.Stat(filepath.Join(secretsDir, name))
		if err != nil {
			t.Fatalf("stat %s after restart: %v", name, err)
		}
		if got := info.Mode().Perm(); got != DefaultSecretFilePerm {
			t.Fatalf("%s permissions after restart = %o, want %o", name, got, DefaultSecretFilePerm)
		}
	}
}

func TestSETUP02A_Redaction(t *testing.T) {
	secretsDir := t.TempDir()
	server, err := NewSetupServer("", "", secretsDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := RedactSecret("bootstrap token="+server.Token, server.Token); strings.Contains(got, server.Token) {
		t.Fatal("known bootstrap token was not redacted from log text")
	}

	index := httptest.NewRecorder()
	server.Router().ServeHTTP(index, httptest.NewRequest(http.MethodGet, "/", nil))
	if strings.Contains(index.Body.String(), server.Token) {
		t.Fatal("bootstrap token leaked into index HTML")
	}
	if !strings.Contains(index.Body.String(), `type="password" id="input-token"`) {
		t.Fatal("bootstrap token input must be masked in the UI")
	}
	for _, route := range []string{
		"/?token=" + server.Token,
		"/healthz?token=" + server.Token,
		"/web/setup.js?token=" + server.Token,
		"/api/status?token=" + server.Token,
	} {
		query := httptest.NewRecorder()
		server.Router().ServeHTTP(query, httptest.NewRequest(http.MethodGet, route, nil))
		if query.Code != http.StatusBadRequest || strings.Contains(query.Body.String(), server.Token) {
			t.Fatalf("URL query token was accepted or reflected on %s: status=%d body=%q", route, query.Code, query.Body.String())
		}
	}

	web, err := WebFS.ReadFile("web/setup.js")
	if err != nil {
		t.Fatal(err)
	}
	webText := string(web)
	for _, forbidden := range []string{"sessionStorage", "URLSearchParams", "qs_setup_token"} {
		if strings.Contains(webText, forbidden) {
			t.Fatalf("bootstrap token persisted or read from UI state: %s", forbidden)
		}
	}
	tokenInfo, err := os.Stat(filepath.Join(secretsDir, BootstrapTokenFileName))
	if err != nil {
		t.Fatalf("expected protected bootstrap token file: %v", err)
	}
	if tokenInfo.Mode().Perm() != DefaultSecretFilePerm {
		t.Fatalf("bootstrap token file permissions = %o, want %o", tokenInfo.Mode().Perm(), DefaultSecretFilePerm)
	}
	stateInfo, err := os.Stat(filepath.Join(secretsDir, BootstrapStateFileName))
	if err != nil {
		t.Fatalf("expected protected bootstrap state file: %v", err)
	}
	if stateInfo.Mode().Perm() != DefaultSecretFilePerm {
		t.Fatalf("bootstrap state file permissions = %o, want %o", stateInfo.Mode().Perm(), DefaultSecretFilePerm)
	}
}

// The session outlives the 15-minute window of the single-use token: the service install (image loading, compose up, waiting for
// health) can exceed this time and the token cannot be reused; still, the session has its own upper limit.
func TestSETUP02A_SessionOutlivesTokenWindowButStaysBounded(t *testing.T) {
	clock := time.Date(2026, 10, 16, 9, 0, 0, 0, time.UTC)
	server, err := NewSetupServerWithOptions("", "", t.TempDir(), nil, SetupServerOptions{
		TokenTTL:   time.Minute,
		SessionTTL: time.Hour,
		Now:        func() time.Time { return clock },
	})
	if err != nil {
		t.Fatal(err)
	}
	router := server.Router()
	cookie := issueSetupSession(t, server, router)
	status := func() int {
		req := httptest.NewRequest(http.MethodGet, "/api/status", nil)
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec.Code
	}
	clock = clock.Add(30 * time.Minute) // far beyond the token window
	if code := status(); code != http.StatusOK {
		t.Fatalf("oturum belirteç penceresinden sonra da geçerli olmalı, alınan %d", code)
	}
	clock = clock.Add(31 * time.Minute) // session upper limit (1 hour) exceeded
	if code := status(); code != http.StatusUnauthorized {
		t.Fatalf("oturum kendi üst sınırında sona ermeli, alınan %d", code)
	}
	// The token cannot be reused.
	replay := httptest.NewRequest(http.MethodPost, "/api/setup/session", nil)
	replay.Header.Set("X-Setup-Token", server.Token)
	replayRec := httptest.NewRecorder()
	router.ServeHTTP(replayRec, replay)
	if replayRec.Code != http.StatusUnauthorized {
		t.Fatalf("tüketilmiş belirteç yeniden kabul edilmemeli, alınan %d", replayRec.Code)
	}
	if DefaultSetupSessionTTL != 2*time.Hour || DefaultBootstrapTokenTTL != 15*time.Minute {
		t.Fatal("varsayılan süreler: belirteç 15 dk, oturum 2 saat")
	}
}

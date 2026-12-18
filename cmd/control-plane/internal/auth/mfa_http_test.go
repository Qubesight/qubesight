// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// Built-in two-step verification: HTTP-level tests with the real middleware + real handlers.

type mfaHTTP struct {
	t      *testing.T
	s      *SessionStore
	h      *AuthHandler
	srv    http.Handler
	clock  *mfaClock
	mu     sync.Mutex
	events []Event
}

func newMFAHTTP(t *testing.T) *mfaHTTP {
	t.Helper()
	e := &mfaHTTP{t: t, clock: useMFAClock(t)}
	e.s = newPolicyStore(t, nil)
	e.h = NewAuthHandler(e.s)
	mux := http.NewServeMux()
	for path, fn := range map[string]http.HandlerFunc{
		"/api/v1/auth/login": e.h.LoginHandler, "/api/v1/auth/logout": e.h.LogoutHandler, "/api/v1/auth/me": e.h.MeHandler,
		"/api/v1/auth/change-password": e.h.ChangePasswordHandler, "/api/v1/auth/password-policy": e.h.PasswordPolicyHandler,
		"/api/v1/auth/mfa/verify": e.h.MFAVerifyHandler, "/api/v1/auth/mfa/status": e.h.MFAStatusHandler,
		"/api/v1/auth/mfa/enroll/begin": e.h.MFAEnrollBeginHandler, "/api/v1/auth/mfa/enroll/confirm": e.h.MFAEnrollConfirmHandler,
		"/api/v1/auth/mfa/disable": e.h.MFADisableHandler, "/api/v1/auth/mfa/recovery-codes": e.h.MFARecoveryCodesHandler,
		"/api/v1/dummy": func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) },
	} {
		mux.HandleFunc(path, fn)
	}
	e.srv = AuthMiddleware(e.s)(mux)
	SetAuditSink(func(_ context.Context, ev Event) {
		e.mu.Lock()
		e.events = append(e.events, ev)
		e.mu.Unlock()
	})
	t.Cleanup(func() { SetAuditSink(nil) })
	return e
}

func (e *mfaHTTP) do(method, path, token string, body any) (*httptest.ResponseRecorder, map[string]any) {
	e.t.Helper()
	var rdr *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rdr = bytes.NewReader(b)
	} else {
		rdr = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, rdr)
	req.RemoteAddr = "10.5.5.5:4444"
	req.Header.Set("User-Agent", "mfa-http-test")
	req.Header.Set("X-Request-ID", "req-mfa-test")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	e.srv.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec, out
}

func (e *mfaHTTP) actions() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]string, 0, len(e.events))
	for _, ev := range e.events {
		out = append(out, ev.Action)
	}
	return out
}

func (e *mfaHTTP) event(action string) *Event {
	e.mu.Lock()
	defer e.mu.Unlock()
	for i := len(e.events) - 1; i >= 0; i-- {
		if e.events[i].Action == action {
			ev := e.events[i]
			return &ev
		}
	}
	return nil
}

// signIn logs in with the password (and the code if needed) and returns the session token.
func (e *mfaHTTP) signIn(username, password, code string) string {
	e.t.Helper()
	rec, body := e.do(http.MethodPost, "/api/v1/auth/login", "", map[string]string{"username": username, "password": password})
	if rec.Code == http.StatusOK {
		return body["token"].(string)
	}
	if rec.Code != http.StatusUnauthorized || body["error"] != "mfa_required" {
		e.t.Fatalf("giriş: %d %s", rec.Code, rec.Body.String())
	}
	rec, body = e.do(http.MethodPost, "/api/v1/auth/mfa/verify", "", map[string]string{"mfa_token": body["mfa_token"].(string), "code": code})
	if rec.Code != http.StatusOK {
		e.t.Fatalf("doğrulama: %d %s", rec.Code, rec.Body.String())
	}
	return body["token"].(string)
}

// enrollHTTP completes the enrolment over HTTP; it returns the secret key and the recovery codes.
func (e *mfaHTTP) enrollHTTP(token, password string) (string, []string) {
	e.t.Helper()
	rec, begin := e.do(http.MethodPost, "/api/v1/auth/mfa/enroll/begin", token, map[string]string{"password": password})
	if rec.Code != http.StatusOK {
		e.t.Fatalf("begin: %d %s", rec.Code, rec.Body.String())
	}
	secret := begin["secret"].(string)
	code, _ := TOTPCodeAt(secret, mfaNow())
	rec, conf := e.do(http.MethodPost, "/api/v1/auth/mfa/enroll/confirm", token, map[string]string{"enroll_token": begin["enroll_token"].(string), "code": code})
	if rec.Code != http.StatusOK {
		e.t.Fatalf("confirm: %d %s", rec.Code, rec.Body.String())
	}
	var codes []string
	for _, c := range conf["recovery_codes"].([]any) {
		codes = append(codes, c.(string))
	}
	e.clock.advance(30 * time.Second)
	return secret, codes
}

func TestMFAHTTPLoginIsTwoStepWithNoCookiesBeforeTheSecondFactor(t *testing.T) {
	e := newMFAHTTP(t)
	newSettledMFAUser(t, e.s, "http.ali", RoleAnalyst)

	tok := e.signIn("http.ali", mfaPass, "")
	secret, codes := e.enrollHTTP(tok, mfaPass)

	rec, body := e.do(http.MethodPost, "/api/v1/auth/login", "", map[string]string{"username": "http.ali", "password": mfaPass})
	if rec.Code != http.StatusUnauthorized || body["error"] != "mfa_required" {
		t.Fatalf("ikinci adım bekleniyordu: %d %s", rec.Code, rec.Body.String())
	}
	if len(rec.Result().Cookies()) != 0 {
		t.Fatalf("ikinci adımdan önce çerez konmamalı: %v", rec.Result().Cookies())
	}
	if _, has := body["token"]; has {
		t.Fatal("ikinci adımdan önce oturum belirteci dönmemeli")
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("meydan okuma yanıtı önbelleğe alınmamalı")
	}
	mfaTok, _ := body["mfa_token"].(string)
	if !strings.HasPrefix(mfaTok, "mc_") || body["expires_in"].(float64) < 1 {
		t.Fatalf("yanıt: %v", body)
	}
	if methods, _ := body["methods"].([]any); len(methods) != 2 {
		t.Fatalf("yöntemler: %v", body["methods"])
	}

	// wrong code: 401 mfa_invalid_code; the audit event says which account it is for
	rec, body = e.do(http.MethodPost, "/api/v1/auth/mfa/verify", "", map[string]string{"mfa_token": mfaTok, "code": "000000"})
	if rec.Code != http.StatusUnauthorized || body["error"] != "mfa_invalid_code" {
		t.Fatalf("yanlış kod: %d %s", rec.Code, rec.Body.String())
	}
	if len(rec.Result().Cookies()) != 0 {
		t.Fatal("başarısız doğrulamada çerez konmamalı")
	}
	if ev := e.event("login_failed"); ev == nil || ev.Actor != "http.ali" || ev.Details["reason"] != "mfa_invalid_code" || ev.IP != "10.5.5.5" {
		t.Fatalf("login_failed olayı: %+v", ev)
	}

	// correct code: session + cookies + response
	code, _ := TOTPCodeAt(secret, mfaNow())
	rec, body = e.do(http.MethodPost, "/api/v1/auth/mfa/verify", "", map[string]string{"mfa_token": mfaTok, "code": code})
	if rec.Code != http.StatusOK || body["mfa_method"] != "totp" || body["token"] == "" {
		t.Fatalf("doğrulama: %d %s", rec.Code, rec.Body.String())
	}
	names := map[string]bool{}
	for _, c := range rec.Result().Cookies() {
		names[c.Name] = true
		if c.Name == CookieSessionName && !c.HttpOnly {
			t.Fatal("oturum çerezi HttpOnly olmalı")
		}
	}
	if !names[CookieSessionName] || !names[CookieCSRFName] {
		t.Fatalf("çerezler: %v", names)
	}
	if rec, _ := e.do(http.MethodGet, "/api/v1/dummy", body["token"].(string), nil); rec.Code != http.StatusOK {
		t.Fatalf("oturum geçerli olmalı: %d", rec.Code)
	}
	if ev := e.event("login_success"); ev == nil || ev.Details["mfa"] != "totp" || ev.Actor != "http.ali" {
		t.Fatalf("login_success olayı mfa yöntemini taşımalı: %+v", ev)
	}
	for _, a := range []string{"mfa_challenge_issued", "login_failed", "login_success", "mfa_enrolled"} {
		found := false
		for _, got := range e.actions() {
			found = found || got == a
		}
		if !found {
			t.Errorf("denetim olayı yok: %s (var: %v)", a, e.actions())
		}
	}

	// used token and method/body errors
	rec, body = e.do(http.MethodPost, "/api/v1/auth/mfa/verify", "", map[string]string{"mfa_token": mfaTok, "code": code})
	if rec.Code != http.StatusUnauthorized || body["error"] != "mfa_challenge_expired" {
		t.Fatalf("kullanılmış belirteç: %d %s", rec.Code, rec.Body.String())
	}
	if rec, _ := e.do(http.MethodGet, "/api/v1/auth/mfa/verify", "", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET: %d", rec.Code)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/mfa/verify", strings.NewReader("{bozuk"))
	r2 := httptest.NewRecorder()
	e.srv.ServeHTTP(r2, req)
	if r2.Code != http.StatusBadRequest {
		t.Fatalf("bozuk gövde: %d", r2.Code)
	}

	// login with a recovery code: the method and the remaining count are in the response
	e.clock.advance(30 * time.Second)
	rec, body = e.do(http.MethodPost, "/api/v1/auth/login", "", map[string]string{"username": "http.ali", "password": mfaPass})
	rec, body = e.do(http.MethodPost, "/api/v1/auth/mfa/verify", "", map[string]string{"mfa_token": body["mfa_token"].(string), "code": codes[0]})
	if rec.Code != http.StatusOK || body["mfa_method"] != "recovery" || body["recovery_codes_remaining"].(float64) != float64(recoveryCodeCount-1) {
		t.Fatalf("kurtarma kodu girişi: %d %s", rec.Code, rec.Body.String())
	}
	if ev := e.event("mfa_recovery_code_used"); ev == nil || ev.Severity != "warning" {
		t.Fatalf("kurtarma kodu kullanımı uyarı düzeyinde denetlenmeli: %+v", ev)
	}
}

func TestMFAHTTPLockedAccountGetsRetryAfter(t *testing.T) {
	e := newMFAHTTP(t)
	newSettledMFAUser(t, e.s, "http.lock", RoleAnalyst)
	tok := e.signIn("http.lock", mfaPass, "")
	e.enrollHTTP(tok, mfaPass)
	var last *httptest.ResponseRecorder
	var lastBody map[string]any
	for i := 0; i < 2; i++ {
		_, b := e.do(http.MethodPost, "/api/v1/auth/login", "", map[string]string{"username": "http.lock", "password": mfaPass})
		mt, _ := b["mfa_token"].(string)
		for j := 0; j < mfaChallengeMaxAttempts; j++ {
			last, lastBody = e.do(http.MethodPost, "/api/v1/auth/mfa/verify", "", map[string]string{"mfa_token": mt, "code": "000000"})
		}
	}
	if last.Code != http.StatusLocked || lastBody["error"] != "account_locked" || last.Header().Get("Retry-After") == "" {
		t.Fatalf("kilit: %d %s", last.Code, last.Body.String())
	}
	if rec, body := e.do(http.MethodPost, "/api/v1/auth/login", "", map[string]string{"username": "http.lock", "password": mfaPass}); rec.Code != http.StatusLocked || body["error"] != "account_locked" {
		t.Fatalf("kilitliyken giriş: %d %s", rec.Code, rec.Body.String())
	}
}

func TestMFAHTTPEnrollmentAndStatusNeverLeakSecretsAndAvoid401ForUserMistakes(t *testing.T) {
	e := newMFAHTTP(t)
	newSettledMFAUser(t, e.s, "http.enroll", RoleAnalyst)
	tok := e.signIn("http.enroll", mfaPass, "")

	// no identity -> 401 (real lack of a session)
	for _, p := range []string{"/api/v1/auth/mfa/status", "/api/v1/auth/mfa/enroll/begin", "/api/v1/auth/mfa/enroll/confirm", "/api/v1/auth/mfa/disable", "/api/v1/auth/mfa/recovery-codes"} {
		if rec, _ := e.do(http.MethodPost, p, "", map[string]string{}); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s oturumsuz: %d", p, rec.Code)
		}
	}
	// the user typing a wrong password/code is 400, NOT 401 (the UI's common layer ends the session on every 401)
	rec, body := e.do(http.MethodPost, "/api/v1/auth/mfa/enroll/begin", tok, map[string]string{"password": "yanlış"})
	if rec.Code != http.StatusBadRequest || body["error"] != "invalid_password" {
		t.Fatalf("yanlış parola: %d %s", rec.Code, rec.Body.String())
	}
	rec, begin := e.do(http.MethodPost, "/api/v1/auth/mfa/enroll/begin", tok, map[string]string{"password": mfaPass})
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("begin: %d %s", rec.Code, rec.Body.String())
	}
	for _, k := range []string{"secret", "otpauth_uri", "enroll_token", "expires_at", "replacing", "issuer", "account"} {
		if _, ok := begin[k]; !ok {
			t.Errorf("begin yanıtında %s yok: %v", k, begin)
		}
	}
	rec, body = e.do(http.MethodPost, "/api/v1/auth/mfa/enroll/confirm", tok, map[string]string{"enroll_token": begin["enroll_token"].(string), "code": "000000"})
	if rec.Code != http.StatusBadRequest || body["error"] != "mfa_invalid_code" {
		t.Fatalf("yanlış ilk kod: %d %s", rec.Code, rec.Body.String())
	}
	rec, body = e.do(http.MethodPost, "/api/v1/auth/mfa/enroll/confirm", tok, map[string]string{"enroll_token": "bozuk", "code": "123456"})
	if rec.Code != http.StatusBadRequest || body["error"] != "mfa_enrollment_invalid" {
		t.Fatalf("bozuk kayıt belirteci: %d %s", rec.Code, rec.Body.String())
	}
	code, _ := TOTPCodeAt(begin["secret"].(string), mfaNow())
	rec, body = e.do(http.MethodPost, "/api/v1/auth/mfa/enroll/confirm", tok, map[string]string{"enroll_token": begin["enroll_token"].(string), "code": code})
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" || len(body["recovery_codes"].([]any)) != recoveryCodeCount {
		t.Fatalf("onay: %d %s", rec.Code, rec.Body.String())
	}
	// status: does not contain the secret key, token, digest or recovery code TEXT
	rec, st := e.do(http.MethodGet, "/api/v1/auth/mfa/status", tok, nil)
	if rec.Code != http.StatusOK || st["enrolled"] != true || st["recovery_codes_remaining"].(float64) != float64(recoveryCodeCount) {
		t.Fatalf("durum: %d %s", rec.Code, rec.Body.String())
	}
	raw := rec.Body.String()
	secret := begin["secret"].(string)
	if strings.Contains(raw, secret) || strings.Contains(raw, "secret") || strings.Contains(raw, "hash") || strings.Contains(raw, "enroll_token") {
		t.Fatalf("durum yanıtı gizli bilgi sızdırıyor: %s", raw)
	}
	for _, c := range body["recovery_codes"].([]any) {
		if strings.Contains(raw, c.(string)) {
			t.Fatal("durum yanıtı kurtarma kodu içermemeli")
		}
	}
	// disable: a wrong password/code is 400, the right one 200
	e.clock.advance(30 * time.Second)
	good, _ := TOTPCodeAt(secret, mfaNow())
	for _, bad := range []map[string]string{{"password": "yanlış", "code": good}, {"password": mfaPass, "code": ""}, {"password": mfaPass, "code": "000000"}} {
		if rec, _ := e.do(http.MethodPost, "/api/v1/auth/mfa/disable", tok, bad); rec.Code != http.StatusBadRequest {
			t.Errorf("%v: %d", bad, rec.Code)
		}
	}
	if rec, _ := e.do(http.MethodPost, "/api/v1/auth/mfa/disable", tok, map[string]string{"password": mfaPass, "code": good}); rec.Code != http.StatusOK {
		t.Fatalf("kapatma: %d %s", rec.Code, rec.Body.String())
	}
	if rec, _ := e.do(http.MethodPost, "/api/v1/auth/mfa/disable", tok, map[string]string{"password": mfaPass, "code": good}); rec.Code != http.StatusConflict {
		t.Fatalf("kayıtsız hesabı kapatma 409 olmalı: %d", rec.Code)
	}
	if rec, _ := e.do(http.MethodPut, "/api/v1/auth/mfa/disable", tok, nil); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("yöntem: %d", rec.Code)
	}
}

func TestMFAHTTPEnrollmentGateBlocksEverythingButEnrollmentAndAccountEndpoints(t *testing.T) {
	e := newMFAHTTP(t)
	newSettledMFAUser(t, e.s, "http.gate", RoleAnalyst)
	tok := e.signIn("http.gate", mfaPass, "")
	if rec, _ := e.do(http.MethodGet, "/api/v1/dummy", tok, nil); rec.Code != http.StatusOK {
		t.Fatalf("kapıdan önce: %d", rec.Code)
	}
	// the policy tightens: an OPEN session also hits the gate on the next request
	if err := e.s.SaveMFAPolicy(MFAPolicy{Enabled: true, Required: MFARequiredAll}, nil); err != nil {
		t.Fatal(err)
	}
	rec, body := e.do(http.MethodGet, "/api/v1/dummy", tok, nil)
	if rec.Code != http.StatusForbidden || body["error"] != "mfa_enrollment_required" {
		t.Fatalf("kapı: %d %s", rec.Code, rec.Body.String())
	}
	for _, p := range []string{"/api/v1/auth/me", "/api/v1/auth/mfa/status", "/api/v1/auth/password-policy", "/api/v1/auth/logout"} {
		method := http.MethodGet
		if p == "/api/v1/auth/logout" {
			method = http.MethodPost
		}
		if rec, _ := e.do(method, p, tok, nil); rec.Code == http.StatusForbidden {
			t.Errorf("%s kapıdayken açık olmalı (kod %d)", p, rec.Code)
		}
		if p == "/api/v1/auth/logout" {
			tok = e.signIn("http.gate", mfaPass, "") // logout closed the session: log in again
		}
	}
	// me reports the gate to the UI
	if _, me := e.do(http.MethodGet, "/api/v1/auth/me", tok, nil); me["mfa_enrollment_required"] != true {
		t.Fatalf("me yanıtı kapıyı bildirmeli: %v", me)
	}
	// the enrolment endpoints are open: complete -> the gate is lifted
	e.enrollHTTP(tok, mfaPass)
	if rec, _ := e.do(http.MethodGet, "/api/v1/dummy", tok, nil); rec.Code != http.StatusOK {
		t.Fatalf("kayıttan sonra kapı kalkmalı: %d", rec.Code)
	}
	if _, me := e.do(http.MethodGet, "/api/v1/auth/me", tok, nil); me["mfa_enrollment_required"] == true {
		t.Fatalf("me artık kapıyı bildirmemeli: %v", me)
	}
}

func TestMFAHTTPGateAndForcedPasswordChangeOpenTheUnionOfBothEndpointSets(t *testing.T) {
	e := newMFAHTTP(t)
	if err := e.s.SaveMFAPolicy(MFAPolicy{Enabled: true, Required: MFARequiredAll}, nil); err != nil {
		t.Fatal(err)
	}
	u, temp, err := e.s.CreateManagedUser(NewUserSpec{Username: "both.gates", Role: RoleAnalyst, CreatedBy: "iam"})
	if err != nil || !u.MustChangePassword {
		t.Fatal(err)
	}
	tok := e.signIn("both.gates", temp, "")
	rec, body := e.do(http.MethodGet, "/api/v1/dummy", tok, nil)
	if rec.Code != http.StatusForbidden || body["error"] != "password_change_required" {
		t.Fatalf("iki kapı da açıkken parola değişikliği önce istenir: %d %s", rec.Code, rec.Body.String())
	}
	// the MFA enrolment endpoints can be used without changing the password too (the user chooses the order)
	if rec, _ := e.do(http.MethodGet, "/api/v1/auth/mfa/status", tok, nil); rec.Code != http.StatusOK {
		t.Fatalf("mfa/status açık olmalı: %d", rec.Code)
	}
	if rec, _ := e.do(http.MethodPost, "/api/v1/auth/mfa/enroll/begin", tok, map[string]string{"password": temp}); rec.Code != http.StatusOK {
		t.Fatalf("enroll/begin açık olmalı: %d", rec.Code)
	}
	// changing the password is open too
	if rec, _ := e.do(http.MethodPost, "/api/v1/auth/change-password", tok, map[string]string{"current_password": temp, "new_password": "Yeni-Kuyruk-9-Mavi!"}); rec.Code != http.StatusOK {
		t.Fatalf("change-password açık olmalı: %d", rec.Code)
	}
	// the password changed but MFA enrolment is in progress: the gate is still closed
	rec, body = e.do(http.MethodGet, "/api/v1/dummy", tok, nil)
	if rec.Code != http.StatusForbidden || body["error"] != "mfa_enrollment_required" {
		t.Fatalf("yalnız MFA kapısı kalmalı: %d %s", rec.Code, rec.Body.String())
	}
}

func TestMFASelfServiceIsOpenToEveryRoleAndVerifyIsPublic(t *testing.T) {
	sod := SoDPolicy{Enforce: true}
	for _, role := range []Role{RoleAdmin, RoleAnalyst, RoleDBA, RoleAuditor, RoleAccessManager} {
		for _, c := range []struct{ method, path string }{
			{"GET", "/api/v1/auth/mfa/status"}, {"POST", "/api/v1/auth/mfa/enroll/begin"}, {"POST", "/api/v1/auth/mfa/enroll/confirm"},
			{"POST", "/api/v1/auth/mfa/disable"}, {"POST", "/api/v1/auth/mfa/recovery-codes"},
		} {
			if d := Decide(role, nil, c.method, c.path, sod); !d.Allowed {
				t.Errorf("%s %s %s reddedildi: %s (kendi MFA'sını her rol yönetebilmeli; denetçi salt okunur olsa bile)", role, c.method, c.path, d.Message)
			}
		}
	}
	if !IsPublicEndpoint("/api/v1/auth/mfa/verify") {
		t.Fatal("mfa/verify oturumsuz çalışmalı")
	}
	for _, p := range []string{"/api/v1/auth/mfa/status", "/api/v1/auth/mfa/enroll/begin", "/api/v1/auth/mfa/disable"} {
		if IsPublicEndpoint(p) {
			t.Errorf("%s herkese açık OLMAMALI", p)
		}
	}
}

func TestMFAHTTPAuditorAndAccessManagerCanManageTheirOwnMFA(t *testing.T) {
	e := newMFAHTTP(t)
	newSettledMFAUser(t, e.s, "http.auditor", RoleAuditor)
	newSettledMFAUser(t, e.s, "http.accessmgr", RoleAccessManager)
	for _, name := range []string{"http.auditor", "http.accessmgr"} {
		tok := e.signIn(name, mfaPass, "")
		e.enrollHTTP(tok, mfaPass)
		if rec, st := e.do(http.MethodGet, "/api/v1/auth/mfa/status", tok, nil); rec.Code != http.StatusOK || st["enrolled"] != true {
			t.Fatalf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
	}
}

func TestMFAHTTPCookieSessionNeedsCSRFOnMutations(t *testing.T) {
	e := newMFAHTTP(t)
	newSettledMFAUser(t, e.s, "http.csrf", RoleAnalyst)
	tok := e.signIn("http.csrf", mfaPass, "")
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/mfa/enroll/begin", strings.NewReader(`{"password":"`+mfaPass+`"}`))
	req.AddCookie(&http.Cookie{Name: CookieSessionName, Value: tok})
	rec := httptest.NewRecorder()
	e.srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "csrf_invalid") {
		t.Fatalf("CSRF'siz çerezli POST reddedilmeli: %d %s", rec.Code, rec.Body.String())
	}
}

func TestMFAHTTPMeAndLoginReportEnrollmentRequirement(t *testing.T) {
	e := newMFAHTTP(t)
	newSettledMFAUser(t, e.s, "http.me", RoleAnalyst)
	if err := e.s.SaveMFAPolicy(MFAPolicy{Enabled: true, Required: MFARequiredAll}, nil); err != nil {
		t.Fatal(err)
	}
	rec, body := e.do(http.MethodPost, "/api/v1/auth/login", "", map[string]string{"username": "http.me", "password": mfaPass})
	if rec.Code != http.StatusOK || body["mfa_enrollment_required"] != true {
		t.Fatalf("giriş yanıtı kayıt zorunluluğunu bildirmeli: %d %s", rec.Code, rec.Body.String())
	}
}

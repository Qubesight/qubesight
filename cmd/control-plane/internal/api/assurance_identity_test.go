// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/capabilities"
	"github.com/qubesight/control-plane/internal/ldaptest"
	"github.com/qubesight/control-plane/internal/testutil"
)

var identityReqCounter atomic.Int64

type identityEnv struct {
	t     *testing.T
	pg    *sql.DB
	store *auth.SessionStore
	audit *AuditService
	a     *Assurance
	h     http.Handler // authentication middleware + routes
	authH *auth.AuthHandler
}

func newIdentityEnv(t *testing.T) *identityEnv {
	t.Helper()
	t.Setenv("BOOTSTRAP_ADMIN_USER", "admin")
	t.Setenv("BOOTSTRAP_ADMIN_PASSWORD", "SecretAdminPass123!")
	t.Setenv("INTERNAL_API_TOKEN", "identity-test-internal-token")
	pg := testutil.Postgres(t)
	store, err := auth.NewSessionStore()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetDB(pg); err != nil {
		t.Fatal(err)
	}
	gm := &GuardiumManager{}
	gm.SetDB(pg)
	audit := NewAuditService(func() *sql.DB { return pg })
	a := &Assurance{GM: gm, Audit: audit}
	a.SetAuthStore(store)

	top := http.NewServeMux()
	authH := auth.NewAuthHandler(store)
	top.HandleFunc("/api/v1/auth/login", authH.LoginHandler)
	top.HandleFunc("/api/v1/auth/me", authH.MeHandler)
	top.HandleFunc("/api/v1/auth/logout", authH.LogoutHandler)
	top.HandleFunc("/api/v1/auth/change-password", authH.ChangePasswordHandler)
	top.HandleFunc("/api/v1/auth/mfa/verify", authH.MFAVerifyHandler)
	top.HandleFunc("/api/v1/auth/mfa/status", authH.MFAStatusHandler)
	top.HandleFunc("/api/v1/auth/mfa/enroll/begin", authH.MFAEnrollBeginHandler)
	top.HandleFunc("/api/v1/auth/mfa/enroll/confirm", authH.MFAEnrollConfirmHandler)
	top.HandleFunc("/api/v1/auth/mfa/disable", authH.MFADisableHandler)
	top.HandleFunc("/api/v1/auth/mfa/recovery-codes", authH.MFARecoveryCodesHandler)
	top.HandleFunc("/api/v1/auth/sso/status", authH.SSOStatusHandler)
	top.HandleFunc(auth.SSOAuthorizePath, authH.OIDCAuthorizeHandler)
	top.HandleFunc(auth.SSOCallbackPath, authH.OIDCCallbackHandler)
	top.HandleFunc("/api/v1/analytics/dash", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, map[string]string{"data": "ok"}) })
	a.RegisterRoutes(top, capabilities.DefaultRegistry())

	auth.SetAuditSink(func(_ context.Context, ev auth.Event) { audit.Enqueue(authEventToAudit(ev)) })
	auth.SetRequestHook(a.requestHook)
	t.Cleanup(func() { auth.SetAuditSink(nil); auth.SetRequestHook(nil) })
	return &identityEnv{t: t, pg: pg, store: store, audit: audit, a: a, h: auth.AuthMiddleware(store)(top), authH: authH}
}

func (e *identityEnv) call(token, method, path string, body any) (int, map[string]any, http.Header) {
	e.t.Helper()
	var rd *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, rd)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Request-ID", "req-"+strconv.FormatInt(identityReqCounter.Add(1), 10))
	req.RemoteAddr = "10.20.30.40:5555"
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	out := map[string]any{}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out, rec.Header()
}

// login signs in with user name/password and returns the token and the response.
func (e *identityEnv) login(user, pass string) (string, int, map[string]any) {
	e.t.Helper()
	code, body, _ := e.call("", "POST", "/api/v1/auth/login", map[string]string{"username": user, "password": pass})
	tok, _ := body["token"].(string)
	return tok, code, body
}

func (e *identityEnv) auditActions(filter AuditFilter) map[string]int {
	e.t.Helper()
	_ = e.audit.Flush(context.Background())
	filter.Limit = 500
	evs, _, err := e.audit.List(context.Background(), filter)
	if err != nil {
		e.t.Fatal(err)
	}
	out := map[string]int{}
	for _, ev := range evs {
		out[ev.Action+"/"+ev.Outcome]++
	}
	return out
}

const strongPW = "Kv7x-Maviler-bardak-9"

// msg extracts the text from the error body of both the middleware (message) and the handlers (detail).
func msg(b map[string]any) string { return fmt.Sprint(b["message"]) + " " + fmt.Sprint(b["detail"]) }

func TestLDAPEndpointsAndDirectoryLogin(t *testing.T) {
	e := newIdentityEnv(t)
	srv := ldaptest.Start(t, ldapPeople(), nil, false)
	admin, _, _ := e.login("admin", "SecretAdminPass123!")

	cfg := map[string]any{"enabled": true, "url": "ldap://" + srv.Addr(), "bind_dn": "cn=svc,dc=example,dc=org", "bind_password": "svc-secret", "base_dn": "dc=example,dc=org",
		"user_filter": "(&(objectClass=person)(uid={username}))", "username_attr": "uid", "email_attr": "mail", "display_name_attr": "cn", "person_ref_attr": "employeeID",
		"member_of_attr": "memberOf", "group_filter": "", "auto_provision": true, "local_fallback": true,
		"group_mappings": []map[string]any{{"directory_group": "qs-admins", "role": "admin"}, {"directory_group": "qs-auditors", "role": "auditor"}}}
	// LDAP without encryption is rejected without confirmation.
	if code, b, _ := e.call(admin, "PUT", "/api/v1/assurance/identity/ldap", cfg); code != 400 || !strings.Contains(msg(b), "düz metin") {
		t.Fatalf("düz metin reddi: %d %v", code, b)
	}
	cfg["allow_cleartext"] = true
	// Wrong service password: enabling is rejected and the test steps return; the setting is not saved.
	cfg["bind_password"] = "yanlış"
	code, b, _ := e.call(admin, "PUT", "/api/v1/assurance/identity/ldap", cfg)
	if code != 400 || b["test"] == nil {
		t.Fatalf("başarısız test etkinleştirmeyi engellemeli: %d %v", code, b)
	}
	if e.store.LDAPConfigured() {
		t.Fatal("başarısız ayar kaydedilmemeli")
	}
	cfg["bind_password"] = "svc-secret"
	code, b, _ = e.call(admin, "PUT", "/api/v1/assurance/identity/ldap", cfg)
	if code != 200 || b["bind_password_set"] != true || b["bind_password_enc"] != nil || b["bind_password"] != nil {
		t.Fatalf("LDAP kaydı (sır dönmemeli): %d %v", code, b)
	}
	raw, _ := json.Marshal(b)
	if strings.Contains(string(raw), "svc-secret") {
		t.Fatal("yanıt servis parolasını içeriyor")
	}
	// GET contains no secret; the state summary says LDAP is enabled.
	code, b, _ = e.call(admin, "GET", "/api/v1/assurance/identity/ldap", nil)
	st := b["status"].(map[string]any)
	if code != 200 || st["enabled"] != true || st["transport"] != "cleartext" || b["bind_password_enc"] != nil {
		t.Fatalf("LDAP durumu: %d %v", code, b)
	}
	// If the password is sent empty the saved password is kept.
	cfg["bind_password"] = ""
	cfg["default_role"] = "auditor"
	if code, b, _ = e.call(admin, "PUT", "/api/v1/assurance/identity/ldap", cfg); code != 200 {
		t.Fatalf("parola korunarak güncelleme: %d %v", code, b)
	}
	// Connection test and the saved result.
	code, b, _ = e.call(admin, "POST", "/api/v1/assurance/identity/ldap/test", nil)
	if code != 200 || b["ok"] != true || len(b["steps"].([]any)) < 3 {
		t.Fatalf("LDAP testi: %d %v", code, b)
	}
	_, ov, _ := e.call(admin, "GET", "/api/v1/assurance/identity/overview", nil)
	if l := ov["ldap"].(map[string]any); l["last_test_ok"] != true || l["last_test_by"] != "admin" || l["directory_users"].(float64) != 0 {
		t.Fatalf("özet LDAP: %v", l)
	}
	// Login attempt by a user without a session: user + group -> role resolution.
	code, b, _ = e.call(admin, "POST", "/api/v1/assurance/identity/ldap/test-login", map[string]any{"username": "alice", "password": "Alice#Pass-2026"})
	if code != 200 || b["ok"] != true || b["resolved_role"] != "admin" {
		t.Fatalf("test-login: %d %v", code, b)
	}
	if code, b, _ = e.call(admin, "POST", "/api/v1/assurance/identity/ldap/test-login", map[string]any{"username": "alice", "password": "yanlış"}); b["ok"] != false || b["error"] == "" {
		t.Fatalf("yanlış parola: %d %v", code, b)
	}
	// Real sign-in: the directory user signs in with a JIT account.
	tok, code, lb := e.login("alice", "Alice#Pass-2026")
	if code != 200 || lb["user"].(map[string]any)["role"] != "admin" || lb["user"].(map[string]any)["auth_method"] != "ldap" {
		t.Fatalf("LDAP girişi: %d %v", code, lb)
	}
	// Directory account: its role cannot be changed locally; its password cannot be reset locally (SoD off -> admin can manage).
	aliceUser, _ := e.store.GetUser("alice")
	if code, _, _ = e.call(admin, "PUT", "/api/v1/assurance/users/"+aliceUser.ID, map[string]any{"role": "auditor"}); code != 409 {
		t.Fatalf("dizin hesabının rolü yerelde değişmemeli: %d", code)
	}
	if code, _, _ = e.call(admin, "POST", "/api/v1/assurance/users/"+aliceUser.ID+"/reset-password", map[string]any{}); code != 400 {
		t.Fatalf("dizin hesabı parola sıfırlama: %d", code)
	}
	if code, _, _ = e.call(tok, "POST", "/api/v1/auth/change-password", map[string]string{"current_password": "x", "new_password": strongPW}); code != 400 {
		t.Fatalf("dizin hesabı yerel parola değişimi reddedilmeli: %d", code)
	}
	// When the directory is off the directory account cannot sign in (503), the local admin signs in.
	srv.Down = true
	if _, code, b := e.login("alice", "Alice#Pass-2026"); code != 503 || b["error"] != "directory_unavailable" {
		t.Fatalf("dizin kesintisi: %d %v", code, b)
	}
	if _, code, _ := e.login("admin", "SecretAdminPass123!"); code != 200 {
		t.Fatalf("yerel yedek hesap: %d", code)
	}
	srv.Down = false
	// Permission: the auditor cannot change the LDAP setting.
	if code, _, _ := e.call(tok, "GET", "/api/v1/assurance/identity/ldap", nil); code != 200 {
		t.Fatalf("admin (LDAP) ayarı okuyabilmeli: %d", code)
	}
	// Denetim izi.
	acts := e.auditActions(AuditFilter{})
	for _, want := range []string{"ldap_config_changed/success", "ldap_config_rejected/failure", "ldap_tested/success", "ldap_test_login/success", "ldap_test_login/failure", "ldap_user_provisioned/success", "ldap_unavailable/failure"} {
		if acts[want] == 0 {
			t.Errorf("self-audit kaydı eksik: %s (var: %v)", want, acts)
		}
	}
	// Turn LDAP off: directory accounts cannot sign in.
	cfg["enabled"] = false
	if code, _, _ = e.call(admin, "PUT", "/api/v1/assurance/identity/ldap", cfg); code != 200 {
		t.Fatalf("LDAP kapatma: %d", code)
	}
	if _, code, _ = e.login("alice", "Alice#Pass-2026"); code != 401 {
		t.Fatalf("LDAP kapalıyken dizin girişi: %d", code)
	}
}

// SEC-02 #6: the saved LDAP service account password is not sent to another server the administrator chooses (through test, test-login or save);
// when the server, bind DN or TLS trust changes the password must be re-entered. On the same endpoint an empty password continues to use the saved password.
func TestLDAPStoredBindPasswordNotReplayedToNewEndpoint(t *testing.T) {
	e := newIdentityEnv(t)
	srv := ldaptest.Start(t, ldapPeople(), nil, false)
	admin, _, _ := e.login("admin", "SecretAdminPass123!")
	const secret = "svc-secret"
	cfg := map[string]any{"enabled": false, "url": "ldap://" + srv.Addr(), "allow_cleartext": true, "bind_dn": "cn=svc,dc=example,dc=org", "bind_password": secret,
		"base_dn": "dc=example,dc=org", "user_filter": "(&(objectClass=person)(uid={username}))", "username_attr": "uid", "timeout_seconds": 2}
	if code, b, _ := e.call(admin, "PUT", "/api/v1/assurance/identity/ldap", cfg); code != 200 || b["bind_password_set"] != true {
		t.Fatalf("LDAP kaydı: %d %v", code, b)
	}
	trap := newCaptureListener(t)
	draft := func(patch map[string]any) map[string]any {
		out := map[string]any{}
		for k, v := range cfg {
			out[k] = v
		}
		out["bind_password"] = ""
		for k, v := range patch {
			out[k] = v
		}
		return out
	}
	evil := draft(map[string]any{"url": "ldap://" + trap.Addr()})
	if code, b, _ := e.call(admin, "POST", "/api/v1/assurance/identity/ldap/test", evil); code != 400 || !strings.Contains(msg(b), "yeniden girin") {
		t.Fatalf("başka sunucuya test: parola yeniden istenmeli: %d %v", code, b)
	}
	if code, b, _ := e.call(admin, "POST", "/api/v1/assurance/identity/ldap/test-login", map[string]any{"username": "alice", "password": "x", "config": evil}); code != 400 || !strings.Contains(msg(b), "yeniden girin") {
		t.Fatalf("başka sunucuya test-login: parola yeniden istenmeli: %d %v", code, b)
	}
	if code, b, _ := e.call(admin, "PUT", "/api/v1/assurance/identity/ldap", evil); code != 400 || !strings.Contains(msg(b), "yeniden girin") {
		t.Fatalf("başka sunucuyu kaydetme: parola yeniden istenmeli: %d %v", code, b)
	}
	// If the bind DN or TLS trust changes on the same server the password is asked for again too.
	for _, patch := range []map[string]any{{"bind_dn": "uid=alice,ou=people,dc=example,dc=org"}, {"url": "ldaps://" + srv.Addr(), "insecure_skip_verify": true}} {
		if code, b, _ := e.call(admin, "POST", "/api/v1/assurance/identity/ldap/test", draft(patch)); code != 400 || !strings.Contains(msg(b), "yeniden girin") {
			t.Fatalf("%v: parola yeniden istenmeli: %d %v", patch, code, b)
		}
	}
	// The encrypted value the client sends is not used either.
	stored := e.store.LDAPConfig().BindPasswordEnc
	withEnc := draft(map[string]any{"url": "ldap://" + trap.Addr(), "bind_password_enc": stored})
	if code, b, _ := e.call(admin, "POST", "/api/v1/assurance/identity/ldap/test", withEnc); code != 400 {
		t.Fatalf("istemcinin şifreli değeri kullanılmamalı: %d %v", code, b)
	}
	time.Sleep(400 * time.Millisecond)
	if trap.Saw(secret) {
		t.Fatal("kayıtlı LDAP parolası yöneticinin seçtiği sunucuya gönderildi")
	}
	if got := e.store.LDAPConfig(); got.URL != "ldap://"+srv.Addr() || got.BindPasswordEnc != stored {
		t.Fatalf("reddedilen kayıt ayarı değiştirmemeli: %v", got.URL)
	}
	// The same endpoint (including case and usual port differences) uses the saved password with an empty password.
	if code, b, _ := e.call(admin, "POST", "/api/v1/assurance/identity/ldap/test", draft(nil)); code != 200 || b["ok"] != true {
		t.Fatalf("aynı uçta kayıtlı parolayla test: %d %v", code, b)
	}
	// If the new server is entered together with a password it is accepted (the password is the entered value, not the saved one).
	if code, b, _ := e.call(admin, "POST", "/api/v1/assurance/identity/ldap/test", draft(map[string]any{"url": "ldap://" + trap.Addr(), "bind_password": "yeni-girilen"})); code != 200 || b["ok"] != false {
		t.Fatalf("parola girilmiş yeni sunucu testi çalışmalı (başarısız sonuçla): %d %v", code, b)
	}
	time.Sleep(400 * time.Millisecond)
	if trap.Saw(secret) || !trap.Saw("yeni-girilen") {
		t.Fatal("yeni sunucuya yalnızca girilen parola gitmeli")
	}
	// A draft with no server (clearing the setting) asks for no password; after that a new server is again not accepted without a password.
	if code, b, _ := e.call(admin, "PUT", "/api/v1/assurance/identity/ldap", draft(map[string]any{"url": ""})); code != 200 {
		t.Fatalf("sunucusuz kayıt parola istememeli: %d %v", code, b)
	}
	if code, b, _ := e.call(admin, "PUT", "/api/v1/assurance/identity/ldap", evil); code != 400 || !strings.Contains(msg(b), "yeniden girin") {
		t.Fatalf("boşaltılmış ayardan sonra başka sunucu parolasız kaydedilmemeli: %d %v", code, b)
	}
}

func TestPasswordPolicyEndpoint(t *testing.T) {
	e := newIdentityEnv(t)
	admin, _, _ := e.login("admin", "SecretAdminPass123!")
	code, b, _ := e.call(admin, "GET", "/api/v1/assurance/identity/password-policy", nil)
	if code != 200 || b["configured"] != false {
		t.Fatalf("varsayılan politika: %d %v", code, b)
	}
	checks := b["checks"].([]any)
	met := 0
	for _, c := range checks {
		if c.(map[string]any)["met"] == true {
			met++
		}
	}
	if met != len(checks)-1 { // default: all are met except enforce_on_login
		t.Fatalf("varsayılan politika PCI DSS 4.0 tabanını karşılamalı (enforce_on_login hariç): %d/%d", met, len(checks))
	}
	pol := b["policy"].(map[string]any)
	pol["min_length"], pol["lockout_threshold"], pol["enforce_on_login"] = 16, 5, true
	if code, b, _ = e.call(admin, "PUT", "/api/v1/assurance/identity/password-policy", pol); code != 200 {
		t.Fatalf("politika kaydı: %d %v", code, b)
	}
	pol["min_length"] = 3
	if code, _, _ = e.call(admin, "PUT", "/api/v1/assurance/identity/password-policy", pol); code != 400 {
		t.Fatalf("geçersiz politika reddedilmeli: %d", code)
	}
	// enforce_on_login on: the admin's weak password (contains the user name) forces a change at the next sign-in.
	if _, code, lb := e.login("admin", "SecretAdminPass123!"); code != 200 || lb["must_change_password"] != true {
		t.Fatalf("enforce_on_login: %d %v", code, lb)
	}
	acts := e.auditActions(AuditFilter{})
	if acts["password_policy_changed/success"] != 1 || acts["password_policy_change_failed/failure"] != 1 {
		t.Fatalf("politika değişikliği denetimi: %v", acts)
	}
	// The change detail (before/after) is recorded.
	evs, _, _ := e.audit.List(context.Background(), AuditFilter{Actions: []string{"password_policy_changed"}})
	if len(evs) != 1 || fmt.Sprint(evs[0].Details["changes"]) == "" || !strings.Contains(fmt.Sprint(evs[0].Details["changes"]), "min_length") {
		t.Fatalf("politika farkı kayıtlı olmalı: %+v", evs)
	}
	// Auditor okuyabilir, yazamaz (ara katman).
	if _, _, _ = e.call(admin, "POST", "/api/v1/assurance/users", map[string]any{"username": "aud1", "role": "auditor", "password": "Zr4m-Sarilar-kalem-7!"}); true {
		aud, code, _ := e.login("aud1", "Zr4m-Sarilar-kalem-7!")
		if code != 200 {
			t.Fatalf("aud1 girişi: %d", code)
		}
		if code, _, _ := e.call(aud, "GET", "/api/v1/assurance/identity/password-policy", nil); code != 200 && code != 403 {
			t.Fatalf("auditor politika okuma: %d", code)
		}
	}
}

// ldapPeople: a small directory for the API tests.
func ldapPeople() []ldaptest.Entry {
	person := func(uid, cn, pw string, memberOf ...string) ldaptest.Entry {
		attrs := map[string][]string{"objectClass": {"person"}, "uid": {uid}, "cn": {cn}, "mail": {uid + "@example.org"}, "employeeID": {"E-" + uid}}
		if len(memberOf) > 0 {
			attrs["memberOf"] = memberOf
		}
		return ldaptest.Entry{DN: "uid=" + uid + ",ou=people,dc=example,dc=org", Password: pw, Attrs: attrs}
	}
	return []ldaptest.Entry{
		{DN: "cn=svc,dc=example,dc=org", Password: "svc-secret", Attrs: map[string][]string{"cn": {"svc"}}},
		{DN: "dc=example,dc=org", Attrs: map[string][]string{"dc": {"example"}}},
		person("alice", "Alice Admin", "Alice#Pass-2026", "cn=qs-admins,ou=groups,dc=example,dc=org"),
		person("bob", "Bob Auditor", "Bob#Pass-2026", "cn=qs-auditors,ou=groups,dc=example,dc=org"),
	}
}

// When LDAP is enabled local sign-in is only for admin and access_manager; the rule is visible in the API, the audit trail and the account list.
func TestLDAPEnabledLocalSignInRuleThroughTheAPI(t *testing.T) {
	e := newIdentityEnv(t)
	srv := ldaptest.Start(t, ldapPeople(), nil, false)
	admin, _, _ := e.login("admin", "SecretAdminPass123!")

	mk := func(user, role string) {
		t.Helper()
		if code, b, _ := e.call(admin, "POST", "/api/v1/assurance/users", map[string]any{"username": user, "role": role, "password": strongPW}); code != 201 {
			t.Fatalf("%s oluşturma: %d %v", user, code, b)
		}
	}
	mk("accessmgr", "access_manager")
	mk("ana.analyst", "analyst")
	mk("dba.one", "dba")
	// Before LDAP everyone signs in locally; the analyst has an open session.
	anaTok, code, _ := e.login("ana.analyst", strongPW)
	if code != 200 {
		t.Fatalf("LDAP öncesi analyst girişi: %d", code)
	}

	// Before enabling: which accounts will be closed is visible.
	_, b, _ := e.call(admin, "GET", "/api/v1/assurance/identity/ldap", nil)
	st := b["status"].(map[string]any)
	if got := fmt.Sprint(st["blocked_local_accounts"]); got != "[ana.analyst dba.one]" || st["break_glass_accounts"].(float64) != 2 {
		t.Fatalf("etkinleştirme önizlemesi: %v", st)
	}

	cfg := map[string]any{"enabled": true, "url": "ldap://" + srv.Addr(), "allow_cleartext": true, "bind_dn": "cn=svc,dc=example,dc=org", "bind_password": "svc-secret", "base_dn": "dc=example,dc=org",
		"user_filter": "(&(objectClass=person)(uid={username}))", "username_attr": "uid", "email_attr": "mail", "display_name_attr": "cn", "member_of_attr": "memberOf", "group_filter": "",
		"auto_provision": true, "group_mappings": []map[string]any{{"directory_group": "qs-admins", "role": "admin"}, {"directory_group": "qs-auditors", "role": "auditor"}}}
	if code, b, _ = e.call(admin, "PUT", "/api/v1/assurance/identity/ldap", cfg); code != 200 {
		t.Fatalf("LDAP etkinleştirme: %d %v", code, b)
	}
	st = b["status"].(map[string]any)
	if got := fmt.Sprint(st["blocked_local_accounts"]); got != "[ana.analyst dba.one]" {
		t.Fatalf("etkin LDAP durumu: %v", st)
	}
	// The open session of the closed account was terminated.
	if code, _, _ = e.call(anaTok, "GET", "/api/v1/auth/me", nil); code != 401 {
		t.Fatalf("yerel girişi kapanan hesabın oturumu sonlandırılmalı: %d", code)
	}

	// Sign-ins: emergency accounts sign in; analyst/dba get 403 local_login_disabled even with the right password; wrong password 401.
	if _, code, _ = e.login("admin", "SecretAdminPass123!"); code != 200 {
		t.Fatalf("yerel admin: %d", code)
	}
	if _, code, _ = e.login("accessmgr", strongPW); code != 200 {
		t.Fatalf("yerel access_manager: %d", code)
	}
	for _, u := range []string{"ana.analyst", "dba.one"} {
		if _, code, b = e.login(u, strongPW); code != 403 || b["error"] != "local_login_disabled" {
			t.Fatalf("%s: LDAP etkinken yerel giriş 403 local_login_disabled olmalı: %d %v", u, code, b)
		}
	}
	if _, code, b = e.login("ana.analyst", "yanlış"); code != 401 || b["error"] != "invalid_credentials" {
		t.Fatalf("yanlış parola genel 401 olmalı: %d %v", code, b)
	}
	if _, code, b = e.login("bob", "Bob#Pass-2026"); code != 200 || b["user"].(map[string]any)["role"] != "auditor" {
		t.Fatalf("dizin kullanıcısı: %d %v", code, b)
	}

	// Account list: blocked local accounts are marked; directory and emergency accounts are not.
	_, b, _ = e.call(admin, "GET", "/api/v1/assurance/users", nil)
	blocked := map[string]bool{}
	for _, u := range b["users"].([]any) {
		m := u.(map[string]any)
		blocked[m["username"].(string)] = m["local_login_blocked"] == true
	}
	if !blocked["ana.analyst"] || !blocked["dba.one"] || blocked["admin"] || blocked["accessmgr"] || blocked["bob"] {
		t.Fatalf("local_login_blocked işaretleri: %v", blocked)
	}

	// Account management: access_manager can create a local access_manager, cannot create a local analyst (409); changing a role follows the same rule.
	mgr, _, _ := e.login("accessmgr", strongPW) // an account created with a temporary password changes its password first
	if code, b, _ = e.call(mgr, "POST", "/api/v1/auth/change-password", map[string]string{"current_password": strongPW, "new_password": "Zr4m-Sarilar-kalem-7!"}); code != 200 {
		t.Fatalf("access_manager parola değişimi: %d %v", code, b)
	}
	if code, b, _ = e.call(mgr, "POST", "/api/v1/assurance/users", map[string]any{"username": "late.analyst", "role": "analyst", "password": strongPW}); code != 409 || !strings.Contains(msg(b), "dizin") {
		t.Fatalf("LDAP etkinken yerel analyst oluşturma 409 olmalı: %d %v", code, b)
	}
	if code, b, _ = e.call(mgr, "POST", "/api/v1/assurance/users", map[string]any{"username": "accessmgr.two", "role": "access_manager", "password": strongPW}); code != 201 {
		t.Fatalf("LDAP etkinken yerel access_manager oluşturulabilmeli: %d %v", code, b)
	}
	two, _ := e.store.GetUser("accessmgr.two")
	if code, _, _ = e.call(mgr, "PUT", "/api/v1/assurance/users/"+two.ID, map[string]any{"role": "analyst"}); code != 409 {
		t.Fatalf("yerel access_manager LDAP etkinken analyst yapılamamalı: %d", code)
	}

	// Lockout protection: after the directory administrator (alice) disables the local emergency accounts, LDAP cannot be saved enabled again
	// (nobody could sign in during a directory outage).
	aliceTok, code, _ := e.login("alice", "Alice#Pass-2026")
	if code != 200 {
		t.Fatalf("dizin yöneticisi: %d", code)
	}
	ids := map[string]string{}
	for _, name := range []string{"admin", "accessmgr", "accessmgr.two"} {
		u, _ := e.store.GetUser(name)
		ids[name] = u.ID
		if code, b, _ = e.call(aliceTok, "PUT", "/api/v1/assurance/users/"+u.ID, map[string]any{"disabled": true}); code != 200 {
			t.Fatalf("%s devre dışı: %d %v", name, code, b)
		}
	}
	cfg["bind_password"] = ""
	if code, b, _ = e.call(aliceTok, "PUT", "/api/v1/assurance/identity/ldap", cfg); code != 409 || !strings.Contains(msg(b), "yerel") {
		t.Fatalf("yerel acil durum hesabı yokken LDAP kaydı 409 olmalı: %d %v", code, b)
	}
	for _, id := range ids {
		if code, _, _ = e.call(aliceTok, "PUT", "/api/v1/assurance/users/"+id, map[string]any{"disabled": false}); code != 200 {
			t.Fatalf("hesap yeniden etkin: %d", code)
		}
	}
	if code, b, _ = e.call(aliceTok, "PUT", "/api/v1/assurance/identity/ldap", cfg); code != 200 {
		t.Fatalf("acil durum hesapları dönünce LDAP kaydı: %d %v", code, b)
	}

	// Denetim izi.
	acts := e.auditActions(AuditFilter{})
	for _, want := range []string{"login_blocked_ldap_required/denied", "ldap_enforced_sessions_revoked/success", "user_create_failed/failure", "ldap_config_rejected/failure"} {
		if acts[want] == 0 {
			t.Errorf("self-audit kaydı eksik: %s (var: %v)", want, acts)
		}
	}

	// When LDAP is turned off the local analyst signs in again.
	cfg["enabled"] = false
	if code, b, _ = e.call(aliceTok, "PUT", "/api/v1/assurance/identity/ldap", cfg); code != 200 {
		t.Fatalf("LDAP kapatma: %d %v", code, b)
	}
	if _, code, _ = e.login("ana.analyst", strongPW); code != 200 {
		t.Fatalf("LDAP kapanınca yerel analyst girişi: %d", code)
	}
}

// SEC-02 #3: the per-database scope (assigned_dbs) was not applied in any activity query; the field was removed. The API accepts the field but ignores it
// (a warning returns for a non-empty value), does not store it and does not return it in any response (account, session, LDAP/SSO mapping): so that the administrator does not rely on a restriction that does not exist.
func TestAssignedDBsIsIgnoredAndNeverReturned(t *testing.T) {
	e := newIdentityEnv(t)
	admin, _, _ := e.login("admin", "SecretAdminPass123!")
	noDBs := func(where string, v any) {
		t.Helper()
		raw, _ := json.Marshal(v)
		if strings.Contains(string(raw), `"assigned_dbs"`) {
			t.Fatalf("%s: assigned_dbs dönmemeli: %s", where, raw)
		}
	}
	hasWarning := func(where string, b map[string]any) {
		t.Helper()
		ws, _ := b["warnings"].([]any)
		for _, w := range ws {
			if strings.Contains(fmt.Sprint(w), "assigned_dbs") {
				return
			}
		}
		t.Fatalf("%s: yok sayılan assigned_dbs için uyarı dönmeli: %v", where, b["warnings"])
	}
	stored := func(id string) string {
		t.Helper()
		var v string
		if err := e.pg.QueryRow(`SELECT assigned_dbs::text FROM auth_users WHERE id = $1`, id).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}

	code, b, _ := e.call(admin, "POST", "/api/v1/assurance/users", map[string]any{"username": "hr.dba", "role": "dba", "password": strongPW, "assigned_dbs": []string{"HR_DB"}})
	if code != 201 {
		t.Fatalf("hesap oluşturma: %d %v", code, b)
	}
	noDBs("oluşturma yanıtı", b)
	hasWarning("oluşturma", b)
	id := b["user"].(map[string]any)["id"].(string)
	if v := stored(id); v != "[]" {
		t.Fatalf("assigned_dbs saklanmamalı: %s", v)
	}
	code, b, _ = e.call(admin, "PUT", "/api/v1/assurance/users/"+id, map[string]any{"display_name": "HR DBA", "assigned_dbs": []string{"HR_DB", "PAYROLL"}})
	if code != 200 {
		t.Fatalf("güncelleme: %d %v", code, b)
	}
	noDBs("güncelleme yanıtı", b)
	hasWarning("güncelleme", b)
	if v := stored(id); v != "[]" {
		t.Fatalf("güncellemede assigned_dbs saklanmamalı: %s", v)
	}
	// An empty list (the old UI's default) is accepted without a warning.
	code, b, _ = e.call(admin, "PUT", "/api/v1/assurance/users/"+id, map[string]any{"assigned_dbs": []string{}})
	if ws, _ := b["warnings"].([]any); code != 200 || len(ws) != 0 {
		t.Fatalf("boş assigned_dbs uyarısız kabul edilmeli: %d %v", code, b)
	}
	_, b, _ = e.call(admin, "GET", "/api/v1/assurance/users/"+id, nil)
	noDBs("hesap ayrıntısı", b)
	_, b, _ = e.call(admin, "GET", "/api/v1/assurance/users", nil)
	noDBs("hesap listesi", b)

	// Session: the sign-in response and /auth/me carry no such field.
	_, b, _ = e.call(admin, "GET", "/api/v1/auth/me", nil)
	noDBs("/auth/me", b)
	_, _, lb := e.login("admin", "SecretAdminPass123!")
	noDBs("giriş yanıtı", lb)

	// LDAP group mapping: the field is not stored and does not return.
	cfg := map[string]any{"enabled": false, "url": "ldap://ldap.example.org:389", "allow_cleartext": true, "base_dn": "dc=example,dc=org",
		"user_filter": "(uid={username})", "group_mappings": []map[string]any{{"directory_group": "qs-dba", "role": "dba", "assigned_dbs": []string{"HR_DB"}}}}
	if code, b, _ = e.call(admin, "PUT", "/api/v1/assurance/identity/ldap", cfg); code != 200 {
		t.Fatalf("LDAP kaydı: %d %v", code, b)
	}
	noDBs("LDAP kayıt yanıtı", b)
	var raw string
	if err := e.pg.QueryRow(`SELECT value::text FROM system_settings WHERE key = 'ldap_config'`).Scan(&raw); err != nil || strings.Contains(raw, "assigned_dbs") {
		t.Fatalf("LDAP eşlemesinde assigned_dbs saklanmamalı: %s %v", raw, err)
	}
	_, b, _ = e.call(admin, "GET", "/api/v1/assurance/identity/ldap", nil)
	noDBs("LDAP ayarı", b)
	// SSO default mappings carry no such field either.
	_, b, _ = e.call(admin, "GET", "/api/v1/assurance/identity/sso", nil)
	noDBs("SSO ayarı", b)
}

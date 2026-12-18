// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"fmt"

	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
)

// Built-in two-step verification (EE-15): management endpoints (policy, coverage, reset), the role model and the audit record. Real middleware + real PostgreSQL.

const settledPW = "Zr4m-Sarilar-kalem-7!"

// mkSettled creates an account that has changed its password (the first sign-in requirement) and returns the session token.
func mkSettled(e *identityEnv, name string, role auth.Role) (token, id string) {
	e.t.Helper()
	u, _, err := e.store.CreateManagedUser(auth.NewUserSpec{Username: name, Role: role, Password: strongPW, CreatedBy: "t"})
	if err != nil {
		e.t.Fatal(err)
	}
	s, err := e.store.Authenticate(name, strongPW)
	if err != nil {
		e.t.Fatal(err)
	}
	if err := e.store.ChangeOwnPassword(u.ID, s.Token, strongPW, settledPW); err != nil {
		e.t.Fatal(err)
	}
	tok, code, body := e.login(name, settledPW)
	if code != 200 {
		e.t.Fatalf("%s girişi: %d %v", name, code, body)
	}
	return tok, u.ID
}

// enrollOver completes enrolment over HTTP (real clock: the TOTP window is +/-30 s) and returns the secret key.
func enrollOver(e *identityEnv, token, password string) string {
	e.t.Helper()
	code, begin, _ := e.call(token, "POST", "/api/v1/auth/mfa/enroll/begin", map[string]string{"password": password})
	if code != 200 {
		e.t.Fatalf("begin: %d %v", code, begin)
	}
	secret := begin["secret"].(string)
	c, _ := auth.TOTPCodeAt(secret, time.Now())
	if code, conf, _ := e.call(token, "POST", "/api/v1/auth/mfa/enroll/confirm", map[string]string{"enroll_token": begin["enroll_token"].(string), "code": c}); code != 200 {
		e.t.Fatalf("confirm: %d %v", code, conf)
	}
	return secret
}

func TestMFAPolicyEndpointsRolesValidationAndAudit(t *testing.T) {
	e := newIdentityEnv(t)
	admin, _, _ := e.login("admin", "SecretAdminPass123!")
	iam, _ := mkSettled(e, "iam.mfa", auth.RoleAccessManager)
	aud, _ := mkSettled(e, "aud.mfa", auth.RoleAuditor)
	ana, _ := mkSettled(e, "ana.mfa", auth.RoleAnalyst)

	// okuma: admin/access_manager/auditor; analyst yok
	for _, c := range []struct {
		tok  string
		want int
	}{{admin, 200}, {iam, 200}, {aud, 200}, {ana, 403}, {"", 401}} {
		if code, _, _ := e.call(c.tok, "GET", "/api/v1/assurance/identity/mfa-policy", nil); code != c.want {
			t.Fatalf("GET mfa-policy: %d, beklenen %d", code, c.want)
		}
	}
	code, view, hdr := e.call(admin, "GET", "/api/v1/assurance/identity/mfa-policy", nil)
	pol := view["policy"].(map[string]any)
	if code != 200 || pol["enabled"] != true || pol["required"] != "none" || view["configured"] != false || hdr.Get("Cache-Control") != "no-store" {
		t.Fatalf("varsayılan ilke: %d %v", code, view)
	}
	if view["defaults"].(map[string]any)["enabled"] != true || view["self_enrolled"] != false {
		t.Fatalf("varsayılanlar / kendi durumu: %v", view)
	}

	// write: admin only (not access_manager and auditor)
	for _, tok := range []string{iam, aud, ana} {
		if code, _, _ := e.call(tok, "PUT", "/api/v1/assurance/identity/mfa-policy", map[string]any{"required": "all"}); code != 403 {
			t.Fatalf("admin dışı yazamamalı: %d", code)
		}
	}
	// validation: an unknown level is 400
	if code, _, _ := e.call(admin, "PUT", "/api/v1/assurance/identity/mfa-policy", map[string]any{"required": "everyone"}); code != 400 {
		t.Fatalf("bilinmeyen düzey: %d", code)
	}
	// a self-locking policy: "admins" while the admin has no MFA -> 409; the audit record writes the failure
	if code, b, _ := e.call(admin, "PUT", "/api/v1/assurance/identity/mfa-policy", map[string]any{"required": "admins"}); code != 409 || !strings.Contains(fmt.Sprint(b["detail_en"]), "lock your own account") {
		t.Fatalf("yönetici kendini kilitleyemez: %d %v", code, b)
	}
	// once the administrator enrols the same policy is saved
	enrollOver(e, admin, "SecretAdminPass123!")
	code, saved, _ := e.call(admin, "PUT", "/api/v1/assurance/identity/mfa-policy", map[string]any{"required": "admins"})
	if code != 200 || saved["policy"].(map[string]any)["required"] != "admins" || saved["policy"].(map[string]any)["updated_by"] != "admin" {
		t.Fatalf("ilke kaydı: %d %v", code, saved)
	}
	// partial update: if only enabled comes required is kept
	if code, b, _ := e.call(admin, "PUT", "/api/v1/assurance/identity/mfa-policy", map[string]any{"enabled": false}); code != 200 || b["policy"].(map[string]any)["required"] != "admins" || b["policy"].(map[string]any)["enabled"] != false {
		t.Fatalf("kısmi güncelleme: %d %v", code, b)
	}
	// enrolment cannot be done under a disabled policy
	if code, b, _ := e.call(ana, "POST", "/api/v1/auth/mfa/enroll/begin", map[string]string{"password": settledPW}); code != 403 || b["error"] != "mfa_disabled" {
		t.Fatalf("ilke kapalıyken kayıt: %d %v", code, b)
	}
	if code, _, _ = e.call(admin, "PUT", "/api/v1/assurance/identity/mfa-policy", map[string]any{"enabled": true}); code != 200 {
		t.Fatal("yeniden açma")
	}

	acts := e.auditActions(AuditFilter{})
	for _, want := range []string{"mfa_policy_changed/success", "mfa_policy_change_failed/failure", "mfa_enrolled/success"} {
		if acts[want] == 0 {
			t.Errorf("denetim olayı yok: %s (var: %v)", want, acts)
		}
	}
}

func TestMFARoleMatrixRowsAreDerivedFromTheLiveDecision(t *testing.T) {
	e := newIdentityEnv(t)
	enforced := auth.DefaultSoDPolicy()
	enforced.Enforce = true
	m := e.a.Matrix(enforced)
	allowed := func(role auth.Role, area string) bool { return m.Cells[string(role)][area].Allowed }
	// own MFA: every role
	for _, r := range []auth.Role{auth.RoleAdmin, auth.RoleAccessManager, auth.RoleAnalyst, auth.RoleDBA, auth.RoleAuditor} {
		if !allowed(r, "mfa_self_service") {
			t.Errorf("%s kendi MFA'sını yönetebilmeli", r)
		}
	}
	// policy: admin only
	for r, want := range map[auth.Role]bool{auth.RoleAdmin: true, auth.RoleAccessManager: false, auth.RoleAnalyst: false, auth.RoleDBA: false, auth.RoleAuditor: false} {
		if got := allowed(r, "mfa_policy_write"); got != want {
			t.Errorf("mfa_policy_write × %s: %v, beklenen %v", r, got, want)
		}
	}
	// reset: only access_manager when SoD is mandatory
	for r, want := range map[auth.Role]bool{auth.RoleAdmin: false, auth.RoleAccessManager: true, auth.RoleAnalyst: false, auth.RoleDBA: false, auth.RoleAuditor: false} {
		if got := allowed(r, "mfa_reset"); got != want {
			t.Errorf("mfa_reset × %s (SoD zorunlu): %v, beklenen %v", r, got, want)
		}
	}
	open := e.a.Matrix(auth.DefaultSoDPolicy())
	if !open.Cells["admin"]["mfa_reset"].Allowed {
		t.Error("SoD kapalıyken admin MFA sıfırlayabilmeli")
	}
}

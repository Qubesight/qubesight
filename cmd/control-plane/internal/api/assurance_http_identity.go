// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
)

var identityReaderRoles = []auth.Role{auth.RoleAdmin, auth.RoleAccessManager, auth.RoleAuditor}

func (a *Assurance) identity(w http.ResponseWriter) *IdentityService {
	if a.Identity == nil {
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, L("kimlik yönetimi hazır değil", "identity management is not ready"))
		return nil
	}
	return a.Identity
}

// iamWrite is the permission gate for account/session management write operations: the same decision function as the middleware (auth.Decide)
// is used; rejected attempts are written to the self-audit chain.
func (a *Assurance) iamWrite(w http.ResponseWriter, r *http.Request) (*auth.User, bool) {
	u, ok := auth.UserFromContext(r.Context())
	if !ok || u == nil {
		writeJSONErrorLoc(w, http.StatusUnauthorized, L("kimlik doğrulaması gerekli", "authentication required"))
		return nil, false
	}
	if a.Identity == nil {
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, L("kimlik yönetimi hazır değil", "identity management is not ready"))
		return nil, false
	}
	d := auth.Decide(u.Role, u.Permissions, r.Method, r.URL.Path, a.Identity.store.SoD())
	if !d.Allowed {
		a.auditReq(r, AuditCatAccount, "iam_denied", "denied", "route", r.URL.Path, map[string]any{"reason": d.Message})
		writeJSON(w, http.StatusForbidden, map[string]any{"status": "failed", "error": d.MessageTR, "detail": d.MessageTR, "error_en": d.MessageEN, "detail_en": d.MessageEN})
		return u, false
	}
	if probing(r) {
		w.WriteHeader(http.StatusNoContent)
		return u, false
	}
	return u, true
}

func noStore(w http.ResponseWriter) { w.Header().Set("Cache-Control", "no-store") }

// ---- hesaplar ----

func (a *Assurance) handleUsersList(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, identityReaderRoles...); !ok {
		return
	}
	svc := a.identity(w)
	if svc == nil {
		return
	}
	q := r.URL.Query()
	users := svc.Users(q.Get("q"), q.Get("role"), q.Get("status"))
	if users == nil {
		users = []UserView{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": users, "total": len(users), "policy": svc.store.Policy(), "sod_enforced": svc.store.SoD().Enforce,
		"ldap_enforced": svc.store.LDAPEnforced()})
}

type userInput struct {
	Username    string     `json:"username"`
	DisplayName *string    `json:"display_name"`
	Email       *string    `json:"email"`
	PersonRef   *string    `json:"person_ref"`
	Role        *auth.Role `json:"role"`
	// LegacyAssignedDBs is the removed database scope field (SEC-02 #3): no data path applied it. It is accepted so that old clients do not break
	// but IGNORED; if a non-empty value is sent a warning returns in the response (it is not silently saved as if a restriction existed).
	LegacyAssignedDBs []string  `json:"assigned_dbs"`
	Permissions       *[]string `json:"permissions"`
	Disabled          *bool     `json:"disabled"`
	Password          string    `json:"password"`
}

// legacyAssignedDBsWarning returns a warning if the removed assigned_dbs field was sent with a non-empty value.
func legacyAssignedDBsWarning(dbs []string) []Loc {
	for _, d := range dbs {
		if strings.TrimSpace(d) != "" {
			return []Loc{L("assigned_dbs (veritabanı kapsamı) desteklenmiyor ve yok sayıldı: hesap tüm izlenen veritabanlarının verisini rolünün izin verdiği ölçüde görür",
				"assigned_dbs (database scope) is not supported and was ignored: the account sees the data of all monitored databases as far as its role allows")}
		}
	}
	return nil
}

// splitLocs splits the bilingual warning list into the "warnings" (TR) and "warnings_en" (EN in the same order) arrays in the response.
func splitLocs(ls []Loc) (tr, en []string) {
	for _, l := range ls {
		tr, en = append(tr, l.TR), append(en, l.EN)
	}
	return tr, en
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// conflictsFor returns the person conflicts the candidate account is part of.
func (s *IdentityService) conflictsFor(sod auth.SoDPolicy, cand *auth.User, excludeID string) []PersonConflict {
	key := personKey(cand)
	if key == "" {
		return nil
	}
	var out []PersonConflict
	for _, c := range s.Conflicts(sod, excludeID, cand) {
		if "ref:"+strings.ToLower(c.Person) == key || "mail:"+strings.ToLower(c.Person) == key {
			out = append(out, c)
		}
	}
	return out
}

func conflictText(cs []PersonConflict) string {
	parts := make([]string, 0, len(cs))
	for _, c := range cs {
		roles := make([]string, len(c.Roles))
		for i, r := range c.Roles {
			roles[i] = string(r)
		}
		parts = append(parts, fmt.Sprintf("%s (%s)", c.Person, strings.Join(roles, " + ")))
	}
	return strings.Join(parts, "; ")
}

func (a *Assurance) handleUserCreate(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.iamWrite(w, r)
	if !ok {
		return
	}
	svc := a.identity(w)
	if svc == nil {
		return
	}
	var in userInput
	if !decodeJSON(w, r, &in) {
		return
	}
	if in.Role == nil {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("rol zorunlu", "role is required"))
		return
	}
	sod := svc.store.SoD()
	cand := &auth.User{ID: "new", Username: in.Username, Role: *in.Role, Email: str(in.Email), PersonRef: str(in.PersonRef)}
	var warnings []Loc
	if cs := svc.conflictsFor(sod, cand, ""); len(cs) > 0 {
		if sod.Enforce {
			a.auditReq(r, AuditCatAccount, "sod_violation_blocked", "denied", "user", in.Username, map[string]any{"role": string(*in.Role), "conflicts": conflictText(cs)})
			writeJSONErrorLoc(w, http.StatusConflict, L("görev ayrılığı ihlali: aynı kişi çakışan rollere sahip olamaz — "+conflictText(cs), "separation-of-duties violation: the same person cannot hold conflicting roles — "+conflictText(cs)))
			return
		}
		warnings = append(warnings, L("görev ayrılığı uyarısı: "+conflictText(cs), "separation-of-duties warning: "+conflictText(cs)))
	}
	spec := auth.NewUserSpec{Username: in.Username, DisplayName: str(in.DisplayName), Email: str(in.Email), PersonRef: str(in.PersonRef), Role: *in.Role,
		Password: in.Password, CreatedBy: actor.Username}
	warnings = append(warnings, legacyAssignedDBsWarning(in.LegacyAssignedDBs)...)
	if in.Permissions != nil {
		spec.Permissions = *in.Permissions
	}
	user, temp, err := svc.store.CreateManagedUser(spec)
	if err != nil {
		var pe *auth.PolicyError
		if errors.As(err, &pe) {
			a.auditReq(r, AuditCatAccount, "user_create_failed", "failure", "user", in.Username, map[string]any{"reason": "password_policy", "violations": pe.Violations})
			noStore(w)
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": pe.Error(), "violations": pe.Violations})
			return
		}
		a.auditReq(r, AuditCatAccount, "user_create_failed", "failure", "user", in.Username, map[string]any{"reason": err.Error()})
		if errors.Is(err, auth.ErrLocalAccountBlockedByLDAP) {
			writeJSONErrorFrom(w, http.StatusConflict, err)
			return
		}
		writeJSONErrorFrom(w, http.StatusBadRequest, err)
		return
	}
	warnTR, warnEN := splitLocs(warnings)
	a.auditReq(r, AuditCatAccount, "user_created", "success", "user", user.ID, map[string]any{"username": user.Username, "role": string(user.Role), "auth_source": "local",
		"temporary_password_generated": temp != "", "person_ref": user.PersonRef, "warnings": warnTR})
	noStore(w)
	resp := map[string]any{"user": svc.view(user, svc.store.Policy(), time.Now()), "warnings": warnTR, "warnings_en": warnEN}
	if temp != "" {
		resp["temporary_password"] = temp
	}
	writeJSON(w, http.StatusCreated, resp)
}

func (a *Assurance) handleUserGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, identityReaderRoles...); !ok {
		return
	}
	svc := a.identity(w)
	if svc == nil {
		return
	}
	u, ok := svc.store.GetUserByID(r.PathValue("id"))
	if !ok {
		writeJSONErrorLoc(w, http.StatusNotFound, L("hesap bulunamadı", "account not found"))
		return
	}
	u.PasswordHash = ""
	writeJSON(w, http.StatusOK, svc.view(u, svc.store.Policy(), time.Now()))
}

// canSignInNow: whether the account can sign in right now: a local account always; a directory (LDAP) account only when LDAP is enabled; an SSO account only when SSO is enabled.
// The old accounts of a disabled feature must not count as "active administrators": otherwise the last local administrator is deleted and nobody can sign in.
func canSignInNow(u *auth.User, ldapOn, ssoOn bool) bool {
	if u.Disabled {
		return false
	}
	switch u.AuthSource {
	case "ldap":
		return ldapOn
	case "oidc":
		return ssoOn
	}
	return true
}

// guardLastPrivileged prevents losing the last active admin / (when mandatory) access_manager account and, when SSO is enabled, the last local emergency (break-glass) account.
func (s *IdentityService) guardLastPrivileged(target *auth.User, newRole *auth.Role, disabling bool) Loc {
	if target.Disabled {
		return Loc{}
	}
	leaving := disabling || (newRole != nil && auth.NormalizeRole(*newRole) != auth.NormalizeRole(target.Role))
	if !leaving {
		return Loc{}
	}
	ldapOn, ssoOn := s.store.LDAPEnforced(), s.store.SSOConfig().Active()
	others := func(role auth.Role) int { // active accounts other than the target that can sign in right now
		n := 0
		for _, u := range s.store.ListUsers() {
			if u.ID != target.ID && auth.NormalizeRole(u.Role) == auth.NormalizeRole(role) && canSignInNow(u, ldapOn, ssoOn) {
				n++
			}
		}
		return n
	}
	if target.Role == auth.RoleAdmin && canSignInNow(target, ldapOn, ssoOn) && others(auth.RoleAdmin) == 0 {
		return L("son etkin yönetici hesabı kaldırılamaz/devre dışı bırakılamaz", "the last active administrator account cannot be removed or disabled")
	}
	if target.Role == auth.RoleAccessManager && s.store.SoD().Enforce && canSignInNow(target, ldapOn, ssoOn) && others(auth.RoleAccessManager) == 0 {
		return L("görev ayrılığı zorunluyken son etkin hesap yöneticisi hesabı kaldırılamaz (hesap yönetimi kilitlenir)",
			"while separation of duties is enforced, the last active access manager account cannot be removed (account management would be locked out)")
	}
	// When SSO is enabled, if the identity provider goes down the ONLY way to sign in is the local emergency (break-glass) accounts: even if an SSO account is admin the last local
	// admin/access_manager account cannot be removed. (For LDAP the same rule applies only on saving the setting - the EE-10 behaviour was not changed in this patch.)
	local := target.AuthSource == "" || target.AuthSource == "local"
	losesBreakGlass := disabling || (newRole != nil && !auth.BreakGlassRole(*newRole))
	if ssoOn && local && auth.BreakGlassRole(target.Role) && losesBreakGlass && s.store.CountBreakGlass() <= 1 {
		return L("SSO etkinken son etkin yerel acil durum hesabı (yönetici/hesap yöneticisi) kaldırılamaz, devre dışı bırakılamaz ve rolü düşürülemez: kimlik sağlayıcı erişilemezken kimse giremez",
			"while SSO is enabled, the last active local emergency account (administrator/access manager) cannot be removed, disabled or demoted: nobody could sign in while the identity provider is unreachable")
	}
	return Loc{}
}

func (a *Assurance) handleUserUpdate(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.iamWrite(w, r)
	if !ok {
		return
	}
	svc := a.identity(w)
	if svc == nil {
		return
	}
	id := r.PathValue("id")
	target, found := svc.store.GetUserByID(id)
	if !found {
		writeJSONErrorLoc(w, http.StatusNotFound, L("hesap bulunamadı", "account not found"))
		return
	}
	var in userInput
	if !decodeJSON(w, r, &in) {
		return
	}
	self := target.ID == actor.ID || strings.EqualFold(target.Username, actor.Username)
	if self && (in.Role != nil || in.Disabled != nil || in.Permissions != nil) {
		a.auditReq(r, AuditCatAccount, "user_update_blocked", "denied", "user", id, map[string]any{"reason": "self_modification"})
		writeJSONErrorLoc(w, http.StatusConflict, L("kendi hesabınızın rolünü, durumunu veya yetkilerini değiştiremezsiniz (yetki yükseltme önlemi)", "you cannot change your own account's role, status or permissions (privilege-escalation guard)"))
		return
	}
	if target.AuthSource == "ldap" && (in.Role != nil || in.Permissions != nil) {
		writeJSONErrorLoc(w, http.StatusConflict, L("dizin hesabının rolü ve kapsamı dizin gruplarından gelir; LDAP grup eşlemesini değiştirin", "a directory account's role and scope come from directory groups; change the LDAP group mapping"))
		return
	}
	if target.AuthSource == "oidc" && (in.Role != nil || in.Permissions != nil) {
		writeJSONErrorLoc(w, http.StatusConflict, L("SSO hesabının rolü ve kapsamı kimlik sağlayıcıdaki grup/rol eşlemesinden gelir (her girişte yenilenir); SSO ayarındaki grup eşlemesini değiştirin", "An SSO account's role and scope come from the group/role mapping at the identity provider (refreshed at every sign-in); change the group mapping in the SSO settings"))
		return
	}
	if in.Role != nil && !auth.ValidRole(*in.Role) {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("geçersiz rol", "invalid role"))
		return
	}
	disabling := in.Disabled != nil && *in.Disabled
	if msg := svc.guardLastPrivileged(target, in.Role, disabling); msg.TR != "" {
		a.auditReq(r, AuditCatAccount, "user_update_blocked", "denied", "user", id, map[string]any{"reason": "last_privileged_account"})
		writeJSONErrorLoc(w, http.StatusConflict, msg)
		return
	}
	// Separation of duties: does the resulting state conflict?
	sod := svc.store.SoD()
	cand := *target
	if in.Role != nil {
		cand.Role = auth.NormalizeRole(*in.Role)
	}
	if in.Email != nil {
		cand.Email = *in.Email
	}
	if in.PersonRef != nil {
		cand.PersonRef = *in.PersonRef
	}
	if in.Disabled != nil {
		cand.Disabled = *in.Disabled
	}
	var warnings []Loc
	if !cand.Disabled {
		if cs := svc.conflictsFor(sod, &cand, target.ID); len(cs) > 0 {
			if sod.Enforce {
				a.auditReq(r, AuditCatAccount, "sod_violation_blocked", "denied", "user", id, map[string]any{"role": string(cand.Role), "conflicts": conflictText(cs)})
				writeJSONErrorLoc(w, http.StatusConflict, L("görev ayrılığı ihlali: aynı kişi çakışan rollere sahip olamaz — "+conflictText(cs), "separation-of-duties violation: the same person cannot hold conflicting roles — "+conflictText(cs)))
				return
			}
			warnings = append(warnings, L("görev ayrılığı uyarısı: "+conflictText(cs), "separation-of-duties warning: "+conflictText(cs)))
		}
	}
	warnings = append(warnings, legacyAssignedDBsWarning(in.LegacyAssignedDBs)...)
	upd := auth.UserUpdate{Role: in.Role, DisplayName: in.DisplayName, Email: in.Email, PersonRef: in.PersonRef, Permissions: in.Permissions, Disabled: in.Disabled}
	before, after, err := svc.store.UpdateUser(id, upd)
	if err != nil {
		a.auditReq(r, AuditCatAccount, "user_update_failed", "failure", "user", id, map[string]any{"reason": err.Error()})
		if errors.Is(err, auth.ErrLocalAccountBlockedByLDAP) {
			writeJSONErrorFrom(w, http.StatusConflict, err)
			return
		}
		writeJSONErrorFrom(w, http.StatusBadRequest, err)
		return
	}
	diff := map[string]any{}
	chg := func(name string, from, to any) {
		if fmt.Sprint(from) != fmt.Sprint(to) {
			diff[name] = map[string]any{"from": from, "to": to}
		}
	}
	chg("role", string(before.Role), string(after.Role))
	chg("disabled", before.Disabled, after.Disabled)
	chg("display_name", before.DisplayName, after.DisplayName)
	chg("email", before.Email, after.Email)
	chg("person_ref", before.PersonRef, after.PersonRef)
	chg("permissions", strings.Join(before.Permissions, ","), strings.Join(after.Permissions, ","))
	warnTR, warnEN := splitLocs(warnings)
	a.auditReq(r, AuditCatAccount, "user_updated", "success", "user", id, map[string]any{"username": after.Username, "changes": diff, "warnings": warnTR})
	if before.Role != after.Role {
		a.auditReq(r, AuditCatAccount, "role_changed", "success", "user", id, map[string]any{"username": after.Username, "from": string(before.Role), "to": string(after.Role)})
	}
	after.PasswordHash = ""
	writeJSON(w, http.StatusOK, map[string]any{"user": svc.view(after, svc.store.Policy(), time.Now()), "warnings": warnTR, "warnings_en": warnEN})
}

func (a *Assurance) handleUserDelete(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.iamWrite(w, r)
	if !ok {
		return
	}
	svc := a.identity(w)
	if svc == nil {
		return
	}
	id := r.PathValue("id")
	target, found := svc.store.GetUserByID(id)
	if !found {
		writeJSONErrorLoc(w, http.StatusNotFound, L("hesap bulunamadı", "account not found"))
		return
	}
	if target.ID == actor.ID || strings.EqualFold(target.Username, actor.Username) {
		writeJSONErrorLoc(w, http.StatusConflict, L("kendi hesabınızı silemezsiniz", "you cannot delete your own account"))
		return
	}
	if msg := svc.guardLastPrivileged(target, nil, true); msg.TR != "" {
		a.auditReq(r, AuditCatAccount, "user_delete_blocked", "denied", "user", id, map[string]any{"reason": "last_privileged_account"})
		writeJSONErrorLoc(w, http.StatusConflict, msg)
		return
	}
	if _, err := svc.store.DeleteUser(id); err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	a.auditReq(r, AuditCatAccount, "user_deleted", "success", "user", id, map[string]any{"username": target.Username, "role": string(target.Role), "auth_source": target.AuthSource})
	writeJSON(w, http.StatusOK, map[string]any{"status": "deleted"})
}

func (a *Assurance) handleUserResetPassword(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.iamWrite(w, r)
	if !ok {
		return
	}
	svc := a.identity(w)
	if svc == nil {
		return
	}
	id := r.PathValue("id")
	target, found := svc.store.GetUserByID(id)
	if !found {
		writeJSONErrorLoc(w, http.StatusNotFound, L("hesap bulunamadı", "account not found"))
		return
	}
	if target.ID == actor.ID {
		writeJSONErrorLoc(w, http.StatusConflict, L("kendi parolanızı sıfırlayamazsınız; parola değiştirme ekranını kullanın", "you cannot reset your own password; use the change-password screen"))
		return
	}
	var body struct {
		Password string `json:"password"`
	}
	_ = decodeJSONOptional(r, &body)
	generated, err := svc.store.ResetPassword(id, body.Password)
	if err != nil {
		var pe *auth.PolicyError
		if errors.As(err, &pe) {
			a.auditReq(r, AuditCatAccount, "password_reset_failed", "failure", "user", id, map[string]any{"reason": "password_policy", "violations": pe.Violations})
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": pe.Error(), "violations": pe.Violations})
			return
		}
		a.auditReq(r, AuditCatAccount, "password_reset_failed", "failure", "user", id, map[string]any{"reason": err.Error()})
		writeJSONErrorFrom(w, http.StatusBadRequest, err)
		return
	}
	a.auditReq(r, AuditCatAccount, "password_reset", "success", "user", id, map[string]any{"username": target.Username, "temporary_password_generated": generated != "", "sessions_revoked": true})
	noStore(w)
	resp := map[string]any{"status": "reset", "must_change_password": true}
	if generated != "" {
		resp["temporary_password"] = generated
	}
	writeJSON(w, http.StatusOK, resp)
}

func (a *Assurance) handleUserUnlock(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.iamWrite(w, r); !ok {
		return
	}
	svc := a.identity(w)
	if svc == nil {
		return
	}
	id := r.PathValue("id")
	target, found := svc.store.GetUserByID(id)
	if !found {
		writeJSONErrorLoc(w, http.StatusNotFound, L("hesap bulunamadı", "account not found"))
		return
	}
	if err := svc.store.UnlockUser(id); err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	a.auditReq(r, AuditCatAccount, "user_unlocked", "success", "user", id, map[string]any{"username": target.Username})
	writeJSON(w, http.StatusOK, map[string]any{"status": "unlocked"})
}

// ---- oturumlar ----

func (a *Assurance) handleSessionsList(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, identityReaderRoles...); !ok {
		return
	}
	svc := a.identity(w)
	if svc == nil {
		return
	}
	list := svc.store.ListSessions()
	if list == nil {
		list = []auth.SessionInfo{}
	}
	if cur, ok := auth.SessionFromContext(r.Context()); ok && cur != nil {
		id := auth.SessionID(cur)
		for i := range list {
			list[i].Current = list[i].ID == id
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": list, "idle_timeout_minutes": svc.store.Policy().IdleTimeoutMinutes})
}

func (a *Assurance) handleSessionRevoke(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.iamWrite(w, r); !ok {
		return
	}
	svc := a.identity(w)
	if svc == nil {
		return
	}
	id := r.PathValue("id")
	user, err := svc.store.RevokeSessionByID(id)
	if err != nil {
		writeJSONErrorLoc(w, http.StatusNotFound, L("oturum bulunamadı", "session not found"))
		return
	}
	a.auditReq(r, AuditCatAccount, "session_revoked", "success", "session", id, map[string]any{"username": user})
	writeJSON(w, http.StatusOK, map[string]any{"status": "revoked"})
}

// ---- overview, policy ----

func (a *Assurance) handleIdentityOverview(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, identityReaderRoles...); !ok {
		return
	}
	svc := a.identity(w)
	if svc == nil {
		return
	}
	writeJSON(w, http.StatusOK, svc.Overview(r.Context()))
}

func (a *Assurance) handleIdentityAccess(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, identityReaderRoles...); !ok {
		return
	}
	svc := a.identity(w)
	if svc == nil {
		return
	}
	sum, err := svc.Access(r.Context(), queryInt(r, "days", 30))
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, sum)
}

func (a *Assurance) handlePolicyGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, identityReaderRoles...); !ok {
		return
	}
	svc := a.identity(w)
	if svc == nil {
		return
	}
	p := svc.store.Policy()
	writeJSON(w, http.StatusOK, map[string]any{"policy": p, "version": auth.PolicyVersion(p), "configured": svc.store.PolicyConfigured(), "checks": PolicyChecks(p), "defaults": auth.DefaultPasswordPolicy()})
}

func (a *Assurance) handlePolicyPut(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, auth.RoleAdmin); !ok {
		return
	}
	svc := a.identity(w)
	if svc == nil {
		return
	}
	// The body may carry only the changed fields of the policy (a field not sent keeps its saved value). "version" (or If-Match) is
	// the version the client read: if the policy was changed meanwhile from another screen it returns 409 and nothing is written.
	var patch map[string]json.RawMessage
	if !decodeJSON(w, r, &patch) {
		return
	}
	expect := strings.Trim(strings.TrimSpace(r.Header.Get("If-Match")), `"`)
	if raw, ok := patch["version"]; ok {
		var v string
		if err := json.Unmarshal(raw, &v); err != nil {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("version metin olmalı", "version must be a string"))
			return
		}
		expect = v
		delete(patch, "version")
	}
	if len(patch) == 0 {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("değiştirilecek politika alanı yok", "no policy field to change"))
		return
	}
	before, in, err := svc.store.UpdatePolicy(patch, expect)
	if errors.Is(err, auth.ErrPolicyConflict) {
		a.auditReq(r, AuditCatConfig, "password_policy_change_failed", "failure", "password_policy", "", map[string]any{"error": "stale_version"})
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "code": "policy_version_conflict", "policy": before, "version": auth.PolicyVersion(before)})
		return
	}
	if err != nil {
		a.auditReq(r, AuditCatConfig, "password_policy_change_failed", "failure", "password_policy", "", map[string]any{"error": err.Error()})
		writeJSONErrorFrom(w, http.StatusBadRequest, err)
		return
	}
	bj, _ := json.Marshal(before)
	aj, _ := json.Marshal(in)
	var bm, am map[string]any
	_ = json.Unmarshal(bj, &bm)
	_ = json.Unmarshal(aj, &am)
	diff := map[string]any{}
	for k, v := range am {
		if fmt.Sprint(bm[k]) != fmt.Sprint(v) {
			diff[k] = map[string]any{"from": bm[k], "to": v}
		}
	}
	a.auditReq(r, AuditCatConfig, "password_policy_changed", "success", "password_policy", "", map[string]any{"changes": diff})
	writeJSON(w, http.StatusOK, map[string]any{"policy": in, "version": auth.PolicyVersion(in), "checks": PolicyChecks(in)})
}

// ---- LDAP ----

type ldapView struct {
	auth.LDAPConfig
	BindPasswordSet bool            `json:"bind_password_set"`
	Status          LDAPSummary     `json:"status"`
	Defaults        auth.LDAPConfig `json:"defaults"`
}

func (s *IdentityService) ldapView() ldapView {
	c := s.store.LDAPConfig()
	set := c.BindPasswordEnc != ""
	c.BindPasswordEnc, c.BindPassword = "", ""
	return ldapView{LDAPConfig: c, BindPasswordSet: set, Status: s.LDAPStatus(), Defaults: auth.DefaultLDAPConfig()}
}

func (a *Assurance) handleLDAPGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, identityReaderRoles...); !ok {
		return
	}
	svc := a.identity(w)
	if svc == nil {
		return
	}
	writeJSON(w, http.StatusOK, svc.ldapView())
}

// errLDAPBindPasswordReentry: the directory server, bind DN or TLS trust changed, the password was not re-entered.
var errLDAPBindPasswordReentry = L("LDAP sunucusu, bind DN ya da TLS ayarı değişti: kayıtlı servis hesabı parolası yeni hedefe gönderilmez; parolayı yeniden girin",
	"the LDAP server, bind DN or TLS setting changed: the saved service account password is not sent to the new target; enter the password again")

// ldapSecretBinding is the endpoint identity the saved service account password was entered for: scheme://server:port, bind DN and TLS trust (StartTLS,
// certificate verification, CA). The password is reused only if this identity has not changed (see secret_endpoint.go).
func ldapSecretBinding(c auth.LDAPConfig) string {
	return strings.Join([]string{
		urlEndpoint(c.URL, map[string]int{"ldap": 389, "ldaps": 636}),
		strings.ToLower(strings.TrimSpace(c.BindDN)),
		fmt.Sprint(c.StartTLS), fmt.Sprint(c.InsecureSkipVerify),
		strings.TrimSpace(c.CACertPEM),
	}, "\x00")
}

// mergeLDAP merges the incoming draft with the saved setting: if the password is empty the saved encrypted password is kept ONLY if the endpoint identity (server, bind DN, TLS trust)
// has not changed. If the endpoint changed and it will bind with the service account it returns needPassword: the password must be re-entered; otherwise the
// administrator could capture the saved directory password by making it be sent to a server of their choice. The encrypted value the client sends is never used.
func (s *IdentityService) mergeLDAP(in auth.LDAPConfig) (merged auth.LDAPConfig, needPassword bool) {
	in.BindPasswordEnc = ""
	if in.BindPassword != "" {
		return in, false
	}
	cur := s.store.LDAPConfig()
	if strings.TrimSpace(cur.BindPasswordEnc) == "" {
		return in, false
	}
	if ldapSecretBinding(cur) == ldapSecretBinding(in) {
		in.BindPasswordEnc = strings.TrimSpace(cur.BindPasswordEnc)
		return in, false
	}
	// In an anonymous search (no bind DN) or in a draft with no server the password is sent nowhere: re-entry is not needed.
	return in, strings.TrimSpace(in.BindDN) != "" && strings.TrimSpace(in.URL) != ""
}

func (a *Assurance) handleLDAPPut(w http.ResponseWriter, r *http.Request) {
	u, ok := requireRole(w, r, identitySourceWriterRoles...)
	if !ok {
		return
	}
	svc := a.identity(w)
	if svc == nil {
		return
	}
	var in auth.LDAPConfig
	if !decodeJSONSettings(w, r, &in) {
		return
	}
	before := svc.store.LDAPConfig()
	// Separation of duties (SEC-02 #16): when mandatory the admin cannot add/change a privileged role mapping and cannot change the directory identity.
	lock := identitySourceSoDLock(u, svc.store.SoD(), ldapDirectoryIdentity(before) != ldapDirectoryIdentity(in), before.GroupMappings, in.GroupMappings)
	if sod := svc.store.SoD(); sod.Enforce && u != nil && auth.NormalizeRole(u.Role) == auth.RoleAdmin {
		// Per-user role: a user mapping that grants admin/access_manager (or that falls to a privileged group mapping when removed) is locked too.
		lock.PrivilegedGains = append(lock.PrivilegedGains, auth.UserMappingGains(before.UserMappings, in.UserMappings, in.GroupMappings, privilegedDirectoryRole)...)
	}
	if lock.locked() {
		a.auditReq(r, AuditCatConfig, "ldap_config_rejected", "denied", "ldap", ldapHost(in.URL), map[string]any{"reason": "sod_identity_source_locked",
			"directory_changed": lock.ProviderChanged, "privileged_gains": lock.PrivilegedGains, "mappings_unprovable": lock.MappingsUnprovable})
		writeSSOError(w, http.StatusForbidden, lock.message("LDAP")) // iki dilli: error (TR), error_en
		return
	}
	pwChanged := in.BindPassword != ""
	merged, needPassword := svc.mergeLDAP(in)
	if needPassword {
		a.auditReq(r, AuditCatConfig, "ldap_config_rejected", "failure", "ldap", ldapHost(merged.URL), map[string]any{"reason": "bind_password_reentry_required"})
		writeJSONErrorLoc(w, http.StatusBadRequest, errLDAPBindPasswordReentry)
		return
	}
	// A real connection test before enabling: prevents directory accounts from being locked out by a wrong setting.
	if merged.Enabled {
		if err := merged.Validate(); err != nil {
			writeJSONErrorFrom(w, http.StatusBadRequest, err)
			return
		}
		// When LDAP is enabled only admin and access_manager sign in with a local password: there must be at least one active local emergency account
		// that can get into the system while the directory is unreachable (otherwise nobody can sign in during a directory outage).
		if svc.store.CountBreakGlass() < 1 {
			a.auditReq(r, AuditCatConfig, "ldap_config_rejected", "failure", "ldap", ldapHost(merged.URL), map[string]any{"reason": "no_local_break_glass_account"})
			writeJSONErrorLoc(w, http.StatusConflict, L("LDAP etkinleştirilemez: dizin erişilemezken girebilecek etkin bir yerel yönetici ya da hesap yöneticisi hesabı yok", "LDAP cannot be enabled: there is no active local administrator or access manager account that could sign in while the directory is unreachable"))
			return
		}
		if res := merged.Test(); !res.OK {
			a.auditReq(r, AuditCatConfig, "ldap_config_rejected", "failure", "ldap", ldapHost(merged.URL), map[string]any{"steps": res.Steps})
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "LDAP bağlantı sınaması başarısız; ayar kaydedilmedi",
				"error_en": "The LDAP connection test failed; the settings were not saved", "test": res})
			return
		}
	}
	if err := svc.store.SaveLDAPConfig(merged); err != nil {
		a.auditReq(r, AuditCatConfig, "ldap_config_change_failed", "failure", "ldap", ldapHost(merged.URL), map[string]any{"error": err.Error()})
		writeJSONErrorFrom(w, http.StatusBadRequest, err)
		return
	}
	blocked := 0 // the number of active local accounts (other than admin/access_manager) whose local login is closed if LDAP is enabled
	if merged.Enabled {
		blocked = len(svc.store.LocalAccountsBlockedByLDAP())
	}
	a.auditReq(r, AuditCatConfig, "ldap_config_changed", "success", "ldap", ldapHost(merged.URL), map[string]any{
		"enabled_before": before.Enabled, "enabled": merged.Enabled, "url_host": ldapHost(merged.URL), "start_tls": merged.StartTLS, "allow_cleartext": merged.AllowCleartext,
		"insecure_skip_verify": merged.InsecureSkipVerify, "bind_dn": merged.BindDN, "bind_password_changed": pwChanged, "base_dn": merged.BaseDN, "group_mappings": len(merged.GroupMappings), "user_mappings": userMappingAudit(merged.UserMappings),
		"default_role": merged.DefaultRole, "auto_provision": merged.AutoProvision, "local_login_blocked_accounts": blocked})
	writeJSON(w, http.StatusOK, svc.ldapView())
}

func (a *Assurance) handleLDAPTest(w http.ResponseWriter, r *http.Request) {
	u, ok := requireRole(w, r, identitySourceWriterRoles...)
	if !ok {
		return
	}
	svc := a.identity(w)
	if svc == nil {
		return
	}
	var in auth.LDAPConfig
	_ = decodeJSONOptional(r, &in)
	cfg := svc.store.LDAPConfig()
	if strings.TrimSpace(in.URL) != "" {
		var needPassword bool
		if cfg, needPassword = svc.mergeLDAP(in); needPassword {
			writeJSONErrorLoc(w, http.StatusBadRequest, errLDAPBindPasswordReentry)
			return
		}
	}
	res := cfg.Test()
	_ = svc.store.SaveSetting("ldap_last_test", ldapTestRecord{At: time.Now().UTC(), OK: res.OK, By: u.Username})
	a.auditReq(r, AuditCatConfig, "ldap_tested", map[bool]string{true: "success", false: "failure"}[res.OK], "ldap", ldapHost(cfg.URL), map[string]any{"ok": res.OK, "warnings": res.Warnings})
	writeJSON(w, http.StatusOK, res)
}

func (a *Assurance) handleLDAPTestLogin(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, auth.RoleAdmin); !ok {
		return
	}
	svc := a.identity(w)
	if svc == nil {
		return
	}
	var in struct {
		Username string           `json:"username"`
		Password string           `json:"password"`
		Config   *auth.LDAPConfig `json:"config"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	cfg := svc.store.LDAPConfig()
	if in.Config != nil && strings.TrimSpace(in.Config.URL) != "" {
		var needPassword bool
		if cfg, needPassword = svc.mergeLDAP(*in.Config); needPassword {
			writeJSONErrorLoc(w, http.StatusBadRequest, errLDAPBindPasswordReentry)
			return
		}
	}
	res := cfg.TestLogin(in.Username, in.Password, svc.store.SoD())
	a.auditReq(r, AuditCatConfig, "ldap_test_login", map[bool]string{true: "success", false: "failure"}[res.OK], "ldap", in.Username, map[string]any{"ok": res.OK, "resolved_role": res.ResolvedRole, "sod_conflict": res.Conflict})
	writeJSON(w, http.StatusOK, res)
}

// ---- separation of duties ----

// userMappingAudit gives the user mappings in the audit record as a "user=role" list (so that who got which role can be traced).
func userMappingAudit(ms []auth.UserMapping) []string {
	out := make([]string, 0, len(ms))
	for _, m := range ms {
		out = append(out, strings.TrimSpace(m.Username)+"="+string(auth.NormalizeRole(m.Role)))
	}
	return out
}

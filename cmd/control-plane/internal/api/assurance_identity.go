// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
)

// Loc is bilingual (TR/EN) text; the UI chooses by the current language.
type Loc struct {
	TR string `json:"tr"`
	EN string `json:"en"`
}

// L creates a Loc.
func L(tr, en string) Loc { return Loc{TR: tr, EN: en} }

// IdentityService is the business logic of account governance (users, password policy, LDAP, separation of duties).
type IdentityService struct {
	a     *Assurance
	store *auth.SessionStore
}

func (a *Assurance) pg() *sql.DB {
	if a == nil || a.GM == nil {
		return nil
	}
	return a.GM.getDB()
}

// ---- user view ----

// UserView is the API view of an account (contains no password digest and no secrets).
type UserView struct {
	ID                 string     `json:"id"`
	Username           string     `json:"username"`
	DisplayName        string     `json:"display_name"`
	Email              string     `json:"email"`
	PersonRef          string     `json:"person_ref"`
	Role               auth.Role  `json:"role"`
	AuthSource         string     `json:"auth_source"`
	Status             string     `json:"status"` // active | disabled | locked
	Disabled           bool       `json:"disabled"`
	Locked             bool       `json:"locked"`
	LockedUntil        *time.Time `json:"locked_until"`
	FailedAttempts     int        `json:"failed_attempts"`
	MustChangePassword bool       `json:"must_change_password"`
	PasswordChangedAt  *time.Time `json:"password_changed_at"`
	PasswordAgeDays    *int       `json:"password_age_days"`
	PasswordExpiresAt  *time.Time `json:"password_expires_at"`
	PasswordPolicyOK   *bool      `json:"password_policy_ok"`
	LastLoginAt        *time.Time `json:"last_login_at"`
	LastLoginIP        string     `json:"last_login_ip"`
	MFAEnabled         bool       `json:"mfa_enabled"`
	MFAExempt          bool       `json:"mfa_exempt"`   // SSO account: the second step is at the identity provider
	MFARequired        bool       `json:"mfa_required"` // the MFA policy makes it mandatory for this account
	Permissions        []string   `json:"permissions"`
	CreatedAt          time.Time  `json:"created_at"`
	CreatedBy          string     `json:"created_by"`
	// LocalLoginBlocked: since LDAP is enabled this local account cannot sign in with a password (only admin and access_manager sign in).
	LocalLoginBlocked bool `json:"local_login_blocked"`
}

func tp(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	u := t.UTC()
	return &u
}

func (s *IdentityService) view(u *auth.User, pol auth.PasswordPolicy, now time.Time) UserView {
	v := UserView{ID: u.ID, Username: u.Username, DisplayName: u.DisplayName, Email: u.Email, PersonRef: u.PersonRef, Role: u.Role, AuthSource: u.AuthSource,
		Disabled: u.Disabled, Locked: u.IsLocked(now), LockedUntil: tp(u.LockedUntil), FailedAttempts: u.FailedAttempts, MustChangePassword: u.MustChangePassword,
		PasswordChangedAt: tp(u.PasswordChangedAt), PasswordPolicyOK: u.PasswordPolicyOK, LastLoginAt: tp(u.LastLoginAt), LastLoginIP: u.LastLoginIP, MFAEnabled: u.MFAEnabled,
		Permissions: append([]string{}, u.Permissions...), CreatedAt: u.CreatedAt.UTC(), CreatedBy: u.CreatedBy}
	v.LocalLoginBlocked = (u.AuthSource == "" || u.AuthSource == "local") && !auth.BreakGlassRole(u.Role) && s.store.LDAPEnforced()
	v.MFAExempt = auth.MFAExempt(u)
	v.MFARequired = s.store.MFAPolicy().RequiredFor(u)
	v.Status = "active"
	switch {
	case u.Disabled:
		v.Status = "disabled"
	case v.Locked:
		v.Status = "locked"
	}
	if !u.PasswordChangedAt.IsZero() && u.AuthSource == "local" {
		d := int(now.Sub(u.PasswordChangedAt).Hours() / 24)
		v.PasswordAgeDays = &d
		if pol.MaxAgeDays > 0 {
			exp := u.PasswordChangedAt.Add(time.Duration(pol.MaxAgeDays) * 24 * time.Hour).UTC()
			v.PasswordExpiresAt = &exp
		}
	}
	return v
}

// Users returns the accounts, filtered.
func (s *IdentityService) Users(q, role, status string) []UserView {
	pol, now := s.store.Policy(), time.Now()
	q = strings.ToLower(strings.TrimSpace(q))
	var out []UserView
	enrolled := s.store.MFAEnabledSet() // MFA enrolment state from the source (an enrolment on another replica does not show in a stale cache)
	for _, u := range s.store.ListUsers() {
		if enrolled != nil {
			u.MFAEnabled = enrolled[u.ID]
		}
		v := s.view(u, pol, now)
		if role != "" && !strings.EqualFold(string(v.Role), role) {
			continue
		}
		if status != "" && v.Status != status {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(v.Username+" "+v.DisplayName+" "+v.Email+" "+v.PersonRef), q) {
			continue
		}
		out = append(out, v)
	}
	return out
}

// personKey is the key that identifies the same real person (person_ref, otherwise e-mail).
func personKey(u *auth.User) string {
	if k := strings.ToLower(strings.TrimSpace(u.PersonRef)); k != "" {
		return "ref:" + k
	}
	if k := strings.ToLower(strings.TrimSpace(u.Email)); k != "" {
		return "mail:" + k
	}
	return ""
}

// PersonConflict is the case where the same person has conflicting roles.
type PersonConflict struct {
	Person   string         `json:"person"`
	Accounts []string       `json:"accounts"`
	Roles    []auth.Role    `json:"roles"`
	Pairs    [][2]auth.Role `json:"pairs"`
}

// Conflicts finds person-based role conflicts among active accounts. If overrideID/overrideRole is given that account
// is evaluated as if it had that role (for a check before assignment).
func (s *IdentityService) Conflicts(sod auth.SoDPolicy, overrideID string, override *auth.User) []PersonConflict {
	groups := map[string][]*auth.User{}
	for _, u := range s.store.ListUsers() {
		if u.ID == overrideID {
			continue
		}
		if u.Disabled {
			continue
		}
		if k := personKey(u); k != "" {
			groups[k] = append(groups[k], u)
		}
	}
	if override != nil && !override.Disabled {
		if k := personKey(override); k != "" {
			groups[k] = append(groups[k], override)
		}
	}
	var out []PersonConflict
	for k, us := range groups {
		if len(us) < 2 {
			continue
		}
		roles := make([]auth.Role, 0, len(us))
		names := make([]string, 0, len(us))
		for _, u := range us {
			roles = append(roles, u.Role)
			names = append(names, u.Username)
		}
		if pairs := sod.ConflictsIn(roles); len(pairs) > 0 {
			sort.Strings(names)
			out = append(out, PersonConflict{Person: strings.SplitN(k, ":", 2)[1], Accounts: names, Roles: uniqRoles(roles), Pairs: pairs})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Person < out[j].Person })
	return out
}

func uniqRoles(in []auth.Role) []auth.Role {
	seen := map[auth.Role]bool{}
	var out []auth.Role
	for _, r := range in {
		if !seen[r] {
			seen[r] = true
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// ---- password policy compliance check ----

// PolicyCheck is the comparison of the policy with a standard baseline.
type PolicyCheck struct {
	Key      string `json:"key"`
	Title    Loc    `json:"title"`
	Standard string `json:"standard"`
	Required string `json:"required"`
	Actual   string `json:"actual"`
	// RequiredEN/ActualEN are the English equivalents if the value depends on language (yes/no); if empty the numeric value is the same in both languages.
	RequiredEN  string `json:"required_en,omitempty"`
	ActualEN    string `json:"actual_en,omitempty"`
	Met         bool   `json:"met"`
	Implemented bool   `json:"implemented"`
}

// requiredIn / actualIn return the value in the requested language.
func (c PolicyCheck) requiredIn(en bool) string {
	if en && c.RequiredEN != "" {
		return c.RequiredEN
	}
	return c.Required
}

func (c PolicyCheck) actualIn(en bool) string {
	if en && c.ActualEN != "" {
		return c.ActualEN
	}
	return c.Actual
}

func itoa(n int) string { return strconv.Itoa(n) }

// PolicyChecks compares the current policy with the expectations of PCI DSS 4.0 / NIST SP 800-63B / ISO 27001.
func PolicyChecks(p auth.PasswordPolicy) []PolicyCheck {
	// Yes/no valued check: the required is "yes", the current according to the setting.
	flag := func(key string, title Loc, standard string, actual bool) PolicyCheck {
		rt, re := yn(true)
		at, ae := yn(actual)
		return PolicyCheck{Key: key, Title: title, Standard: standard, Required: rt, RequiredEN: re, Actual: at, ActualEN: ae, Met: actual, Implemented: true}
	}
	return []PolicyCheck{
		{Key: "min_length", Title: L("En az parola uzunluğu", "Minimum password length"), Standard: "PCI DSS 4.0 8.3.6", Required: "≥ 12", Actual: itoa(p.MinLength), Met: p.MinLength >= 12, Implemented: true},
		{Key: "classes", Title: L("Karakter çeşitliliği", "Character classes"), Standard: "PCI DSS 4.0 8.3.6", Required: "≥ 2", Actual: itoa(p.MinClasses), Met: p.MinClasses >= 2, Implemented: true},
		{Key: "history", Title: L("Parola geçmişi (yeniden kullanım yasağı)", "Password history (no reuse)"), Standard: "PCI DSS 4.0 8.3.7", Required: "≥ 4", Actual: itoa(p.HistoryCount), Met: p.HistoryCount >= 4, Implemented: true},
		{Key: "max_age", Title: L("Azami parola yaşı (gün)", "Maximum password age (days)"), Standard: "PCI DSS 4.0 8.3.9", Required: "≤ 90", Actual: itoa(p.MaxAgeDays), Met: p.MaxAgeDays > 0 && p.MaxAgeDays <= 90, Implemented: true},
		{Key: "lockout_threshold", Title: L("Hesap kilitleme eşiği", "Account lockout threshold"), Standard: "PCI DSS 4.0 8.3.4", Required: "≤ 10", Actual: itoa(p.LockoutThreshold), Met: p.LockoutThreshold > 0 && p.LockoutThreshold <= 10, Implemented: true},
		{Key: "lockout_duration", Title: L("Kilitleme süresi (dk)", "Lockout duration (min)"), Standard: "PCI DSS 4.0 8.3.4", Required: "≥ 30", Actual: itoa(p.LockoutMinutes), Met: p.LockoutMinutes >= 30, Implemented: true},
		{Key: "idle_timeout", Title: L("Boşta kalma zaman aşımı (dk)", "Idle session timeout (min)"), Standard: "PCI DSS 4.0 8.2.8", Required: "≤ 15", Actual: itoa(p.IdleTimeoutMinutes), Met: p.IdleTimeoutMinutes > 0 && p.IdleTimeoutMinutes <= 15, Implemented: true},
		flag("deny_common", L("Yaygın/sızmış parola reddi", "Common-password denial"), "NIST SP 800-63B 5.1.1.2", p.DenyCommon),
		flag("deny_username", L("Kullanıcı adını içeren parola reddi", "Username-in-password denial"), "ISO 27001 A.5.17", p.DenyUsername),
		flag("enforce_on_login", L("Uyumsuz parola girişte değiştirtilir", "Non-compliant passwords forced to change at login"), "PCI DSS 4.0 8.3.6", p.EnforceOnLogin),
	}
}

// ---- overview and findings ----

// Finding is an identity governance finding.
type Finding struct {
	Key      string   `json:"key"`
	Severity string   `json:"severity"` // high | medium | low | info
	Title    Loc      `json:"title"`
	Detail   Loc      `json:"detail"`
	Users    []string `json:"users,omitempty"`
}

// IdentityOverview is the identity governance summary.
type IdentityOverview struct {
	Totals struct {
		Users         int            `json:"users"`
		Active        int            `json:"active"`
		Disabled      int            `json:"disabled"`
		Locked        int            `json:"locked"`
		NeverLoggedIn int            `json:"never_logged_in"`
		Stale90d      int            `json:"stale_90d"`
		MustChange    int            `json:"must_change"`
		NonCompliant  int            `json:"noncompliant_password"`
		UnknownAge    int            `json:"unknown_password_age"`
		Expired       int            `json:"expired_password"`
		MFA           int            `json:"mfa_enabled"`
		ByRole        map[string]int `json:"by_role"`
		BySource      map[string]int `json:"by_source"`
		Sessions      int            `json:"active_sessions"`
	} `json:"totals"`
	Policy           auth.PasswordPolicy `json:"policy"`
	PolicyConfigured bool                `json:"policy_configured"`
	PolicyChecks     []PolicyCheck       `json:"policy_checks"`
	MFA              MFASummary          `json:"mfa"`
	LDAP             LDAPSummary         `json:"ldap"`
	SoD              SoDSummary          `json:"sod"`
	Findings         []Finding           `json:"findings"`
}

// SoDSummary is the separation of duties summary.
type SoDSummary struct {
	Enforced        bool   `json:"enforced"`
	Verdict         string `json:"verdict"`
	AccessManagers  int    `json:"access_managers"`
	Admins          int    `json:"admins"`
	PersonConflicts int    `json:"person_conflicts"`
}

// LDAPSummary is the LDAP state summary (contains no secret).
type LDAPSummary struct {
	Configured    bool   `json:"configured"`
	Enabled       bool   `json:"enabled"`
	Host          string `json:"host"`
	Transport     string `json:"transport"` // ldaps | starttls | cleartext
	Mappings      int    `json:"mappings"`
	UserMappings  int    `json:"user_mappings"` // number of per-user (no group) role mappings
	AutoProvision bool   `json:"auto_provision"`
	// When LDAP is enabled only the local admin/access_manager sign in with a password: the number of usable emergency accounts and
	// (if LDAP is enabled) the names of the accounts whose local login is closed.
	BreakGlass     int        `json:"break_glass_accounts"`
	BlockedLocal   []string   `json:"blocked_local_accounts"`
	DirectoryUsers int        `json:"directory_users"`
	LastTestAt     *time.Time `json:"last_test_at"`
	LastTestOK     *bool      `json:"last_test_ok"`
	LastTestBy     string     `json:"last_test_by"`
	InsecureVerify bool       `json:"insecure_skip_verify"`
}

type ldapTestRecord struct {
	At time.Time `json:"at"`
	OK bool      `json:"ok"`
	By string    `json:"by"`
}

func ldapHost(url string) string {
	u := strings.TrimPrefix(strings.TrimPrefix(url, "ldaps://"), "ldap://")
	if i := strings.IndexAny(u, "/?"); i >= 0 {
		u = u[:i]
	}
	return u
}

// LDAPStatus produces the LDAP state summary.
func (s *IdentityService) LDAPStatus() LDAPSummary {
	c := s.store.LDAPConfig()
	sum := LDAPSummary{Configured: s.store.LDAPConfigured() && c.URL != "", Enabled: c.Enabled, Host: ldapHost(c.URL), Mappings: len(c.GroupMappings), UserMappings: len(c.UserMappings),
		AutoProvision: c.AutoProvision, InsecureVerify: c.InsecureSkipVerify, BreakGlass: s.store.CountBreakGlass(), BlockedLocal: s.store.LocalAccountsBlockedByLDAP()}
	sum.Transport = c.Transport() // ldaps | starttls | cleartext (the scheme is case-insensitive)
	for _, u := range s.store.ListUsers() {
		if u.AuthSource == "ldap" {
			sum.DirectoryUsers++
		}
	}
	var rec ldapTestRecord
	if s.store.LoadSetting("ldap_last_test", &rec) {
		t := rec.At
		ok := rec.OK
		sum.LastTestAt, sum.LastTestOK, sum.LastTestBy = &t, &ok, rec.By
	}
	return sum
}

// Overview summarises the account, policy, LDAP and separation of duties state; produces the findings.
func (s *IdentityService) Overview(ctx context.Context) IdentityOverview {
	pol, now := s.store.Policy(), time.Now()
	sod := s.store.SoD()
	var o IdentityOverview
	o.Policy, o.PolicyConfigured, o.PolicyChecks = pol, s.store.PolicyConfigured(), PolicyChecks(pol)
	o.Totals.ByRole, o.Totals.BySource = map[string]int{}, map[string]int{}
	users := s.store.ListUsers()
	if enrolled := s.store.MFAEnabledSet(); enrolled != nil { // MFA enrolment state from the source
		for _, u := range users {
			u.MFAEnabled = enrolled[u.ID]
		}
	}
	o.MFA = s.MFASummary(users)
	o.Totals.Users = len(users)
	var stale, noncompliant, unknownAge, expired, locked, neverLogged []string
	for _, u := range users {
		o.Totals.ByRole[string(u.Role)]++
		o.Totals.BySource[u.AuthSource]++
		if u.MFAEnabled {
			o.Totals.MFA++
		}
		if u.Disabled {
			o.Totals.Disabled++
			continue
		}
		o.Totals.Active++
		if u.IsLocked(now) {
			o.Totals.Locked++
			locked = append(locked, u.Username)
		}
		if u.MustChangePassword {
			o.Totals.MustChange++
		}
		if u.LastLoginAt.IsZero() {
			o.Totals.NeverLoggedIn++
			neverLogged = append(neverLogged, u.Username)
		} else if now.Sub(u.LastLoginAt) > 90*24*time.Hour {
			o.Totals.Stale90d++
			stale = append(stale, u.Username)
		}
		if u.AuthSource == "local" {
			if u.PasswordPolicyOK != nil && !*u.PasswordPolicyOK {
				o.Totals.NonCompliant++
				noncompliant = append(noncompliant, u.Username)
			}
			if u.PasswordChangedAt.IsZero() {
				o.Totals.UnknownAge++
				unknownAge = append(unknownAge, u.Username)
			} else if pol.MaxAgeDays > 0 && now.Sub(u.PasswordChangedAt) > time.Duration(pol.MaxAgeDays)*24*time.Hour {
				o.Totals.Expired++
				expired = append(expired, u.Username)
			}
		}
	}
	o.Totals.Sessions = len(s.store.ListSessions())
	o.LDAP = s.LDAPStatus()
	o.SoD = SoDSummary{Enforced: sod.Enforce, AccessManagers: s.store.CountActive(auth.RoleAccessManager), Admins: s.store.CountActive(auth.RoleAdmin),
		PersonConflicts: len(s.Conflicts(sod, "", nil))}
	switch {
	case o.SoD.PersonConflicts > 0 || (sod.Enforce && o.SoD.AccessManagers == 0):
		o.SoD.Verdict = "non_compliant"
	case !sod.Enforce || o.SoD.AccessManagers == 0:
		o.SoD.Verdict = "partial"
	default:
		o.SoD.Verdict = "compliant"
	}

	add := func(f Finding) { o.Findings = append(o.Findings, f) }
	if len(noncompliant) > 0 {
		sev := "medium"
		for _, n := range noncompliant {
			if u, ok := s.store.GetUser(n); ok && u.Role == auth.RoleAdmin {
				sev = "high"
			}
		}
		add(Finding{Key: "noncompliant_passwords", Severity: sev, Users: noncompliant,
			Title:  L("Parolası güncel politikaya uymayan hesaplar var", "Accounts with passwords that do not meet the current policy"),
			Detail: L("Son girişte parola, politikayı (uzunluk/çeşitlilik/yaygın parola/kullanıcı adı) karşılamıyordu. 'Girişte zorla değiştir' ayarı açılırsa bir sonraki girişte değiştirmeleri zorunlu olur.", "At last login the password did not meet the policy (length/classes/common/username). Enable 'force change at login' to require a change at next login.")})
	}
	if len(expired) > 0 {
		add(Finding{Key: "expired_passwords", Severity: "medium", Users: expired,
			Title:  L("Süresi dolmuş parolalar", "Expired passwords"),
			Detail: L("Parola yaşı azami süreyi aştı; bir sonraki girişte değiştirmek zorunda kalacaklar.", "Password age exceeds the maximum; users must change it at next login.")})
	}
	if len(unknownAge) > 0 {
		add(Finding{Key: "unknown_password_age", Severity: "low", Users: unknownAge,
			Title:  L("Parola yaşı bilinmeyen eski hesaplar", "Legacy accounts with unknown password age"),
			Detail: L("Bu hesaplar parola yönetişimi öncesinden kalma; parola yaşı kaydı yok. İlk parola değişikliğinden sonra süre takibi başlar.", "These accounts predate password governance and have no password-age record. Tracking starts after the first change.")})
	}
	if len(stale) > 0 {
		add(Finding{Key: "stale_accounts", Severity: "medium", Users: stale,
			Title:  L("90 gündür giriş yapmayan etkin hesaplar", "Active accounts without login for 90+ days"),
			Detail: L("Kullanılmayan etkin hesaplar saldırı yüzeyidir; devre dışı bırakmayı düşünün.", "Unused active accounts are attack surface; consider disabling them.")})
	}
	if len(locked) > 0 {
		add(Finding{Key: "locked_accounts", Severity: "info", Users: locked,
			Title:  L("Şu anda kilitli hesaplar", "Currently locked accounts"),
			Detail: L("Tekrarlanan başarısız girişler nedeniyle kilitlendi; süre dolunca otomatik açılır ya da hesap yöneticisi açabilir.", "Locked after repeated failed attempts; unlock automatically after the lockout period or by an access manager.")})
	}
	if o.SoD.AccessManagers == 0 {
		add(Finding{Key: "no_access_manager", Severity: "medium",
			Title:  L("Ayrı bir hesap yöneticisi hesabı yok", "No dedicated access manager account"),
			Detail: L("Hesap yönetimi ile sistem yönetimi aynı kişilerde; görev ayrılığı sağlanamıyor. En az bir hesap yöneticisi hesabı oluşturup görev ayrılığını zorunlu kılın.", "Account management and system administration are not separated. Create an access manager account and enforce segregation of duties.")})
	}
	if !sod.Enforce {
		add(Finding{Key: "sod_not_enforced", Severity: "medium",
			Title:  L("Görev ayrılığı zorunlu kılınmamış", "Segregation of duties is not enforced"),
			Detail: L("Yönetici hesap oluşturabilir/rol atayabilir. Görev ayrılığını açtığınızda bu yetkiler yalnızca hesap yöneticisi rolüne kalır.", "Administrators can create accounts and assign roles. Enabling enforcement reserves these to the access manager role.")})
	}
	if c := s.store.LDAPConfig(); c.Enabled && c.Cleartext() {
		add(Finding{Key: "ldap_cleartext", Severity: "medium",
			Title: L("LDAP bağlantısı şifresiz", "LDAP connection is not encrypted"),
			Detail: L("Kullanıcı parolaları ağda açık gider; ldaps:// (636) ya da ldap:// + StartTLS kullanın ve dizin sunucusu sertifikasını imzalayan CA'yı ekleyin.",
				"User passwords travel in cleartext; use ldaps:// (636) or ldap:// + StartTLS and add the CA that signed the directory server certificate.")})
	}
	if c := s.store.LDAPConfig(); c.Enabled && c.InsecureSkipVerify && !c.Cleartext() {
		add(Finding{Key: "ldap_no_verify", Severity: "medium",
			Title:  L("LDAP sunucu sertifikası doğrulanmıyor", "LDAP server certificate is not verified"),
			Detail: L("insecure_skip_verify etkin: ortadaki adam saldırısına açıktır.", "insecure_skip_verify is on: exposed to man-in-the-middle attacks.")})
	}
	if !o.LDAP.Enabled {
		add(Finding{Key: "ldap_disabled", Severity: "info",
			Title:  L("Kurumsal dizin (LDAP/AD) kimlik doğrulaması devre dışı", "Directory (LDAP/AD) authentication is disabled"),
			Detail: L("Tüm hesaplar yerel. Kurumsal dizine bağlanarak merkezî kimlik yönetimi sağlayabilirsiniz.", "All accounts are local. Connect a directory for centralized identity management.")})
	}
	// Two-step verification (EE-15): built-in TOTP + recovery codes; SSO accounts are verified at the identity provider (exempt).
	privWithout := o.MFA.Privileged - o.MFA.PrivilegedEnroled
	switch {
	case !o.MFA.Policy.Enabled:
		add(Finding{Key: "mfa_disabled", Severity: "medium",
			Title:  L("İki adımlı doğrulama (MFA) yönetici tarafından kapatılmış", "Two-step verification (MFA) is turned off by an administrator"),
			Detail: L("Hesaplar yalnızca parolayla giriyor. Kimlik ve Erişim → MFA sekmesinden açın; yöneticiler için zorunlu kılmanız önerilir (PCI DSS 8.4.2).", "Accounts sign in with a password only. Turn it on under Identity & Access → MFA and require it for administrators (PCI DSS 8.4.2).")})
	case privWithout > 0 && o.MFA.Policy.Required == auth.MFARequiredNone:
		var names []string
		for _, p := range o.MFA.Pending {
			if p.Role == auth.RoleAdmin || p.Role == auth.RoleAccessManager {
				names = append(names, p.Username)
			}
		}
		add(Finding{Key: "privileged_without_mfa", Severity: "medium", Users: names,
			Title:  L("Yönetici hesaplarında iki adımlı doğrulama (MFA) yok", "Administrator accounts without two-step verification (MFA)"),
			Detail: L("Yönetici erişimi için MFA önerilir (PCI DSS 8.4.2). Kimlik ve Erişim → MFA sekmesinden 'Yöneticiler için zorunlu' seçin; hesaplar bir sonraki girişte kaydolur.", "MFA is recommended for administrative access (PCI DSS 8.4.2). Choose 'Required for administrators' under Identity & Access → MFA; accounts enrol at their next sign-in.")})
	case o.MFA.PendingTotal > 0 && o.MFA.Policy.Required != auth.MFARequiredNone:
		add(Finding{Key: "mfa_enrollment_pending", Severity: "info",
			Title:  L("MFA zorunlu; kaydolmamış hesaplar var", "MFA is required; some accounts have not enrolled yet"),
			Detail: L("Bu hesaplar bir sonraki istekte iki adımlı doğrulamayı kurmaya yönlendirilir.", "These accounts are sent to set up two-step verification on their next request.")})
	}
	sort.SliceStable(o.Findings, func(i, j int) bool { return sevRank(o.Findings[i].Severity) > sevRank(o.Findings[j].Severity) })
	return o
}

func sevRank(s string) int {
	switch s {
	case "high":
		return 3
	case "medium":
		return 2
	case "low":
		return 1
	}
	return 0
}

// ---- role matrix (evidence): the real application decision and the real handler check ----

type probeKey struct{}

func probing(r *http.Request) bool { return r.Context().Value(probeKey{}) != nil }

type rbacArea struct {
	Key    string `json:"key"`
	Title  Loc    `json:"title"`
	Method string `json:"method"`
	Path   string `json:"path"`
	Probe  bool   `json:"-"` // true: the handler layer is also really probed
}

var rbacAreas = []rbacArea{
	{"accounts_write", L("Hesap ve rol yönetimi (oluştur, rol ata, parola sıfırla, oturum kapat)", "Account & role management (create, assign roles, reset passwords, end sessions)"), "POST", "/api/v1/assurance/users", true},
	{"accounts_read", L("Hesap listesini görüntüleme", "View account list"), "GET", "/api/v1/assurance/users", true},
	{"identity_policy_write", L("Parola politikasını değiştirme", "Change the password policy"), "PUT", "/api/v1/assurance/identity/password-policy", true},
	{"identity_source_write", L("LDAP ve SSO (kimlik kaynağı) ayarlarını değiştirme — görev ayrılığı zorunluyken yönetici, yönetici/hesap yöneticisi rolü veren eşlemeyi ve sağlayıcı kimliğini değiştiremez",
		"Change LDAP and SSO (identity source) settings — while segregation of duties is enforced an administrator cannot change mappings that grant the Administrator or Access manager role, or the provider identity"), "PUT", "/api/v1/assurance/identity/ldap", true},
	{"sod_policy_write", L("Görev ayrılığı politikasını değiştirme", "Change segregation-of-duties policy"), "PUT", "/api/v1/assurance/identity/sod-policy", true},
	{"mfa_policy_write", L("İki adımlı doğrulama (MFA) politikasını değiştirme (etkin/devre dışı, yöneticiler/herkes için zorunlu)", "Change the two-step verification (MFA) policy (on/off, required for administrators / everyone)"), "PUT", "/api/v1/assurance/identity/mfa-policy", true},
	{"mfa_reset", L("Başka bir hesabın iki adımlı doğrulamasını sıfırlama (cihaz/kurtarma kodu kaybı)", "Reset another account's two-step verification (lost device / recovery codes)"), "POST", "/api/v1/assurance/users/probe/reset-mfa", true},
	{"mfa_self_service", L("Kendi iki adımlı doğrulamasını yönetme (kayıt, kapatma, kurtarma kodları)", "Manage your own two-step verification (enrol, turn off, recovery codes)"), "POST", "/api/v1/auth/mfa/enroll/begin", false},
	{"notification_config", L("Bildirim kanalı (SMTP/syslog) yapılandırma", "Configure notification channels (SMTP/syslog)"), "PUT", "/api/v1/assurance/notifications/channels/probe", true},
	{"alert_rules_write", L("Alarm kuralı değiştirme", "Change alert rules"), "PUT", "/api/v1/assurance/alert-rules/probe", true},
	{"alert_actions", L("Alarm onaylama / çözme", "Acknowledge / resolve alerts"), "POST", "/api/v1/assurance/alerts/0/ack", true},
	{"sensitive_catalog_write", L("Hassas veri etiketlerini değiştirme", "Change sensitive-data labels"), "PUT", "/api/v1/assurance/sensitive/catalog", true},
	{"audit_read", L("Denetim kayıtlarını okuma", "Read self-audit trail"), "GET", "/api/v1/assurance/audit/events", true},
	{"audit_export", L("Denetim kayıtlarını dışa aktarma", "Export self-audit trail"), "GET", "/api/v1/assurance/audit/export", true},
	{"data_query", L("Veritabanı etkinlik verisini sorgulama (dashboard/rapor)", "Query database activity (dashboards / reports)"), "GET", "/api/v1/analytics/dash", false},
	{"reports_export", L("Rapor dışa aktarma", "Export reports"), "POST", "/api/v1/system/reports/export", false},
	{"license_wipe", L("Lisans yükleme ve Guardium geri alma işlemleri", "License upload and Guardium rollback operations"), "POST", "/api/v1/license", false},
	{"integration_config_write", L("Guardium ve akış kaynağı entegrasyonlarını değiştirme (Guardium bağlantısı, SNMP/SMTP, Event Hub, Kinesis, Filebeat, arşiv kaynakları)", "Change Guardium and stream-source integrations (Guardium connection, SNMP/SMTP, Event Hub, Kinesis, Filebeat, archive sources)"), "POST", "/api/v1/guardium/settings", false},
	{"pipeline_config_write", L("Boru hattı kurallarını değiştirme (alım politikaları, sistem kuralları, yeniden işleme)", "Change pipeline rules (ingest policies, system rules, reprocessing)"), "POST", "/api/v1/system/policies", false},
	{"system_settings_write", L("Genel ayarları ve izlenen veritabanı envanterini değiştirme (saat dilimi, varlıklar)", "Change general settings and the monitored-database inventory (time zone, assets)"), "POST", "/api/v1/system/time-zone", false},
	{"guardium_policy_edit", L("Guardium politika kurallarını ve gruplarını düzenleme, eşitleme", "Edit and synchronise Guardium policy rules and groups"), "POST", "/api/v1/guardium/policies/rules/create", false},
	{"guardium_policy_reinstall", L("Guardium politikasını yeniden kurma (yönetici ya da 'policies:reinstall' izni)", "Reinstall a Guardium policy (administrator or the 'policies:reinstall' permission)"), "POST", "/api/v1/guardium/policies/reinstall", false},
	{"report_templates_write", L("Ortak rapor şablonlarını kaydetme / silme (filtre ve sütun tanımları)", "Save / delete shared report templates (filter and column definitions)"), "POST", "/api/v1/system/reports", false},
	{"report_run", L("Rapor çalıştırma", "Run reports"), "POST", "/api/v1/system/reports/execute", false},
	{"guardium_ignore_apply", L("Guardium ignore önerisini uygulama / geri alma (politikaya yazar ve yeniden basar)", "Apply / revert a Guardium ignore proposal (writes to the policy and reinstalls it)"), "POST", "/api/v1/guardium/ignore/proposals/probe/apply", true},
}

// RBACCell is a role x area cell.
type RBACCell struct {
	Allowed bool `json:"allowed"`
	// Reason is the reason for the denial (API text, unchanged for old clients); empty in an allowed cell.
	Reason string `json:"reason,omitempty"`
	// ReasonLoc is the bilingual form of the same reason shown in the UI.
	ReasonLoc *Loc `json:"reason_loc,omitempty"`
}

// RBACMatrix are the role x area decisions.
type RBACMatrix struct {
	Roles []string                       `json:"roles"`
	Areas []rbacArea                     `json:"areas"`
	Cells map[string]map[string]RBACCell `json:"cells"`
	// Source explains how the matrix was produced (evidence for the auditor).
	Source Loc `json:"source"`
}

// Matrix evaluates every area for each role with the real middleware decision (auth.Decide) and the real handler probe.
func (a *Assurance) Matrix(sod auth.SoDPolicy) RBACMatrix {
	roles := []auth.Role{auth.RoleAdmin, auth.RoleAccessManager, auth.RoleAnalyst, auth.RoleDBA, auth.RoleAuditor}
	m := RBACMatrix{Areas: rbacAreas, Cells: map[string]map[string]RBACCell{}, Source: L(
		"Bu matris statik bir belge değildir: her hücre, canlı sistemin yetki kararını (ara katman) ve ilgili uç işleyicisinin gerçek rol denetimini çalıştırarak üretilir.",
		"This matrix is not a static document: every cell is produced by running the live authorization decision (middleware) and the endpoint handler's real role check.")}
	for _, r := range roles {
		m.Roles = append(m.Roles, string(r))
		m.Cells[string(r)] = map[string]RBACCell{}
		perms := []string{}
		if r == auth.RoleAnalyst || r == auth.RoleDBA {
			perms = nil // a base role without a privilege grant
		}
		for _, area := range rbacAreas {
			d := auth.Decide(r, perms, area.Method, area.Path, sod)
			cell := RBACCell{Allowed: d.Allowed}
			if !d.Allowed {
				cell.Reason, cell.ReasonLoc = d.Message, &Loc{TR: d.MessageTR, EN: d.MessageEN}
			}
			if d.Allowed && area.Probe && a.mux != nil {
				req := httptest.NewRequest(area.Method, area.Path, nil)
				ctx := context.WithValue(req.Context(), probeKey{}, true)
				ctx = auth.ContextWithUser(ctx, &auth.User{ID: "probe", Username: "rbac-probe", Role: r})
				rec := httptest.NewRecorder()
				a.mux.ServeHTTP(rec, req.WithContext(ctx))
				if rec.Code != http.StatusNoContent {
					cell.Allowed = false
					if rec.Code == http.StatusForbidden {
						cell.Reason, cell.ReasonLoc = "handler: yetki yok / no permission", &Loc{TR: "uç işleyicisi: yetki yok", EN: "endpoint handler: no permission"}
					} else {
						st := http.StatusText(rec.Code)
						cell.Reason, cell.ReasonLoc = "handler: "+st, &Loc{TR: "uç işleyicisi: " + st, EN: "endpoint handler: " + st}
					}
				}
			}
			m.Cells[string(r)][area.Key] = cell
		}
	}
	return m
}

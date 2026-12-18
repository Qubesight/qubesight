// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/ldaptest"
)

// The user mapping comes before the group and the default role; it is case-insensitive; the conflict rule is not applied.
func TestUserMappingTakesPrecedenceOverGroupsAndDefault(t *testing.T) {
	c := DefaultLDAPConfig()
	c.GroupMappings = []GroupMapping{{DirectoryGroup: "qs-admins", Role: RoleAdmin}}
	c.DefaultRole = string(RoleAnalyst)
	c.UserMappings = []UserMapping{{Username: "TestUser1", Role: RoleAdmin}, {Username: "testuser2", Role: RoleAccessManager}, {Username: "carol", Role: RoleAuditor}}
	sod := SoDPolicy{Enforce: true}

	cases := []struct {
		user   string
		groups []string
		want   Role
	}{
		{"testuser1", nil, RoleAdmin},                 // no group, admin from the mapping
		{"TESTUSER2", nil, RoleAccessManager},         // case-insensitive
		{"carol", []string{"qs-admins"}, RoleAuditor}, // even if a group gives admin the user mapping comes first
		{"dave", nil, RoleAnalyst},                    // no mapping: the default role
		{"erin", []string{"qs-admins"}, RoleAdmin},    // no mapping: group
	}
	for _, tc := range cases {
		got, conflict := c.ResolveRoleFor(tc.user, tc.groups, sod)
		if got != tc.want || conflict {
			t.Errorf("%s: rol %q çakışma %v, beklenen %q", tc.user, got, conflict, tc.want)
		}
	}
	if p := c.permissionsFor("carol", []string{"qs-admins"}, RoleAuditor); len(p) != 0 {
		t.Fatalf("kullanıcı eşlemesi ek izin vermemeli: %v", p)
	}
}

func TestUserMappingValidation(t *testing.T) {
	base := DefaultLDAPConfig()
	base.URL, base.AllowCleartext, base.BaseDN = "ldap://127.0.0.1:389", true, "dc=x"
	bad := map[string][]UserMapping{
		"boş ad":       {{Username: " ", Role: RoleAdmin}},
		"boşluklu ad":  {{Username: "a b", Role: RoleAdmin}},
		"satır sonu":   {{Username: "a\nb", Role: RoleAdmin}},
		"geçersiz rol": {{Username: "a", Role: "root"}},
		"tekrar":       {{Username: "a", Role: RoleAdmin}, {Username: "A", Role: RoleAnalyst}},
	}
	for name, ms := range bad {
		c := base
		c.UserMappings = ms
		if err := c.Validate(); err == nil {
			t.Errorf("%s kabul edildi", name)
		}
	}
	many := make([]UserMapping, maxUserMappings+1)
	for i := range many {
		many[i] = UserMapping{Username: "u" + strings.Repeat("x", i%7) + string(rune('a'+i%26)) + itoa(i), Role: RoleAnalyst}
	}
	c := base
	c.UserMappings = many
	if err := c.Validate(); err == nil {
		t.Error("üst sınır aşıldı ama kabul edildi")
	}
	c.UserMappings = []UserMapping{{Username: "testuser1", Role: RoleAdmin}, {Username: "testuser2", Role: RoleAccessManager}}
	if err := c.Validate(); err != nil {
		t.Fatalf("geçerli eşleme reddedildi: %v", err)
	}
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b []byte
	for i > 0 {
		b = append([]byte{byte('0' + i%10)}, b...)
		i /= 10
	}
	return string(b)
}

// Separation of duties lock: a new/changed user mapping that gives a privileged role and (while a privileged group mapping exists) a removed mapping.
func TestUserMappingGains(t *testing.T) {
	priv := func(r Role) bool { return r == RoleAdmin || r == RoleAccessManager }
	before := []UserMapping{{Username: "a", Role: RoleAnalyst}, {Username: "b", Role: RoleAdmin}}
	if g := UserMappingGains(before, before, nil, priv); len(g) != 0 {
		t.Fatalf("değişiklik yok ama kazanım: %v", g)
	}
	// a analyst -> admin, c new access_manager: both locked. Keeping b as admin is free.
	after := []UserMapping{{Username: "A", Role: RoleAdmin}, {Username: "b", Role: RoleAdmin}, {Username: "c", Role: RoleAccessManager}}
	g := UserMappingGains(before, after, nil, priv)
	if len(g) != 2 || !strings.Contains(strings.Join(g, "|"), "kullanıcı A: analyst → admin") || !strings.Contains(strings.Join(g, "|"), "kullanıcı c: — → access_manager") {
		t.Fatalf("kazanımlar: %v", g)
	}
	// Lowering a role is free.
	if g := UserMappingGains(before, []UserMapping{{Username: "a", Role: RoleAnalyst}, {Username: "b", Role: RoleAuditor}}, nil, priv); len(g) != 0 {
		t.Fatalf("rol düşürmek kilitlenmemeli: %v", g)
	}
	// Removing a mapping: free if there is no privileged group mapping; if there is, locked because the user could become admin from the group.
	if g := UserMappingGains(before, before[1:], nil, priv); len(g) != 0 {
		t.Fatalf("ayrıcalıklı grup yokken kaldırma kilitlenmemeli: %v", g)
	}
	if g := UserMappingGains(before, before[1:], []GroupMapping{{DirectoryGroup: "qs-admins", Role: RoleAdmin}}, priv); len(g) != 1 {
		t.Fatalf("ayrıcalıklı grup varken kaldırma kilitlenmeli: %v", g)
	}
}

// End to end (fake directory): a user with no group logs in with the mapping and the account is created JIT; when the mapping changes the role changes at the next login;
// when the mapping is removed and there is no group/default role the login is rejected.
func TestStoreLDAPLoginWithUserMappingNoGroups(t *testing.T) {
	srv := ldaptest.Start(t, people(), nil, false)
	s := newLDAPStore(t, srv)
	cfg := s.LDAPConfig()
	cfg.UserMappings = []UserMapping{{Username: "dave", Role: RoleAccessManager}}
	if err := s.SaveLDAPConfig(cfg); err != nil {
		t.Fatal(err)
	}
	sess, err := s.AuthenticateMeta("dave", "Dave#Pass-2026", LoginMeta{IP: "10.3.3.3"})
	if err != nil || sess.Role != RoleAccessManager || sess.AuthMethod != "ldap" {
		t.Fatalf("dave (grupsuz, eşlemeli): %+v %v", sess, err)
	}
	if u, ok := s.GetUser("dave"); !ok || u.AuthSource != "ldap" || u.Role != RoleAccessManager || u.CreatedBy != "ldap-jit" {
		t.Fatalf("JIT hesap: %+v", u)
	}

	cfg = s.LDAPConfig()
	cfg.UserMappings = []UserMapping{{Username: "dave", Role: RoleAuditor}}
	if err := s.SaveLDAPConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if sess, err = s.AuthenticateMeta("dave", "Dave#Pass-2026", LoginMeta{}); err != nil || sess.Role != RoleAuditor {
		t.Fatalf("rol değişikliği sonraki girişte uygulanmalı: %+v %v", sess, err)
	}

	cfg = s.LDAPConfig()
	cfg.UserMappings = nil
	if err := s.SaveLDAPConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AuthenticateMeta("dave", "Dave#Pass-2026", LoginMeta{}); err == nil {
		t.Fatal("eşleme kaldırılınca (grup/varsayılan yok) giriş reddedilmeli")
	}
	// A wrong password does not allow login even if there is a mapping (the directory verifies).
	cfg.UserMappings = []UserMapping{{Username: "dave", Role: RoleAdmin}}
	if err := s.SaveLDAPConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AuthenticateMeta("dave", "yanlis", LoginMeta{}); err == nil {
		t.Fatal("yanlış parola kabul edildi")
	}
	if r := s.LDAPConfig().TestLogin("dave", "Dave#Pass-2026", s.SoD()); !r.OK || !r.UserMapped || r.ResolvedRole != string(RoleAdmin) {
		t.Fatalf("TestLogin: %+v", r)
	}
}

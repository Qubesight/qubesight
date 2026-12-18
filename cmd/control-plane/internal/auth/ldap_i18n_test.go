// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"errors"
	"net"
	"strings"
	"testing"
)

const ldapTRLetters = "çğıöşüÇĞİÖŞÜ"

// The LDAP connection test and settings validation must appear in English in the English UI (2.0.109: on a new installation the test rows and validation
// errors came in Turkish). The Turkish text (Error, Detail) stays as before.
func TestLDAPValidateErrorsAreBilingual(t *testing.T) {
	base := DefaultLDAPConfig()
	base.URL, base.BaseDN = "ldaps://dir.example:636", "dc=example,dc=com"
	cases := []func(*LDAPConfig){
		func(c *LDAPConfig) { c.URL = "" },
		func(c *LDAPConfig) { c.URL = "http://x" },
		func(c *LDAPConfig) { c.URL = "ldap://dir.example:389"; c.StartTLS = false; c.AllowCleartext = false },
		func(c *LDAPConfig) { c.BaseDN = "" },
		func(c *LDAPConfig) { c.UserFilter = "(uid=x)" },
		func(c *LDAPConfig) { c.CACertPEM = "not a pem" },
		func(c *LDAPConfig) { c.GroupMappings = []GroupMapping{{DirectoryGroup: " ", Role: RoleAnalyst}} },
		func(c *LDAPConfig) { c.GroupMappings = []GroupMapping{{DirectoryGroup: "g", Role: "root"}} },
		func(c *LDAPConfig) { c.DefaultRole = string(RoleAdmin) },
		func(c *LDAPConfig) { c.UserMappings = []UserMapping{{Username: "", Role: RoleAnalyst}} },
		func(c *LDAPConfig) { c.UserMappings = []UserMapping{{Username: "a", Role: "root"}} },
		func(c *LDAPConfig) {
			c.UserMappings = []UserMapping{{Username: "a", Role: RoleAnalyst}, {Username: "A", Role: RoleAnalyst}}
		},
	}
	for i, mut := range cases {
		c := base
		mut(&c)
		err := c.Validate()
		if err == nil {
			t.Fatalf("durum %d: hata bekleniyordu", i)
		}
		lt := AsLocText(err)
		if lt.TR != err.Error() || lt.EN == "" || lt.EN == lt.TR || strings.ContainsAny(lt.EN, ldapTRLetters) {
			t.Errorf("durum %d: iki dilli değil: TR %q EN %q", i, lt.TR, lt.EN)
		}
		// The first step ("config") of Test() and TestLogin() carry the same English.
		res := c.Test()
		if len(res.Steps) != 1 || res.Steps[0].Name != "config" || res.Steps[0].Detail != lt.TR || res.Steps[0].DetailEN != lt.EN {
			t.Errorf("durum %d: test adımı %+v", i, res.Steps)
		}
		if lr := c.TestLogin("u", "p", SoDPolicy{}); lr.Error != lt.TR || lr.ErrorEN != lt.EN {
			t.Errorf("durum %d: giriş testi %q / %q", i, lr.Error, lr.ErrorEN)
		}
	}
}

// When the directory cannot be reached and when the service account cannot bind, the step detail carries the English; the error class (ErrLDAPUnavailable) is preserved.
func TestLDAPTestStepsCarryEnglish(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close() // closed port: the connection is refused
	c := DefaultLDAPConfig()
	c.URL, c.BaseDN, c.AllowCleartext, c.TimeoutSeconds = "ldap://"+addr, "dc=example,dc=com", true, 2
	res := c.Test()
	last := res.Steps[len(res.Steps)-1]
	if res.OK || last.Name != "connect" || last.DetailEN == "" || strings.ContainsAny(last.DetailEN, ldapTRLetters) {
		t.Fatalf("bağlantı adımı: %+v", res.Steps)
	}
	if len(res.WarningsEN) != len(res.Warnings) || len(res.WarningsEN) == 0 || strings.ContainsAny(strings.Join(res.WarningsEN, " "), ldapTRLetters) {
		t.Fatalf("uyarılar: %q / %q", res.Warnings, res.WarningsEN)
	}

	e := unavailable(errors.New("boom"), "servis hesabı bağlanamadı: %v", "the service account could not bind: %v", "boom")
	if !errors.Is(e, ErrLDAPUnavailable) || AsLocText(e).EN != "the service account could not bind: boom" || e.Error() != "servis hesabı bağlanamadı: boom" {
		t.Fatalf("servis hesabı hatası: %v / %+v", e, AsLocText(e))
	}
}

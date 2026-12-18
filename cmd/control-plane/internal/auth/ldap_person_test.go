// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"testing"

	"github.com/go-ldap/ldap/v3"
)

func TestLDAPPersonFromEntry(t *testing.T) {
	c := DefaultLDAPConfig()
	e := ldap.NewEntry("cn=Ayse,ou=Users,dc=x,dc=io", map[string][]string{
		"uid": {"ayse"}, "cn": {"Ayse Yilmaz"}, "mail": {" ayse@x.io "}, "department": {"Finance"},
		"manager": {"cn=Mehmet Kaya,ou=Users,dc=x,dc=io"},
	})
	p, mgr := c.personFromEntry(e, "AYSE")
	if p.Username != "ayse" || p.Name != "Ayse Yilmaz" || p.Mail != "ayse@x.io" || p.Department != "Finance" || mgr != "cn=Mehmet Kaya,ou=Users,dc=x,dc=io" {
		t.Fatalf("%+v %q", p, mgr)
	}
	// department fallback attributes + configured attribute names
	c.DisplayNameAttr, c.EmailAttr = "displayName", "userPrincipalName"
	e2 := ldap.NewEntry("cn=Bob", map[string][]string{"cn": {"Bob"}, "userPrincipalName": {"bob@x.io"}, "departmentNumber": {"D-42"}})
	p2, mgr2 := c.personFromEntry(e2, "bob")
	if p2.Name != "Bob" || p2.Mail != "bob@x.io" || p2.Department != "D-42" || mgr2 != "" {
		t.Fatalf("%+v %q", p2, mgr2)
	}
	if got := cnOf("cn=Mehmet Kaya,ou=Users,dc=x,dc=io"); got != "Mehmet Kaya" {
		t.Fatalf("cnOf=%q", got)
	}
}

func TestLDAPLookupPersonRejectsBadInputWithoutDialing(t *testing.T) {
	c := DefaultLDAPConfig()
	for _, u := range []string{"", "   ", string(make([]byte, 300))} {
		if _, err := c.LookupPerson(u); err == nil {
			t.Errorf("accepted %q", u)
		}
	}
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package ldaplookup

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/auth"
)

// Runs against a real OpenLDAP; skipped if QS_TEST_LDAP_URL is not set (environment variables: URL, BIND_DN, BIND_PW, BASE_DN).
// Setup: docs/testing/2.0.121/fix121-ldap.md ("Live LDAP test").
func liveCfg(t *testing.T) auth.LDAPConfig {
	t.Helper()
	url := os.Getenv("QS_TEST_LDAP_URL")
	if url == "" {
		t.Skip("QS_TEST_LDAP_URL not set")
	}
	c := auth.DefaultLDAPConfig()
	c.Enabled, c.URL, c.AllowCleartext = true, url, true
	c.BindDN, c.BindPassword, c.BaseDN = os.Getenv("QS_TEST_LDAP_BIND_DN"), os.Getenv("QS_TEST_LDAP_BIND_PW"), os.Getenv("QS_TEST_LDAP_BASE_DN")
	c.TimeoutSeconds = 4
	return c
}

func TestLiveLookupPerson(t *testing.T) {
	c := liveCfg(t)
	p, err := c.LookupPerson("u1042")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("u1042 -> %+v", *p)
	if p.Mail != "u1042@example.test" || p.Name != "Ugur Employee" || p.Department != "Finance" || p.ManagerName != "Bora Boss" || p.ManagerMail != "bora.boss@example.test" {
		t.Fatalf("unexpected person (manager DN read?): %+v", *p)
	}
	if _, err := c.LookupPerson("U1042"); err != nil { // case-insensitive
		t.Fatalf("case-insensitive: %v", err)
	}
	if p, err := c.LookupPerson("nomail1"); err != nil || p.Mail != "" {
		t.Fatalf("no mail: %+v %v", p, err)
	}
	if _, err := c.LookupPerson("ghost"); !errors.Is(err, auth.ErrLDAPNotFound) || !errors.Is(err, auth.ErrLDAPInvalid) {
		t.Fatalf("not found: %v", err)
	}
	if _, err := c.LookupPerson("dupe1"); !errors.Is(err, auth.ErrLDAPAmbiguous) {
		t.Fatalf("ambiguous: %v", err)
	}
	// filter injection: a value such as ")(uid=*" matches nothing and returns no error
	if _, err := c.LookupPerson(")(uid=*"); !errors.Is(err, auth.ErrLDAPNotFound) {
		t.Fatalf("injection must be escaped: %v", err)
	}
	// unreachable server
	bad := c
	bad.URL = "ldap://127.0.0.1:1"
	if _, err := bad.LookupPerson("u1042"); !errors.Is(err, auth.ErrLDAPUnavailable) {
		t.Fatalf("unreachable: %v", err)
	}
	// wrong password: unreachable class, the password is not in the message
	wrong := c
	wrong.BindPassword = "definitely-wrong"
	if _, err := wrong.LookupPerson("u1042"); !errors.Is(err, auth.ErrLDAPUnavailable) {
		t.Fatalf("wrong bind: %v", err)
	} else if msg := err.Error(); strings.Contains(msg, "definitely-wrong") || strings.Contains(msg, c.BindPassword) {
		t.Fatalf("error leaks the password: %q", msg)
	}
}

func TestLiveLookerDomainAndOSUser(t *testing.T) {
	c := liveCfg(t)
	k := &Looker{L: c, Cache: NewCache(), Fingerprint: "live"}
	b := k.LookupMany(context.Background(), []string{"corp/johndoe", `CORP\JOHNDOE`, "johndoe@example.com", "'U1042'", "ghost", "dupe1", "nomail1", "APPDB"})
	want := []string{"", "", "", "", ReasonNotFound, ReasonAmbiguous, ReasonNoMail, ReasonNotFound}
	for i, w := range want {
		if b.Outcomes[i].Reason != w {
			t.Errorf("%q: reason %q want %q", b.Outcomes[i].Account, b.Outcomes[i].Reason, w)
		}
	}
	if o := b.Outcomes[0]; !o.Found() || o.Person.Mail != "johndoe@example.test" || o.Lookup != "johndoe" {
		t.Fatalf("domain form: %+v", o)
	}
	// the DB user is unknown, the OS user u1042 is found
	b = k.LookupMany(context.Background(), []string{"APPDB", "u1042"})
	if b.Outcomes[0].Found() || !b.Outcomes[1].Found() || b.Outcomes[1].Person.ManagerMail != "bora.boss@example.test" {
		t.Fatalf("%+v", b.Outcomes)
	}
	// second call comes from the cache
	if b2 := k.LookupMany(context.Background(), []string{"u1042"}); !b2.Outcomes[0].Cached || b2.Looked != 0 {
		t.Fatalf("cache: %+v", b2)
	}
}

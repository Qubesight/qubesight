// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/directory"
	"github.com/qubesight/control-plane/internal/ldaplookup"
)

type dirFake map[string]auth.LDAPPerson

func (d dirFake) LookupPerson(u string) (*auth.LDAPPerson, error) {
	switch {
	case strings.HasPrefix(u, "down"):
		return nil, auth.ErrLDAPUnavailable
	case strings.HasPrefix(u, "amb"):
		return nil, auth.ErrLDAPAmbiguous
	}
	if p, ok := d[strings.ToLower(u)]; ok {
		return &p, nil
	}
	return nil, auth.ErrLDAPNotFound
}

func TestBulkPreviewTable(t *testing.T) {
	k := &ldaplookup.Looker{L: dirFake{
		"johndoe": {Name: "A G", Mail: "ag@example.test", Department: "Fin", ManagerName: "Boss", ManagerMail: "boss@example.test"},
		"nomail":  {Name: "N"},
	}, Limits: ldaplookup.Limits{Cap: 7}}
	accounts := []string{"corp/johndoe", "JOHNDOE", "ghost", "nomail", "amb1", "down1", "mapped1", "x1", "x2", "  "}
	r := buildLDAPBulk(context.Background(), k, accounts, map[string]bool{"mapped1": true})
	by := map[string]ldapBulkItem{}
	for _, it := range r.Items {
		by[strings.ToLower(it.Account)] = it
	}
	if len(r.Items) != 9 { // empty skipped, JOHNDOE a separate account (corp/johndoe a different string)
		t.Fatalf("items %d: %+v", len(r.Items), r.Items)
	}
	if a := by["corp/johndoe"]; !a.Found || a.Mail != "ag@example.test" || a.ManagerMail != "boss@example.test" || a.Department != "Fin" || a.Lookup != "johndoe" {
		t.Fatalf("%+v", a)
	}
	for acc, want := range map[string]string{"ghost": "ldap_not_found", "nomail": "ldap_no_mail", "amb1": "ldap_ambiguous", "down1": "ldap_unreachable", "mapped1": "already_mapped"} {
		if it := by[acc]; it.Found || it.Reason != want {
			t.Errorf("%s: %+v want %s", acc, it, want)
		}
	}
	// upper limit: 4 of the accounts to be searched are asked, the rest is ldap_cap
	if r.Capped == 0 || r.Cap != 7 {
		t.Fatalf("cap not reported: %+v", r)
	}
	capped := 0
	for _, it := range r.Items {
		if it.Reason == "ldap_cap" {
			capped++
		}
	}
	if capped != r.Capped {
		t.Fatalf("capped rows %d vs %d", capped, r.Capped)
	}
}

func TestDecideRefresh(t *testing.T) {
	cur := directory.Account{ID: 7, DBUser: "u1042", Name: "Old Name", Mail: "old@example.test", Department: "Fin", ManagerName: "Old Boss", ManagerMail: "oldboss@example.test", Kind: "person", Source: "ldap", Note: "n"}
	found := func(p auth.LDAPPerson) ldaplookup.Outcome { return ldaplookup.Outcome{Person: &p} }
	// the mail changed, the manager could not be read (empty): the old manager stays
	d, ok := decideRefresh(cur, found(auth.LDAPPerson{Name: "Old Name", Mail: "new@example.test", Department: "Fin"}))
	if !ok || d.State != "ok" || d.Updated.Mail != "new@example.test" || d.Updated.ManagerMail != "oldboss@example.test" || len(d.Changed) != 1 || d.Changed[0] != "mail" || d.Updated.Note != "n" {
		t.Fatalf("%+v", d)
	}
	// nothing changed
	if d, _ = decideRefresh(cur, found(auth.LDAPPerson{Name: "Old Name", Mail: "old@example.test"})); d.State != "ok" || len(d.Changed) != 0 {
		t.Fatalf("%+v", d)
	}
	// the person left: marked, the content does not change
	for reason, state := range map[string]string{ldaplookup.ReasonNotFound: "not_found", ldaplookup.ReasonNoMail: "no_mail", ldaplookup.ReasonAmbiguous: "ambiguous"} {
		d, ok = decideRefresh(cur, ldaplookup.Outcome{Reason: reason})
		if !ok || d.State != state || d.Updated.Mail != "" || len(d.Changed) != 0 {
			t.Errorf("%s: %+v", reason, d)
		}
	}
	// the directory could not be reached: no decision (the state does not change)
	for _, reason := range []string{ldaplookup.ReasonUnreachable, ldaplookup.ReasonBudget, ldaplookup.ReasonCap} {
		if _, ok = decideRefresh(cur, ldaplookup.Outcome{Reason: reason}); ok {
			t.Errorf("%s must not decide", reason)
		}
	}
}

// If "Suggest from LDAP" cannot reach the directory the raw Go dial text (host, port) does not go to the user; a clean bilingual sentence is returned.
func TestLDAPSuggestUnreachableAnswersCleanSentence(t *testing.T) {
	raw := errors.New("dial tcp 10.1.2.3:636: connect: connection refused")
	for _, err := range []error{raw, auth.ErrLDAPUnavailable, errors.Join(auth.ErrLDAPUnavailable, raw)} {
		rec := httptest.NewRecorder()
		writeLDAPSuggest(rec, nil, err)
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("status %d", rec.Code)
		}
		body := rec.Body.String()
		for _, bad := range []string{"10.1.2.3", "636", "dial", "tcp", "refused", "ldap:"} {
			if strings.Contains(body, bad) {
				t.Fatalf("raw text %q leaked: %s", bad, body)
			}
		}
		if !strings.Contains(body, "Dizine") || !strings.Contains(body, "could not be reached") {
			t.Fatalf("not bilingual: %s", body)
		}
	}
	rec := httptest.NewRecorder()
	writeLDAPSuggest(rec, nil, auth.ErrLDAPNotFound)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("not found: %d", rec.Code)
	}
}

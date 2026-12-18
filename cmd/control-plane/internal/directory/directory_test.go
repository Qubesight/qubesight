// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package directory

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/identnorm"
)

func p(name, mail, kind string) Person {
	return Person{Name: name, Mail: mail, Kind: kind, Source: SourceManual}
}

func TestResolvePrecedence(t *testing.T) {
	rules := []Rule{
		{ID: 1, DBUser: "scott", Person: p("User Level", "u@x.io", KindPerson)},
		{ID: 2, DBUser: "scott", Server: "db1", Person: p("Server Level", "s@x.io", KindPerson)},
		{ID: 3, DBUser: "SCOTT", Server: "db1", ClientIP: "10.0.0.5", Person: p("IP Level", "i@x.io", KindPerson)},
	}
	cases := []struct {
		q    Query
		want string
	}{
		{Query{DBUser: "scott", Server: "db1", ClientIP: "10.0.0.5"}, "IP Level"},
		{Query{DBUser: "Scott", Server: "DB1", ClientIP: "10.0.0.9"}, "Server Level"},
		{Query{DBUser: "scott", Server: "db2", ClientIP: "10.0.0.5"}, "User Level"}, // the IP rule is also bound to a server, does not match
		{Query{DBUser: "scott"}, "User Level"},
	}
	for _, c := range cases {
		r := ResolveFrom(rules, c.q)
		if !r.Found || r.Name != c.want {
			t.Errorf("%+v -> %+v, want %s", c.q, r, c.want)
		}
	}
}

func TestResolveReasons(t *testing.T) {
	rules := []Rule{
		{ID: 1, DBUser: "svc_app", Person: p("Payments team", "", KindService)},
		{ID: 2, DBUser: "SYS", Person: p("DBA pool", "", KindShared)},
		{ID: 3, DBUser: "SYS", ClientIP: "10.1.1.1", Person: p("Ayse", "ayse@x.io", KindShared)},
		{ID: 4, DBUser: "nomail", Person: p("No Mail", "", KindPerson)},
	}
	check := func(q Query, found bool, reason string) {
		t.Helper()
		r := ResolveFrom(rules, q)
		if r.Found != found || r.Reason != reason {
			t.Errorf("%+v -> found=%v reason=%q, want %v %q", q, r.Found, r.Reason, found, reason)
		}
	}
	check(Query{DBUser: "svc_app"}, false, ReasonService)
	check(Query{DBUser: "sys"}, false, ReasonSharedNeedsIP)
	check(Query{DBUser: "sys", ClientIP: "10.9.9.9"}, false, ReasonSharedNeedsIP)
	check(Query{DBUser: "sys", ClientIP: "10.1.1.1"}, true, "")
	check(Query{DBUser: "nomail"}, false, ReasonNoMail)
	check(Query{DBUser: "ghost"}, false, ReasonUnmapped)
	check(Query{}, false, ReasonUnmapped)
	if r := ResolveFrom(rules, Query{DBUser: "svc_app"}); r.Name != "Payments team" || r.Kind != KindService {
		t.Errorf("service person not returned: %+v", r.Person)
	}
}

func TestResolveManyOrderAndEmpty(t *testing.T) {
	rules := []Rule{{ID: 1, DBUser: "a", Person: p("A", "a@x.io", KindPerson)}, {ID: 2, DBUser: "b", Person: p("B", "b@x.io", KindPerson)}}
	rs := ResolveManyFrom(rules, []Query{{DBUser: "b"}, {DBUser: "zz"}, {DBUser: "A"}})
	if len(rs) != 3 || rs[0].Name != "B" || rs[1].Reason != ReasonUnmapped || rs[2].Name != "A" || rs[0].Query.DBUser != "b" {
		t.Fatalf("%+v", rs)
	}
	s := &Store{}
	if out, err := s.ResolveMany(context.Background(), nil); err != nil || len(out) != 0 {
		t.Fatalf("empty: %v %v", out, err)
	}
	if _, _, err := s.Resolve(context.Background(), Query{DBUser: "a"}); !errors.Is(err, ErrNoDB) {
		t.Fatalf("want ErrNoDB, got %v", err)
	}
}

func TestNormalize(t *testing.T) {
	ok := Account{DBUser: " scott ", DBType: " Oracle ", ClientIP: "010.0.0.1x"}
	if err := Normalize(&ok); err == nil {
		t.Fatal("bad ip accepted")
	}
	a := Account{DBUser: " scott ", DBType: " Oracle ", Name: "S", ClientIP: "::1"}
	if err := Normalize(&a); err != nil || a.DBUser != "scott" || a.DBType != "oracle" || a.Kind != KindPerson || a.Source != SourceManual {
		t.Fatalf("%v %+v", err, a)
	}
	for _, bad := range []Account{
		{DBUser: "", Name: "x"},
		{DBUser: "u"}, // person: no name or mail
		{DBUser: "u", Name: "x", Mail: "a b@c.io"},
		{DBUser: "u", Name: "x", Mail: "Name <a@b.io>"},
		{DBUser: "u", Name: "x", Mail: "a@b"},
		{DBUser: "u", Name: "x", ManagerMail: "nope"},
		{DBUser: "u", Name: "x", Kind: "robot"},
		{DBUser: "u", Name: "x\nInjected: 1"},
		{DBUser: "u", Kind: KindShared, ClientIP: "10.0.0.1"},
	} {
		b := bad
		if err := Normalize(&b); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	for _, good := range []Account{{DBUser: "u", Kind: KindService}, {DBUser: "SYS", Kind: KindShared}, {DBUser: "u", Mail: "a@b.io"}} {
		g := good
		if err := Normalize(&g); err != nil {
			t.Errorf("rejected %+v: %v", good, err)
		}
	}
}

func TestParseCSVQuotesBOMAndBadMail(t *testing.T) {
	src := "\xef\xbb\xbfAccount,Server,DB Type,Client IP,Name,E-mail,Department,Manager,Manager mail,Kind,Note\r\n" +
		"scott,db1,Oracle,,\"Doe, John\",john@x.io,\"R&D \"\"Core\"\"\",Jane Boss,jane@x.io,person,\"line1\nline2\"\r\n" +
		"bad,,,,Bob,not-a-mail,,,,,\r\n" +
		"\r\n" +
		"svc,,,,Payments,,,,,service,\r\n" +
		"shared1,,,300.1.1.1,X,x@x.io,,,,shared,\r\n"
	rows, err := ParseCSV([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 4 {
		t.Fatalf("rows=%d %+v", len(rows), rows)
	}
	r0 := rows[0]
	if r0.Err != nil || r0.Account.Name != "Doe, John" || r0.Account.Department != `R&D "Core"` || r0.Account.Note != "line1\nline2" || r0.Account.DBType != "oracle" || r0.Account.ManagerName != "Jane Boss" {
		t.Fatalf("row0 %+v", r0)
	}
	if rows[1].Err == nil || rows[1].Err.Field != "mail" || rows[1].Line != 4 {
		t.Fatalf("row1 should fail on mail: %+v", rows[1])
	}
	if rows[2].Err != nil || rows[2].Account.Kind != KindService {
		t.Fatalf("row2 %+v", rows[2])
	}
	if rows[3].Err == nil || rows[3].Err.Field != "client_ip" {
		t.Fatalf("row3 %+v", rows[3])
	}
}

func TestParseCSVSemicolonAndErrors(t *testing.T) {
	rows, err := ParseCSV([]byte("hesap;ad soyad;eposta\nali;Ali Veli;ali@x.io\n"))
	if err != nil || len(rows) != 1 || rows[0].Account.DBUser != "ali" || rows[0].Account.Mail != "ali@x.io" || rows[0].Account.Source != SourceCSV {
		t.Fatalf("%v %+v", err, rows)
	}
	for _, bad := range []string{"", "\xef\xbb\xbf  \n", "name,mail\nx,y@z.io\n", "account,name\n"} {
		if _, err := ParseCSV([]byte(bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	// unclosed quote: a row error, no crash
	rows, err = ParseCSV([]byte("account,name,mail\nok,Ok,ok@x.io\nbad,\"Unclosed,b@x.io\n"))
	if err == nil {
		var errs int
		for _, r := range rows {
			if r.Err != nil {
				errs++
			}
		}
		if errs == 0 {
			t.Errorf("quote error not reported: %+v", rows)
		}
	}
	if _, err := ParseCSV(bytes.Repeat([]byte("a"), MaxCSVBytes+1)); err == nil {
		t.Error("oversize accepted")
	}
}

func TestCSVRoundTripAndFormulaGuard(t *testing.T) {
	in := []Account{{DBUser: "u1", Name: "=HYPERLINK(\"x\")", Mail: "a@b.io", Kind: KindPerson, Note: "-5 note", Server: "s"}}
	var buf bytes.Buffer
	if err := WriteCSV(&buf, in); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "'=HYPERLINK") {
		t.Fatalf("formula not guarded: %q", buf.String())
	}
	rows, err := ParseCSV(buf.Bytes())
	if err != nil || len(rows) != 1 || rows[0].Err != nil || rows[0].Account.Name != "=HYPERLINK(\"x\")" || rows[0].Account.Note != "-5 note" {
		t.Fatalf("%v %+v", err, rows)
	}
}

func TestPlanImport(t *testing.T) {
	existing := map[string]Account{}
	same := Account{DBUser: "a", Name: "A", Mail: "a@x.io", Kind: KindPerson, Source: SourceCSV}
	diff := Account{DBUser: "b", Name: "B", Mail: "b@x.io", Kind: KindPerson, Source: SourceManual}
	existing[same.ScopeKey()] = same
	existing[diff.ScopeKey()] = diff
	src := "account,name,mail\na,A,a@x.io\nB,B New,b@x.io\nc,C,c@x.io\nC,Dup,d@x.io\nz,Z,bad\n"
	rows, err := ParseCSV([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	plan, sum := PlanImport(rows, existing)
	want := []string{ActionUnchanged, ActionUpdate, ActionCreate, ActionError, ActionError}
	for i, w := range want {
		if plan[i].Action != w {
			t.Errorf("row %d: %s want %s (%+v)", i, plan[i].Action, w, plan[i])
		}
	}
	if sum != (ImportSummary{Create: 1, Update: 1, Unchanged: 1, Errors: 2}) {
		t.Errorf("%+v", sum)
	}
	if v := ValidAccounts(plan); len(v) != 3 {
		t.Errorf("valid=%d", len(v))
	}
}

func TestResolveNormalisedAccountNames(t *testing.T) {
	rules := []Rule{
		{ID: 1, DBUser: "johndoe", Person: Person{Name: "Short", Mail: "short@example.com", Kind: KindPerson}},
		{ID: 2, DBUser: `CORP\johndoe`, Person: Person{Name: "Exact", Mail: "exact@example.com", Kind: KindPerson}},
		{ID: 3, DBUser: "u1042", Person: Person{Name: "Emp", Mail: "emp@example.com", Kind: KindPerson}},
	}
	cases := []struct {
		in, wantMail, matched string
	}{
		{"johndoe", "short@example.com", "johndoe"},
		{"corp/johndoe", "short@example.com", "johndoe"},      // DOMAIN/ -> normalized
		{`CORP\johndoe`, "exact@example.com", `CORP\johndoe`}, // an exact match wins
		{"johndoe@example.com", "short@example.com", "johndoe"},
		{"U1042", "emp@example.com", "u1042"},
		{`'U1042'`, "emp@example.com", "u1042"},
		{"nobody", "", ""},
	}
	for _, c := range cases {
		r := ResolveManyNorm(rules, []Query{{DBUser: c.in}}, identnorm.Rule{})[0]
		if c.wantMail == "" {
			if r.Found || r.Reason != ReasonUnmapped {
				t.Errorf("%q: %+v", c.in, r)
			}
			continue
		}
		if !r.Found || r.Mail != c.wantMail || !strings.EqualFold(r.Matched, c.matched) || r.DBUser != c.in {
			t.Errorf("%q: %+v", c.in, r)
		}
	}
	// customer rule
	r := ResolveManyNorm(rules, []Query{{DBUser: "APP_u1042"}}, identnorm.Rule{Regex: `^[A-Z]+_(u\d+)$`})[0]
	if !r.Found || r.Mail != "emp@example.com" {
		t.Errorf("regex rule: %+v", r)
	}
	if r := ResolveManyNorm(rules, []Query{{DBUser: "APP_u1042"}}, identnorm.Rule{})[0]; r.Found {
		t.Errorf("without the rule it must not match: %+v", r)
	}
}

func TestPeopleListHeaderAliasesAndIdentities(t *testing.T) {
	cases := []struct{ name, csv string }{
		{"EN", "employee_number;username;first_name;last_name;mail;department;manager\nu1042;johndoe;Ayse;Yilmaz;a@example.test;Fin;u0100\nu0100;mkaya;Mehmet;Kaya;m@example.test;Fin;\n"},
		{"TR", "Sicil No,Kullanıcı Adı,Ad,Soyad,E-posta,Birim,Yönetici Sicil\nu1042,johndoe,Ayse,Yilmaz,a@example.test,Fin,u0100\nu0100,mkaya,Mehmet,Kaya,m@example.test,Fin,\n"},
		{"tab+sicil", "sicil\tuid\tadi\tsoyadi\teposta\tbolum\tamir\nu1042\tjohndoe\tAyse\tYilmaz\ta@example.test\tFin\tu0100\nu0100\tmkaya\tMehmet\tKaya\tm@example.test\tFin\t\n"},
	}
	for _, c := range cases {
		rows, err := ParseCSV([]byte(c.csv))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if len(rows) != 4 { // two people x (registry number + user name)
			t.Fatalf("%s: %d rows, want 4 (one per identity)", c.name, len(rows))
		}
		m := map[string]Account{}
		for _, r := range rows {
			if r.Err != nil {
				t.Fatalf("%s: row error %v", c.name, r.Err)
			}
			m[r.Account.DBUser] = r.Account
		}
		for _, id := range []string{"u1042", "johndoe"} {
			a := m[id]
			if a.Name != "Ayse Yilmaz" || a.Mail != "a@example.test" || a.Department != "Fin" || a.ManagerName != "Mehmet Kaya" || a.ManagerMail != "m@example.test" || a.Source != SourceCSV {
				t.Errorf("%s: %s -> %+v", c.name, id, a)
			}
		}
	}
	// if the manager is given as an e-mail it stays as it is; a registry number that is not in the file is written as a name
	rows, _ := ParseCSV([]byte("sicil,mail,ad,yonetici\nu1,x@example.test,X,boss@example.test\nu2,y@example.test,Y,u999\n"))
	if rows[0].Account.ManagerMail != "boss@example.test" || rows[1].Account.ManagerName != "u999" {
		t.Errorf("%+v %+v", rows[0].Account, rows[1].Account)
	}
	// registry number = user name: a single row; the account column is backward compatible
	rows, _ = ParseCSV([]byte("sicil,kullanici,mail,ad\nu1,U1,x@example.test,X\n"))
	if len(rows) != 1 {
		t.Errorf("same identity twice must collapse: %d", len(rows))
	}
	rows, err := ParseCSV([]byte("account,name,mail\nali,Ali,ali@example.test\n"))
	if err != nil || len(rows) != 1 || rows[0].Account.DBUser != "ali" || rows[0].Account.Name != "Ali" {
		t.Errorf("legacy format: %v %+v", err, rows)
	}
	// a bad e-mail is a row error, not a file error; if there is no identity column at all it is a file error
	rows, _ = ParseCSV([]byte("sicil,mail,ad\nu1,nomail,X\nu2,ok@example.test,Y\n"))
	if rows[0].Err == nil || rows[1].Err != nil {
		t.Errorf("%+v", rows)
	}
	if _, err := ParseCSV([]byte("mail,ad\na@example.test,A\n")); err == nil {
		t.Error("no identity column must be a file error")
	}
}

func TestPeopleTemplateParses(t *testing.T) {
	rows, err := ParseCSV([]byte(PeopleTemplateCSV))
	if err != nil || len(rows) != 4 {
		t.Fatalf("%v %d", err, len(rows))
	}
	for _, r := range rows {
		if r.Err != nil {
			t.Fatalf("template row error: %v", r.Err)
		}
	}
}

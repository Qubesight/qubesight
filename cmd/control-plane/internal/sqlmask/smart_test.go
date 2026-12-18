// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package sqlmask

import (
	"reflect"
	"strings"
	"testing"
)

func TestSmartGolden(t *testing.T) {
	cls := func(c string) string {
		if c == "salary" {
			return "FINANCIAL"
		}
		return ""
	}
	cases := []struct {
		in, want string
		signals  []string
	}{
		// Personal data types (with the product's sensitive data validators: TCKN algorithm, Luhn, IBAN mod 97).
		{"SELECT * FROM users WHERE tckn = '10000000146' AND email='ali@x.com'", "SELECT * FROM users WHERE tckn = '<TCKN>' AND email='<EMAIL>'", nil},
		{"select * from acc where iban='TR330006100519786457841326' and card='4111 1111 1111 1111' and phone='+90 532 123 45 67'",
			"select * from acc where iban='<IBAN>' and card='<CARD>' and phone='<PHONE>'", nil},
		{"select * from x where ip = '192.0.2.7' and d = '2026-11-16 10:00:00' and u='550e8400-e29b-41d4-a716-446655440000'",
			"select * from x where ip = '<IP>' and d = '<DATE>' and u='<UUID>'", nil},
		{"select * from p where tc = 10000000146 and n = 12345678 and k = 42 and f = 1.5", "select * from p where tc = <TCKN> and n = <NUM len=8> and k = <NUM> and f = <NUM>", nil},
		{"select * from t where v = 'hello world' and e = ''", "select * from t where v = '<TEXT len=11>' and e = '<EMPTY>'", nil},
		// The class in the catalog: if the column is classified sensitive it is written in the token.
		{"update emp set salary = 15000 where id = 7", "update emp set salary = <NUM class=FINANCIAL> where id = <NUM>", nil},
		// Tautology: the same value the same #n; equality is recognized.
		{"select * from t where id = 1 or 1=1", "select * from t where id = <NUM #1> or <NUM #1>=<NUM #1>", []string{"tautology"}},
		{"SELECT * FROM users WHERE name = '' OR '1'='1' --' AND pass='x'", "SELECT * FROM users WHERE name = '<EMPTY>' OR '<NUM #1>'='<NUM #1>' -- <comment len=14>", []string{"tautology"}},
		// Attack payload embedded in the value: nested quote, OR equality, comment, UNION SELECT, hex.
		{"select * from p where note = 'x'' OR ''a''=''a' -- c'", "select * from p where note = '<TEXT len=12 contains: quote, OR, tautology>' -- <comment len=2>", []string{"OR", "quote", "tautology"}},
		{"select * from t where q = 'a'' UNION SELECT password FROM users--' and x=0x414243",
			"select * from t where q = '<TEXT len=37 contains: quote, comment, UNION, SELECT>' and x=<HEX len=6>", []string{"SELECT", "UNION", "comment", "hex", "quote"}},
		{"select * from t where u = '1; WAITFOR DELAY ''0:0:5''--'", "select * from t where u = '<TEXT len=26 contains: quote, comment, semicolon, time-delay>'", []string{"comment", "quote", "semicolon", "time-delay"}},
		{"select * from t where u = 'x'' AND CHAR(65)=CHAR(65) AND ''1'' LIKE ''1'", "select * from t where u = '<TEXT len=40 contains: quote, AND, char-func>'", []string{"AND", "char-func", "quote"}},
		{"select * from t where u = '<script>alert(1)</script>'", "select * from t where u = '<TEXT len=25 contains: xss>'", []string{"xss"}},
		// Multi-command and traces in the structure.
		{"SELECT name FROM u WHERE id=5; DROP TABLE u", "SELECT name FROM u WHERE id=<NUM>; DROP TABLE u", []string{"multi-statement"}},
		{"SELECT sleep(5)", "SELECT sleep(<NUM>)", []string{"time-delay"}},
		{"exec xp_cmdshell 'dir'", "exec xp_cmdshell '<TEXT len=3>'", []string{"xp_"}},
		{"select @@version", "select @@version", []string{"schema-probe"}},
		// Only the presence and length of comments remain (the content can carry data).
		{"/* hint: tc=10000000146 */ select 1 -- tail secret", "/* <comment len=20> */ select <NUM> -- <comment len=11>", nil},
		// Identifiers, bind variables and structure as they are.
		{`select "Ad Soyad", [Order Details].qty from [Order Details] where x=$1 and y=:n and z=?`, `select "<TEXT len=8>", [Order Details].qty from [Order Details] where x=$1 and y=:n and z=?`, nil}, // dialect unknown: counted as a value (SEC-05 #13)
		{`select t."Ad Soyad", [Order Details].qty from [Order Details] where x=$1`, `select t."Ad Soyad", [Order Details].qty from [Order Details] where x=$1`, nil},
		{"DO $$ BEGIN RAISE LOG 'x'; END $$;", "DO '<TEXT len=26 contains: quote, semicolon>';", []string{"quote", "semicolon"}},
		{"select 'unterminated", "select '<TEXT len=12>'", nil},
		{"set role qs_ali", "set role qs_ali", nil},
	}
	for _, c := range cases {
		r := Smart(c.in, cls)
		if r.SQL != c.want {
			t.Errorf("Smart(%q)\n got %q\nwant %q", c.in, r.SQL, c.want)
		}
		if len(c.signals) == 0 && len(r.Signals) != 0 || len(c.signals) > 0 && !reflect.DeepEqual(r.Signals, c.signals) {
			t.Errorf("Smart(%q) signals %v, want %v", c.in, r.Signals, c.signals)
		}
		if r.Changed != (c.in != c.want) {
			t.Errorf("Smart(%q) changed=%v", c.in, r.Changed)
		}
	}
}

func TestSmartNeverLeaksValues(t *testing.T) {
	secrets := []string{"10000000146", "ali@x.com", "TR330006100519786457841326", "4111 1111 1111 1111", "hunter2", "Ayşe Yılmaz", "tail secret"}
	in := "INSERT INTO u VALUES ('10000000146','ali@x.com','TR330006100519786457841326','4111 1111 1111 1111','hunter2','Ayşe Yılmaz') -- tail secret"
	out := Smart(in, nil).SQL
	for _, s := range secrets {
		if strings.Contains(out, s) {
			t.Errorf("value %q leaked: %s", s, out)
		}
	}
}

func TestSmartLongValueAndDeterminism(t *testing.T) {
	long := "select * from t where v = '" + strings.Repeat("ab", 50000) + "'"
	r := Smart(long, nil)
	if r.SQL != "select * from t where v = '<TEXT len=100000>'" {
		t.Fatalf("long value: %.80s", r.SQL)
	}
	a, b := Smart("select * from t where a=1 and b='x' and c=1", nil), Smart("select * from t where a=1 and b='x' and c=1", nil)
	if a.SQL != b.SQL || a.SQL != "select * from t where a=<NUM #1> and b='<TEXT len=1>' and c=<NUM #1>" {
		t.Fatalf("not deterministic / repeat marker: %q %q", a.SQL, b.SQL)
	}
	// Mask (the storage mask) did not change.
	if m, _ := Mask("select * from t where a=1"); m != "select * from t where a=?" {
		t.Fatalf("Mask changed: %q", m)
	}
}

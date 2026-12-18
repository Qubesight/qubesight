// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package sqlmask

import (
	"strings"
	"testing"
)

// 2.0.139: SensitiveDialect tokenizes only sensitive values; everything else (values, comments, structure) stays in its original spelling.
func TestSensitiveDialectMasksOnlySensitiveValues(t *testing.T) {
	cls := func(c string) string {
		if c == "salary" {
			return "FINANCIAL"
		}
		return ""
	}
	cases := []struct{ in, want string }{
		// A valid TC ID number (algorithm) and an e-mail are masked; names, numbers, dates and structure stay as is.
		{"SELECT ad, soyad FROM musteri WHERE tckn = '10000000146' AND email='ali@example.com' AND sube = 'Kadıköy' AND id > 42 -- rapor",
			"SELECT ad, soyad FROM musteri WHERE tckn = '<TCKN>' AND email='<EMAIL>' AND sube = 'Kadıköy' AND id > 42 -- rapor"},
		// An unquoted TC ID number too; an 11-digit number that does not pass the check stays.
		{"update p set x = 1 where tc = 10000000146 or tc = 12345678901", "update p set x = 1 where tc = <TCKN> or tc = 12345678901"},
		// IBAN, kart, telefon.
		{"insert into acc values ('TR330006100519786457841326', '4111 1111 1111 1111', '+90 532 123 45 67', 'note')",
			"insert into acc values ('<IBAN>', '<CARD>', '<PHONE>', 'note')"},
		// A value compared with a column of a sensitive class in the catalog (whatever its format) is masked.
		{"update emp set salary = 15000, title = 'Lead' where id = 7", "update emp set salary = <NUM class=FINANCIAL>, title = 'Lead' where id = 7"},
		// The same sensitive value twice: a shared #n.
		{"select 1 from t where a='10000000146' or b='10000000146'", "select 1 from t where a='<TCKN #1>' or b='<TCKN #1>'"},
		// A statement with no values as is.
		{"SELECT * FROM dual", "SELECT * FROM dual"},
		// A block comment and a dollar-quoted body as is.
		{"/* job */ select $$abc$$, 'x''y'", "/* job */ select $$abc$$, 'x''y'"},
	}
	for _, c := range cases {
		got := SensitiveDialect(c.in, cls, DialectUnknown)
		if got.SQL != c.want {
			t.Errorf("\n in: %s\ngot: %s\nwant: %s", c.in, got.SQL, c.want)
		}
	}
	// A MySQL double-quoted value: the sensitive one is masked, the other as is.
	got := SensitiveDialect(`select * from u where mail = "ali@example.com" and city = "Izmir"`, nil, DialectMySQL)
	if got.SQL != `select * from u where mail = "<EMAIL>" and city = "Izmir"` {
		t.Errorf("mysql dq: %s", got.SQL)
	}
	// The attack traces are the same as in Smart (even if the value stays as is).
	inj := "select * from u where name = '' OR 1=1 --'"
	if s := SensitiveDialect(inj, nil, DialectUnknown); !strings.Contains(s.SQL, "OR 1=1") || len(s.Signals) == 0 {
		t.Errorf("injection: %+v", s)
	}
}

// Owner rule: if the SQL has a TC ID (or e-mail, IBAN, card, phone) it is masked in a comment, or in text the parser does not count as a value, too.
func TestSensitiveDialectMasksValuesInCommentsAndUnparsedText(t *testing.T) {
	cases := []struct{ in, want string }{
		// A line comment.
		{"SELECT ad FROM musteri WHERE id = 7 -- talep: 10000000146 icin, ali@example.com\nORDER BY ad",
			"SELECT ad FROM musteri WHERE id = 7 -- talep: <TCKN> icin, <EMAIL>\nORDER BY ad"},
		// Blok yorum.
		{"/* musteri 10000000146 IBAN TR330006100519786457841326 tel +90 532 123 45 67 */ SELECT 1",
			"/* musteri <TCKN> IBAN <IBAN> tel <PHONE> */ SELECT 1"},
		// A statement that cannot be parsed: an unclosed quote (everything else is counted as a single value) and an unquoted e-mail.
		{"UPDATE musteri SET note = 'kimlik 10000000146 kart 4111 1111 1111 1111 WHERE id = 3",
			"UPDATE musteri SET note = 'kimlik <TCKN> kart <CARD> WHERE id = 3"},
		{"exec sp_bul @mail = ali@example.com, @kod = X1", "exec sp_bul @mail = <EMAIL>, @kod = X1"},
		// A TC ID embedded in a non-sensitive value.
		{"insert into log values ('basvuru 10000000146 alindi', 5)", "insert into log values ('basvuru <TCKN> alindi', 5)"},
		// Numbers that do not pass the check and an ordinary comment stay as is.
		{"select t12345678901 from x -- batch 12345678901 run 42", "select t12345678901 from x -- batch 12345678901 run 42"},
		// 2.0.139 D1: the boundary is a digit, not a word boundary: it is masked adjacent to a letter / _, in a regular expression escape (\b), and in JSON-escaped text too.
		{"select t10000000146 from x", "select t<TCKN> from x"},
		{"select * from l where m ~ '(?i)\\b10000000146\\b'", "select * from l where m ~ '(?i)\\b<TCKN>\\b'"},
		{"select * from l where m regexp '\\bTR330006100519786457841326\\b'", "select * from l where m regexp '\\b<IBAN>\\b'"},
		{"select * from l where m like '%_10000000146_%' -- id_10000000146", "select * from l where m like '%_<TCKN>_%' -- id_<TCKN>"},
		{`select j from l where j = '{"q":"\\b10000000146\\b","m":"ali%40example.com"}'`, `select j from l where j = '{"q":"\\b<TCKN>\\b","m":"<EMAIL>"}'`},
		{"select '\\b4111111111111111\\b'", "select '\\b<CARD>\\b'"},
		// 11 digits that are part of a longer number are not masked.
		{"select 910000000146, '10000000146910000000146'", "select 910000000146, '10000000146910000000146'"},
	}
	for _, c := range cases {
		if got := SensitiveDialect(c.in, nil, DialectUnknown).SQL; got != c.want {
			t.Errorf("\n in: %q\ngot: %q\nwant: %q", c.in, got, c.want)
		}
	}
	// Smart (what goes to the model) did not change: the comment is still only its length.
	if got := SmartDialect("select 1 -- 10000000146", nil, DialectUnknown).SQL; got != "select <NUM> -- <comment len=11>" {
		t.Errorf("smart changed: %q", got)
	}
}

// 2.0.139 D1 audit: Smart, which goes to the model, tokenizes the value entirely so there is no word-boundary gap; the ID number
// inside a regular expression escape, and the e-mail, do not go to the model either.
func TestSmartMasksIDInsideRegexLiteral(t *testing.T) {
	for _, in := range []string{
		`select * from l where m ~ '(?i)\b10000000146\b'`,
		`select * from l where m = 'kimlik10000000146_x' or e = 'a%40example.com'`,
		`select j from l where j = '{"q":"\\b10000000146\\b"}'`,
	} {
		got := SmartDialect(in, nil, DialectUnknown).SQL
		if strings.Contains(got, "10000000146") || strings.Contains(got, "example.com") {
			t.Errorf("raw value reached the model copy: %q -> %q", in, got)
		}
	}
}

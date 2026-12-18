// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package sqlmask

import (
	"strings"
	"testing"
)

func TestMask(t *testing.T) {
	cases := []struct{ in, want string }{
		{"SELECT * FROM t WHERE id=1", "SELECT * FROM t WHERE id=?"},
		{"INSERT INTO invoices VALUES (1,'Ayşe Yılmaz','4111-1111-1111-1111', 12.50)", "INSERT INTO invoices VALUES (?,'?','?', ?)"},
		{"update t set name = 'O''Brien' where id = 7", "update t set name = '?' where id = ?"},
		{"select E'it\\'s' , e'x'", "select E'?' , e'?'"},
		{"select N'Ünlü', X'1F', 0x1F, 1e10, .5, -3", "select N'?', X'?', ?, ?, ?, -?"},
		{"DO $$ BEGIN RAISE LOG 'x'; END $$;", "DO '?';"},
		{"select $tag$secret$tag$, $1, :name, @p1, ?", "select '?', $1, :name, @p1, ?"},
		{`select "col1", t2.c3, [Order Details].qty from [Order Details] where x=2`, `select "?", t2.c3, [Order Details].qty from [Order Details] where x=?`}, // dialect unknown: "..." may be a value (MySQL)
		{`select t."col1", "s"."t".c from "public"."t" where x=2`, `select t."col1", "s"."t".c from "public"."t" where x=?`},
		{"/* qs-run=pg-t2 */ SELECT 1 -- id=5", "/* qs-run=pg-t2 */ SELECT ? -- id=5"},
		{"select arr[1] from t where tc_no in ('123','456')", "select arr[?] from t where tc_no in ('?','?')"},
		{"set role qs_ali", "set role qs_ali"},
		{"select set_config('role','qs_ali',false)", "select set_config('?','?',false)"},
		{"CREATE TABLE t2(id int, v varchar(20))", "CREATE TABLE t2(id int, v varchar(?))"},
		{"select 'unterminated", "select '?'"},
	}
	for _, c := range cases {
		got, changed := Mask(c.in)
		if got != c.want {
			t.Errorf("Mask(%q)\n got %q\nwant %q", c.in, got, c.want)
		}
		if changed != (c.in != c.want) {
			t.Errorf("Mask(%q) changed=%v", c.in, changed)
		}
	}
}

func TestMaskIsIdempotent(t *testing.T) {
	for _, s := range []string{"INSERT INTO t VALUES (1,'a')", "select x from y where z = 'q' and n > 3.5"} {
		once, _ := Mask(s)
		twice, _ := Mask(once)
		if twice != once {
			t.Errorf("not idempotent: %q → %q → %q", s, once, twice)
		}
	}
}

// SEC-05 #13: dialect, backslash escape and Oracle q-quote.
func TestMaskDialects(t *testing.T) {
	cases := []struct {
		d       Dialect
		in, out string
	}{
		{DialectANSI, `select "Ad Soyad" from t where n = 'x'`, `select "Ad Soyad" from t where n = '?'`},
		{DialectMySQL, `select * from u where email = "ali@x.com" and n = 'b'`, `select * from u where email = "?" and n = '?'`},
		{DialectMySQL, `select * from u where n = 'O\'Brien Ayşe' and x = 1`, `select * from u where n = '?' and x = ?`},
		{DialectUnknown, `select * from u where n = 'O\'Brien Ayşe'`, `select * from u where n = '?'`},
		{DialectUnknown, `update u set name = "Ayşe Yılmaz" where id = 3`, `update u set name = "?" where id = ?`},
		{DialectUnknown, `select * from "Users" u join "Orders" o on o.id = u.id`, `select * from "Users" u join "Orders" o on o.id = u.id`},
		{DialectJSON, `{"find": "users", "filter": {"email": "ali@x.com", "age": 42}}`, `{"find": "?", "filter": {"email": "?", "age": ?}}`},
		{DialectUnknown, `db.users.find({"tckn": "12345678901"})`, `db.users.find({"tckn": "?"})`},
		{DialectANSI, `insert into t values (q'[it's Ayşe]', nq'{x}', Q'!y!')`, `insert into t values (q'?', nq'?', Q'?')`},
		{DialectANSI, `select 'C:\' , 'x' from dual`, `select '?' , '?' from dual`},
	}
	for _, c := range cases {
		got, _ := MaskDialect(c.in, c.d)
		if got != c.out {
			t.Errorf("MaskDialect(%q, %d)\n got %q\nwant %q", c.in, c.d, got, c.out)
		}
		sm := SmartDialect(c.in, nil, c.d).SQL
		for _, leak := range []string{"Brien", "Ayşe", "ali@x.com", "12345678901"} {
			if strings.Contains(c.in, leak) && strings.Contains(sm, leak) {
				t.Errorf("SmartDialect(%q, %d) sızdırıyor %q: %q", c.in, c.d, leak, sm)
			}
		}
	}
	for st, want := range map[string]Dialect{"MySQL": DialectMySQL, "postgres": DialectANSI, "MongoDB": DialectJSON, "MSSQL": DialectANSI, "": DialectUnknown, "Couchbase": DialectJSON} {
		if got := DialectFor(st); got != want {
			t.Errorf("DialectFor(%q)=%d want %d", st, got, want)
		}
	}
}

func TestErrorText(t *testing.T) {
	for in, want := range map[string]string{
		`duplicate key value violates unique constraint "u_email" DETAIL: Key (email)=(ali@x.com) already exists.`: `duplicate key value violates unique constraint "?" DETAIL: Key (email)=(?) already exists.`,
		`ORA-00001: unique constraint (APP.PK) violated`:                                                           `ORA-00001: unique constraint (APP.PK) violated`,
		`Duplicate entry 'ali@x.com' for key 'email'`:                                                              `Duplicate entry '?' for key '?'`,
		`Conversion failed when converting the varchar value 'Ayşe' to data type int.`:                             `Conversion failed when converting the varchar value '?' to data type int.`,
	} {
		if got, _ := ErrorText(in); got != want {
			t.Errorf("ErrorText(%q)\n got %q\nwant %q", in, got, want)
		}
	}
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package directory

import "testing"

func TestValidateSelect(t *testing.T) {
	ok := []string{
		"SELECT sicil, mail FROM hr.people",
		"select sicil from people;",
		"  SELECT a FROM t WHERE name = 'x; DROP TABLE y' ",
		"SELECT a -- trailing comment ; DROP\nFROM t",
		"/* lead */ SELECT a FROM t",
		"WITH m AS (SELECT sicil FROM managers) SELECT p.sicil FROM people p JOIN m ON m.sicil = p.manager",
		`SELECT "into" FROM t`,
		"SELECT a FROM t WHERE x = 'it''s; INSERT'",
	}
	for _, q := range ok {
		if _, tr, _, good := ValidateSelect(q); !good {
			t.Errorf("should pass: %q (%s)", q, tr)
		}
	}
	bad := []string{
		"",
		"   ",
		"DELETE FROM people",
		"SELECT a FROM t; DROP TABLE t",
		"SELECT a FROM t;;",
		"SELECT a INTO newtbl FROM t",
		"SELECT * INTO OUTFILE '/tmp/x' FROM t",
		"WITH x AS (DELETE FROM t RETURNING *) SELECT * FROM x",
		"WITH x AS (INSERT INTO t VALUES (1) RETURNING *) SELECT * FROM x",
		"SELECT a FROM t FOR UPDATE",
		"SELECT a FROM t FOR SHARE",
		"SELECT pg_sleep(100)",
		"EXEC sp_who",
		"SET ROLE admin",
		"select 1 /* unterminated",
		"SELECT 'unterminated",
		"UPDATE t SET a=1",
		"SELECT a FROM t -- ok\n; SELECT b FROM u",
		"SELECT dblink('x','y')",
		"COPY (SELECT 1) TO '/tmp/x'",
	}
	for _, q := range bad {
		if _, _, _, good := ValidateSelect(q); good {
			t.Errorf("should be rejected: %q", q)
		}
	}
	if c, _, _, _ := ValidateSelect("SELECT 1;"); c != "SELECT 1" {
		t.Errorf("trailing semicolon must be stripped: %q", c)
	}
}

func TestDiffSync(t *testing.T) {
	mk := func(user, mail, src string) Account {
		return Account{DBUser: user, Name: user, Mail: mail, Kind: KindPerson, Source: src}
	}
	existing := map[string]Account{}
	for _, a := range []Account{mk("same", "same@x.io", SourceDB), mk("chg", "old@x.io", SourceDB), mk("gone", "gone@x.io", SourceDB), mk("hand", "hand@x.io", SourceManual), mk("viaCSV", "c@x.io", SourceCSV)} {
		existing[a.ScopeKey()] = a
	}
	incoming := []Account{mk("same", "same@x.io", ""), mk("chg", "new@x.io", ""), mk("fresh", "f@x.io", ""), mk("hand", "other@x.io", ""), mk("viaCSV", "c@x.io", "")}
	d := DiffSync(incoming, existing, false)
	if d.Create != 1 || d.Update != 1 || d.Unchanged != 1 || d.Protected != 2 || len(d.Removed) != 1 || d.Removed[0].DBUser != "gone" {
		t.Fatalf("%+v", d)
	}
	for _, c := range d.Changes {
		if c.Account.Source != SourceDB {
			t.Errorf("incoming must carry source db: %+v", c)
		}
	}
	// "source wins": the manual entry is overwritten (update), it becomes a db source
	d = DiffSync(incoming, existing, true)
	if d.Protected != 0 || d.Update != 3 { // chg + hand + viaCSV (the source is changing)
		t.Fatalf("source wins: %+v", d)
	}
	// never delete: Removed only reports
	if d = DiffSync(nil, existing, false); len(d.Removed) != 3 || d.Create+d.Update != 0 {
		t.Fatalf("%+v", d)
	}
}

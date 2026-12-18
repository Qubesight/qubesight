// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package directory

import (
	"testing"
)

var trCols = []string{"sicil", "ad", "soyad", "eposta", "bolum", "yonetici_sicil"}

func TestAutoMappingTurkishAndEnglish(t *testing.T) {
	m := AutoMapping(trCols)
	want := map[string]string{"employee_no": "sicil", "first_name": "ad", "last_name": "soyad", "mail": "eposta", "department": "bolum", "manager_ref": "yonetici_sicil"}
	for f, c := range want {
		if m[f] != c {
			t.Errorf("%s -> %q, want %q (%v)", f, m[f], c, m)
		}
	}
	en := AutoMapping([]string{"Employee ID", "UserName", "Full Name", "E-Mail", "Department", "Manager", "server", "ip"})
	for f, c := range map[string]string{"employee_no": "Employee ID", "username": "UserName", "name": "Full Name", "department": "Department", "manager_ref": "Manager"} {
		if en[f] != c {
			t.Errorf("EN %s -> %q want %q (%v)", f, en[f], c, en)
		}
	}
	if _, ok := en["server"]; ok {
		t.Error("server/ip must not be mappable (global scope)")
	}
}

func TestEffectiveMappingOverrideAndErrors(t *testing.T) {
	m, err := EffectiveMapping(trCols, map[string]string{"mail": "BOLUM", "department": ""})
	if err != nil || m["mail"] != "bolum" || m["department"] != "" {
		t.Fatalf("%v %v", err, m)
	}
	if _, err := EffectiveMapping(trCols, map[string]string{"mail": "yok_kolon"}); err == nil {
		t.Error("unknown column must be rejected")
	}
	if _, err := EffectiveMapping(trCols, map[string]string{"zzz": "ad"}); err == nil {
		t.Error("unknown field must be rejected")
	}
	if _, err := EffectiveMapping([]string{"ad", "soyad"}, nil); err == nil {
		t.Error("no identity column must be rejected")
	}
}

func personRows() [][]string {
	return [][]string{
		{"u1042", "Ayşe", "YÄ±lmaz", "ayse.yilmaz@example.com", "Finans", "u0100"},
		{"u0100", "Mehmet", "Kaya", "mehmet.kaya@example.com", "Finans", ""},
		{"u0300", "Bozuk", "Posta", "bozuk-posta", "IT", "u0100"},
	}
}

func TestRowsFromTableManagerAndErrors(t *testing.T) {
	m, _ := EffectiveMapping(trCols, nil)
	rows := RowsFromTable(trCols, personRows(), m)
	if len(rows) != 3 {
		t.Fatalf("%d rows", len(rows))
	}
	a := rows[0].Account
	if a.DBUser != "u1042" || a.Name != "Ayşe YÄ±lmaz" || a.Mail != "ayse.yilmaz@example.com" || a.Department != "Finans" || a.Source != SourceDB {
		t.Fatalf("%+v", a)
	}
	if a.ManagerName != "Mehmet Kaya" || a.ManagerMail != "mehmet.kaya@example.com" {
		t.Fatalf("manager from the same result: %+v", a)
	}
	if rows[2].Err == nil || rows[2].Err.Field != "mail" {
		t.Fatalf("bad mail must be a row error: %+v", rows[2])
	}
}

func TestRowsFromTableEveryIdentityIsItsOwnRow(t *testing.T) {
	cols := []string{"sicil", "kullanici", "adsoyad", "mail"}
	m, _ := EffectiveMapping(cols, nil)
	rows := RowsFromTable(cols, [][]string{{"u1042", "johndoe", "Ayşe YÄ±lmaz", "a@x.io"}}, m)
	if len(rows) != 2 || rows[0].Account.DBUser != "u1042" || rows[1].Account.DBUser != "johndoe" || rows[1].Account.Name != "Ayşe YÄ±lmaz" {
		t.Fatalf("%+v", rows)
	}
}

func dbAcc(user, mail string, src int64, state string) Account {
	s := src
	return Account{ID: src*100 + int64(len(user)), DBUser: user, Name: user, Mail: mail, Kind: KindPerson, Source: SourceDB, SourceID: &s, SourceState: state}
}

func planFor(t *testing.T, rows []CSVRow, existing []Account, src int64, wins, trunc bool) SyncPlan {
	t.Helper()
	m := map[string]Account{}
	for _, a := range existing {
		m[a.ScopeKey()] = a
	}
	return PlanSync(rows, m, src, wins, trunc)
}

func mkRow(line int, user, mail string) CSVRow {
	a := Account{DBUser: user, Name: user, Mail: mail, Kind: KindPerson, Source: SourceDB}
	r := CSVRow{Line: line, Account: a}
	if err := Normalize(&r.Account); err != nil {
		r.Err = err.(*ValidationError)
	}
	return r
}

func TestPlanSyncHandEditedGoneOtherSourceAndErrors(t *testing.T) {
	existing := []Account{
		dbAcc("same", "same@x.io", 1, "ok"),
		dbAcc("chg", "old@x.io", 1, "ok"),
		dbAcc("gone", "gone@x.io", 1, "ok"),
		dbAcc("goneold", "g2@x.io", 1, "gone"), // already marked: not counted again
		dbAcc("badmail", "was@x.io", 1, "ok"),  // exists in the source but its row is faulty: not counted as lost
		dbAcc("other", "o@x.io", 2, "ok"),      // another source: protected
		{DBUser: "hand", Name: "Hand", Mail: "hand@x.io", Kind: KindPerson, Source: SourceManual},
	}
	rows := []CSVRow{mkRow(1, "same", "same@x.io"), mkRow(2, "chg", "new@x.io"), mkRow(3, "fresh", "f@x.io"), mkRow(4, "hand", "other@x.io"),
		mkRow(5, "badmail", "nope"), mkRow(6, "other", "x@x.io"), mkRow(7, "fresh", "dup@x.io")}
	p := planFor(t, rows, existing, 1, false, false)
	c := p.Counts
	if c.Create != 1 || c.Update != 1 || c.Unchanged != 1 || c.Protected != 2 || c.Errors != 2 || c.Removed != 1 || p.Removed[0].DBUser != "gone" {
		t.Fatalf("%+v removed=%v", c, p.Removed)
	}
	act := map[string]string{}
	for _, r := range p.Rows {
		act[r.Account.DBUser+"#"+itoa(r.Line)] = r.Action
	}
	if act["hand#4"] != "protected" || act["other#6"] != "protected" || act["badmail#5"] != ActionError || act["fresh#7"] != ActionError || act["fresh#3"] != ActionCreate {
		t.Fatalf("%v", act)
	}
	// source wins: the manual entry and the entry of another source are overwritten
	p = planFor(t, rows, existing, 1, true, false)
	if p.Counts.Protected != 0 || p.Counts.Update != 3 {
		t.Fatalf("source wins: %+v", p.Counts)
	}
}

func TestPlanSyncNeverFlagsOnTruncatedOrEmpty(t *testing.T) {
	existing := []Account{dbAcc("a", "a@x.io", 1, "ok"), dbAcc("b", "b@x.io", 1, "ok")}
	if p := planFor(t, []CSVRow{mkRow(1, "a", "a@x.io")}, existing, 1, false, true); p.Counts.Removed != 0 || !p.Counts.Truncated {
		t.Fatalf("truncated result must not flag removals: %+v", p.Counts)
	}
	if p := planFor(t, nil, existing, 1, false, false); p.Counts.Removed != 0 {
		t.Fatalf("empty result must not flag everyone: %+v", p.Counts)
	}
	if p := planFor(t, []CSVRow{mkRow(1, "a", "a@x.io")}, existing, 1, false, false); p.Counts.Removed != 1 {
		t.Fatalf("%+v", p.Counts)
	}
}

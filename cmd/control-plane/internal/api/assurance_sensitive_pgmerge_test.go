// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/sensitive"
)

// ---- pure merge rules ----

func TestMergeCatRowsKeepsHigherAndManual(t *testing.T) {
	t0 := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	c := pgCatRow{level: sensitive.LevelHigh, score: 70, source: "auto", labels: []string{"PII"}, regs: []string{"GDPR"},
		basis: []sensitive.Evidence{{RuleID: "pii_name", Matched: "customers"}}, first: sql.NullTime{Time: t0.Add(time.Hour), Valid: true},
		last: sql.NullTime{Time: t0.Add(5 * time.Hour), Valid: true}, events: 13}
	l := pgCatRow{level: sensitive.LevelCritical, score: 90, source: "manual", setBy: "dba", note: "card numbers", labels: []string{"PCI"},
		regs: []string{"PCI DSS"}, first: sql.NullTime{Time: t0, Valid: true}, last: sql.NullTime{Time: t0.Add(2 * time.Hour), Valid: true}, events: 1}
	m := mergeCatRows(c, l)
	if m.level != sensitive.LevelCritical || m.score != 90 || m.source != "manual" || m.setBy != "dba" || m.note != "card numbers" {
		t.Fatalf("merged: %+v", m)
	}
	if !hasAll(m.labels, "PII", "PCI") || len(m.labels) != 2 || len(m.regs) != 2 || len(m.basis) != 1 {
		t.Fatalf("labels/regs/basis: %+v", m)
	}
	if !m.first.Time.Equal(t0) || !m.last.Time.Equal(t0.Add(5*time.Hour)) || m.events != 14 {
		t.Fatalf("times/events: %+v", m)
	}
	// Two manual labels: the higher level wins, both notes are kept.
	c2 := pgCatRow{level: sensitive.LevelMedium, source: "manual", setBy: "a", note: "n1"}
	l2 := pgCatRow{level: sensitive.LevelHigh, source: "manual", setBy: "b", note: "n2"}
	m2 := mergeCatRows(c2, l2)
	if m2.level != sensitive.LevelHigh || m2.setBy != "b" || m2.note != "n2 | n1" {
		t.Fatalf("manual+manual: %+v", m2)
	}
}

func TestMergeGroupMembersRules(t *testing.T) {
	t0 := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	c := pgGroupMember{source: groupSourceCatalog, level: sensitive.LevelHigh, addedBy: "system", addedAt: t0.Add(time.Hour), isNew: true, labels: []string{"PII"}}
	l := pgGroupMember{source: groupSourceManual, level: sensitive.LevelCritical, addedBy: "alice", addedAt: t0, isNew: false, reviewedBy: "alice",
		reviewedAt: sql.NullTime{Time: t0, Valid: true}, labels: []string{"PCI"}}
	m := mergeGroupMembers(c, l)
	if m.source != groupSourceManual || m.addedBy != "alice" || !m.addedAt.Equal(t0) || m.isNew || m.reviewedBy != "alice" || m.level != sensitive.LevelCritical {
		t.Fatalf("merged: %+v", m)
	}
	if strings.Join(m.labels, ",") != "PII,PCI" {
		t.Fatalf("labels: %v", m.labels)
	}
	// Still new only if both were new.
	if mm := mergeGroupMembers(pgGroupMember{isNew: true}, pgGroupMember{isNew: true}); !mm.isNew {
		t.Fatal("both new → new")
	}
}

func TestVerdictPreferLegacy(t *testing.T) {
	t0 := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	at := func(h int) sql.NullTime { return sql.NullTime{Time: t0.Add(time.Duration(h) * time.Hour), Valid: true} }
	if !verdictPreferLegacy(pgVerdict{reviewdAt: at(5)}, pgVerdict{decision: "false_positive", decidedAt: at(1)}) {
		t.Fatal("a user decision must win over a newer undecided review")
	}
	if verdictPreferLegacy(pgVerdict{decision: "confirmed", decidedAt: at(1)}, pgVerdict{reviewdAt: at(9)}) {
		t.Fatal("canonical decision must be kept")
	}
	if !verdictPreferLegacy(pgVerdict{decision: "confirmed", decidedAt: at(1)}, pgVerdict{decision: "false_positive", decidedAt: at(2)}) {
		t.Fatal("latest decision wins")
	}
	if verdictPreferLegacy(pgVerdict{reviewdAt: at(3)}, pgVerdict{reviewdAt: at(2)}) {
		t.Fatal("latest review wins")
	}
}

// ---- PostgreSQL + ClickHouse ----

// TestReclassifyMergesPostgresPublicSchemaDuplicates: F6 (2.0.110 AWS RDS/Aurora test). pgaudit DDL names "public.customers", DML
// names "customers"; the catalog must hold one row, existing state under the legacy key must be merged without losing decisions,
// and the access statistics/alert scope must count both spellings as one table. Non-PostgreSQL names are not touched.
func TestReclassifyMergesPostgresPublicSchemaDuplicates(t *testing.T) {
	svc, gm, conn, pg := sensitiveEnv(t)
	ctx := context.Background()
	pgEv := testEvent{db: "appdb", serverType: "POSTGRESQL", serverIP: "10.0.0.9"}
	mk := func(base testEvent, ts, user, verb, objects string, n int) testEvent {
		e := base
		e.ts, e.user, e.verb, e.objects, e.eventCount = ts, user, verb, objects, n
		e.sql = verb + " ... " + objects
		return e
	}
	msEv := testEvent{db: "crm", serverType: "MSSQL", serverIP: "10.0.0.1"}
	insertEvents(t, conn, []testEvent{
		mk(pgEv, "2026-11-20 09:00:00", "qs_app", "CREATE", "public.customers", 1),
		mk(pgEv, "2026-11-20 09:01:00", "qs_app", "SELECT", "customers", 10),
		mk(pgEv, "2026-11-20 09:02:00", "analyst", "SELECT", "customers", 3),
		mk(pgEv, "2026-11-20 09:03:00", "qs_app", "SELECT", "billing.payments", 2),
		mk(msEv, "2026-11-20 09:04:00", "sa", "SELECT", "public.salary", 4),
	})
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	if err := svc.EnsureBuiltinGroups(ctx); err != nil {
		t.Fatal(err)
	}
	gid := func(key string) int64 {
		var id int64
		if err := pg.QueryRow(`SELECT group_id FROM qubesight_groups WHERE group_key=$1`, key).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	all, pci, crit, pii := gid("sens.all"), gid("class.pci"), gid("sens.critical"), gid("class.pii")
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pg.Exec(q, args...); err != nil {
			t.Fatalf("%v: %s", err, q)
		}
	}
	// Pre-2.0.111 state: both spellings in the catalog; the legacy one carries the manual label.
	exec(`INSERT INTO sensitive_catalog (db_name, obj, level, score, labels, regulations, basis, source, set_by, note, events)
		VALUES ('appdb','public.customers','critical',95,'["PCI"]','["PCI DSS"]','[]','manual','dba','card numbers',1),
		       ('appdb','customers','high',70,'["PII"]','["GDPR"]','[]','auto','','',13),
		       ('crm','public.salary','high',75,'["FIN"]','[]','[]','manual','dba','mssql row',4)`)
	// Groups: reviewed legacy member + new canonical member (sens.all); pinned legacy member (sens.critical); legacy false positive
	// against a canonical rule member (class.pci); legacy false positive alone (class.pii).
	exec(`INSERT INTO qs_group_objects (group_id, db_name, obj, source, level, added_by, is_new, reviewed_by, reviewed_at) VALUES
		($1,'appdb','public.customers','catalog','critical','system',false,'alice',NOW()),
		($1,'appdb','customers','catalog','high','system',true,'',NULL),
		($2,'appdb','public.customers','manual','critical','bob',false,'bob',NOW()),
		($3,'appdb','customers','catalog','high','system',false,'',NULL)`, all, crit, pci)
	exec(`INSERT INTO qs_group_exclusions (group_id, db_name, obj, reason, prev_source, excluded_by) VALUES
		($1,'appdb','public.customers','test data','catalog','carol'), ($2,'appdb','public.customers','not personal','catalog','carol')`, pci, pii)
	exec(`INSERT INTO sens_ai_verdicts (source, db_name, object, column_name, rule_id, confidence, verdict, decision, decided_by, decided_at, reviewed_at) VALUES
		('log','appdb','public.customers','email','pii_email',20,'wrong','false_positive','dave',NOW(), NOW() - interval '1 day'),
		('log','appdb','customers','email','pii_email',80,'correct','','',NULL,NOW())`)
	exec(`INSERT INTO log_findings (db_name, obj, column_name, rule_id, label, level, score, engine, matches) VALUES
		('appdb','public.customers','card_no','pci_pan','PCI','critical',92,'POSTGRESQL',7)`)
	exec(`INSERT INTO sensitivity_rule_exceptions (rule_id, source, db_name, object, column_name, reason) VALUES
		('pii_phone','log','appdb','public.customers','phone','fax'), ('pii_name','*','appdb','public.customers','*','codes')`)

	if _, err := svc.Reclassify(ctx); err != nil {
		t.Fatal(err)
	}

	// Catalog: one appdb row, merged; MSSQL name untouched; non-public schema stays qualified.
	cat := map[string]CatalogEntry{}
	list, _, err := svc.List(ctx, CatalogFilter{Limit: 500})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range list {
		cat[e.DBName+"|"+e.Object] = e
	}
	if _, dup := cat["appdb|public.customers"]; dup {
		t.Fatalf("legacy key still listed: %+v", cat)
	}
	cu, ok := cat["appdb|customers"]
	if !ok || cu.Source != "manual" || cu.Level != sensitive.LevelCritical || cu.Note != "card numbers" || !hasAll(cu.Labels, "PCI", "PII") {
		t.Fatalf("merged catalog row: %+v", cu)
	}
	if cu.Events != 14 {
		t.Fatalf("events must count both spellings (1 DDL + 13 SELECT): %d", cu.Events)
	}
	if ms, ok := cat["crm|public.salary"]; !ok || ms.Note != "mssql row" {
		t.Fatalf("MSSQL row must stay as logged: %+v", cat)
	}
	if chRank(t, conn, "public.customers") != 0 || chRank(t, conn, "customers") == 0 {
		t.Fatalf("ClickHouse mirror: legacy rank %d, canonical rank %d", chRank(t, conn, "public.customers"), chRank(t, conn, "customers"))
	}

	// Groups.
	member := func(g int64, obj string) (src string, isNew bool, reviewedBy string, ok bool) {
		err := pg.QueryRow(`SELECT source, is_new, reviewed_by FROM qs_group_objects WHERE group_id=$1 AND db_name='appdb' AND obj=$2`, g, obj).Scan(&src, &isNew, &reviewedBy)
		return src, isNew, reviewedBy, err == nil
	}
	var legacyMembers int
	_ = pg.QueryRow(`SELECT count(*) FROM qs_group_objects WHERE obj='public.customers'`).Scan(&legacyMembers)
	if legacyMembers != 0 {
		t.Fatalf("legacy memberships left: %d", legacyMembers)
	}
	if _, isNew, rb, ok := member(all, "customers"); !ok || isNew || rb != "alice" {
		t.Fatalf("sens.all: review must survive the merge (ok=%v new=%v by=%q)", ok, isNew, rb)
	}
	if src, _, _, ok := member(crit, "customers"); !ok || src != groupSourceManual {
		t.Fatalf("sens.critical: pinned member must survive (%v %q)", ok, src)
	}
	if _, _, _, ok := member(pci, "customers"); ok {
		t.Fatal("class.pci: the false-positive decision must win over the rule member")
	}
	if _, _, _, ok := member(pii, "customers"); ok {
		t.Fatal("class.pii: excluded table must not come back")
	}
	var excl int
	_ = pg.QueryRow(`SELECT count(*) FROM qs_group_exclusions WHERE db_name='appdb' AND obj='customers' AND group_id IN ($1,$2)`, pci, pii).Scan(&excl)
	if excl != 2 {
		t.Fatalf("exclusions under the canonical key: %d", excl)
	}
	var mirrored uint64
	if err := conn.QueryRow(ctx, `SELECT count() FROM qs_group_objects FINAL WHERE active = 1 AND obj = 'public.customers'`).Scan(&mirrored); err != nil || mirrored != 0 {
		t.Fatalf("ClickHouse group mirror still has the legacy key: %d %v", mirrored, err)
	}

	// AI verdict: the user decision survives under the canonical key.
	var dec string
	var nv int
	_ = pg.QueryRow(`SELECT count(*) FROM sens_ai_verdicts WHERE db_name='appdb'`).Scan(&nv)
	if err := pg.QueryRow(`SELECT decision FROM sens_ai_verdicts WHERE source='log' AND db_name='appdb' AND object='customers' AND column_name='email'`).Scan(&dec); err != nil || dec != "false_positive" || nv != 1 {
		t.Fatalf("verdict: %q (%d rows) %v", dec, nv, err)
	}
	// Log finding renamed; exceptions follow log findings.
	var lf int
	_ = pg.QueryRow(`SELECT count(*) FROM log_findings WHERE db_name='appdb' AND obj='customers' AND rule_id='pci_pan' AND score=92`).Scan(&lf)
	if lf != 1 {
		t.Fatalf("log finding not merged: %d", lf)
	}
	exc := map[string]bool{}
	rows, err := pg.Query(`SELECT rule_id || '|' || source || '|' || object FROM sensitivity_rule_exceptions WHERE db_name='appdb'`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		exc[s] = true
	}
	rows.Close()
	if !exc["pii_phone|log|customers"] || exc["pii_phone|log|public.customers"] || !exc["pii_name|*|public.customers"] || !exc["pii_name|log|customers"] {
		t.Fatalf("exceptions: %v", exc)
	}

	// Idempotent: a second round finds nothing to merge and changes nothing.
	again, err := svc.mergePGSchemaDuplicates(ctx)
	if err != nil || again.changed() {
		t.Fatalf("second merge: %+v %v", again, err)
	}
	if _, err := svc.Reclassify(ctx); err != nil {
		t.Fatal(err)
	}
	if n := countCatalog(t, pg, "appdb", "customers"); n != 1 {
		t.Fatalf("appdb customers rows after second round: %d", n)
	}
	if n := countCatalog(t, pg, "appdb", "public.customers"); n != 0 {
		t.Fatalf("legacy row came back: %d", n)
	}

	// Access statistics: both spellings count for one table.
	ov, err := svc.Overview(ctx, 30, "medium")
	if err != nil {
		t.Fatal(err)
	}
	var top *ObjectAccess
	for i, o := range ov.TopObjects {
		if o.DBName == "appdb" && strings.Contains(o.Object, "customers") {
			if top != nil {
				t.Fatalf("customers listed twice in top objects: %+v", ov.TopObjects)
			}
			top = &ov.TopObjects[i]
		}
	}
	if top == nil || top.Object != "customers" || top.Events != 14 || top.Users != 2 || top.Ops["DDL"] != 1 {
		t.Fatalf("top object: %+v", top)
	}
	mx, err := svc.ObjectAccessMatrix(ctx, "appdb", "customers", 0)
	if err != nil {
		t.Fatal(err)
	}
	sawDDL := false
	for _, e := range mx {
		if e.User == "qs_app" && e.Op == "DDL" {
			sawDDL = true
		}
	}
	if !sawDDL {
		t.Fatalf("access matrix must include the schema-qualified DDL: %+v", mx)
	}

	// A client still sending the legacy name (API script, page opened before the update) edits the canonical row; MSSQL is untouched.
	if err := svc.SetManual(ctx, "appdb", "public.customers", sensitive.LevelHigh, []string{"PII"}, "api", "erin"); err != nil {
		t.Fatal(err)
	}
	if n := countCatalog(t, pg, "appdb", "public.customers"); n != 0 {
		t.Fatal("SetManual with the legacy name created a duplicate")
	}
	if got := svc.canonicalPGKey(ctx, "crm", "public.salary"); got != "public.salary" {
		t.Fatalf("MSSQL name canonicalised: %q", got)
	}

	// Alert scope: the DDL on public.customers is in scope of the canonical catalog key.
	var n uint64
	q := `SELECT count() FROM (` + objectOpInner(evRel{from: "global_db_activity_logs WHERE 1 = 1"}, "") + `) WHERE db_name = 'appdb' AND op = 'DDL' AND obj = 'customers' AND ` + sensitiveFilter(sensitive.LevelHigh)
	if err := conn.QueryRow(ctx, q).Scan(&n); err != nil || n != 1 {
		t.Fatalf("alert scope: %d %v", n, err)
	}
	var msObj string
	q = `SELECT any(obj) FROM (` + objectOpInner(evRel{from: "global_db_activity_logs WHERE 1 = 1"}, "") + `) WHERE db_name = 'crm'`
	if err := conn.QueryRow(ctx, q).Scan(&msObj); err != nil || msObj != "public.salary" {
		t.Fatalf("MSSQL object in alert rows: %q %v", msObj, err)
	}
}

func hasAll(have []string, want ...string) bool {
	set := map[string]bool{}
	for _, h := range have {
		set[h] = true
	}
	for _, w := range want {
		if !set[w] {
			return false
		}
	}
	return true
}

func countCatalog(t *testing.T, pg *sql.DB, dbName, obj string) int {
	t.Helper()
	var n int
	if err := pg.QueryRow(`SELECT count(*) FROM sensitive_catalog WHERE db_name=$1 AND obj=$2`, dbName, obj).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Log discovery now keys PostgreSQL objects canonically ("public.zz_registry" -> "zz_registry"); statements still name the table
// schema-qualified, and the evidence must be the same as before.
func TestAnalyzeObjectCanonicalPostgresNameSameEvidence(t *testing.T) {
	full, strict := logTestScanners(t)
	stmts := []string{
		`SELECT ref, national_no FROM public.zz_registry WHERE national_no = '10000000146'`,
		`SELECT ref FROM public.zz_registry WHERE national_no IN ('12345678950', '11111111110')`,
		`UPDATE public.zz_registry SET contact = 'ali@example.com' WHERE ref = 7`,
	}
	qual := analyzeObject(full, strict, mineObj("crm", "public.zz_registry", "POSTGRESQL", stmts...))
	canon := analyzeObject(full, strict, mineObj("crm", sensitive.CanonicalObject("POSTGRESQL", "public.zz_registry"), "POSTGRESQL", stmts...))
	if len(qual) == 0 || len(qual) != len(canon) {
		t.Fatalf("evidence differs: qualified %d, canonical %d", len(qual), len(canon))
	}
	for i := range qual {
		if qual[i].Column != canon[i].Column || qual[i].RuleID != canon[i].RuleID || qual[i].Matches != canon[i].Matches || canon[i].Obj != "zz_registry" {
			t.Fatalf("finding %d: %+v vs %+v", i, qual[i], canon[i])
		}
	}
}

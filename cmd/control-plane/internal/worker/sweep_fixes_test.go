// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/qubesight/control-plane/internal/testutil"
)

// If the zone abbreviation in the pgaudit prefix is resolved with time.Parse's "MST" pattern, a ZERO offset is invented for unknown abbreviations (EST, CEST, +03)
// and the time silently shifts. UTC/GMT and numeric offsets are resolved correctly; with an unknown abbreviation the time stays empty (the caller falls back to the CloudWatch time).
func TestParsePgAuditTimeZones(t *testing.T) {
	cases := []struct {
		in   string
		want string // UTC; "" = must not be resolved
	}{
		{"2026-10-27 09:00:00 UTC", "2026-10-27 09:00:00"},
		{"2026-10-27 09:00:00.123 GMT", "2026-10-27 09:00:00.123"},
		{"2026-10-27 12:00:00 +03", "2026-10-27 09:00:00"},
		{"2026-10-27 04:00:00 -05", "2026-10-27 09:00:00"},
		{"2026-10-27 14:30:00 +0530", "2026-10-27 09:00:00"},
		{"2026-10-27 14:30:00 +05:30", "2026-10-27 09:00:00"},
		{"2026-10-27 04:00:00 EST", ""},
		{"2026-10-27 11:00:00 CEST", ""},
		{"2026-10-27 11:00:00 +3", ""},
		{"2026-10-27 11:00:00 +99", ""},
	}
	for _, c := range cases {
		ts, ok := parsePgAuditTime(c.in)
		if c.want == "" {
			if ok {
				t.Errorf("%q çözülmemeli, %v verdi", c.in, ts)
			}
			continue
		}
		got := ts.UTC().Format("2006-01-02 15:04:05.999")
		if !ok || got != c.want {
			t.Errorf("%q → %q (ok=%v), beklenen %q", c.in, got, ok, c.want)
		}
	}
	// End to end: with an unknown zone SqlTimestamp stays empty; with UTC it is filled.
	line := "2026-10-27 04:00:00 EST:10.0.0.1(5432):app@orders:[42]:LOG:  AUDIT: SESSION,1,1,READ,SELECT,,,select 1;,<not logged>"
	if raw, ok := parsePgAuditLine(line); !ok || raw.SqlTimestamp != "" {
		t.Fatalf("EST zamanı uydurulmamalı: %q ok=%v", raw.SqlTimestamp, ok)
	}
	line = "2026-10-27 09:00:00 UTC:10.0.0.1(5432):app@orders:[42]:LOG:  AUDIT: SESSION,1,1,READ,SELECT,,,select 1;,<not logged>"
	if raw, ok := parsePgAuditLine(line); !ok || raw.SqlTimestamp != "2026-10-27 09:00:00.000" {
		t.Fatalf("UTC zamanı çözülmeli: %q ok=%v", raw.SqlTimestamp, ok)
	}
}

func dbAlertRows(recs ...map[string]any) *eventHubTestRows {
	return &eventHubTestRows{records: recs} // columns are read from the query
}

// DB_ALERT rules: an interrupted read or an unreadable row returns an error (the caller keeps the previous set); a single broken conditional rule is skipped.
func TestLoadDBAlertRulesKeepsPreviousOnIncompleteRead(t *testing.T) {
	good := map[string]any{"name": "r1", "regex_pattern": `{"query_category":"DDL"}`, "severity": "HIGH"}
	bad := map[string]any{"name": "bozuk", "regex_pattern": `{not json`, "severity": "LOW"}

	rules, err := loadDBAlertRules(context.Background(), fakeCfgQuery(&eventHubTestConn{rows: dbAlertRows(good, bad)}))
	if err != nil || len(rules) != 1 || rules[0].Name != "r1" {
		t.Fatalf("bozuk kural atlanmalı, öteki yüklenmeli: %+v %v", rules, err)
	}
	for _, kind := range []string{"iteration", "scan"} {
		rows := dbAlertRows(good)
		if kind == "iteration" {
			rows.iterationErr = errors.New("bağlantı koptu")
		} else {
			rows.scanErr = errors.New("okunamadı")
		}
		if rules, err := loadDBAlertRules(context.Background(), fakeCfgQuery(&eventHubTestConn{rows: rows})); err == nil {
			t.Fatalf("%s: eksik küme kabul edilmemeli: %+v", kind, rules)
		}
	}
	// refreshSharedDBAlertRules keeps the previous value on error.
	prev := []DBAlertRule{{Name: "önceki"}}
	prevShared := sharedDBAlertRules.Load()
	prevDB := configDB.Load()
	sharedDBAlertRules.Store(&prev)
	t.Cleanup(func() { sharedDBAlertRules.Store(prevShared); configDB.Store(prevDB) })
	SetConfigDB(nil)
	refreshSharedDBAlertRules(context.Background(), nil)
	if p := sharedDBAlertRules.Load(); p == nil || len(*p) != 1 || (*p)[0].Name != "önceki" {
		t.Fatalf("okunamayan kurallar öncekinin yerine geçmemeli: %+v", p)
	}
}

// A rule whose criteria payload cannot be parsed does not load the policy, the previous policy stays in effect: an IGNORE rule left with empty criteria matches every event
// and would drop all logs. Negative control: the same policy with valid criteria loads.
func TestIngestPolicyWithUndecodableCriteriaKeepsThePreviousPolicy(t *testing.T) {
	pg := testutil.Postgres(t)
	prevDB := configDB.Load()
	prevSnap := ingestPolicyPtr.Load()
	SetConfigDB(func() *sql.DB { return pg })
	t.Cleanup(func() { configDB.Store(prevDB); ingestPolicyPtr.Store(prevSnap) })
	ctx := context.Background()
	for _, q := range []string{
		`INSERT INTO ingest_policies (id, name, enabled) VALUES ('p1', 'Bozuk', TRUE)`,
		`INSERT INTO ingest_policy_rules (policy_id, rule_order, description, action, criteria) VALUES
			('p1', 1, 'her şeyi yoksayan bozuk kural', 'IGNORE', '{"field":"db_user"}')`,
	} {
		if _, err := pg.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	previous := &IngestPolicySnapshot{Name: "önceki", Source: "test"}
	ingestPolicyPtr.Store(previous)
	refreshIngestPolicy(ctx, nil)
	if ingestPolicyPtr.Load() != previous {
		t.Fatalf("bozuk kriterli politika yüklenmemeli: %+v", ingestPolicyPtr.Load())
	}
	if a, _ := EvaluateIngestAction(&RawLog{DbUser: "herkes"}); a != ActionLog {
		t.Fatalf("olay yazılmalı: %v", a)
	}
	// Negative control: when the criteria are fixed the policy loads.
	if _, err := pg.ExecContext(ctx, `UPDATE ingest_policy_rules SET criteria = '[{"field":"db_user","operator":"in_group","group":"yok"}]'`); err != nil {
		t.Fatal(err)
	}
	refreshIngestPolicy(ctx, nil)
	if snap := ingestPolicyPtr.Load(); snap == previous || snap.Name != "Bozuk" || len(snap.Rules) != 1 || len(snap.Rules[0].Criteria) != 1 {
		t.Fatalf("geçerli politika yüklenmeli: %+v", snap)
	}
}

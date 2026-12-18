// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// 2.0.95 lab finding: SQL injection was visible on the dashboard but there was no alarm rule. The security_detection kind catches the same
// rows as the dashboard's definition; the correlation (injection -> tampering within 10 min) produces a separate match.
func TestSecurityDetectionRuleMatchesDashboardDefinition(t *testing.T) {
	gm, conn := testGM(t)
	user := "SQLI_" + strings.ToUpper(uuid.NewString()[:6])
	other := "OK_" + strings.ToUpper(uuid.NewString()[:6])
	ip := fmt.Sprintf("10.66.%d.%d", time.Now().UnixNano()%250, time.Now().UnixNano()/3%250)
	at := time.Now().UTC().Add(-26 * time.Hour).Truncate(time.Second)
	b, err := conn.PrepareBatch(context.Background(), `INSERT INTO global_db_activity_logs (log_id, received_at, sql_timestamp, source, log_source, server_type,
		server_hostname, server_ip, db_name, db_user, client_ip, sql_query, verb, objects, request_type, source_program, session_id, succeeded, product)`)
	if err != nil {
		t.Fatal(err)
	}
	add := func(u, sqlText string, ts time.Time) {
		if err := b.Append(uuid.New(), ts, ts, "kafka:raw-db-logs", "pgaudit", "POSTGRESQL", "app-db", "10.0.0.9", "TRBENCH", u, ip, sqlText, "SELECT", "",
			"DB_SQL", "psql", "s1", "TRUE", "PostgreSQL"); err != nil {
			t.Fatal(err)
		}
	}
	add(user, "select * from ata.musteri where ad = '' or '1'='1' --", at)
	add(user, "select ad from ata.musteri where id = 1 union select null, usename from pg_user", at.Add(10*time.Second))
	add(user, "select pg_sleep(5)", at.Add(20*time.Second))
	add(user, "delete from ata.denetim_izi", at.Add(3*time.Minute)) // tampering (unconditional DELETE), 3 min after the injection
	add(other, "select * from ata.musteri where id = 5", at)        // ordinary
	add(other, "delete from ata.gecici", at.Add(time.Minute))       // tampering but no injection before it
	if err := b.Send(); err != nil {
		t.Fatal(err)
	}
	e := &AlertEngine{gm: gm, kinds: alertKinds()}
	rel := historyRel(at.Add(-time.Hour), at.Add(time.Hour))
	scope := fmt.Sprintf("sql_timestamp >= toDateTime64(%s, 3) AND sql_timestamp < toDateTime64(%s, 3)", chStr(at.Add(-2*time.Hour).Format("2006-01-02 15:04:05")), chStr(at.Add(time.Hour).Format("2006-01-02 15:04:05")))
	run := func(p map[string]any) evalResult {
		t.Helper()
		p["max_event_age_hours"] = 0
		r, err := e.securityDetectionOver(context.Background(), AlertRule{ID: "t", Kind: "security_detection", Params: p}, rel, 0, 0, scope)
		if err != nil {
			t.Fatal(err)
		}
		var mine evalResult
		for _, m := range r.Matches {
			if strings.Contains(m.Fingerprint, ip) {
				mine.Matches = append(mine.Matches, m)
			}
		}
		return mine
	}
	if r := run(map[string]any{"detector": "sqli_exploitation"}); len(r.Matches) != 1 || r.Matches[0].Count != 1 || r.Matches[0].Evidence["user"] != user {
		t.Fatalf("exploitation = %+v", r.Matches)
	}
	if r := run(map[string]any{"detector": "sqli_data"}); len(r.Matches) != 1 {
		t.Fatalf("data = %+v", r.Matches)
	}
	if r := run(map[string]any{"detector": "sqli_any"}); len(r.Matches) != 1 || r.Matches[0].Count != 3 {
		t.Fatalf("any = %+v", r.Matches)
	}
	if r := run(map[string]any{"detector": "sqli_any", "threshold": 4}); len(r.Matches) != 0 {
		t.Fatalf("threshold 4 = %+v", r.Matches)
	}
	if r := run(map[string]any{"detector": "sqli_command"}); len(r.Matches) != 0 {
		t.Fatalf("command = %+v", r.Matches)
	}
	r := run(map[string]any{"detector": "sqli_any", "followed_by": "tampering", "follow_minutes": 10})
	if len(r.Matches) != 1 || r.Matches[0].Evidence["user"] != user || !strings.Contains(r.Matches[0].RawSQL, "denetim_izi") || r.Matches[0].Evidence["prior_sql"] == "" {
		t.Fatalf("correlation = %+v", r.Matches)
	}
	if r := run(map[string]any{"detector": "sqli_any", "followed_by": "tampering", "follow_minutes": 1}); len(r.Matches) != 0 {
		t.Fatalf("correlation outside window = %+v", r.Matches)
	}
	if err := validateRuleParams(AlertRule{Kind: "security_detection", Params: map[string]any{"detector": "nope"}}); err == nil {
		if err := validateCatalogParams(AlertRule{Kind: "security_detection", Params: map[string]any{"detector": "nope"}}); err == nil {
			t.Fatal("unknown detector accepted")
		}
	}
	// Built-in rules: all six are defined, enabled and have English names.
	got := map[string]AlertRule{}
	for _, br := range builtinRules() {
		got[br.ID] = br
	}
	for _, id := range []string{"sqli-exploitation", "sqli-command", "sqli-data", "sqli-probing", "sqli-side-channel", "sqli-then-tampering"} {
		br, ok := got[id]
		if !ok || !br.Enabled || br.Kind != "security_detection" || builtinRuleEN[id][0] == "" {
			t.Fatalf("built-in %s = %+v", id, br)
		}
		if err := validateCatalogParams(br); err != nil {
			t.Fatalf("built-in %s params: %v", id, err)
		}
	}
}

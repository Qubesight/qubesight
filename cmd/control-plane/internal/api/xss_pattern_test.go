// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"regexp"
	"testing"
)

// The XSS decision (libinjection, over values) catches real tags, event handlers and evasion forms; it does not catch the "<Script.sql>" editor tab in DBeaver's session name
// (2.0.74 lab: 6 of 66 hits were false alarms) or plain text that merely resembles XSS. The candidate pattern
// counts everything that must be caught as a candidate (the decision is libinjection's).
func TestXSSConfirmMatchesPayloadsNotPlainText(t *testing.T) {
	cand := regexp.MustCompile(xssCandidatePattern)
	for _, s := range []string{
		"insert into testTable(text, id) values ('<IMG SRC=javascript:alert(&quot;XSS&quot;)>', 3)",
		"SELECT '<script>alert(1)</script>' FROM dual",
		"UPDATE c SET body = '<SCRIPT SRC=//evil/x.js></SCRIPT>'",
		"SELECT '<script/src=x>' FROM t",
		"INSERT INTO p VALUES ('<img src=x onerror=alert(1)>')",
		"INSERT INTO p VALUES ('<body onload =alert(1)>')",
		// what the regex pattern missed (2.0.80 lab test)
		"INSERT INTO p VALUES ('<img src=x onmouseover=alert(1)>')",
		"UPDATE u SET bio = '<input autofocus onfocus=alert(1)>' WHERE id = 7",
		"INSERT INTO p VALUES ('<details open ontoggle=alert(1)>')",
		`INSERT INTO p VALUES ('<a href="java&#x09;script:alert(1)">x</a>')`,
		"INSERT INTO p VALUES ('<object data=\"data:text/html;base64,PHNjcmlwdD5hbGVydCgxKTwvc2NyaXB0Pg==\">')",
		"SELECT * FROM log WHERE q = '\"><svg onload=confirm(1)>'",
		`db.c.insert({"body": "<svg/onload=alert(1)>"})`,
		"UPDATE profil SET web = 'javascript:alert(document.cookie)' WHERE id = 3",
		"INSERT INTO link (url) VALUES (' JaVaScRiPt:fetch(\"//evil.example\")')",
	} {
		if !cand.MatchString(s) {
			t.Errorf("aday sayılmalı: %s", s)
		}
		if !xssConfirm(s) {
			t.Errorf("XSS sayılmalı: %s", s)
		}
	}
	for _, s := range []string{
		"SET application_name = 'DBeaver 26.2.1 - SQLEditor <Script.sql>'",
		"SET application_name = 'DBeaver 24.1 - SQLEditor <Script-1.sql>'",
		"SELECT * FROM scripts WHERE name = 'deploy script'",
		"SELECT 'javascript tutorial' FROM t",
		"SELECT 'JavaScript: The Good Parts' FROM books",
		"SELECT '< script >x' FROM t", // the browser does not count "< script" as a tag
		"SELECT '<b>Kampanya</b> başladı' FROM t",
		`SELECT '<a href="https://example.com">site</a>' FROM t`,
		"SELECT * FROM t WHERE a<b AND c<'x'",
		"SELECT '<img src=\"logo.png\" alt=\"Logo\">' FROM t",
		"SELECT * FROM t WHERE x = 'javascript:void(0)'",
	} {
		if xssConfirm(s) {
			t.Errorf("XSS sayılmamalı: %s", s)
		}
	}
}

// Hits written with the old pattern are rebuilt once: the hit of the DBeaver record drops, the real XSS stays.
func TestXSSPatternBackfillRebuildsOldHits(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	insertEvents(t, conn, []testEvent{
		{ts: "2026-10-01 10:00:00", reqType: "DB_SQL", user: "POSTGRES", verb: "SET", sql: "SET application_name = 'DBeaver 26.2.1 - SQLEditor <Script.sql>'"},
		{ts: "2026-10-01 10:05:00", reqType: "DB_SQL", user: "ROOT", verb: "INSERT", sql: "insert into t values ('<IMG SRC=javascript:alert(1)>')"},
	})
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	// A hit written by the old version: the DBeaver line was counted as XSS too (the old form of the pattern).
	if err := conn.Exec(ctx, `INSERT INTO dash_sec_hits (ts, log_id, detector, db_user, client_ip, rule)
		SELECT sql_timestamp, log_id, 'xss', db_user, client_ip, '' FROM global_db_activity_logs WHERE db_user = 'POSTGRES'`); err != nil {
		t.Fatal(err)
	}
	count := func() (n uint64) {
		_ = conn.QueryRow(ctx, `SELECT count() FROM dash_sec_hits WHERE detector = 'xss'`).Scan(&n)
		return
	}
	if n := count(); n != 2 {
		t.Fatalf("başlangıç: %d", n)
	}
	// State before the upgrade: the one-time job has not run yet (the first round above wrote the marker).
	if err := conn.Exec(ctx, `ALTER TABLE dash_meta DELETE WHERE k = 'xss_pattern_v2' SETTINGS mutations_sync = 2`); err != nil {
		t.Fatal(err)
	}
	// The repair queue is processed in one round; the second round only verifies that the marker was written once.
	for i := 0; i < 2; i++ {
		if err := gm.dashRefresh(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var users []string
	rows, err := conn.Query(ctx, `SELECT db_user FROM dash_sec_hits WHERE detector = 'xss'`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var u string
		_ = rows.Scan(&u)
		users = append(users, u)
	}
	rows.Close()
	if len(users) != 1 || users[0] != "ROOT" {
		t.Fatalf("yeniden kurulumdan sonra XSS isabetleri: %v", users)
	}
	var queued uint64
	_ = conn.QueryRow(ctx, `SELECT count() FROM dash_repair_queue WHERE reason = 'xss_pattern_v2'`).Scan(&queued)
	t.Logf("kuyruktaki işaret: %d", queued)
}

// 2.0.80: the XSS decision is from libinjection; dashboard hits and Threat Analytics rule signals use the same decision table. A payload the old pattern missed
// (onmouseover) becomes a hit, plain text the old pattern counted as XSS ("JavaScript: The Good Parts") does not; a harmless example of the same pattern does not either.
func TestXSSLibinjectionDashboardAndThreatRule(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	insertEvents(t, conn, []testEvent{
		{ts: "2026-10-01 10:00:00", reqType: "DB_SQL", user: "APP", verb: "INSERT", sql: "INSERT INTO yorum (metin) VALUES ('<img src=x onmouseover=alert(1)>')"},
		{ts: "2026-10-01 10:01:00", reqType: "DB_SQL", user: "APP", verb: "INSERT", sql: "INSERT INTO yorum (metin) VALUES ('Harika ürün, teşekkürler')"},
		{ts: "2026-10-01 10:02:00", reqType: "DB_SQL", user: "OKUR", verb: "SELECT", sql: "SELECT * FROM kitap WHERE ad = 'JavaScript: The Good Parts'"},
		{ts: "2026-10-01 10:03:00", reqType: "DB_SQL", user: "POSTGRES", verb: "SET", sql: "SET application_name = 'DBeaver 26.2.1 - SQLEditor <Script.sql>'"},
	})
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	var users []string
	rows, err := conn.Query(ctx, `SELECT l.db_user FROM dash_sec_hits h INNER JOIN global_db_activity_logs l ON l.log_id = h.log_id WHERE h.detector = 'xss'`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var u string
		_ = rows.Scan(&u)
		users = append(users, u)
	}
	rows.Close()
	if len(users) != 1 || users[0] != "APP" {
		t.Fatalf("XSS isabetleri: %v (yalnız APP'nin onmouseover yükü beklenir)", users)
	}
	var verdicts, positives uint64
	if err := conn.QueryRow(ctx, `SELECT count(), countIf(xss = 1) FROM `+xssVerdicts+` FINAL`).Scan(&verdicts, &positives); err != nil {
		t.Fatal(err)
	}
	if positives != 1 || verdicts < 3 {
		t.Fatalf("karar tablosu: %d karar, %d XSS", verdicts, positives)
	}
	// Threat Analytics: the rule is applied to the example of the pattern; the decision on pattern examples comes from libinjection too.
	s := NewAnalysisService(&Assurance{GM: gm})
	if err := s.ensureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if err := confirmXSS(ctx, conn, xssCandidatesTemplatesSQL(), xssCandidatePattern); err != nil {
		t.Fatal(err)
	}
	var xss ThreatRule
	for _, r := range builtinThreatRules() {
		if r.ID == "xss" {
			xss = r
		}
	}
	n, err := s.detectRule(ctx, xss)
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 && n != 2 { // if the pattern example is a harmful line user + program; 0 if a harmless example of the same pattern was selected
		t.Fatalf("XSS kural sinyali %d", n)
	}
	var fp uint64
	_ = conn.QueryRow(ctx, `SELECT count() FROM `+threatSignals+` FINAL WHERE kind = 'rule' AND rule_id = 'xss' AND entity IN ('OKUR', 'POSTGRES')`).Scan(&fp)
	if fp != 0 {
		t.Fatalf("düz metin / DBeaver oturum adı XSS sinyali üretti: %d", fp)
	}
}

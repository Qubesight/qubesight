// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestAnalysisSignalsRulesAndNovelty(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	s := NewAnalysisService(&Assurance{GM: gm})
	if err := s.ensureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	day := 24 * time.Hour
	// Baseline: ROOT and APP have worked with the salary/personnel tables for 20 days.
	insertEvents(t, conn, []testEvent{
		{user: "ROOT", program: "SSMS", verb: "SELECT", sql: "SELECT ad, soyad, tutar FROM maas WHERE id = 5", tsAgo: 20 * day, receivedNow: true},
		{user: "ROOT", program: "SSMS", verb: "SELECT", sql: "SELECT ad, soyad FROM personel WHERE bolum = 'IT'", tsAgo: 19 * day, receivedNow: true},
		{user: "ROOT", program: "SSMS", verb: "UPDATE", sql: "UPDATE maas SET tutar = 10 WHERE id = 3", tsAgo: 18 * day, receivedNow: true},
		{user: "APP", program: "java", verb: "SELECT", sql: "SELECT ad, soyad, tutar FROM maas WHERE id = 7", tsAgo: 20 * day, receivedNow: true},
		{user: "APP", program: "java", verb: "SELECT", sql: "SELECT ad FROM personel WHERE id = 1", tsAgo: 19 * day, receivedNow: true},
		{user: "APP", program: "java", verb: "INSERT", sql: "INSERT INTO maas (id, tutar) VALUES (9, 100)", tsAgo: 18 * day, receivedNow: true},
		// New account: no baseline, produces no novelty signal.
		{user: "NEWBIE", program: "dbeaver", verb: "SELECT", sql: "SELECT * FROM gizli_tablo WHERE x = 1", tsAgo: day, receivedNow: true},
	})
	// In the last days: APP reads the same table with a small difference (close), ROOT runs an operating system command for the first time (far + rule).
	insertEvents(t, conn, []testEvent{
		{user: "APP", program: "java", verb: "SELECT", sql: "SELECT ad, soyad, tutar FROM maas WHERE bolum = 'IT'", tsAgo: 2 * day, receivedNow: true},
		{user: "ROOT", program: "SSMS", verb: "EXEC", sql: "EXEC master..xp_cmdshell 'whoami /all'", tsAgo: day, receivedNow: true},
		// ROOT looked at a new table 3 days ago and 1 day ago ran almost the same: the first pattern is compared only with those BEFORE it
		// (a later similar one does not make it "known").
		{user: "ROOT", program: "SSMS", verb: "SELECT", sql: "SELECT olay, kaynak FROM log_kayit WHERE seviye = 'HATA'", tsAgo: 3 * day, receivedNow: true},
		{user: "ROOT", program: "SSMS", verb: "SELECT", sql: "SELECT olay, kaynak FROM log_kayit WHERE seviye = 'UYARI' AND kaynak = 'x'", tsAgo: day, receivedNow: true},
	})
	// Custom rule: anything that touches the salary table (only the administrator writes; here through the service).
	custom := ThreatRule{ID: "custom_maas", Name: "Maaş tablosu", Severity: "low", Basis: "custom", Enabled: true}
	custom.cond = func(q *secQB) string { return q.re("sql_query", `(?i)\bmaas\b`) }
	if n, err := s.detectRule(ctx, custom); err != nil || n != 10 { // salary patterns: ROOT 2, APP 3; each for user and program
		t.Fatalf("özel kural isabeti %d (%v), beklenen 10", n, err)
	}

	s.tick(ctx) // indexes, applies the built-in rules and novelty
	sigs, counts, err := s.listSignals(ctx, signalQuery{Days: 0, Limit: 500}, append(builtinThreatRules(), custom))
	if err != nil {
		t.Fatal(err)
	}
	find := func(kind, rule, ek, entity, sqlPart string) *ThreatSignal {
		for i := range sigs {
			g := &sigs[i]
			if g.Kind == kind && g.RuleID == rule && g.EntityKind == ek && g.Entity == entity && strings.Contains(g.SampleSQL, sqlPart) {
				return g
			}
		}
		return nil
	}
	// Built-in rule: xp_cmdshell -> sqli_command, for user and program.
	if find(signalRule, "sqli_command", "user", "ROOT", "xp_cmdshell") == nil || find(signalRule, "sqli_command", "program", "SSMS", "xp_cmdshell") == nil {
		t.Fatalf("xp_cmdshell kural sinyali yok: %+v", sigs)
	}
	// Novelty (2.0.80, model-free): ROOT's first xp_cmdshell is high (OS command, far from what it knows); APP's new SELECT with a small difference is almost
	// the same as the known salary query ("info", hidden in the list). "info" signals are read separately.
	infos, _, err := s.listSignals(ctx, signalQuery{Days: 0, Limit: 500, Severity: "info"}, append(builtinThreatRules(), custom))
	if err != nil {
		t.Fatal(err)
	}
	all := append(append([]ThreatSignal{}, sigs...), infos...)
	findAll := func(entity, sqlPart string) *ThreatSignal {
		for i := range all {
			g := &all[i]
			if g.Kind == signalNewTemplate && g.EntityKind == "user" && g.Entity == entity && strings.Contains(g.SampleSQL, sqlPart) {
				return g
			}
		}
		return nil
	}
	far := find(signalNewTemplate, "", "user", "ROOT", "xp_cmdshell")
	near := findAll("APP", "bolum")
	if far == nil || near == nil {
		t.Fatalf("yenilik sinyalleri eksik: uzak=%v yakın=%v (%d sinyal)", far, near, len(all))
	}
	if !(far.Distance > near.Distance) || far.Severity != "high" || near.Severity == "high" || near.Severity == "medium" {
		t.Fatalf("yenilik puanı: uzak %+v / yakın %+v", far, near)
	}
	// The first log_kayit pattern is compared only with those BEFORE it; since it is an ordinary SELECT it is "low".
	if g := findAll("ROOT", "seviye = 'HATA'"); g == nil || g.Severity != "low" || strings.Contains(g.NearestTemplate, "log_kayit") {
		t.Fatalf("ilk log_kayit kalıbı sonradan gelen benzeriyle kıyaslanmamalı: %+v", g)
	}
	if g := findAll("ROOT", "UYARI"); g == nil || g.Severity == "high" || !strings.Contains(g.NearestTemplate, "log_kayit") {
		t.Fatalf("ikinci log_kayit kalıbı öncekine yakın olmalı: %+v", g)
	}
	if !strings.Contains(near.NearestTemplate, "maas") {
		t.Fatalf("en yakın bildik kalıp maaş sorgusu olmalı: %q", near.NearestTemplate)
	}
	// An account without a baseline and baseline patterns are not counted as novelty.
	if find(signalNewTemplate, "", "user", "NEWBIE", "gizli") != nil || find(signalNewTemplate, "", "user", "ROOT", "personel") != nil {
		t.Fatal("temel çizgisi olmayan hesap ya da temel çizgi kalıbı yenilik sayıldı")
	}
	// Custom rule: all the salary patterns (ROOT 2, APP 3) for user and program.
	if c := countSignals(sigs, signalRule, "custom_maas"); c != 10 {
		t.Fatalf("özel kural isabeti %d, beklenen 10", c)
	}
	if counts["high"] == 0 {
		t.Fatalf("önem sayıları: %v", counts)
	}

	// Second round: nothing changed; the signal count and the first detection moment stay the same.
	firstDetected := far.DetectedAt
	before := len(sigs)
	s.tick(ctx)
	sigs2, _, err := s.listSignals(ctx, signalQuery{Days: 0, Limit: 500}, append(builtinThreatRules(), custom))
	if err != nil {
		t.Fatal(err)
	}
	if len(sigs2) != before {
		t.Fatalf("ikinci tur sinyal sayısı %d, önce %d", len(sigs2), before)
	}
	sigs = sigs2
	if g := find(signalNewTemplate, "", "user", "ROOT", "xp_cmdshell"); g == nil || !g.DetectedAt.Equal(firstDetected) {
		t.Fatalf("ikinci turda ilk tespit anı değişti: %+v", g)
	}
	var dup int64
	if err := conn.QueryRow(ctx, `SELECT count() - uniqExact(kind, rule_id, entity_kind, entity, template_hash) FROM `+threatSignals+` FINAL`).Scan(&dup); err != nil || dup != 0 {
		t.Fatalf("yinelenen sinyal: %d (%v)", dup, err)
	}
	// When the same pattern runs again the rule signal's last-seen and event count are updated (the first detection moment is kept).
	insertEvents(t, conn, []testEvent{{user: "ROOT", program: "SSMS", verb: "EXEC", sql: "EXEC master..xp_cmdshell 'dir'", tsAgo: time.Hour, receivedNow: true}})
	ruleBefore := find(signalRule, "sqli_command", "user", "ROOT", "xp_cmdshell")
	s.tick(ctx)
	sigs, _, _ = s.listSignals(ctx, signalQuery{Days: 0, Limit: 500}, builtinThreatRules())
	ruleAfter := find(signalRule, "sqli_command", "user", "ROOT", "xp_cmdshell")
	if ruleAfter == nil || ruleAfter.Events != 2 || !ruleAfter.LastSeen.After(ruleBefore.LastSeen) || !ruleAfter.DetectedAt.Equal(ruleBefore.DetectedAt) {
		t.Fatalf("kural sinyali güncellenmedi: önce %+v sonra %+v", ruleBefore, ruleAfter)
	}

	// In the cluster an old-code node (no calibration version, calib = 0) rewrites a novelty signal with the old rules and a newer time:
	// the next round deletes it and writes it with the new calibration.
	if err := conn.Exec(ctx, `INSERT INTO `+threatSignals+` (kind, rule_id, entity_kind, entity, template_hash, severity, score, distance, nearest_hash, first_seen, last_seen, events, detected_at, updated_at)
		SELECT kind, rule_id, entity_kind, entity, template_hash, 'medium', score, distance, nearest_hash, first_seen, last_seen, events, detected_at, now64(3) + INTERVAL 1 MINUTE
		FROM `+threatSignals+` FINAL WHERE kind = ? AND entity = 'ROOT' AND severity = 'high'`, signalNewTemplate); err != nil {
		t.Fatal(err)
	}
	var stale, calibOK uint64
	_ = conn.QueryRow(ctx, `SELECT countIf(calib < ?), countIf(calib = ?) FROM `+threatSignals+` FINAL WHERE kind = ?`, noveltyCalib, noveltyCalib, signalNewTemplate).Scan(&stale, &calibOK)
	if stale == 0 {
		t.Fatal("eski kalibrasyonlu satır görünmeli (test kurulumu)")
	}
	s.tick(ctx)
	_ = conn.QueryRow(ctx, `SELECT countIf(calib < ?) FROM `+threatSignals+` FINAL WHERE kind = ?`, noveltyCalib, signalNewTemplate).Scan(&stale)
	sigs, _, _ = s.listSignals(ctx, signalQuery{Days: 0, Limit: 500}, builtinThreatRules())
	if g := find(signalNewTemplate, "", "user", "ROOT", "xp_cmdshell"); stale != 0 || g == nil || g.Severity != "high" {
		t.Fatalf("eski kalibrasyonlu sinyal düzeltilmedi: eski=%d %+v", stale, g)
	}
}

func countSignals(sigs []ThreatSignal, kind, rule string) int {
	n := 0
	for _, g := range sigs {
		if g.Kind == kind && g.RuleID == rule {
			n++
		}
	}
	return n
}

func TestValidateRuleInput(t *testing.T) {
	ok := ruleInput{Name: "Maaş", Pattern: `(?i)\bmaas\b`, Severity: "high"}
	if err := validateRuleInput(ok, true); err != nil {
		t.Fatal(err)
	}
	for name, in := range map[string]ruleInput{
		"boş ad":          {Pattern: "x"},
		"RE2 dışı":        {Name: "a", Pattern: `(a)\1`},
		"bilinmeyen önem": {Name: "a", Pattern: "x", Severity: "critical"},
		"boş ifade":       {Name: "a", Pattern: "  "},
	} {
		if validateRuleInput(in, true) == nil {
			t.Errorf("%s kabul edildi", name)
		}
	}
}

func TestNoveltySeverityCalibration(t *testing.T) {
	cases := []struct {
		d      float64
		recent int
		risk   int
		want   string
	}{
		{0.05, 0, 3, "info"}, {0.6, 0, 0, "info"}, // almost identical / session command
		{0.3, 0, 1, "low"}, {0.3, 0, 2, "medium"}, {0.3, 0, 3, "high"},
		{0.3, 12, 3, "medium"}, {0.3, 12, 2, "low"}, {0.3, 12, 1, "low"},
		{0.3, 20, 3, "low"}, {0.9, 300, 3, "low"},
	}
	for _, c := range cases {
		if got, _ := noveltySeverity(c.d, c.recent, c.risk, false); got != c.want {
			t.Errorf("noveltySeverity(%v, %d, risk %d) = %s, beklenen %s", c.d, c.recent, c.risk, got, c.want)
		}
	}
	if got, _ := noveltySeverity(0.6, 0, 3, true); got != "low" {
		t.Fatalf("servis hesabı: %s", got)
	}
}

// 2.0.80: the risk class from what the pattern does (examples from the high/medium novelty signals in the lab).
func TestNoveltyRiskClasses(t *testing.T) {
	for q, want := range map[string]int{
		"ALTER SERVER ROLE [sysadmin] ADD MEMBER [demo]":            3,
		"GRANT ALL PRIVILEGES ON *.* TO ?@? WITH GRANT OPTION":      3,
		"create user SA IDENTIFIED BY ***********":                  3,
		"DROP TABLE IF EXISTS log_test_tablosu":                     3,
		"TRUNCATE TABLE Persons;":                                   3,
		"update custome set id=?":                                   3,
		"SELECT ? AS test, pg_sleep(?)":                             3,
		"EXEC master..xp_cmdshell ?":                                3,
		"test.$cmd.createUser({?:?..:**********})":                  3,
		"UPDATE #tmp_role_member_ids SET role_id = id":              2,
		"DELETE FROM Persons WHERE PersonID = ?;":                   2,
		"CREATE TABLE customers (customer_id varchar2(?) NOT NULL)": 2,
		"SELECT count(*) from mysql.user where Shutdown_priv = ?":   2,
		"select * from dba_users":                                   2,
		"SELECT name FROM sys.databases;":                           2,
		"SELECT ad, soyad FROM personel WHERE bolum = ?":            1,
		"desc musteri":                          0,
		"select @@trancount":                    0,
		"BEGIN":                                 0,
		"select version()":                      0,
		"SELECT current_schema(),session_user":  1, // two columns: an ordinary query
		"alter session set NLS_DATE_LANGUAGE=?": 0,
		"select pg_is_in_recovery()":            0,
	} {
		if got := noveltyRisk(q); got != want {
			t.Errorf("noveltyRisk(%q) = %d, beklenen %d", q, got, want)
		}
	}
}

func TestNoveltySessionAndServiceCalibration(t *testing.T) {
	for _, q := range []string{"SET SHOWPLAN_TEXT OFF", "set ansi_padding on", "DECLARE @i bigint", "  USE master", "BEGIN TRAN", "COMMIT", "SESSION_STARTED", "SHOW VARIABLES LIKE ?"} {
		if !noveltySessionRE.MatchString(q) {
			t.Errorf("oturum/ayar sayılmalı: %q", q)
		}
	}
	for _, q := range []string{"SELECT * FROM maas", "SETTINGS_UPDATE x", "BEGIN DROP TABLE x END", "SHOW TABLES", "UPDATE t SET a = 1", "EXEC xp_cmdshell ?"} {
		if noveltySessionRE.MatchString(q) {
			t.Errorf("oturum/ayar sayılmamalı: %q", q)
		}
	}
	for _, e := range []string{`NT SERVICE\SQLTELEMETRY`, `NT SERVICE\SQLTELEMETRY (OS USER)`, "SQLSERVERCEIP", "SQLCEIP.EXE", "GUARDIUM", `NT AUTHORITY\SYSTEM`} {
		if !noveltyServiceRE.MatchString(e) {
			t.Errorf("servis hesabı sayılmalı: %q", e)
		}
	}
	for _, e := range []string{"ROOT", "SA", "alexadmin", "APP"} {
		if noveltyServiceRE.MatchString(e) {
			t.Errorf("servis hesabı sayılmamalı: %q", e)
		}
	}
}

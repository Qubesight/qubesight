// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// 2. The error texts of the "Restore missing days from the archive" job are bilingual too: in an old record or a raw Go error error_en is a copy of the Turkish; there is no Turkish in the English output.
func TestRestoreMissingJobErrorsAreEnglishInEnglishOutput(t *testing.T) {
	j := ColdRestoreJob{State: "failed", Error: "20261203 günü yüklenemedi: kilitli depo (soğuk katman) ayarı yok", ErrorEN: "20261203 günü yüklenemedi: kilitli depo (soğuk katman) ayarı yok",
		Days: []restoreDayState{
			{Day: "20261203", State: "failed", Error: "20261203 günü yüklenemedi: ham hata", ErrorEN: "20261203 günü yüklenemedi: ham hata"},
			{Day: "20261204", State: "failed", Error: "bu gün başka", ErrorEN: "this day failed"},
			{Day: "20261205", State: "done"},
		}}
	raw, err := json.Marshal(j)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		ErrorEN string `json:"error_en"`
		Days    []struct {
			Day     string `json:"day"`
			ErrorEN string `json:"error_en"`
		} `json:"days"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if out.ErrorEN == "" || textLooksTurkish(out.ErrorEN) {
		t.Fatalf("job error_en: %q", out.ErrorEN)
	}
	for _, d := range out.Days {
		switch d.Day {
		case "20261203":
			if d.ErrorEN == "" || textLooksTurkish(d.ErrorEN) {
				t.Fatalf("day error_en: %q", d.ErrorEN)
			}
		case "20261204":
			if d.ErrorEN != "this day failed" {
				t.Fatalf("doğru İngilizce korunmalı: %q", d.ErrorEN)
			}
		case "20261205":
			if d.ErrorEN != "" {
				t.Fatalf("hatasız gün: %q", d.ErrorEN)
			}
		}
	}
	if j.Days[0].ErrorEN != "20261203 günü yüklenemedi: ham hata" {
		t.Fatal("kayıtlı değer değişmemeli")
	}
}

// 3(b). Pre-drop protection: a month containing a day that has rows in the table that are NOT in the archive is not dropped; it says the day and the difference. It is allowed once the archive catches up (approved completion).
// Even if the day check is shown "ok and fresh" (a stale record) the independent count check rejects.
func TestColdDropRefusesMonthWhenATableDayHasMoreRowsThanTheArchive(t *testing.T) {
	e := newLateEnv(t)
	e.stopMerges(t)
	part := e.old.Format("200601")
	e.sealedShortDay(t, 4) // table 7 rows, archive 3
	e.verifyAround(t, e.b)
	// The check itself would already find the violation; we set up a stale/wrong "ok" record by hand: so that only the count check remains.
	for _, q := range []string{
		`UPDATE cold_blocks SET status = 'ok', violation = NULL, detail = ''`,
		`UPDATE cold_day_checks SET status = 'ok', violation = NULL, hot_mod_at = NOW() + interval '1 hour'`,
	} {
		if _, err := e.s.db().ExecContext(e.ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	ok, why := e.s.hotDropAllowed(e.ctx, e.cfg, part, true)
	if ok || !strings.Contains(why, e.day) || !strings.Contains(why, "7/3 (+4)") || !strings.Contains(why, "toplam 4 satır fazla") {
		t.Fatalf("fazla satırlı gün düşürmeyi gün ve farkla reddetmeli: %v %q", ok, why)
	}
	if en := coldTextEN(why); en == "" || textLooksTurkish(en) || !strings.Contains(en, "7/3 (+4)") {
		t.Fatalf("neden İngilizce de okunmalı: %q", en)
	}
	// The last check the lifecycle uses (DropPlan) also rejects and says the same reason.
	if ok, why := e.s.DropPlan(e.ctx, part); ok || !strings.Contains(why, e.day) {
		t.Fatalf("DropPlan reddetmeli: %v %q", ok, why)
	}
	// The archive catches up: administrator-approved completion -> verification -> allowed.
	e.verifyAround(t, e.b)
	if rec := e.complete("admin", map[string]any{"scope": "day", "day": e.day, "expected_rows": 4, "expected_digest": e.dayDigestOf(t, e.day), "note": "tamamla"}); rec.Code != 202 {
		t.Fatalf("onay: %d %s", rec.Code, rec.Body.String())
	}
	for i := 0; i < 8; i++ {
		e.tick(t)
		e.verifyAround(t, e.b)
		if _, rows := e.dayBatches(t, e.day); rows == 7 && e.checkStatus(t, e.day) == "ok" {
			break
		}
	}
	e.verifyAround(t, e.b)
	if ok, why := e.s.hotDropAllowed(e.ctx, e.cfg, part, true); !ok {
		t.Fatalf("arşiv yetişince ay düşürülebilmeli: %s", why)
	}
	if ok, why := e.s.hotDropRowCountCheck(e.ctx, part, []string{e.day}); !ok {
		t.Fatalf("sayılar eşit: %s", why)
	}
	_ = time.Now
}

// 3. Rows in sealed quarantine (lab 3 Dec: 12,602 <-> 12,579 = 10+10+3) prevent reading the day from the table (rows not in the archive would be visible) but the reason is stated clearly;
// if there is no quarantine the plain count reason remains.
func TestTableProofNamesSealedQuarantineAsTheCauseOfTheDifference(t *testing.T) {
	e := newTblEnv(t)
	e.seed()
	// 3 rows on 31 Aug not taken into the archive (the same day, in the table, absent in the sim archive).
	for i := 0; i < 3; i++ {
		e.exec(`INSERT INTO global_db_activity_logs (log_id, received_at, sql_timestamp, request_type, db_user, client_ip, verb, sql_query, source)
			VALUES (generateUUIDv4(), now64(3) - toIntervalSecond(?), '2026-08-31 12:00:0' || toString(?), 'DB_SQL', 'q', '192.0.2.3', 'SELECT', 'select 1 /* quarantined */', 'qs138z')`, 700+i, i)
	}
	e.exec("OPTIMIZE TABLE global_db_activity_logs FINAL")
	if err := e.s.ProveDay(e.ctx, "20260831"); err != nil {
		t.Fatal(err)
	}
	r, _ := e.proofOf("20260831")
	if r.proven || !strings.HasPrefix(r.reason, "tablo özeti arşivle tutmuyor (tablo ") || strings.Contains(r.reason, "karantina") {
		t.Fatalf("karantinasız fark düz sayı nedeni vermeli: %+v", r)
	}
	if _, err := e.pg.ExecContext(e.ctx, `INSERT INTO cold_late_exceptions (scope, day, rows, digest, decided_by, note, violation, scope_key, state, days)
		VALUES ('block', '20260831', 3, '3:1:1', 'admin', 'test', '{}'::jsonb, 'k1', 'sealed', ARRAY['20260831'])`); err != nil {
		t.Fatal(err)
	}
	// The proof is not retried with the same fingerprint and signature: delete the record and prove again.
	if _, err := e.pg.ExecContext(e.ctx, `DELETE FROM cold_day_table_proof WHERE day = '20260831'`); err != nil {
		t.Fatal(err)
	}
	if err := e.s.ProveDay(e.ctx, "20260831"); err != nil {
		t.Fatal(err)
	}
	r, _ = e.proofOf("20260831")
	if r.proven || !strings.Contains(r.reason, "3 satır var: hepsi mühürlü karantinada (yönetici kararı #") {
		t.Fatalf("neden karantinayı söylemeli: %+v", r)
	}
	if en := coldTextEN(r.reason); en == "" || textLooksTurkish(en) || !strings.Contains(en, "sealed quarantine") {
		t.Fatalf("İngilizce neden: %q", en)
	}
}

// 2.0.140 lab5, B3: -cold-drop-plan lists EVERY guard with its verdict, in both languages, not only the first refusal. Two guards refuse here (the long-term lock
// of a daily file is missing, and the table holds more rows than the archive); the first refusal is still the one hotDropAllowed reports.
func TestDropPlanListsEveryGuardWhenTwoRefuse(t *testing.T) {
	e := newLateEnv(t)
	part := e.old.Format("200601")
	e.sealedShortDay(t, 4) // table 7 rows, archive 3
	e.verifyAround(t, e.b)
	for _, q := range []string{
		`UPDATE cold_blocks SET status = 'ok', violation = NULL, detail = ''`,
		`UPDATE cold_day_checks SET status = 'ok', violation = NULL, hot_mod_at = NOW() + interval '1 hour'`,
		`UPDATE cold_days SET retain_until = NULL`,
	} {
		if _, err := e.s.db().ExecContext(e.ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	res := e.s.DropPlanReport(e.ctx, part)
	if res.Allowed || res.Month != part {
		t.Fatalf("the month must be refused: %+v", res)
	}
	verdict := map[string]DropPlanCheck{}
	for _, c := range res.Checks {
		verdict[c.ID] = c
		if c.Name == "" || c.NameEN == "" || textLooksTurkish(c.NameEN) {
			t.Errorf("guard %s needs a Turkish and an English name: %q / %q", c.ID, c.Name, c.NameEN)
		}
		if c.Verdict == "refuse" && (c.Reason == "" || c.ReasonEN == "" || textLooksTurkish(c.ReasonEN)) {
			t.Errorf("guard %s: a refusal needs a reason in both languages: %q / %q", c.ID, c.Reason, c.ReasonEN)
		}
	}
	if l := verdict[dgLongLock]; l.Verdict != "refuse" || !strings.Contains(l.Reason, "uzun kilidi henüz kurulmadı") {
		t.Fatalf("long-term lock guard: %+v", l)
	}
	if r := verdict[dgRowCount]; r.Verdict != "refuse" || !strings.Contains(r.Reason, "7/3 (+4)") || !strings.Contains(r.ReasonEN, "7/3 (+4)") {
		t.Fatalf("row-count guard must refuse too, with the day and the difference: %+v", r)
	}
	for _, id := range []string{dgStoreEnabled, dgBlocksExported, dgBlockStatus, dgDayStatus} {
		if verdict[id].Verdict != "pass" {
			t.Errorf("guard %s must pass: %+v", id, verdict[id])
		}
	}
	for _, id := range []string{"replica_sync", dgExportBacklog, dgBlocksMerged, dgDayChecks, dgQuarantineRows, "store_live"} {
		if _, ok := verdict[id]; !ok {
			t.Errorf("guard %s missing from the plan", id)
		}
	}
	refused := 0
	for _, c := range res.Checks {
		if c.Verdict == "refuse" {
			refused++
		}
	}
	if refused < 2 {
		t.Fatalf("an operator must see all reasons at once: %d refusals", refused)
	}
	// the old single answer is unchanged: the first refusal in guard order, and the plan names the same one
	ok, why := e.s.hotDropAllowed(e.ctx, e.cfg, part, true)
	if ok || !strings.Contains(why, "uzun kilidi henüz kurulmadı") || res.Reason != why {
		t.Fatalf("hotDropAllowed keeps reporting the first refusal: %v %q / plan %q", ok, why, res.Reason)
	}
	// the JSON keeps the old fields and adds the English reason and the list
	raw, _ := json.Marshal(res)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	for _, k := range []string{"month", "allowed", "reason", "reason_en", "checks"} {
		if _, ok := m[k]; !ok {
			t.Errorf("JSON lacks %q", k)
		}
	}
}

// 2.0.140 lab5, B2: a day recorded as unproven by an older evaluator ("tp-v2", reason text written before the sealed-quarantine wording) is evaluated again
// without any change of signature or fingerprint, and its reason is replaced (the lab's 2026-12-03 case). A recorded unproven day whose last evaluation is old
// is evaluated again too (a quarantine decision taken later changes the reason although nothing else did); work per run is bounded.
func TestUnprovenDaysAreEvaluatedAgain(t *testing.T) {
	e := newTblEnv(t)
	e.seed()
	oldDelay, oldPause := dayVerifyStartDelay, dayVerifyPause
	dayVerifyStartDelay, dayVerifyPause = 0, 0
	t.Cleanup(func() { dayVerifyStartDelay, dayVerifyPause = oldDelay, oldPause; resetProveQueue() })
	resetProveQueue()
	for i := 0; i < 3; i++ {
		e.exec(`INSERT INTO global_db_activity_logs (log_id, received_at, sql_timestamp, request_type, db_user, client_ip, verb, sql_query, source)
			VALUES (generateUUIDv4(), now64(3) - toIntervalSecond(?), '2026-08-31 12:00:0' || toString(?), 'DB_SQL', 'q', '192.0.2.3', 'SELECT', 'select 1 /* quarantined */', 'qs138z')`, 700+i, i)
	}
	e.exec("OPTIMIZE TABLE global_db_activity_logs FINAL")
	if err := e.s.ProveDay(e.ctx, "20260831"); err != nil {
		t.Fatal(err)
	}
	r, _ := e.proofOf("20260831")
	if r.proven || r.ver != unprovenProofVer || !strings.HasPrefix(r.reason, "tablo özeti arşivle tutmuyor (tablo ") {
		t.Fatalf("setup: unproven with the current evaluator: %+v", r)
	}
	oldReason := r.reason
	// The lab's state: written by the evaluator before the fix (version tp-v2) while a sealed decision for the day exists.
	if _, err := e.pg.ExecContext(e.ctx, `INSERT INTO cold_late_exceptions (scope, day, rows, digest, decided_by, note, violation, scope_key, state, days)
		VALUES ('block', '20260831', 3, '3:1:1', 'admin', 'test', '{}'::jsonb, 'k1', 'sealed', ARRAY['20260831'])`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pg.ExecContext(e.ctx, `UPDATE cold_day_table_proof SET proof_ver = $1 WHERE day = '20260831'`, tableProofVersion); err != nil {
		t.Fatal(err)
	}
	// nothing changed in the signature or the fingerprint: the sweep (and the watcher) must still pick the day up
	if n := e.s.QueueUnprovenDays(e.ctx); n == 0 {
		t.Fatal("an unproven day recorded by an older evaluator must be queued again")
	}
	for i := 0; i < 20 && e.s.proveNext(); i++ {
	}
	r, _ = e.proofOf("20260831")
	if r.proven || r.ver != unprovenProofVer || r.reason == oldReason || !strings.Contains(r.reason, "hepsi mühürlü karantinada (yönetici kararı #") {
		t.Fatalf("the reason must be replaced by the sealed-quarantine wording: %+v", r)
	}
	if en := tableProofReasonEN(r.reason); en == "" || textLooksTurkish(en) || !strings.Contains(en, "sealed quarantine") {
		t.Fatalf("English reason: %q", en)
	}
	sum, err := e.s.a.ArchiveSummary(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, u := range sum.UnprovenDays {
		if u.Day == "2026-08-31" {
			found = true
			if u.Reason != r.reason || u.ReasonEN == "" || textLooksTurkish(u.ReasonEN) {
				t.Errorf("summary reason in both languages: %+v", u)
			}
		}
	}
	if !found {
		t.Fatalf("the summary lists the unproven day with its reason: %+v", sum.UnprovenDays)
	}
	// current version and young evaluation: left alone; an old evaluation is picked again
	if got := e.s.staleUnprovenDays(e.ctx, e.s.tableStateNow(e.ctx, true).node, tableUnprovenRecheckEvery, 10); len(got) != 0 {
		t.Fatalf("a freshly evaluated unproven day is not picked: %v", got)
	}
	if _, err := e.pg.ExecContext(e.ctx, `UPDATE cold_day_table_proof SET verified_at = NOW() - interval '30 hours' WHERE day = '20260831'`); err != nil {
		t.Fatal(err)
	}
	got := e.s.staleUnprovenDays(e.ctx, e.s.tableStateNow(e.ctx, true).node, tableUnprovenRecheckEvery, 10)
	if len(got) != 1 || got[0] != "20260831" {
		t.Fatalf("an old evaluation is picked: %v", got)
	}
	if got := e.s.staleUnprovenDays(e.ctx, e.s.tableStateNow(e.ctx, true).node, tableUnprovenRecheckEvery, 0); len(got) != 0 {
		t.Fatalf("work per run is bounded: %v", got)
	}
	// a day that was recorded unproven by the older evaluator but is provable gets proven when it is evaluated again
	e.proveAll()
	if r, _ := e.proofOf("20260828"); !r.proven {
		t.Fatalf("setup: seeded day is provable: %+v", r)
	}
	if _, err := e.pg.ExecContext(e.ctx, `UPDATE cold_day_table_proof SET proven = FALSE, proof_ver = $1, reason = 'tablo özeti arşivle tutmuyor (tablo 5 satır, arşiv 4 satır)' WHERE day = '20260828'`, tableProofVersion); err != nil {
		t.Fatal(err)
	}
	resetProveQueue()
	if n := e.s.QueueUnprovenDays(e.ctx); n == 0 {
		t.Fatal("the stale unproven record must be queued")
	}
	for i := 0; i < 20 && e.s.proveNext(); i++ {
	}
	if r, _ := e.proofOf("20260828"); !r.proven || r.ver != tableProofVersion {
		t.Fatalf("a day that became provable must be proven: %+v", r)
	}
}

// pgStateHash: the content of every table of the test database (row text, ordered) as one hash per table.
func pgStateHash(t *testing.T, e lateEnv) map[string]string {
	t.Helper()
	rows, err := e.s.db().QueryContext(e.ctx, `SELECT table_name FROM information_schema.tables WHERE table_schema = current_schema() AND table_type = 'BASE TABLE' ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	rows.Close()
	out := map[string]string{}
	for _, n := range names {
		var h sql.NullString
		if err := e.s.db().QueryRowContext(e.ctx, `SELECT md5(string_agg(x::text, '|' ORDER BY x::text)) FROM "`+n+`" x`).Scan(&h); err != nil {
			t.Fatalf("%s: %v", n, err)
		}
		out[n] = h.String
	}
	return out
}

// 2.0.140 lab6, F4: -cold-drop-plan is strictly read-only. A day without a verification record used to be queued for verification by the plan ("verification was
// queued", then day_status refused until the next run). The plan now reports "verification has not run" as its verdict and writes nothing: no table of the
// metadata database changes (jobs, proof and check tables included), and the real drop guard still queues the verification.
func TestDropPlanWritesNothingAndReportsVerificationNotRun(t *testing.T) {
	e := newLateEnv(t)
	e.stopMerges(t)
	part := e.old.Format("200601")
	e.lateTestRows(t, 3, e.old, e.old.Add(time.Minute), "A")
	e.sealDay(t)
	e.verifyAround(t, e.b)
	dayC := e.old.AddDate(0, 0, 1)
	keyC := dayC.Format("20060102")
	e.lateTestRows(t, 2, dayC, e.old.Add(2*time.Minute), "NEWDAY") // an event day with no verification record
	before := pgStateHash(t, e)
	res := e.s.DropPlanReport(e.ctx, part)
	after := pgStateHash(t, e)
	for tbl, h := range before {
		if after[tbl] != h {
			t.Errorf("the plan changed table %s", tbl)
			if tbl == "system_settings" {
				rs, _ := e.s.db().QueryContext(e.ctx, `SELECT key, left(value::text, 150), updated_at FROM system_settings ORDER BY updated_at DESC LIMIT 4`)
				for rs.Next() {
					var k, v, u string
					_ = rs.Scan(&k, &v, &u)
					t.Logf("settings: %s = %s (%s)", k, v, u)
				}
				rs.Close()
			}
		}
	}
	var n int
	if err := e.s.db().QueryRowContext(e.ctx, `SELECT count(*) FROM cold_day_checks WHERE day = $1`, keyC).Scan(&n); err != nil || n != 0 {
		t.Fatalf("the plan must not queue the day for verification: %d %v", n, err)
	}
	var dc DropPlanCheck
	for _, c := range res.Checks {
		if c.ID == dgDayChecks {
			dc = c
		}
	}
	if res.Allowed || dc.Verdict != "refuse" || !strings.Contains(dc.Reason, "doğrulama çalışmadı") || strings.Contains(dc.Reason, "sıraya alındı") ||
		dc.ReasonEN == "" || textLooksTurkish(dc.ReasonEN) || !strings.Contains(dc.ReasonEN, "has not run") {
		t.Fatalf("the verdict must say the verification has not run, in both languages: %+v", dc)
	}
	// the real guard (the drop itself) still queues the day
	if ok, why := e.s.HotDropAllowed(e.ctx, e.cfg, part); ok || !strings.Contains(why, "sıraya alındı") {
		t.Fatalf("the real guard keeps queueing the verification: %v %q", ok, why)
	}
	if err := e.s.db().QueryRowContext(e.ctx, `SELECT count(*) FROM cold_day_checks WHERE day = $1`, keyC).Scan(&n); err != nil || n != 1 {
		t.Fatalf("the real guard queued the day: %d %v", n, err)
	}
}

// 2.0.140 lab6, F5: a day that is exported as block files but not yet merged into its daily file has no daily file; the row-count guard used to print
// "table/archive 11678/0" for it, which reads as "the archive holds none". It now says the day is not yet merged (pending block files counted), in both languages.
func TestDropPlanRowCountSaysNotYetMergedInsteadOfZeroInArchive(t *testing.T) {
	e := newLateEnv(t)
	part := e.old.Format("200601")
	e.lateTestRows(t, 3, e.old, e.old.Add(time.Minute), "A")
	e.tick(t) // exported as a block file; not verified, not merged into a daily file
	if n, _ := e.dayBatches(t, e.day); n != 0 {
		t.Fatalf("setup: no daily file yet: %d", n)
	}
	res := e.s.DropPlanReport(e.ctx, part)
	var rc DropPlanCheck
	for _, c := range res.Checks {
		if c.ID == dgRowCount {
			rc = c
		}
	}
	if rc.Verdict != "refuse" {
		t.Fatalf("the row-count guard refuses a day without a daily file: %+v", rc)
	}
	if strings.Contains(rc.Reason, "/0 (") || strings.Contains(rc.ReasonEN, "/0 (") {
		t.Fatalf("must not print '0 in the archive': %q / %q", rc.Reason, rc.ReasonEN)
	}
	if !strings.Contains(rc.Reason, "henüz günlük dosyaya birleşmedi") || !strings.Contains(rc.Reason, e.day+": 3 / 1") ||
		!strings.Contains(rc.ReasonEN, "not yet merged into a daily file") || !strings.Contains(rc.ReasonEN, e.day+": 3 / 1") || textLooksTurkish(rc.ReasonEN) {
		t.Fatalf("pending state in both languages: %q / %q", rc.Reason, rc.ReasonEN)
	}
}

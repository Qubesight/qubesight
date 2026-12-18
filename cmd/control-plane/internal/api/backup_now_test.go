// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/backup"
	"github.com/qubesight/control-plane/internal/backupdest/sftptest"
	"github.com/qubesight/control-plane/internal/recovery"
	"github.com/qubesight/control-plane/internal/restoremode"
	"github.com/qubesight/control-plane/internal/testutil"
)

// fastBackupNow shortens the service's wait times in the test.
func fastBackupNow(s *BackupService) {
	s.nowTimes = &backupNowTimings{heartbeat: 100 * time.Millisecond, busyWait: time.Minute, busyPoll: 50 * time.Millisecond, tickWait: 300 * time.Millisecond,
		dead: 10 * time.Minute}
}

// waitBackupNow waits for the job to finish (the state is read from PostgreSQL, as on screen).
func waitBackupNow(t *testing.T, s *BackupService, id string) BackupNowJob {
	t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		j, err := s.BackupNowStatus(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if j != nil && j.ID == id && j.Status != "running" {
			return *j
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("iş %s bitmedi", id)
	return BackupNowJob{}
}

func stageOf(j BackupNowJob, name string) BackupNowStage {
	for _, st := range j.Stages {
		if st.Name == name {
			return st
		}
	}
	return BackupNowStage{}
}

// A single button: the settings backup is taken, the closed ClickHouse backup appears as "skipped" (not a failure); when the backup location is not SFTP there is no log copy
// stage at all. The state, the run record and the audit record are consistent.
func TestBackupNowRunsStagesAndRecordsStatus(t *testing.T) {
	e := newBackupEnv(t)
	fastBackupNow(e.s)
	ctx := context.Background()
	if j, err := e.s.BackupNowStatus(ctx); err != nil || j != nil {
		t.Fatalf("hiç iş yokken durum boş olmalı: %+v %v", j, err)
	}
	started, err := e.s.StartBackupNow(ctx, "tester")
	if err != nil || started.Status != "running" || started.StartedBy != "tester" || started.Node == "" {
		t.Fatalf("iş başlamalı: %+v %v", started, err)
	}
	if len(started.Stages) != 2 || started.Stages[0].Name != nowStagePostgres || started.Stages[1].Name != nowStageClickHouse || started.Stage != nowStagePostgres {
		t.Fatalf("aşamalar sırayla: %+v", started.Stages)
	}
	j := waitBackupNow(t, e.s, started.ID)
	pg, ch := stageOf(j, nowStagePostgres), stageOf(j, nowStageClickHouse)
	if j.Status != "success" || j.Error != "" || j.FinishedAt == nil || j.Stage != "" {
		t.Fatalf("iş başarılı bitmeli: %+v", j)
	}
	if pg.Status != "success" || pg.RunID == 0 || pg.StartedAt == nil || pg.FinishedAt == nil {
		t.Fatalf("ayar yedeği aşaması: %+v", pg)
	}
	if ch.Status != "skipped" || !strings.Contains(ch.Reason, "ClickHouse") || ch.RunID != 0 {
		t.Fatalf("kapalı ClickHouse yedeği atlanmalı: %+v", ch)
	}
	run, err := e.s.GetRun(ctx, pg.RunID)
	if err != nil || run.Kind != "postgres" || run.Status != "success" || run.Trigger != "manual" || run.PerformedBy != "tester" {
		t.Fatalf("aşamanın koşu kaydı: %+v %v", run, err)
	}
	// The completion event enters the queue right after the job state is written: a short wait (a race under load; seen in the 2.0.41 full test).
	var evs []AuditEvent
	for i := 0; i < 50 && len(evs) == 0; i++ {
		_ = e.audit.Flush(ctx)
		evs, _, _ = e.audit.List(ctx, AuditFilter{Actions: []string{"backup_now_completed"}, Limit: 5})
		if len(evs) == 0 {
			time.Sleep(100 * time.Millisecond)
		}
	}
	if len(evs) != 1 || evs[0].Actor != "tester" || evs[0].TargetID != j.ID || evs[0].Outcome != "success" {
		t.Fatalf("backup_now_completed olayı: %+v", evs)
	}

	// If a stage fails the next stage still runs, the job ends failed; the error with the stage name.
	e.setConfig(func(c *BackupConfig) { c.LocalDir = "/dev/null/olmaz" })
	started, err = e.s.StartBackupNow(ctx, "tester")
	if err != nil {
		t.Fatal(err)
	}
	j = waitBackupNow(t, e.s, started.ID)
	if j.Status != "failed" || !strings.HasPrefix(j.Error, "postgres: ") || stageOf(j, nowStagePostgres).Status != "failed" || stageOf(j, nowStageClickHouse).Status != "skipped" {
		t.Fatalf("başarısız aşama: %+v", j)
	}
	// The job's final status is stored before its audit event is queued (emitBackupNowEvent), so wait for the event like the success case above does.
	var failedEvs []AuditEvent
	for i := 0; i < 100; i++ {
		_ = e.audit.Flush(ctx)
		failedEvs, _, _ = e.audit.List(ctx, AuditFilter{Actions: []string{"backup_now_failed"}})
		if len(failedEvs) > 0 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if len(failedEvs) != 1 || failedEvs[0].Severity != "high" {
		t.Fatalf("backup_now_failed olayı: %+v", failedEvs)
	}
}

// While the job runs: a second job (from this or another node) does not start, the individual backup buttons give 409, the scheduled backup does not run at the same time.
// When the job ends the scheduled backup runs normally. The state is read from PostgreSQL from every node; the heartbeat refreshes the record.
func TestBackupNowSingleJobAndScheduleCoexist(t *testing.T) {
	e := newBackupEnv(t)
	fastBackupNow(e.s)
	ctx := context.Background()
	entered, proceed := make(chan struct{}), make(chan struct{})
	e.s.nowBeforeStage = func(stage string) {
		if stage == nowStagePostgres {
			close(entered)
			<-proceed
		}
	}
	first, err := e.s.StartBackupNow(ctx, "admin1")
	if err != nil {
		t.Fatal(err)
	}
	<-entered

	var busy *ErrBackupNowBusy
	if _, err := e.s.StartBackupNow(ctx, "admin2"); !errors.As(err, &busy) || busy.Job == nil || busy.Job.ID != first.ID || !strings.Contains(busy.Reason, "admin1") {
		t.Fatalf("ikinci iş reddedilmeli: %v %+v", err, busy)
	}
	// Another node (a separate process): the same PostgreSQL, its own service.
	other := NewBackupService(e.a)
	if _, err := other.StartBackupNow(ctx, "admin2"); !errors.As(err, &busy) {
		t.Fatalf("başka düğümde de ikinci iş reddedilmeli: %v", err)
	}
	if j, err := other.BackupNowStatus(ctx); err != nil || j == nil || j.ID != first.ID || j.Status != "running" || j.Stage != nowStagePostgres {
		t.Fatalf("başka düğüm süren işi görmeli: %+v %v", j, err)
	}

	// Heartbeat: even if the record is old (e.g. a slow disk) the executing process refreshes it, the job is not counted "interrupted".
	if _, err := e.pg.Exec(`UPDATE system_settings SET updated_at = NOW() - interval '10 minutes' WHERE key = $1`, settingBackupNow); err != nil {
		t.Fatal(err)
	}
	time.Sleep(400 * time.Millisecond)
	if _, age, _ := e.s.loadBackupNow(ctx); age > time.Minute {
		t.Fatalf("kalp atışı kaydı tazelemeli: %v", age)
	}

	// Even if the scheduled backup is due it does not run while the job runs.
	e.s.Tick(ctx)
	var sched int
	_ = e.pg.QueryRow(`SELECT count(*) FROM backup_runs WHERE trigger = 'schedule'`).Scan(&sched)
	if sched != 0 {
		t.Fatalf("iş sürerken zamanlanmış yedek alınmamalı: %d", sched)
	}

	// The individual buttons: 409 (the job is taking the same runs).
	h := newHTTPHarness(t, e.a)
	for _, c := range []struct{ path string }{{"/api/v1/assurance/backup/run"}, {"/api/v1/assurance/backup/offsite-logs/run"}} {
		if code, body := h.do(auth.RoleAdmin, "admin2", "POST", c.path, map[string]any{"kind": "postgres"}); code != http.StatusConflict || !strings.Contains(body["error"].(string), "Şimdi yedekle") {
			t.Fatalf("%s iş sürerken 409 vermeli: %d %v", c.path, code, body)
		}
	}
	if code, body := h.do(auth.RoleAdmin, "admin2", "POST", "/api/v1/assurance/backup/now", nil); code != http.StatusConflict || body["job"] == nil {
		t.Fatalf("POST /backup/now iş sürerken 409 + süren iş: %d %v", code, body)
	}
	if code, body := h.do(auth.RoleAuditor, "aud", "GET", "/api/v1/assurance/backup/now", nil); code != 200 || body["running"] != true {
		t.Fatalf("denetçi durumu okur: %d %v", code, body)
	}

	close(proceed)
	j := waitBackupNow(t, e.s, first.ID)
	if j.Status != "success" {
		t.Fatalf("iş başarılı bitmeli: %+v", j)
	}
	// The job finished, the locks were released: the scheduled backup now runs.
	e.s.Tick(ctx)
	_ = e.pg.QueryRow(`SELECT count(*) FROM backup_runs WHERE trigger = 'schedule'`).Scan(&sched)
	if sched != 1 {
		t.Fatalf("iş bitince zamanlanmış yedek çalışmalı: %d", sched)
	}
	if code, body := h.do(auth.RoleAdmin, "admin2", "POST", "/api/v1/assurance/backup/run", map[string]any{"kind": "postgres"}); code != 200 {
		t.Fatalf("iş bitince tek yedek düğmesi çalışmalı: %d %v", code, body)
	}
}

// While a scheduled backup (or rehearsal) is running on another node the job does not start and releases the job lock; it starts when the scheduled backup finishes.
func TestBackupNowRefusedWhileScheduledBackupRuns(t *testing.T) {
	e := newBackupEnv(t)
	fastBackupNow(e.s)
	ctx := context.Background()
	nightly, ok, err := clusterTryLock(ctx, e.pg, lockBackupTick)
	if err != nil || !ok {
		t.Fatalf("kilit: %v %v", ok, err)
	}
	var busy *ErrBackupNowBusy
	if _, err := e.s.StartBackupNow(ctx, "tester"); !errors.As(err, &busy) || !strings.Contains(busy.Reason, "zamanlanmış") {
		t.Fatalf("zamanlanmış yedek sürerken reddedilmeli: %v", err)
	}
	if j, _ := e.s.BackupNowStatus(ctx); j != nil {
		t.Fatalf("reddedilen istek iş kaydı bırakmamalı: %+v", j)
	}
	if rel, ok, _ := clusterTryLock(ctx, e.pg, lockBackupNow); !ok {
		t.Fatal("reddedilen istek iş kilidini bırakmalı")
	} else {
		rel()
	}
	nightly()
	j, err := e.s.StartBackupNow(ctx, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if j = waitBackupNow(t, e.s, j.ID); j.Status != "success" {
		t.Fatalf("iş: %+v", j)
	}
	// It does not start while a disaster recovery is in progress either.
	if _, err := e.pg.Exec(`INSERT INTO system_settings (key, value) VALUES ('disaster_restore', '{"status":"running"}'::jsonb)
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`); err != nil {
		t.Fatal(err)
	}
	restoremode.Invalidate()
	t.Cleanup(restoremode.Invalidate)
	if _, err := e.s.StartBackupNow(ctx, "tester"); !errors.As(err, &busy) || !strings.Contains(busy.Reason, "felaketten") {
		t.Fatalf("felaketten dönüş sürerken reddedilmeli: %v", err)
	}
}

// While a manually started single backup is running in the same process the job's stage waits for it to finish (it does not reject and fail).
func TestBackupNowWaitsForRunningManualBackup(t *testing.T) {
	e := newBackupEnv(t)
	fastBackupNow(e.s)
	ctx := context.Background()
	e.s.runMu.Lock() // a manually started run is in progress
	j, err := e.s.StartBackupNow(ctx, "tester")
	if err != nil {
		e.s.runMu.Unlock()
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	cur, _ := e.s.BackupNowStatus(ctx)
	e.s.runMu.Unlock()
	if cur == nil || cur.Status != "running" || cur.Stage != nowStagePostgres {
		t.Fatalf("aşama beklemeli: %+v", cur)
	}
	if j = waitBackupNow(t, e.s, j.ID); j.Status != "success" || stageOf(j, nowStagePostgres).Status != "success" {
		t.Fatalf("koşu bitince aşama sürmeli: %+v", j)
	}
}

// If the executing process died (the record is not being refreshed and nobody holds the job lock) the job is closed as "interrupted"; if the lock is held (the process is alive,
// the heartbeat is late) it is not touched. A new job starts after the closed job.
func TestBackupNowInterruptedJobIsClosed(t *testing.T) {
	e := newBackupEnv(t)
	fastBackupNow(e.s)
	ctx := context.Background()
	start := time.Now().UTC().Add(-20 * time.Minute)
	dead := BackupNowJob{ID: uuid.NewString(), Status: "running", Stage: nowStageClickHouse, StartedBy: "admin1", StartedAt: start, Node: "node-1",
		Stages: []BackupNowStage{{Name: nowStagePostgres, Status: "success", RunID: 7}, {Name: nowStageClickHouse, Status: "running", StartedAt: &start}, {Name: nowStageLogs, Status: "pending"}}}
	b, _ := json.Marshal(dead)
	if _, err := e.pg.Exec(`INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW() - interval '5 minutes')`, settingBackupNow, string(b)); err != nil {
		t.Fatal(err)
	}
	// The lock is in another process: counted as alive.
	alive, ok, err := clusterTryLock(ctx, e.pg, lockBackupNow)
	if err != nil || !ok {
		t.Fatal(err)
	}
	if j, _ := e.s.BackupNowStatus(ctx); j == nil || j.Status != "running" {
		alive()
		t.Fatalf("kilit tutulurken iş kapatılmamalı: %+v", j)
	}
	alive()
	j, err := e.s.BackupNowStatus(ctx)
	if err != nil || j == nil || j.Status != "interrupted" || j.FinishedAt == nil || !strings.Contains(j.Error, "node-1") {
		t.Fatalf("yarıda kalan iş kapatılmalı: %+v %v", j, err)
	}
	if st := stageOf(*j, nowStageClickHouse); st.Status != "failed" {
		t.Fatalf("süren aşama başarısız: %+v", st)
	}
	if st := stageOf(*j, nowStageLogs); st.Status != "skipped" {
		t.Fatalf("bekleyen aşama atlandı: %+v", st)
	}
	if st := stageOf(*j, nowStagePostgres); st.Status != "success" || st.RunID != 7 {
		t.Fatalf("biten aşama korunur: %+v", st)
	}
	_ = e.audit.Flush(ctx)
	if evs, _, _ := e.audit.List(ctx, AuditFilter{Actions: []string{"backup_now_failed"}}); len(evs) != 1 || evs[0].TargetID != dead.ID {
		t.Fatalf("yarıda kalan iş denetime yazılmalı: %+v", evs)
	}
	next, err := e.s.StartBackupNow(ctx, "admin2")
	if err != nil {
		t.Fatalf("yeni iş başlamalı: %v", err)
	}
	waitBackupNow(t, e.s, next.ID)
}

// Backup location SFTP: the job writes the settings, the ClickHouse tables and the daily log copies to the backup location in order (the same path as control-plane -run-backup
// --kind all, a concurrent call).
func TestBackupNowSFTPTakesAllThreeStages(t *testing.T) {
	testCHHTTP(t)
	ctx := context.Background()
	gm, conn := testGM(t)
	pg := testutil.Postgres(t)
	gm.SetDB(pg)
	ensureRestoreColumnsForTest(t, conn)
	a := NewAssurance(gm)
	b := a.Backup
	fastBackupNow(b)
	now := time.Now().UTC()
	b.now = func() time.Time { return now }
	d1, d2 := now.AddDate(0, 0, -5).Truncate(24*time.Hour).Add(9*time.Hour), now.AddDate(0, 0, -4).Truncate(24*time.Hour).Add(9*time.Hour)
	for i := 0; i < 3; i++ {
		insertActivity(t, ctx, gm, uuid.NewString(), d1.Add(time.Duration(i)*time.Minute))
	}
	insertActivity(t, ctx, gm, uuid.NewString(), d2)
	// The activity table does not enter the ClickHouse stream backup (it goes with the log copies): a small table that will enter the backup.
	for _, q := range []string{"CREATE TABLE qs_bk_now (x UInt8) ENGINE = MergeTree ORDER BY x", "INSERT INTO qs_bk_now VALUES (1), (2)"} {
		if err := conn.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := b.SetPassphrase(ctx, "simdi-yedekle-parolasi-2026", "", "tester"); err != nil {
		t.Fatal(err)
	}
	srv := sftptest.Start(t, "yedekci", "sftp-parolasi")
	cfg := sftpBackupConfig(t, b, srv)
	// Automatic backup disabled: a manually requested full backup does not depend on the schedule, the log copy is taken too (otherwise the activity data would not
	// enter the backup: the ClickHouse stage leaves the activity table to the log copies).
	cfg.Enabled = false
	if err := b.SaveConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}

	j, err := b.RunBackupNow(ctx, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if len(j.Stages) != 3 || j.Stages[2].Name != nowStageLogs {
		t.Fatalf("SFTP'de üç aşama: %+v", j.Stages)
	}
	if j.Status != "success" {
		t.Fatalf("iş başarılı olmalı: %+v", j)
	}
	for _, name := range []string{nowStagePostgres, nowStageClickHouse} {
		st := stageOf(j, name)
		r, err := b.GetRun(ctx, st.RunID)
		if st.Status != "success" || err != nil || r.Kind != name || r.Status != "success" || len(r.Destinations) == 0 {
			t.Fatalf("%s aşaması ve koşusu: %+v %+v %v", name, st, r, err)
		}
	}
	logs := stageOf(j, nowStageLogs)
	if logs.Status != "success" || logs.Detail["days"] != float64(2) && logs.Detail["days"] != 2 {
		t.Fatalf("log kopyası aşaması: %+v", logs)
	}
	var copies int
	_ = pg.QueryRow(`SELECT count(*) FROM backup_log_copies WHERE deleted_at IS NULL AND superseded_at IS NULL`).Scan(&copies)
	if copies != 2 {
		t.Fatalf("iki günlük kopya yazılmalı: %d", copies)
	}
	// The state on screen shows the same job.
	if cur, _ := b.BackupNowStatus(ctx); cur == nil || cur.ID != j.ID || cur.Status != "success" {
		t.Fatalf("durum: %+v", cur)
	}
}

// putBackupNow writes the job record directly (age: the record's age, by the database clock).
func putBackupNow(t *testing.T, pg *sql.DB, j BackupNowJob, age time.Duration) {
	t.Helper()
	b, _ := json.Marshal(j)
	if _, err := pg.Exec(`INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW() - make_interval(secs => $3))
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at`, settingBackupNow, string(b), age.Seconds()); err != nil {
		t.Fatal(err)
	}
}

// The settings backup contains the job's own record as "running". On restore the record becomes "restored" in the same transaction: the settings stage is the backup returned from
// (with its run), the remaining stages are "result not in the backup"; the minute round does not close it as "interrupted" and write backup_now_failed. Without the
// adaptation (the old behaviour) the same backup produces a false failure.
func TestBackupNowSettledOnRestore(t *testing.T) {
	e := newBackupEnv(t)
	fastBackupNow(e.s)
	ctx := context.Background()
	started, err := e.s.StartBackupNow(ctx, "admin1")
	if err != nil {
		t.Fatal(err)
	}
	j := waitBackupNow(t, e.s, started.ID)
	pgStage := stageOf(j, nowStagePostgres)
	if j.Status != "success" || pgStage.RunID == 0 {
		t.Fatalf("iş: %+v", j)
	}
	run, err := e.s.GetRun(ctx, pgStage.RunID)
	if err != nil {
		t.Fatal(err)
	}
	restore := func(fixups ...recovery.PGFixup) (*sql.DB, *Assurance) {
		f, err := os.Open(filepath.Join(e.dir, run.FileName))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		rd, key := backup.PickKey(f, e.s.readKeys(ctx)...)
		newPG := testutil.Postgres(t)
		if rep, err := recovery.RestorePostgresGuarded(ctx, newPG, rd, key, recovery.SchemaGuard{}, fixups...); err != nil || len(rep.Problems) != 0 {
			t.Fatalf("geri yükleme: %+v %v", rep, err)
		}
		gm := &GuardiumManager{}
		gm.SetDB(newPG)
		a := &Assurance{GM: gm, Audit: NewAuditService(func() *sql.DB { return newPG })}
		a.Backup = NewBackupService(a)
		fastBackupNow(a.Backup)
		return newPG, a
	}

	// The old behaviour (no adaptation): the record is "running" in the backup; when it ages "interrupted" + a high severity event.
	oldPG, old := restore()
	var inBackup string
	_ = oldPG.QueryRow(`SELECT value->>'status' || '/' || (value->'stages'->0->>'status') FROM system_settings WHERE key = $1`, settingBackupNow).Scan(&inBackup)
	if inBackup != "running/running" {
		t.Fatalf("sınanan durum: yedek işi ve ayar aşamasını 'running' içermeli: %q", inBackup)
	}
	if _, err := oldPG.Exec(`UPDATE system_settings SET updated_at = NOW() - interval '5 minutes' WHERE key = $1`, settingBackupNow); err != nil {
		t.Fatal(err)
	}
	if cur, _ := old.Backup.BackupNowStatus(ctx); cur == nil || cur.Status != "interrupted" {
		t.Fatalf("uyarlamasız geri yüklemede iş yanlışlıkla kapanır (sınanan hata): %+v", cur)
	}

	// With the adaptation: "restored" in the same transaction, no audit record.
	newPG, a := restore(SettleRestoredBackupNow)
	if _, err := newPG.Exec(`UPDATE system_settings SET updated_at = NOW() - interval '5 minutes' WHERE key = $1`, settingBackupNow); err != nil {
		t.Fatal(err)
	}
	cur, err := a.Backup.BackupNowStatus(ctx)
	if err != nil || cur == nil || cur.ID != j.ID || cur.Status != backupNowRestored || cur.FinishedAt == nil || cur.Error != "" || cur.Stage != "" {
		t.Fatalf("geri yüklenen iş 'restored' olmalı: %+v %v", cur, err)
	}
	if st := stageOf(*cur, nowStagePostgres); st.Status != "success" || st.RunID != pgStage.RunID || st.Detail["restored_from"] != true {
		t.Fatalf("ayar aşaması dönülen yedektir: %+v", st)
	}
	if st := stageOf(*cur, nowStageClickHouse); st.Status != "skipped" || !strings.Contains(st.Reason, "yedeğinde yok") {
		t.Fatalf("kalan aşamanın sonucu yedekte yok: %+v", st)
	}
	_ = a.Audit.Flush(ctx)
	if evs, _, _ := a.Audit.List(ctx, AuditFilter{Actions: []string{"backup_now_failed", "backup_now_completed"}}); len(evs) != 0 {
		t.Fatalf("geri yüklemede iş sonucu denetime yazılmamalı: %+v", evs)
	}
}

// If the manually requested settings backup is a run the stage is waiting to finish (started before the stage), the backup returned from is not the stage's backup: its result
// is unknown. If there is no record or the job has finished the adaptation does nothing.
func TestSettleRestoredBackupNowEdges(t *testing.T) {
	pg := testutil.Postgres(t)
	ctx := context.Background()
	settle := func() {
		t.Helper()
		tx, err := pg.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err := SettleRestoredBackupNow(ctx, tx); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	load := func() BackupNowJob {
		t.Helper()
		var got BackupNowJob
		var raw []byte
		if err := pg.QueryRow(`SELECT value FROM system_settings WHERE key = $1`, settingBackupNow).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		_ = json.Unmarshal(raw, &got)
		return got
	}
	settle() // no record
	stageStart := time.Now().UTC().Add(-time.Minute)
	if _, err := pg.Exec(`INSERT INTO backup_runs (kind, trigger, started_at, status, performed_by) VALUES ('postgres', 'manual', $1, 'running', 'admin1')`,
		stageStart.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	j := BackupNowJob{ID: uuid.NewString(), Status: "running", Stage: nowStagePostgres, StartedBy: "admin1", StartedAt: stageStart, Node: "node-1",
		Stages: []BackupNowStage{{Name: nowStagePostgres, Status: "running", StartedAt: &stageStart}, {Name: nowStageClickHouse, Status: "pending"}}}
	putBackupNow(t, pg, j, 0)
	settle()
	if got := load(); got.Status != backupNowRestored || stageOf(got, nowStagePostgres).Status != "skipped" || stageOf(got, nowStagePostgres).RunID != 0 {
		t.Fatalf("aşamadan önce başlamış koşu aşamanın yedeği sayılmaz: %+v", got)
	}
	done := j
	done.Status = "success"
	putBackupNow(t, pg, done, 0)
	settle()
	if got := load(); got.Status != "success" {
		t.Fatalf("bitmiş işe dokunulmaz: %+v", got)
	}
}

// Log copy stage: only a copy not made because of the configuration is "skipped"; every other reason (automatic backup disabled, a restore
// in progress...) makes the stage fail, the job does not appear successful (-run-backup --kind all exit code 1).
func TestBackupNowLogsSkipOnlyForConfigExclusion(t *testing.T) {
	s := &BackupService{}
	fastBackupNow(s)
	ctx := context.Background()
	for _, c := range []struct {
		err    *ErrOffsiteSkipped
		status string
	}{
		{&ErrOffsiteSkipped{Reason: "yer SFTP değil", Excluded: true}, "skipped"},
		{&ErrOffsiteSkipped{Reason: "felaketten dönüş sürüyor"}, "failed"},
	} {
		s.nowLogsRound = func(context.Context) (OffsiteLogsState, error) { return OffsiteLogsState{}, c.err }
		st := BackupNowStage{Name: nowStageLogs}
		s.backupNowLogs(ctx, &st)
		if st.Status != c.status || (c.status == "failed" && !strings.Contains(st.Error, "kopyalanmadı")) {
			t.Fatalf("%+v → %+v", c.err, st)
		}
	}
}

// Automatic backup disabled, location SFTP: the background round and "Copy now" do not run (409), the "Back up now" round does not depend on the schedule.
func TestOffsiteRoundIgnoresScheduleOnlyForBackupNow(t *testing.T) {
	e := newBackupEnv(t)
	ctx := context.Background()
	var skipped *ErrOffsiteSkipped
	if m := e.s.Config(ctx).Method; m == BackupMethodSFTP {
		t.Fatalf("başlangıç ayarı SFTP olmamalı: %s", m)
	}
	if _, err := e.s.offsiteLogsRound(ctx, true, true); !errors.As(err, &skipped) || !skipped.Excluded {
		t.Fatalf("yer SFTP değilse kopya yapılandırma gereği yapılmaz: %v", err)
	}
	srv := sftptest.Start(t, "yedekci", "sftp-parolasi")
	sftpBackupConfig(t, e.s, srv)
	e.setConfig(func(c *BackupConfig) { c.Enabled = false })
	// The copy lock is in another process: if the round passes the schedule check it returns "busy" (without descending to the copy; there is no ClickHouse in this environment).
	rel, ok, err := clusterTryLock(ctx, e.pg, lockOffsiteLogs)
	if err != nil || !ok {
		t.Fatal(err)
	}
	defer rel()
	if _, err := e.s.OffsiteLogsTick(ctx, true); !errors.As(err, &skipped) || skipped.Busy || skipped.Excluded || !strings.Contains(skipped.Reason, "otomatik") {
		t.Fatalf("zamanlanmış/elle tek tur, otomatik yedekleme devre dışıyken çalışmamalı: %v", err)
	}
	if _, err := e.s.offsiteLogsRound(ctx, true, true); !errors.As(err, &skipped) || !skipped.Busy {
		t.Fatalf("\"Şimdi yedekle\" turu otomatik yedeklemeye bağlı olmamalı (kopya kilidine ulaşmalı): %v", err)
	}
}

// The rounds continue while the round writes new copies, even if the remaining count (months + days mixed in the ClickHouse source) grows when moving to a new month; a round that writes no copy
// ends the loop (the background continues the rest).
func TestBackupNowLogsRoundsWhileCopying(t *testing.T) {
	s := &BackupService{}
	fastBackupNow(s)
	ctx := context.Background()
	run := func(pending, copied []int) (BackupNowStage, int) {
		i := 0
		s.nowLogsRound = func(context.Context) (OffsiteLogsState, error) {
			st := OffsiteLogsState{Pending: pending[i], copied: copied[i]}
			i++
			return st, nil
		}
		st := BackupNowStage{Name: nowStageLogs}
		s.backupNowLogs(ctx, &st)
		return st, i
	}
	// July finishes (31 -> 3), August starts (30 days + 1 month = 31), then all finish.
	pending := []int{31, 29, 17, 3, 31, 12, 0}
	st, n := run(pending, []int{2, 2, 12, 14, 2, 19, 12})
	if st.Status != "success" || n != len(pending) || st.Detail["rounds"] != len(pending) || st.Detail["pending"] != 0 {
		t.Fatalf("kalan büyüse de kopya yazdıkça tur sürmeli: %d tur, %+v", n, st)
	}
	st, n = run([]int{10, 8, 8}, []int{2, 0, 5})
	if st.Status != "success" || n != 2 || st.Detail["pending"] != 8 {
		t.Fatalf("kopya yazmayan tur döngüyü bitirir: %d tur, %+v", n, st)
	}
}

// Even if the lock is free (the PostgreSQL primary changed, the job lock dropped with that session) the scheduled backup does not run while there is a job whose record is being refreshed.
func TestBackupNowTickRespectsActiveJobWithoutLock(t *testing.T) {
	e := newBackupEnv(t)
	fastBackupNow(e.s)
	ctx := context.Background()
	j := BackupNowJob{ID: uuid.NewString(), Status: "running", Stage: nowStageClickHouse, StartedBy: "admin1", StartedAt: time.Now().UTC(), Node: "node-1",
		Stages: []BackupNowStage{{Name: nowStagePostgres, Status: "success"}, {Name: nowStageClickHouse, Status: "running"}}}
	putBackupNow(t, e.pg, j, 0)
	e.s.Tick(ctx)
	var sched int
	_ = e.pg.QueryRow(`SELECT count(*) FROM backup_runs WHERE trigger = 'schedule'`).Scan(&sched)
	if sched != 0 {
		t.Fatalf("süren iş varken zamanlanmış yedek alınmamalı: %d", sched)
	}
	j.Status = "success"
	putBackupNow(t, e.pg, j, 0)
	e.s.Tick(ctx)
	_ = e.pg.QueryRow(`SELECT count(*) FROM backup_runs WHERE trigger = 'schedule'`).Scan(&sched)
	if sched != 1 {
		t.Fatalf("iş bitince zamanlanmış yedek çalışmalı: %d", sched)
	}
}

// The record write is conditional: a closed job cannot bring itself back as "running" but writes its real result; a new job does not start while there is a running job;
// an old job cannot write to a new job's record.
func TestBackupNowSaveIsConditional(t *testing.T) {
	e := newBackupEnv(t)
	load := func() BackupNowJob {
		t.Helper()
		j, _, err := e.s.loadBackupNow(context.Background())
		if err != nil || j == nil {
			t.Fatalf("kayıt: %+v %v", j, err)
		}
		return *j
	}
	a := BackupNowJob{ID: uuid.NewString(), Status: "running", StartedBy: "admin1", StartedAt: time.Now().UTC(), Stages: []BackupNowStage{{Name: nowStagePostgres, Status: "running"}}}
	if err := e.s.saveBackupNow(a, nowSaveBegin); err != nil {
		t.Fatal(err)
	}
	b := a
	b.ID = uuid.NewString()
	if err := e.s.saveBackupNow(b, nowSaveBegin); !errors.Is(err, errBackupNowTaken) {
		t.Fatalf("süren iş varken yeni iş yazılmamalı: %v", err)
	}
	if err := e.s.saveBackupNow(b, nowSaveOwn); !errors.Is(err, errBackupNowTaken) || load().ID != a.ID {
		t.Fatalf("başka işin kaydına yazılmamalı: %v", err)
	}
	closed := a
	closed.Status = "interrupted"
	if err := e.s.saveBackupNow(closed, nowSaveClose); err != nil {
		t.Fatal(err)
	}
	if err := e.s.saveBackupNow(closed, nowSaveClose); !errors.Is(err, errBackupNowTaken) {
		t.Fatalf("kapatılmış iş yeniden kapatılmaz: %v", err)
	}
	if err := e.s.saveBackupNow(a, nowSaveOwn); !errors.Is(err, errBackupNowTaken) || load().Status != "interrupted" {
		t.Fatalf("kapatılmış iş 'running' olarak geri gelmemeli: %v %+v", err, load())
	}
	done := a
	done.Status = "success"
	if err := e.s.saveBackupNow(done, nowSaveOwn); err != nil || load().Status != "success" {
		t.Fatalf("iş gerçek sonucunu yazar: %v %+v", err, load())
	}
	if err := e.s.saveBackupNow(b, nowSaveBegin); err != nil || load().ID != b.ID {
		t.Fatalf("biten işten sonra yeni iş başlar: %v", err)
	}
	if err := e.s.saveBackupNow(done, nowSaveOwn); !errors.Is(err, errBackupNowTaken) || load().ID != b.ID {
		t.Fatalf("eski iş yeni işin kaydına yazmamalı: %v", err)
	}
}

// The job locks are in a single session. If the session drops (simulating a Patroni failover: pg_terminate_backend) the watcher re-acquires the locks, the job continues.
// If someone else took the lock meanwhile the next stage does not start, the job ends failed.
func TestBackupNowDetectsLostLock(t *testing.T) {
	for _, stolen := range []bool{false, true} {
		e := newBackupEnv(t)
		fastBackupNow(e.s)
		e.s.nowTimes.heartbeat = 500 * time.Millisecond
		ctx := context.Background()
		var thief func()
		e.s.nowBeforeStage = func(stage string) {
			if stage != nowStageClickHouse {
				return
			}
			// The watcher goroutine re-acquires a dropped lock on its own tick (heartbeat) and its session is not idle while it probes. So (a) the kill is retried until the idle holder
			// is found, and (b) in the "stolen" variant the thief races the watcher for the freed lock: if the watcher won (it re-took the lock in the few milliseconds between the kill and
			// the thief's first try) the new holder is killed again and the thief retries. Each pass has a very high chance to succeed; the loop only establishes the precondition ("someone
			// else holds the lock"), it does not retry the behaviour under test.
			deadline := time.Now().Add(15 * time.Second)
			for {
				ok, err := terminateIdleLockHolder(ctx, e.pg, lockBackupNow, 0)
				if err != nil {
					t.Errorf("kilit oturumu sonlandırılamadı: %v", err)
					return
				}
				if ok && !stolen {
					break
				}
				if stolen {
					// Try to take the freed lock right away (also when the kill found no idle holder because the watcher was mid-probe: then the next pass kills it).
					for i := 0; i < 20 && thief == nil; i++ {
						if rel, got, _ := clusterTryLock(ctx, e.pg, lockBackupNow); got {
							thief = rel
						} else {
							time.Sleep(2 * time.Millisecond)
						}
					}
					if thief != nil {
						break
					}
				}
				if time.Now().After(deadline) {
					t.Errorf("kilit oturumu sonlandırılamadı / kilit alınamadı (çalındı=%v)", stolen)
					return
				}
				time.Sleep(5 * time.Millisecond)
			}
			time.Sleep(1200 * time.Millisecond) // izleyici en az iki kez yoklar
		}
		started, err := e.s.StartBackupNow(ctx, "admin1")
		if err != nil {
			t.Fatal(err)
		}
		j := waitBackupNow(t, e.s, started.ID)
		ch := stageOf(j, nowStageClickHouse)
		if stolen {
			if j.Status != "failed" || ch.Status != "failed" || !strings.Contains(ch.Error, "başka bir süreçte") {
				t.Fatalf("kilit başkasındayken aşama başlamamalı: %+v", j)
			}
			thief()
		} else if j.Status != "success" || ch.Status != "skipped" {
			t.Fatalf("kilitler yeniden alınmalı, iş sürmeli: %+v", j)
		}
		// The job finished: the locks (both keys) were released.
		for _, key := range []int64{lockBackupNow, lockBackupTick} {
			rel, ok, err := clusterTryLock(ctx, e.pg, key)
			if err != nil || !ok {
				t.Fatalf("iş bitince kilit %x boşta olmalı (çalındı=%v)", key, stolen)
			}
			rel()
		}
	}
}

// The executing node lost power: the lock session sits idle in PostgreSQL, the record is not refreshed. If the record and the session are as silent as dead the session is
// terminated and the job is closed. Even if the record is old a job whose session was probed recently (a living one) is not touched.
func TestBackupNowDeadHolderIsTerminated(t *testing.T) {
	e := newBackupEnv(t)
	fastBackupNow(e.s)
	ctx := context.Background()
	start := time.Now().UTC().Add(-time.Hour)
	j := BackupNowJob{ID: uuid.NewString(), Status: "running", Stage: nowStageClickHouse, StartedBy: "admin1", StartedAt: start, Node: "node-1",
		Stages: []BackupNowStage{{Name: nowStagePostgres, Status: "success", RunID: 3}, {Name: nowStageClickHouse, Status: "running", StartedAt: &start}}}
	putBackupNow(t, e.pg, j, 15*time.Minute)
	holder, ok, err := clusterTryLockFenced(ctx, e.pg, lockBackupNow)
	if err != nil || !ok {
		t.Fatal(err)
	}
	if ok, err := holder.TryAlso(ctx, lockBackupTick); err != nil || !ok {
		t.Fatal(err)
	}
	defer holder.Discard()

	// The record is 15 min old but the session was probed just now (dead 1 s): counted as alive.
	e.s.nowTimes.dead = time.Second
	if err := holder.Alive(ctx); err != nil {
		t.Fatal(err)
	}
	if cur, _ := e.s.BackupNowStatus(ctx); cur == nil || cur.Status != "running" {
		t.Fatalf("oturumu yeni yoklanan iş kapatılmamalı: %+v", cur)
	}
	if err := holder.Alive(ctx); err != nil {
		t.Fatalf("yaşayan oturum sonlandırılmamalı: %v", err)
	}
	// The record is younger than dead (dead 20 min): no matter how idle the session is it is not touched.
	e.s.nowTimes.dead = 20 * time.Minute
	time.Sleep(1200 * time.Millisecond)
	if cur, _ := e.s.BackupNowStatus(ctx); cur == nil || cur.Status != "running" {
		t.Fatalf("kayıt dead'den gençken iş kapatılmamalı: %+v", cur)
	}
	// Both silent: the session is terminated, both locks drop, the job is closed and written to the audit.
	e.s.nowTimes.dead = time.Second
	cur, err := e.s.BackupNowStatus(ctx)
	if err != nil || cur == nil || cur.Status != "interrupted" || !strings.Contains(cur.Error, "ulaşılamaz") || stageOf(*cur, nowStageClickHouse).Status != "failed" {
		t.Fatalf("ölü yürütücünün işi kapatılmalı: %+v %v", cur, err)
	}
	if err := holder.Alive(ctx); err == nil {
		t.Fatal("ölü oturum sonlandırılmalı")
	}
	rel, ok, err := clusterTryLock(ctx, e.pg, lockBackupTick)
	if err != nil || !ok {
		t.Fatal("zamanlanmış yedek kilidi de düşmeli (aynı oturum)")
	}
	rel()
	_ = e.audit.Flush(ctx)
	if evs, _, _ := e.audit.List(ctx, AuditFilter{Actions: []string{"backup_now_failed"}}); len(evs) != 1 || evs[0].TargetID != j.ID {
		t.Fatalf("kapatılan iş denetime yazılmalı: %+v", evs)
	}
	next, err := e.s.StartBackupNow(ctx, "admin2")
	if err != nil {
		t.Fatalf("yeni iş başlamalı: %v", err)
	}
	waitBackupNow(t, e.s, next.ID)
}

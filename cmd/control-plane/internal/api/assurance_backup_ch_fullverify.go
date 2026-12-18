// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/chbackup"
	"github.com/qubesight/control-plane/internal/lifecycle"
	"github.com/qubesight/control-plane/internal/recovery"
)

// FULL verification of the log data backup: all the data tables in the backup are restored into a separate, temporary database on the same ClickHouse server,
// rows are counted, the time is measured (the real restore time including log data) and the temporary database is dropped. The live
// tables are not touched. If the disk will not be enough it does not start at all: the restore must not fill the disk and trigger the disk protection (holding back live ingestion).

const chVerifyDBPrefix = "qs_verify_"

// ErrVerifyDisk: there is not enough disk for the full verification.
var ErrVerifyDisk = errors.New("tam doğrulama için disk yetersiz")

type chFullVerifyPlan struct {
	run      BackupRun
	db       string
	tables   []string
	needed   uint64
	dest     string
	baseDest string
	// folderKey/baseKey: the S3 keys of the backup (and of the base of a differential backup) (ending with "/"); the table definitions are read from here.
	folderKey, baseKey string
	ak, sk             string
}

// StartFullVerifyCH does the pre-checks synchronously (backup, content, disk) and starts the restore in the background.
func (s *BackupService) StartFullVerifyCH(ctx context.Context, id int64, by string) (map[string]any, error) {
	if !s.a.chReady() {
		return nil, errors.New("ClickHouse bağlantısı yok")
	}
	run, err := s.GetRun(ctx, id)
	if err != nil || run.Kind != "clickhouse" || run.Status != "success" || run.FileName == "" {
		return nil, errors.New("doğrulanabilir bir ClickHouse yedeği bulunamadı")
	}
	plan, err := s.planFullVerifyCH(ctx, run)
	if err != nil {
		return nil, err
	}
	if !s.chVerifyMu.TryLock() {
		return nil, errors.New("başka bir tam doğrulama sürüyor")
	}
	s.setVerifySummaryOnly(ctx, id, map[string]any{"status": "running", "method": "tam geri yükleme (geçici veritabanı)", "tables": len(plan.tables), "started_at": s.now().UTC(), "by": by})
	go func() {
		defer s.chVerifyMu.Unlock()
		bg, cancel := context.WithTimeout(context.Background(), 6*time.Hour)
		defer cancel()
		s.runFullVerifyCH(bg, plan, by)
	}()
	return map[string]any{"started": true, "tables": len(plan.tables), "needed_bytes": plan.needed}, nil
}

func (s *BackupService) planFullVerifyCH(ctx context.Context, run BackupRun) (chFullVerifyPlan, error) {
	cfg := s.chConfig(ctx)
	p := chFullVerifyPlan{run: run}
	sub := strings.TrimSuffix(run.FileName, "/")
	var err error
	if p.dest, p.ak, p.sk, err = cfg.chS3Dest(sub); err != nil {
		return p, err
	}
	p.folderKey = sub + "/"
	if base, _ := run.Detail["base"].(string); base != "" {
		if p.baseDest, _, _, err = cfg.chS3Dest(cfg.s3Key("clickhouse", base)); err != nil {
			return p, err
		}
		p.baseKey = cfg.s3Key("clickhouse", base) + "/"
	}
	cl, err := cfg.s3Client()
	if err != nil {
		return p, err
	}
	body, err := cl.Get(ctx, cfg.S3.Bucket, sub+"/.backup")
	if err != nil {
		return p, fmt.Errorf("yedeğin içerik dosyası okunamadı (yedek silinmiş olabilir): %w", err)
	}
	raw, err := io.ReadAll(io.LimitReader(body, 512<<20))
	body.Close()
	if err != nil {
		return p, err
	}
	manifest, _ := recovery.ParseBackupManifest(string(raw))
	conn := s.a.GM.Repo.Conn
	if err := conn.QueryRow(ctx, "SELECT currentDatabase()").Scan(&p.db); err != nil {
		return p, err
	}
	inBackup := map[string]bool{}
	for _, t := range manifest[p.db] {
		inBackup[t] = true
	}
	live, err := s.chDataTables(ctx)
	if err != nil {
		return p, err
	}
	for _, t := range live {
		if inBackup[t] {
			p.tables = append(p.tables, t)
		}
	}
	if len(p.tables) == 0 {
		return p, fmt.Errorf("yedekte bu veritabanının (%s) veri tablosu yok", p.db)
	}
	// Required space: the current disk size of these tables (greater than or equal to that at backup time) + 10%.
	if err := conn.QueryRow(ctx, `SELECT toUInt64(sum(bytes_on_disk) * 1.1) FROM system.parts WHERE active AND database = currentDatabase() AND has(?, table)`, p.tables).Scan(&p.needed); err != nil {
		return p, err
	}
	disks, err := lifecycle.LoadDisks(ctx, conn)
	if err != nil {
		return p, err
	}
	limit := 85.0
	if s.verifyDiskLimit > 0 {
		limit = s.verifyDiskLimit
	} else if s.a.Lifecycle != nil {
		if g := s.a.Lifecycle.Config(ctx).DiskGuard; g.Enabled {
			limit = float64(g.ThresholdPercent) - 5
		}
	}
	var def *lifecycle.Disk
	for i := range disks {
		if disks[i].Name == "default" {
			def = &disks[i]
		}
	}
	if def == nil || def.Total == 0 {
		return p, fmt.Errorf("%w: ClickHouse varsayılan diski okunamadı", ErrVerifyDisk)
	}
	after := float64(def.Total-def.Free+p.needed) / float64(def.Total) * 100
	if after >= limit {
		return p, fmt.Errorf("%w: geri yükleme yaklaşık %.1f GB ister ve diski %%%.0f doluluğa çıkarır (sınır %%%.0f; disk koruması canlı alımı bekletmesin diye başlatılmadı)",
			ErrVerifyDisk, float64(p.needed)/1e9, after, limit)
	}
	return p, nil
}

func (s *BackupService) runFullVerifyCH(ctx context.Context, p chFullVerifyPlan, by string) {
	conn := s.a.GM.Repo.Conn
	started := time.Now()
	vdb := fmt.Sprintf("%s%d_%d", chVerifyDBPrefix, p.run.ID, s.now().Unix())
	sum := map[string]any{"method": "tam geri yükleme (geçici veritabanı)", "backup": p.run.FileName, "tables": len(p.tables)}
	fail := func(msg string) {
		sum["ok"], sum["problem"], sum["seconds"] = false, maskSecret(msg, p.sk), round2(time.Since(started).Seconds())
		s.setVerification(ctx, p.run.ID, false, sum)
		s.recordCHVerifyDrill(ctx, p, by, false, sum)
		log.Printf("[backup] full ClickHouse verification failed (run %d): %s", p.run.ID, sum["problem"])
	}
	s.dropVerifyDatabases(ctx)
	if err := conn.Exec(ctx, "CREATE DATABASE "+chIdent(vdb)); err != nil {
		fail(err.Error())
		return
	}
	defer conn.Exec(context.Background(), "DROP DATABASE IF EXISTS "+chIdent(vdb)+" SYNC")
	// Each table is created from the definition in the backup as non-replicated and only the data is restored (so there is no replica clash in a cluster).
	chCfg := s.chConfig(ctx)
	cl, err := chCfg.s3Client()
	if err != nil {
		fail(err.Error())
		return
	}
	src := chS3Ref(p.dest, p.ak, p.sk)
	baseSetting := ""
	if p.baseDest != "" {
		baseSetting = "base_backup = " + chS3Ref(p.baseDest, p.ak, p.sk)
	}
	for i, t := range p.tables {
		def, err := recovery.TableDefinition(ctx, cl, chCfg.S3.Bucket, p.folderKey, p.baseKey, p.db, t)
		if err == nil {
			// Every table's RESTORE reports into the run's verify_summary (status "running") so that a verification of many hours shows which table it is at and what has been read.
			rctx := chbackup.WithProgress(ctx, chRestoreProgress(t, i+1, len(p.tables), chRunProgressEvery, s.writeVerifyProgress(p.run.ID)))
			err = recovery.RestoreTableData(rctx, conn, def, p.db, t, vdb, t, src, baseSetting)
		}
		if err != nil {
			fail(chRestoreProblemFor(t+": ", err, p.sk))
			return
		}
	}
	restoreSec := time.Since(started).Seconds()
	var total uint64
	per := map[string]map[string]uint64{}
	for _, t := range p.tables {
		var restored, live uint64
		if err := conn.QueryRow(ctx, fmt.Sprintf("SELECT count() FROM %s.%s", chIdent(vdb), chIdent(t))).Scan(&restored); err != nil {
			fail(fmt.Sprintf("%s geri yüklendi ama okunamadı: %v", t, err))
			return
		}
		_ = conn.QueryRow(ctx, fmt.Sprintf("SELECT count() FROM %s.%s", chIdent(p.db), chIdent(t))).Scan(&live)
		total += restored
		per[t] = map[string]uint64{"restored_rows": restored, "live_rows_now": live}
	}
	sum["ok"], sum["rows"], sum["seconds"], sum["restore_seconds"], sum["per_table"] = true, total, round2(time.Since(started).Seconds()), round2(restoreSec), per
	s.setVerification(ctx, p.run.ID, true, sum)
	s.recordCHVerifyDrill(ctx, p, by, true, sum)
	log.Printf("[backup] full ClickHouse verification (run %d): %d tables, %d rows, %.0f s", p.run.ID, len(p.tables), total, restoreSec)
}

// recordCHVerifyDrill records the full verification as a restore rehearsal (the measured restore time including log data).
func (s *BackupService) recordCHVerifyDrill(ctx context.Context, p chFullVerifyPlan, by string, ok bool, sum map[string]any) {
	db := s.db()
	if db == nil {
		return
	}
	rows, _ := sum["rows"].(uint64)
	// When the backup location is the locked store the ClickHouse backup has no activity table: this rehearsal does not measure the log data's recovery time.
	withLogs := slices.Contains(p.tables, coldActivityTbl)
	result := "pass"
	if !ok {
		result = "fail"
	}
	// The English is produced from the detail when read (autoDrillScope); the file name is therefore also kept in the detail.
	scope := drillScopeCH(p.run.FileName, len(p.tables), int64(rows), withLogs, ok, sum["problem"]).TR
	detail, _ := json.Marshal(map[string]any{"kind": "clickhouse_full", "summary": sum, "activity_included": withLogs, "file": p.run.FileName})
	secs, _ := sum["seconds"].(float64)
	_, _ = db.ExecContext(ctx, `INSERT INTO dr_drills (drill_type, source, performed_at, performed_by, scope, result, measured_rto_minutes, backup_run_id, detail)
		VALUES ('restore','auto',NOW(),$1,$2,$3,$4,$5,$6)`, by, trunc(scope, 1000), result, round2(secs/60), p.run.ID, string(detail))
	s.a.invalidateDR()
}

// setVerifySummaryOnly updates only the summary field without changing the verification result (e.g. "in progress").
func (s *BackupService) setVerifySummaryOnly(ctx context.Context, id int64, summary map[string]any) {
	b, _ := json.Marshal(summary)
	_, _ = s.db().ExecContext(ctx, `UPDATE backup_runs SET verify_summary = $2 WHERE id = $1`, id, string(b))
}

// dropVerifyDatabases drops the temporary databases of full verifications that were left half-done (e.g. the process restarted).
func (s *BackupService) dropVerifyDatabases(ctx context.Context) {
	conn := s.a.GM.Repo.Conn
	rows, err := conn.Query(ctx, `SELECT name FROM system.databases WHERE startsWith(name, ?)`, chVerifyDBPrefix)
	if err != nil {
		return
	}
	var names []string
	for rows.Next() {
		var n string
		if rows.Scan(&n) == nil {
			names = append(names, n)
		}
	}
	rows.Close()
	for _, n := range names {
		_ = conn.Exec(ctx, "DROP DATABASE IF EXISTS "+chIdent(n)+" SYNC")
	}
}

// recoverInterruptedVerifies turns full verifications left "in progress" at startup into "interrupted" and drops the temporary databases.
func (s *BackupService) recoverInterruptedVerifies(ctx context.Context) {
	if db := s.db(); db != nil {
		_, _ = db.ExecContext(ctx, `UPDATE backup_runs SET verify_summary = jsonb_set(verify_summary, '{status}', '"interrupted"')
			WHERE kind = 'clickhouse' AND verify_summary->>'status' = 'running'`)
	}
	if s.a.chReady() {
		s.dropVerifyDatabases(ctx)
	}
}

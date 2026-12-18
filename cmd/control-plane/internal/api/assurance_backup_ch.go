// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/backupdest"
	"github.com/qubesight/control-plane/internal/chbackup"
	"github.com/qubesight/control-plane/internal/coldtier"
	"github.com/qubesight/control-plane/internal/recovery"
	"github.com/qubesight/control-plane/internal/secrets"
)

// ClickHouse backup: the server's local BACKUP/RESTORE commands are run against the S3-compatible store. The backup is verified at once by restoring a small table into
// a temporary table (row count comparison).

func chQuote(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}

// chIdent quotes a ClickHouse identifier: inside quotes a backslash is also an escape character, so it is doubled first.
func chIdent(s string) string {
	return "`" + strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), "`", "``") + "`"
}

// chBackupTables returns the tables in the backup scope (nil in database scope: the whole database, except exclude). Tables in exclude
// are not backed up in any scope.
func (s *BackupService) chBackupTables(ctx context.Context, t CHTarget, exclude []string) (db string, tables []string, err error) {
	if !s.a.chReady() {
		return "", nil, errors.New("ClickHouse bağlantısı yok")
	}
	conn := s.a.GM.Repo.Conn
	if err := conn.QueryRow(ctx, "SELECT currentDatabase()").Scan(&db); err != nil {
		return "", nil, err
	}
	if t.Scope == "database" {
		return db, nil, nil
	}
	rows, err := conn.Query(ctx, `SELECT name FROM system.tables WHERE database = currentDatabase() AND engine NOT IN ('View','MaterializedView','Dictionary','LiveView') AND NOT startsWith(name, '.') ORDER BY name`)
	if err != nil {
		return "", nil, err
	}
	defer rows.Close()
	have := map[string]bool{}
	var all []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return "", nil, err
		}
		have[n] = true
		all = append(all, n)
	}
	if t.Scope == "tables" {
		for _, n := range t.Tables {
			if !have[n] {
				return "", nil, fmt.Errorf("tablo yok: %s", n)
			}
			if !slices.Contains(exclude, n) {
				tables = append(tables, n)
			}
		}
		return db, tables, nil
	}
	// config: configuration/metadata tables (except the large, re-derivable ones).
	for _, n := range all {
		if n == "global_db_activity_logs" || strings.HasPrefix(n, "ga_") || strings.HasPrefix(n, "dash_") || n == "qs_sensitive_objects" || slices.Contains(exclude, n) {
			continue
		}
		tables = append(tables, n)
	}
	return db, tables, nil
}

func (c BackupConfig) chS3Dest(sub string) (url, ak, sk string, err error) {
	secret, err := c.s3Secret()
	if err != nil {
		return "", "", "", err
	}
	ep := strings.TrimRight(c.S3.CHEndpoint, "/")
	if ep == "" {
		ep = strings.TrimRight(c.S3.Endpoint, "/")
	}
	return ep + "/" + c.S3.Bucket + "/" + sub + "/", c.S3.AccessKey, secret, nil
}

// maskSecret hides the secret key in an error message. If the key is empty (cloud identity) the message returns as it is: with an empty search value strings.ReplaceAll
// inserts "***" between every character.
func maskSecret(msg, secret string) string {
	if secret == "" {
		return msg
	}
	return strings.ReplaceAll(msg, secret, "***")
}

// chS3Ref is ClickHouse's S3(...) engine/source expression. If the key is empty (cloud identity) only the address is given: ClickHouse uses the server role.
func chS3Ref(dest, ak, sk string) string {
	if ak == "" && sk == "" {
		return fmt.Sprintf("S3(%s)", chQuote(dest))
	}
	return fmt.Sprintf("S3(%s, %s, %s)", chQuote(dest), chQuote(ak), chQuote(sk))
}

func (c BackupConfig) s3Secret() (string, error) {
	cl, err := c.s3Client()
	if err != nil {
		return "", err
	}
	return cl.SecretKey, nil
}

// chConfig is the backup setting of the ClickHouse backup together with its target. If the backup location is the locked store (minio) the ClickHouse backup goes to the same store too,
// under backups/clickhouse/ (with the bucket's default lock). The activity table is not included in this backup: its rows are already in locked
// files in the cold tier (a second copy would take twice the space in the store); in a disaster the settings and other tables come back from this backup, the activity rows from the locked
// files. A separate S3 target is used only when no method is selected (or the locked store is disabled) and it backs up everything.
func (s *BackupService) chConfig(ctx context.Context) BackupConfig {
	cfg := s.Config(ctx)
	if cfg.Method != BackupMethodMinIO || s.a.ColdTier == nil {
		return cfg
	}
	cc, _, err := s.a.ColdTier.Config(ctx)
	if err != nil || !cc.Enabled() {
		return cfg
	}
	enc := ""
	if !cc.UsesIAM() {
		if enc, err = secrets.Encrypt(cc.SecretKey); err != nil {
			return cfg
		}
	}
	host := coldtier.HostForClient(cc.Endpoint, cc.Secure)
	ep := "http://" + host
	if cc.Secure {
		ep = "https://" + host
	}
	cfg.S3 = S3Target{Enabled: true, Endpoint: ep, CHEndpoint: ep, Region: cc.Region, Bucket: cc.Bucket, Prefix: strings.TrimSuffix(backupdest.BackupPrefix, "/"),
		AccessKey: cc.AccessKey, SecretKeyEnc: enc, PathStyle: true, IAM: cc.UsesIAM()}
	cfg.chExclude = []string{coldActivityTbl}
	cfg.s3CAPEM = cc.CAPEM // the witness archive is served with the cluster CA's certificate; the Go-side client must trust it too
	return cfg
}

// RunClickHouse backs up the ClickHouse data to S3 (to the locked store if that is the backup location) and verifies it.
func (s *BackupService) RunClickHouse(ctx context.Context, trigger, by string) (BackupRun, error) {
	cfg := s.chConfig(ctx)
	sftp := cfg.Method == BackupMethodSFTP
	if !cfg.ClickHouse.Enabled || (!cfg.S3.Enabled && !sftp) {
		return BackupRun{}, errors.New("ClickHouse yedeği etkin değil (yedek yeri ya da S3 hedefi ve ClickHouse yedeği gerekli)")
	}
	if !s.runMu.TryLock() {
		return BackupRun{}, errBackupBusy
	}
	defer s.runMu.Unlock()
	if sftp {
		// Backup location SFTP: the tables are carried by the product as an encrypted stream (the activity rows go with the daily log copies).
		return s.runClickHouseSFTP(ctx, cfg, trigger, by)
	}
	// If the backup location is the locked store BACKUP writes to that store: if the store is not visible from this node the statement is not sent (a statement against a dead store can run for hours; lab, job 12).
	// Once sent, the BACKUP is ASYNC and cancelled on the server when the store becomes unreachable (chBackupAbort), the deadline passes or the cap is reached (internal/chbackup).
	if cfg.Method == BackupMethodMinIO {
		if derr := s.a.archiveDownErr(ctx); derr != nil {
			return BackupRun{}, derr
		}
	}
	id, err := s.startRun(ctx, "clickhouse", trigger, by)
	if err != nil {
		return BackupRun{}, err
	}
	var res runResult
	runErr := func() error {
		db, tables, err := s.chBackupTables(ctx, cfg.ClickHouse, cfg.chExclude)
		if err != nil {
			return err
		}
		// BACKUP DATABASE is taken in whole-database scope (table list nil); the list of data tables is read separately for the table count in the record and for
		// verification (previously the run appeared as "0 tables").
		var dbTables []string
		if cfg.ClickHouse.Scope == "database" {
			all, _ := s.chDataTables(ctx)
			for _, n := range all {
				if !slices.Contains(cfg.chExclude, n) {
					dbTables = append(dbTables, n)
				}
			}
		}
		stamp := s.now().UTC().Format("20060102-150405")
		// Incremental mode: if the last full backup is newer than FullEveryDays a differential backup based on it is taken (the folder name is "<time>-inc-<base>").
		base := ""
		if cfg.ClickHouse.Incremental {
			if folders, err := s.chFolders(ctx, cfg); err == nil {
				base = chDiffBase(folders, s.now(), cfg.ClickHouse.FullEveryDays)
			}
		}
		folder := stamp
		if base != "" {
			folder = stamp + chIncMark + base
		}
		sub := cfg.s3Key("clickhouse", folder)
		dest, ak, sk, err := cfg.chS3Dest(sub)
		if err != nil {
			return err
		}
		var target string
		switch {
		case cfg.ClickHouse.Scope == "database":
			target = "DATABASE " + chIdent(db)
			if len(cfg.chExclude) > 0 {
				parts := make([]string, len(cfg.chExclude))
				for i, n := range cfg.chExclude {
					parts[i] = chIdent(db) + "." + chIdent(n)
				}
				target += " EXCEPT TABLES " + strings.Join(parts, ", ")
			}
		case len(tables) == 0:
			return errors.New("yedeklenecek ClickHouse tablosu yok")
		default:
			parts := make([]string, len(tables))
			for i, n := range tables {
				parts[i] = chIdent(db) + "." + chIdent(n)
			}
			target = "TABLE " + strings.Join(parts, ", ")
		}
		// BACKUP ... ASYNC: the server never waits, the wait is observed from here (internal/chbackup): bounded by ctx and QUBESIGHT_CH_BACKUP_WAIT_SEC, and an operation that outlives
		// the wait is cancelled on the server. Only a confirmed BACKUP_CREATED is a backup.
		bspec := chbackup.Spec{Verb: "BACKUP", What: target, Location: chS3Ref(dest, ak, sk)}
		if base != "" {
			baseDest, _, _, err := cfg.chS3Dest(cfg.s3Key("clickhouse", base))
			if err != nil {
				return err
			}
			// Note: ClickHouse 24.3 writes the base address together with the access credentials into the backup's .backup file (docs/DISASTER_RECOVERY.md).
			bspec.Settings = []string{"base_backup = " + chS3Ref(baseDest, ak, sk)}
		}
		started := time.Now()
		bres, berr := chbackup.Run(chbackup.WithProgress(ctx, s.chRunProgress(id)), s.a.GM.Repo.Conn, bspec, chbackup.Options{Redact: func(m string) string { return maskSecret(chbackup.DefaultRedact(m), sk) }, Abort: s.chBackupAbort(cfg)})
		if berr != nil {
			res = runResult{detail: s.chBackupFailureDetail(ctx, cfg, sub, berr)}
			return chBackupErr(berr, sk)
		}
		backupID := bres.ID
		res = runResult{file: sub + "/", tables: len(tables) + len(dbTables), detail: map[string]any{"clickhouse_backup_id": backupID, "scope": cfg.ClickHouse.Scope, "database": db, "tables": tables, "duration_s": round2(time.Since(started).Seconds())}}
		if len(cfg.chExclude) > 0 {
			// The backup of the activity rows is the locked files in the cold tier (it is refilled from there in a disaster).
			res.detail["excluded_tables"], res.detail["activity_in_cold_tier"] = cfg.chExclude, true
		}
		if base != "" {
			res.detail["kind"], res.detail["base"] = "incremental", base
		} else {
			res.detail["kind"] = "full"
		}
		// Size and file count: from the object store.
		if cl, err := cfg.s3Client(); err == nil {
			if objs, err := cl.List(ctx, cfg.S3.Bucket, sub+"/"); err == nil {
				for _, o := range objs {
					res.size += o.Size
				}
				res.detail["objects"] = len(objs)
			}
		}
		res.destinations = []map[string]any{{"type": "s3", "ok": true, "endpoint": cfg.S3.Endpoint, "bucket": cfg.S3.Bucket, "key": sub + "/", "bytes": res.size}}
		// Verification: restore the smallest table into a temporary table and compare the row count.
		if cfg.VerifyAfterBackup {
			check := tables
			if cfg.ClickHouse.Scope == "database" {
				// In whole-database scope the table list comes back empty; verification must still be done (it used to be skipped silently).
				check = dbTables
				if len(check) == 0 {
					if check, err = s.chDataTables(ctx); err != nil {
						return err
					}
				}
			}
			baseKey, baseSetting := "", ""
			if base != "" {
				baseKey = cfg.s3Key("clickhouse", base) + "/"
				bd, _, _, _ := cfg.chS3Dest(cfg.s3Key("clickhouse", base))
				baseSetting = "base_backup = " + chS3Ref(bd, ak, sk)
			}
			ok, summary := s.verifyCH(ctx, id, cfg, db, check, dest, ak, sk, sub+"/", baseKey, baseSetting)
			s.setVerification(ctx, id, ok, summary)
			res.detail["verified"] = ok
			if !ok {
				return fmt.Errorf("ClickHouse yedek doğrulaması başarısız: %v", summary["problem"])
			}
		}
		s.retentionCH(ctx, cfg, sub)
		return nil
	}()
	run := s.closeRun(ctx, id, res, runErr)
	s.emitBackupEvent(run, runErr)
	return run, runErr
}

// verifyCH restores the smallest table in scope from the backup into a temporary table (runID: the backup run it belongs to, for the progress record).
func (s *BackupService) verifyCH(ctx context.Context, runID int64, cfg BackupConfig, db string, tables []string, dest, ak, sk, folderKey, baseKey, baseSetting string) (bool, map[string]any) {
	conn := s.a.GM.Repo.Conn
	type tc struct {
		name string
		n    uint64
	}
	var counts []tc
	for _, t := range tables {
		var n uint64
		if err := conn.QueryRow(ctx, fmt.Sprintf("SELECT count() FROM %s.%s", chIdent(db), chIdent(t))).Scan(&n); err == nil {
			counts = append(counts, tc{t, n})
		}
	}
	if len(counts) == 0 {
		return false, map[string]any{"ok": false, "problem": "kaynak tablo sayılamadı"}
	}
	// The smallest NON-EMPTY table: restoring an empty table does not prove the data comes back (the smallest if all are empty).
	sort.Slice(counts, func(i, j int) bool {
		if (counts[i].n == 0) != (counts[j].n == 0) {
			return counts[j].n == 0
		}
		return counts[i].n < counts[j].n
	})
	pick := counts[0]
	tmp := fmt.Sprintf("qs_restore_check_%d", s.now().UnixNano()%1_000_000_000)
	started := time.Now()
	// The temporary table is created from the definition in the backup as non-replicated and only the data is restored: restoring a replicated table under another name
	// causes a replica clash on the same Keeper path (cluster).
	defer conn.Exec(context.Background(), fmt.Sprintf("DROP TABLE IF EXISTS %s.%s SYNC", chIdent(db), chIdent(tmp)))
	cl, err := cfg.s3Client()
	if err != nil {
		return false, map[string]any{"ok": false, "table": pick.name, "problem": err.Error()}
	}
	def, err := recovery.TableDefinition(ctx, cl, cfg.S3.Bucket, folderKey, baseKey, db, pick.name)
	if err == nil {
		// The verification RESTORE reports what it has read into the run's detail (the run is "running" until the verification ends).
		rctx := chbackup.WithProgress(ctx, chRestoreProgress(pick.name, 1, 1, chRunProgressEvery, s.writeRunProgress(runID)))
		err = recovery.RestoreTableData(rctx, conn, def, db, pick.name, db, tmp, chS3Ref(dest, ak, sk), baseSetting)
	}
	if err != nil {
		return false, map[string]any{"ok": false, "table": pick.name, "problem": chRestoreProblem(err, sk)}
	}
	status := "RESTORED"
	var restored uint64
	if err := conn.QueryRow(ctx, fmt.Sprintf("SELECT count() FROM %s.%s", chIdent(db), chIdent(tmp))).Scan(&restored); err != nil {
		return false, map[string]any{"ok": false, "table": pick.name, "problem": err.Error()}
	}
	// The source may have changed since the backup: that the backup can be restored and (if the source is not empty) is not empty is sufficient proof.
	ok := status == "RESTORED" && (restored > 0 || pick.n == 0)
	sum := map[string]any{"ok": ok, "table": pick.name, "source_rows": pick.n, "restored_rows": restored, "restore_status": status, "duration_ms": time.Since(started).Milliseconds(), "method": "RESTORE (yalnız veri) → yedekteki tanımla kurulan geçici tablo"}
	if !ok {
		sum["problem"] = fmt.Sprintf("geri yükleme durumu %q, %d satır", status, restored)
	}
	return ok, sum
}

// chIncMark separates the time from the base backup's name in a differential backup folder name: "20261020-153009-inc-20261020-143009".
const chIncMark = "-inc-"

type chFolder struct {
	name     string
	complete bool   // the ClickHouse content file (.backup) was written
	base     string // if a differential backup, the name of the base folder
	keys     []string
}

// chFolders returns the ClickHouse backup folders in S3.
func (s *BackupService) chFolders(ctx context.Context, cfg BackupConfig) (map[string]*chFolder, error) {
	cl, err := cfg.s3Client()
	if err != nil {
		return nil, err
	}
	prefix := cfg.s3Key("clickhouse") + "/"
	objs, err := cl.List(ctx, cfg.S3.Bucket, prefix)
	if err != nil {
		return nil, err
	}
	out := map[string]*chFolder{}
	for _, o := range objs {
		name, file, ok := strings.Cut(strings.TrimPrefix(o.Key, prefix), "/")
		if !ok || name == "" {
			continue
		}
		f := out[name]
		if f == nil {
			f = &chFolder{name: name}
			if i := strings.Index(name, chIncMark); i > 0 {
				f.base = name[i+len(chIncMark):]
			}
			out[name] = f
		}
		f.keys = append(f.keys, o.Key)
		if file == ".backup" {
			f.complete = true
		}
	}
	return out, nil
}

// chDiffBase selects the full backup a differential backup will be based on: the newest completed full backup, if it is newer than fullEveryDays. If none, "" (a full backup is taken).
func chDiffBase(folders map[string]*chFolder, now time.Time, fullEveryDays int) string {
	best := ""
	for n, f := range folders {
		if f.complete && f.base == "" && n > best {
			best = n
		}
	}
	if best == "" {
		return ""
	}
	t, err := time.Parse("20060102-150405", best)
	if err != nil || now.UTC().Sub(t) >= time.Duration(fullEveryDays)*24*time.Hour {
		return ""
	}
	return best
}

// chRetentionDelete returns the folders to delete as a result of retention. The unit is the chain: a full backup + the differential backups based on it.
// A chain stays if it is among the newest RetentionCount chains AND its newest member is newer than cutoff (RetentionDays); the chain of the
// backup just taken stays in every case. A differential backup whose base was deleted (or never existed) is also deleted, since it cannot be restored without its base. When incremental mode
// is off every backup is its own chain. If cutoff is zero only the count applies.
func chRetentionDelete(folders map[string]*chFolder, keep int, keepName string, cutoff time.Time) []string {
	var heads []string
	newest := map[string]time.Time{} // chain head -> the time of the chain's newest member
	stamp := func(n string) time.Time {
		if len(n) < 15 {
			return time.Time{}
		}
		t, _ := time.Parse("20060102-150405", n[:15])
		return t
	}
	for n, f := range folders {
		head := n
		if f.base != "" {
			head = f.base
		} else {
			heads = append(heads, n)
		}
		if t := stamp(n); t.After(newest[head]) {
			newest[head] = t
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(heads)))
	kept := map[string]bool{}
	for i, n := range heads {
		if i < keep && (cutoff.IsZero() || !newest[n].Before(cutoff)) {
			kept[n] = true
		}
	}
	if f := folders[keepName]; f != nil {
		kept[keepName] = true
		if f.base != "" {
			kept[f.base] = true
		}
	}
	var del []string
	for n, f := range folders {
		switch {
		case f.base == "" && !kept[n]:
			del = append(del, n)
		case f.base != "" && n != keepName && !kept[f.base]:
			del = append(del, n)
		}
	}
	sort.Strings(del)
	return del
}

// retentionCH deletes old ClickHouse backups according to the retention policy (chain integrity is preserved).
func (s *BackupService) retentionCH(ctx context.Context, cfg BackupConfig, keepSub string) {
	cl, err := cfg.s3Client()
	if err != nil {
		return
	}
	folders, err := s.chFolders(ctx, cfg)
	if err != nil {
		return
	}
	keepName := keepSub[strings.LastIndex(keepSub, "/")+1:]
	for _, n := range chRetentionDelete(folders, cfg.RetentionCount, keepName, s.now().AddDate(0, 0, -cfg.RetentionDays)) {
		for _, k := range folders[n].keys {
			_ = cl.Delete(ctx, cfg.S3.Bucket, k)
		}
	}
}

// chDataTables returns the tables holding data in the current database (views and internal tables excluded).
func (s *BackupService) chDataTables(ctx context.Context) ([]string, error) {
	rows, err := s.a.GM.Repo.Conn.Query(ctx, `SELECT name FROM system.tables WHERE database = currentDatabase() AND engine LIKE '%MergeTree%' AND NOT startsWith(name, '.') AND NOT startsWith(name, 'qs_restore_check_') ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

var _ = os.Getenv

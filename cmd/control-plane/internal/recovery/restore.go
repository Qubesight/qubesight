// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package recovery

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"log"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/qubesight/control-plane/internal/backup"
	"github.com/qubesight/control-plane/internal/chbackup"
	"github.com/qubesight/control-plane/internal/chddl"
	"github.com/qubesight/control-plane/internal/chschema"
	"github.com/qubesight/control-plane/internal/coldtier"
	"github.com/qubesight/control-plane/internal/s3lite"
)

// DR restore: the primary's backups (PostgreSQL .qsb + ClickHouse BACKUP) are restored onto a freshly installed DR server. The target installation
// is the same or a newer version (the schema changes only by addition). PostgreSQL is written in a single transaction (safe while the control-plane is running);
// the worker and snmp-trap stop during the restore.

var identRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func pgIdent(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }
func chIdent(s string) string {
	return "`" + strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), "`", "\\`") + "`"
}
func chStr(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}

// PGReport is the summary of the PostgreSQL restore.
type PGReport struct {
	Tables    int      `json:"tables"`
	Rows      int64    `json:"rows"`
	Sequences int      `json:"sequences"`
	Skipped   []string `json:"skipped"` // tables in the backup but not in DR's product schema (added manually / test leftovers)
	Problems  []string `json:"problems"`
	Seconds   float64  `json:"seconds"`
	// BackupPaused: the scheduled backup coming from the primary was turned off on DR (see below).
	BackupPaused bool `json:"backup_paused"`
	// SourceSchema / SourceVersion: the backup's schema version (newest migration) and the product version that took the backup.
	SourceSchema  int    `json:"source_schema,omitempty"`
	SourceVersion string `json:"source_version,omitempty"`
}

// PGFixup is an extra step that adapts the restored data to this installation in the same transaction (e.g. internal/api SettleRestoredBackupNow: the "Back up now" job
// shown as "running" in the backup). It runs before the restore transaction finishes: the running server never sees the unadapted data. A failed step is
// rolled back and logged; it does not stop the restore.
type PGFixup func(ctx context.Context, tx *sql.Tx) error

// RestorePostgresGuarded writes the .qsb backup (with the admin connection, migrated to the current schema) into the target's public schema: first the user
// triggers (append-only protections) are turned off and the tables are emptied (except schema_migrations), then the backup is written, the sequence
// counters are set to the largest ID and the triggers are turned back on. The target holds only the DR installation's own initial data.
//
// All in ONE transaction. The installation does the restore inside the running control-plane; when done in separate steps the server saw the emptied
// table and wrote its own default, and the row in the backup was skipped on conflict (lab, Oct 24: the locked-store setting stayed 'off',
// the catalog step of the return from disaster failed with "no setting"). In a single transaction the ALTER/TRUNCATE lock is held until the transaction ends: the running server's
// read waits and sees the backup directly when the lock is released; an interrupted restore changes nothing either.
//
// If the backup's schema is newer than this binary knows (guard.Known; an empty guard does not check) it is rejected without anything
// being persisted: the manifest is at the end of the archive, and since what was written is in a single transaction it is rolled back (*SchemaTooNewError). fixups
// run in order in the same transaction after the backup is written.
func RestorePostgresGuarded(ctx context.Context, db *sql.DB, r io.Reader, key []byte, guard SchemaGuard, fixups ...PGFixup) (PGReport, error) {
	started := time.Now()
	rep := PGReport{Problems: []string{}}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return rep, err
	}
	defer tx.Rollback() //nolint:errcheck // Commit'ten sonra etkisizdir
	tables, err := pgTables(ctx, tx)
	if err != nil {
		return rep, err
	}
	for _, t := range tables {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE public.`+pgIdent(t)+` DISABLE TRIGGER USER`); err != nil {
			return rep, fmt.Errorf("%s tetikleyicileri kapatılamadı (yönetici hesabı mı?): %w", t, err)
		}
	}
	var targets []string
	for _, t := range tables {
		if t != "schema_migrations" {
			targets = append(targets, "public."+pgIdent(t))
		}
	}
	if len(targets) > 0 {
		if _, err := tx.ExecContext(ctx, `TRUNCATE TABLE `+strings.Join(targets, ", ")+` CASCADE`); err != nil {
			return rep, fmt.Errorf("DR veritabanı boşaltılamadı: %w", err)
		}
	}
	br, err := backup.Restore(ctx, tx, r, key, backup.RestoreOptions{Schema: "public", BatchSize: 1000, SkipUnknownTables: true})
	if err != nil {
		return rep, fmt.Errorf("yedek geri yüklenemedi: %w", err)
	}
	rep.SourceSchema, rep.SourceVersion = MaxMigration(br.Manifest), SourceVersionOf(br.Manifest, guard.SourceVersion)
	if err := CheckSchema(br.Manifest, guard); err != nil {
		return rep, err // the transaction is rolled back (defer tx.Rollback)
	}
	rep.Tables, rep.Rows, rep.Skipped = br.RestoredTables, br.RestoredRows, br.Skipped
	rep.Problems = append(rep.Problems, br.Problems...)
	// If a sequence counter cannot be set the transaction breaks: the savepoint rescues the transaction, the problem is written to the report.
	if _, err := tx.ExecContext(ctx, `SAVEPOINT qs_sequences`); err != nil {
		return rep, err
	}
	n, err := resetSequences(ctx, tx)
	if err != nil {
		rep.Problems = append(rep.Problems, "dizi sayaçları ayarlanamadı: "+err.Error())
		if _, err := tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT qs_sequences`); err != nil {
			return rep, err
		}
	}
	rep.Sequences = n
	// The backup setting is the primary's (same bucket and prefix). If DR, while passive, backed up its own (old) data there it would prune the primary's backups
	// with the retention policy and at the next restore the "newest backup" would be DR's. So the schedule is turned off on DR;
	// when DR becomes the main server (takeover) the admin turns backup on again with the new target.
	res, err := tx.ExecContext(ctx, `UPDATE system_settings SET value = jsonb_set(value, '{enabled}', 'false'::jsonb), updated_at = NOW()
		WHERE key = 'backup_config' AND value->>'enabled' = 'true'`)
	if err != nil {
		return rep, fmt.Errorf("DR'de zamanlanmış yedekleme kapatılamadı: %w", err)
	}
	if k, _ := res.RowsAffected(); k > 0 {
		rep.BackupPaused = true
	}
	for _, fix := range fixups {
		if _, err := tx.ExecContext(ctx, `SAVEPOINT qs_fixup`); err != nil {
			return rep, err
		}
		if err := fix(ctx, tx); err != nil {
			log.Printf("[restore] could not adapt the restored data (the restore continues): %v", err)
			if _, err := tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT qs_fixup`); err != nil {
				return rep, err
			}
		}
	}
	for _, t := range tables {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE public.`+pgIdent(t)+` ENABLE TRIGGER USER`); err != nil {
			return rep, fmt.Errorf("%s tetikleyicileri açılamadı: %w", t, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return rep, fmt.Errorf("geri yükleme işlemi tamamlanamadı: %w", err)
	}
	rep.Seconds = time.Since(started).Seconds()
	return rep, nil
}

func pgTables(ctx context.Context, db backup.DB) ([]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT table_name FROM information_schema.tables WHERE table_schema = 'public' AND table_type = 'BASE TABLE' ORDER BY table_name`)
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
		if identRE.MatchString(n) {
			out = append(out, n)
		}
	}
	return out, rows.Err()
}

// resetSequences sets every sequence counter in public to the largest value of the column it belongs to (so that new records do not collide with old IDs).
func resetSequences(ctx context.Context, db backup.DB) (int, error) {
	rows, err := db.QueryContext(ctx, `SELECT s.relname, t.relname, a.attname FROM pg_class s
		JOIN pg_depend d ON d.objid = s.oid AND d.deptype IN ('a','i')
		JOIN pg_class t ON t.oid = d.refobjid
		JOIN pg_attribute a ON a.attrelid = t.oid AND a.attnum = d.refobjsubid
		JOIN pg_namespace n ON n.oid = s.relnamespace
		WHERE s.relkind = 'S' AND n.nspname = 'public'`)
	if err != nil {
		return 0, err
	}
	type seq struct{ seq, table, col string }
	var all []seq
	for rows.Next() {
		var x seq
		if err := rows.Scan(&x.seq, &x.table, &x.col); err != nil {
			rows.Close()
			return 0, err
		}
		all = append(all, x)
	}
	rows.Close()
	n := 0
	for _, x := range all {
		q := fmt.Sprintf(`SELECT setval('public.%s', COALESCE((SELECT max(%s) FROM public.%s), 0) + 1, false)`,
			strings.ReplaceAll(pgIdent(x.seq), "'", "''"), pgIdent(x.col), pgIdent(x.table))
		if _, err := db.ExecContext(ctx, q); err != nil {
			return n, fmt.Errorf("%s: %w", x.seq, err)
		}
		n++
	}
	return n, nil
}

// ---------------------------------------------------------------- ClickHouse

// CHTable is the restore result of a table.
type CHTable struct {
	Table   string `json:"table"`
	Rows    uint64 `json:"rows"`
	Created bool   `json:"created"`           // did not exist on DR, created with the definition in the backup
	Skipped string `json:"skipped,omitempty"` // not_a_table: not a data table (view, dictionary...), cluster_schema: derived cluster schema; the product builds it itself, it is not restored
	Error   string `json:"error,omitempty"`
}

// CHReport is the summary of the ClickHouse restore.
type CHReport struct {
	Backup  string    `json:"backup"`
	Tables  []CHTable `json:"tables"`
	Rows    uint64    `json:"rows"`
	Seconds float64   `json:"seconds"`
}

// S3Source is the object store where the backups are kept.
type S3Source struct {
	Endpoint   string // e.g. http://192.0.2.183:19000 (reachable from this machine)
	CHEndpoint string // the address the ClickHouse server will reach (if empty, Endpoint)
	Region     string
	Bucket     string
	Prefix     string // the prefix in the backup setting (e.g. qubesight)
	AccessKey  string
	SecretKey  string
	// CAPEM: the CA that signed the https endpoint's certificate (the cluster CA for the witness archive); empty: system roots only.
	CAPEM string
}

func (s S3Source) client() (*s3lite.Client, error) {
	hc, err := coldtier.S3HTTPClient(s.Endpoint, s.CAPEM)
	if err != nil {
		return nil, err
	}
	return &s3lite.Client{Endpoint: s.Endpoint, Region: s.Region, AccessKey: s.AccessKey, SecretKey: s.SecretKey, PathStyle: true, HTTP: hc}, nil
}

func (s S3Source) key(parts ...string) string {
	all := []string{}
	if p := strings.Trim(s.Prefix, "/"); p != "" {
		all = append(all, p)
	}
	return strings.Join(append(all, parts...), "/")
}

// LatestPostgres finds the newest PostgreSQL backup (its key) in S3.
func LatestPostgres(ctx context.Context, s S3Source) (string, error) {
	cl, err := s.client()
	if err != nil {
		return "", err
	}
	objs, err := cl.List(ctx, s.Bucket, s.key("postgres")+"/")
	if err != nil {
		return "", err
	}
	best := ""
	for _, o := range objs {
		if strings.HasSuffix(o.Key, ".qsb") && o.Key > best {
			best = o.Key
		}
	}
	if best == "" {
		return "", fmt.Errorf("S3'te PostgreSQL yedeği yok (%s)", s.key("postgres"))
	}
	return best, nil
}

// OpenObject reads an object in S3.
func OpenObject(ctx context.Context, s S3Source, key string) (io.ReadCloser, error) {
	cl, err := s.client()
	if err != nil {
		return nil, err
	}
	return cl.Get(ctx, s.Bucket, key)
}

// CHBackup is the ClickHouse backup to be restored.
type CHBackup struct {
	Folder string              // S3 key, ends with "/"
	Base   string              // for an incremental backup, the folder of the full backup it is based on (S3 key, ends with "/"); empty for a full backup
	Tables map[string][]string // database -> tables
}

// LatestClickHouse finds the newest completed ClickHouse backup in S3. The content (tables, base backup) is read from ClickHouse's own
// content file (.backup): the unchanged files (including table definitions) are not in the incremental backup's folder, they are in the base.
func LatestClickHouse(ctx context.Context, s S3Source) (CHBackup, error) {
	cl, err := s.client()
	if err != nil {
		return CHBackup{}, err
	}
	base := s.key("clickhouse") + "/"
	objs, err := cl.List(ctx, s.Bucket, base)
	if err != nil {
		return CHBackup{}, err
	}
	var folders []string
	for _, o := range objs {
		rest := strings.TrimPrefix(o.Key, base)
		if f, file, ok := strings.Cut(rest, "/"); ok && file == ".backup" {
			folders = append(folders, f)
		}
	}
	if len(folders) == 0 {
		return CHBackup{}, fmt.Errorf("S3'te tamamlanmış ClickHouse yedeği yok (%s)", base)
	}
	sort.Strings(folders)
	b := CHBackup{Folder: base + folders[len(folders)-1] + "/"}
	body, err := cl.Get(ctx, s.Bucket, b.Folder+".backup")
	if err != nil {
		return b, fmt.Errorf("yedeğin içerik dosyası okunamadı: %w", err)
	}
	defer body.Close()
	raw, err := io.ReadAll(io.LimitReader(body, 512<<20))
	if err != nil {
		return b, err
	}
	tables, baseFolder := ParseBackupManifest(string(raw))
	if len(tables) == 0 {
		return b, fmt.Errorf("yedeğin içerik dosyasında tablo tanımı yok (%s)", b.Folder)
	}
	b.Tables = tables
	if baseFolder != "" {
		b.Base = base + baseFolder + "/"
	}
	return b, nil
}

var (
	manifestMetaRE = regexp.MustCompile(`<name>metadata/([^<>/]+)/([^<>/]+)\.sql</name>`)
	manifestBaseRE = regexp.MustCompile(`<base_backup>S3\((?:'|&apos;|\\')([^'&\\]+)`)
)

// ParseBackupManifest extracts the tables and (for an incremental backup) the base backup's folder name from the ClickHouse .backup content file.
// The file also contains the S3 credentials of the base backup (ClickHouse 24.3); only the address is read, nothing else is used.
func ParseBackupManifest(xml string) (map[string][]string, string) {
	tables := map[string][]string{}
	seen := map[string]bool{}
	for _, m := range manifestMetaRE.FindAllStringSubmatch(xml, -1) {
		db, tbl := unescapeCH(m[1]), unescapeCH(m[2])
		if seen[db+"\x00"+tbl] {
			continue
		}
		seen[db+"\x00"+tbl] = true
		tables[db] = append(tables[db], tbl)
	}
	baseFolder := ""
	if m := manifestBaseRE.FindStringSubmatch(xml); m != nil {
		parts := strings.Split(strings.TrimRight(m[1], "/"), "/")
		baseFolder = parts[len(parts)-1]
	}
	return tables, baseFolder
}

// unescapeCH decodes the %XX escapes in ClickHouse backup paths.
func unescapeCH(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			var v byte
			if _, err := fmt.Sscanf(s[i+1:i+3], "%02X", &v); err == nil {
				b.WriteByte(v)
				i += 2
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// RestoreClickHouse restores the tables in the backup into DR's database. Each table is first restored under a temporary name, then copied over the COMMON
// columns with the target table (the column set may change across versions) and the counts are compared. A table not on DR is created with
// the definition in the backup. Materialized view sources (the event table) are written first; the summary tables are emptied afterwards and filled
// as in the backup, so that rows the views produce during event insertion are not counted twice.
func RestoreClickHouse(ctx context.Context, conn driver.Conn, s S3Source, b CHBackup, sourceDB string, backupTables []string) (CHReport, error) {
	return RestoreClickHouseWith(ctx, conn, s, b, sourceDB, backupTables, RestoreOptions{})
}

// RestoreOptions tunes RestoreClickHouseWith.
type RestoreOptions struct {
	// Done lists tables that an earlier attempt already restored; they are skipped. If any materialized-view source table (event
	// table) has to be restored again, every summary table is restored again too: re-inserting the event rows feeds the views a
	// second time, and only reloading the summaries from the backup keeps them exact.
	Done map[string]bool
	// Progress is called before each table (current = table name) and after the last one (current = "").
	Progress func(current string, done, total int, rows uint64)
}

// ProgressLine is the compact one-line form of the progress of a running RESTORE for a log (the server and the command line are English): the table, what has been read from the backup so
// far, the time. The screens render the same facts from the structured record (api: chRestoreProgress, UI: backupProgress.ts).
func ProgressLine(p chbackup.Progress, table string, no, total int) string {
	parts := []string{}
	if table != "" {
		if total > 0 {
			parts = append(parts, fmt.Sprintf("table %d/%d %s", no, total, table))
		} else {
			parts = append(parts, "table "+table)
		}
	}
	if p.FilesRead > 0 {
		parts = append(parts, fmt.Sprintf("%d files read", p.FilesRead))
	}
	if p.BytesRead > 0 {
		parts = append(parts, fmt.Sprintf("%d MB read", p.BytesRead>>20))
	}
	if p.FilesRead == 0 && p.BytesRead == 0 {
		parts = append(parts, "the server has not reported counters yet")
	}
	parts = append(parts, "running for "+p.Elapsed.Round(time.Second).String())
	return strings.Join(parts, " · ")
}

// RestoreClickHouseWith is RestoreClickHouse with options (resume and progress).
func RestoreClickHouseWith(ctx context.Context, conn driver.Conn, s S3Source, b CHBackup, sourceDB string, backupTables []string, opts RestoreOptions) (CHReport, error) {
	started := time.Now()
	rep := CHReport{Backup: b.Folder}
	defClient, err := s.client()
	if err != nil {
		return rep, err
	}
	var cur string
	if err := conn.QueryRow(ctx, "SELECT currentDatabase()").Scan(&cur); err != nil {
		return rep, err
	}
	ep := strings.TrimRight(s.CHEndpoint, "/")
	if ep == "" {
		ep = strings.TrimRight(s.Endpoint, "/")
	}
	src := fmt.Sprintf("S3(%s, %s, %s)", chStr(ep+"/"+s.Bucket+"/"+b.Folder), chStr(s.AccessKey), chStr(s.SecretKey))
	baseSetting := ""
	if b.Base != "" {
		// Incremental backup: the base is given explicitly with the address DR reaches and with DR's keys, instead of the address written into the backup
		// (the primary's S3 address or key may differ from DR's).
		baseSetting = fmt.Sprintf("base_backup = S3(%s, %s, %s)", chStr(ep+"/"+s.Bucket+"/"+b.Base), chStr(s.AccessKey), chStr(s.SecretKey))
	}

	type info struct{ engine, deps string }
	existing := map[string]info{}
	rows, err := conn.Query(ctx, `SELECT name, engine, toString(dependencies_table) FROM system.tables WHERE database = currentDatabase()`)
	if err != nil {
		return rep, err
	}
	for rows.Next() {
		var n string
		var in info
		if err := rows.Scan(&n, &in.engine, &in.deps); err != nil {
			rows.Close()
			return rep, err
		}
		existing[n] = in
	}
	rows.Close()

	// Order: those that are materialized view sources first, then the others; non-MergeTree ones such as views/dictionaries/Join are skipped.
	var first, rest []string
	for _, t := range backupTables {
		if !identRE.MatchString(t) && !strings.HasPrefix(t, ".inner") {
			continue
		}
		if strings.HasPrefix(t, ".inner") {
			continue
		}
		if why := restoreSkipReason(t); why != "" {
			rep.Tables = append(rep.Tables, CHTable{Table: t, Skipped: why})
			continue
		}
		in, ok := existing[t]
		if ok && !strings.Contains(in.engine, "MergeTree") {
			continue
		}
		if ok && in.deps != "[]" && in.deps != "" {
			first = append(first, t)
		} else {
			rest = append(rest, t)
		}
	}
	sort.Strings(first)
	sort.Strings(rest)
	redoSummaries := false
	for _, t := range first {
		if !opts.Done[t] {
			redoSummaries = true
		}
	}
	all := append(first, rest...)
	for i, t := range all {
		if opts.Done[t] && (!redoSummaries || i < len(first)) {
			continue
		}
		if opts.Progress != nil {
			opts.Progress(t, i, len(all), rep.Rows)
		}
		res := CHTable{Table: t}
		def, err := TableDefinition(ctx, defClient, s.Bucket, b.Folder, b.Base, sourceDB, t)
		if err == nil && existing[t].engine == "" && !mergeTreeTableDef(def) {
			// A view/dictionary not yet present on this installation: it cannot be built like a table; the product creates it (when needed) with its own definition.
			res.Skipped = "not_a_table"
			rep.Tables = append(rep.Tables, res)
			continue
		}
		if err == nil {
			err = restoreCHTable(ctx, conn, src, baseSetting, def, sourceDB, cur, t, existing[t].engine, existing[t].engine != "", &res)
		}
		if err != nil {
			res.Error = err.Error()
		}
		rep.Tables = append(rep.Tables, res)
		rep.Rows += res.Rows
	}
	if opts.Progress != nil {
		opts.Progress("", len(all), len(all), rep.Rows)
	}
	rep.Seconds = time.Since(started).Seconds()
	return rep, nil
}

// restoreSkipReason is the reason a table in the backup is not restored at all ("" = it is restored). The cluster schema (qs_cluster_schema) is derived
// data: since the restore builds it by dropping the replication part it came back as a local table, the first node's publish wrote into the local table and the joining
// node never saw the schema (2.0.4 #26). It is rewritten from the node's tables when the cluster is built (Convert) and before every join.
func restoreSkipReason(table string) string {
	if table == chschema.SchemaTable {
		return "cluster_schema"
	}
	return ""
}

var tableDefRE = regexp.MustCompile(`(?is)^\s*(CREATE|ATTACH)\s+TABLE\b.*\bENGINE\s*=\s*\w*MergeTree`)

// mergeTreeTableDef is whether the definition in the backup is a MergeTree data table (not a view, dictionary, Memory/Join table).
func mergeTreeTableDef(def string) bool {
	return tableDefRE.MatchString(def)
}

func memoryLimitErr(err error) bool {
	if err == nil {
		return false
	}
	m := err.Error()
	return strings.Contains(m, "code: 241") || strings.Contains(m, "MEMORY_LIMIT_EXCEEDED") || strings.Contains(m, "Memory limit")
}

// sliceRows: a partition that hits the memory limit is copied part by part and, within a part, in slices of this many rows. The materialized views attached
// to the event table process each slice separately; keeping the slice small keeps ClickHouse's total memory limit from being exceeded on small installations too.
var sliceRows uint64 = 100000

// copyPartitionSliced deletes a partition left half-done because of the memory limit from the target and copies it again slice by slice from the temporary table. What the half-done
// copy wrote into the materialized views does not remain, because the summary tables are refilled afterwards as in the backup.
func copyPartitionSliced(ctx context.Context, conn driver.Conn, cur, t, tmp, list, p string) error {
	if err := conn.Exec(ctx, fmt.Sprintf("ALTER TABLE %s.%s DROP PARTITION ID %s", chIdent(cur), chIdent(t), chStr(p))); err != nil {
		return fmt.Errorf("yarım bölüm silinemedi: %w", err)
	}
	rows, err := conn.Query(ctx, `SELECT name, rows FROM system.parts WHERE database = currentDatabase() AND table = ? AND partition_id = ? AND active ORDER BY name`, tmp, p)
	if err != nil {
		return err
	}
	type part struct {
		name string
		rows uint64
	}
	var parts []part
	for rows.Next() {
		var pt part
		if err := rows.Scan(&pt.name, &pt.rows); err != nil {
			rows.Close()
			return err
		}
		parts = append(parts, pt)
	}
	rows.Close()
	for _, pt := range parts {
		for off := uint64(0); off < pt.rows; off += sliceRows {
			q := fmt.Sprintf("INSERT INTO %s.%s (%s) SELECT %s FROM %s.%s WHERE _partition_id = %s AND _part = %s AND _part_offset >= %d AND _part_offset < %d SETTINGS max_threads = 1, max_insert_threads = 1, max_block_size = 8192, insert_deduplicate = 1",
				chIdent(cur), chIdent(t), list, list, chIdent(cur), chIdent(tmp), chStr(p), chStr(pt.name), off, off+sliceRows)
			var err error
			for attempt := 0; attempt < 4; attempt++ {
				if err = conn.Exec(ctx, q); err == nil || !memoryLimitErr(err) {
					break
				}
				// Background merges also take a share of the same total limit: after a short wait the same slice is retried.
				// With wide rows a slice may be split into several blocks and the memory error may come in the second block: on a replicated table the retry
				// skips the blocks already written via block deduplication (insert_deduplicate = 1 is given explicitly; chmem turns it off by default
				// for INSERT ... SELECT).
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(time.Duration(5*(attempt+1)) * time.Second):
				}
			}
			if err != nil {
				return fmt.Errorf("parça %s, satır %d: %w", pt.name, off, err)
			}
		}
	}
	return nil
}

func collapsingEngine(engine string) bool {
	for _, e := range []string{"Replacing", "Summing", "Aggregating", "Collapsing", "Graphite"} {
		if strings.Contains(engine, e) {
			return true
		}
	}
	return false
}

// tablePartitions is the active partition IDs of the table (a single "all" for an unpartitioned table).
func tablePartitions(ctx context.Context, conn driver.Conn, table string) ([]string, error) {
	rows, err := conn.Query(ctx, `SELECT DISTINCT partition_id FROM system.parts WHERE database = currentDatabase() AND table = ? AND active ORDER BY partition_id`, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func restoreCHTable(ctx context.Context, conn driver.Conn, src, baseSetting, def, sourceDB, cur, t, engine string, exists bool, res *CHTable) error {
	if !exists {
		// Not on DR: created with the definition in the backup (the replication part is dropped; if DR is in cluster mode the connection wrapper makes it replicated again),
		// then only the data is restored.
		if err := RestoreTableData(ctx, conn, def, sourceDB, t, cur, t, src, baseSetting); err != nil {
			return err
		}
		res.Created = true
		return conn.QueryRow(ctx, "SELECT count() FROM "+chIdent(cur)+"."+chIdent(t)).Scan(&res.Rows)
	}
	tmp := "__qsr_" + t
	if len(tmp) > 200 {
		return fmt.Errorf("tablo adı çok uzun")
	}
	_ = conn.Exec(ctx, "DROP TABLE IF EXISTS "+chIdent(cur)+"."+chIdent(tmp)+" SYNC")
	if err := RestoreTableData(ctx, conn, def, sourceDB, t, cur, tmp, src, baseSetting); err != nil {
		_ = conn.Exec(context.Background(), "DROP TABLE IF EXISTS "+chIdent(cur)+"."+chIdent(tmp)+" SYNC")
		return err
	}
	defer func() {
		_ = conn.Exec(context.Background(), "DROP TABLE IF EXISTS "+chIdent(cur)+"."+chIdent(tmp)+" SYNC")
	}()
	n, err := copyAndVerify(ctx, conn, cur, t, tmp, engine)
	res.Rows = n
	return err
}

// copyAndVerify copies the temporary table opened from the backup to the target partition by partition over the common columns and compares the row counts.
func copyAndVerify(ctx context.Context, conn driver.Conn, cur, t, tmp, engine string) (uint64, error) {
	var rows uint64
	cols, err := commonColumns(ctx, conn, t, tmp)
	if err != nil {
		return rows, err
	}
	if len(cols) == 0 {
		return rows, fmt.Errorf("ortak sütun yok")
	}
	// Merging engines (Replacing/Summing/Aggregating/Collapsing) reduce rows with the same key to one on write and on merge:
	// the row count of the merged view (FINAL) is compared, not the raw row count.
	final := ""
	if collapsingEngine(engine) {
		final = " FINAL"
	}
	var want uint64
	if err := conn.QueryRow(ctx, "SELECT count() FROM "+chIdent(cur)+"."+chIdent(tmp)+final).Scan(&want); err != nil {
		return rows, err
	}
	if err := conn.Exec(ctx, "TRUNCATE TABLE "+chIdent(cur)+"."+chIdent(t)); err != nil {
		return rows, err
	}
	// Copied partition by partition: copying a large event table (and the materialized views attached to it) in a single query exceeds the query memory limit.
	parts, err := tablePartitions(ctx, conn, tmp)
	if err != nil {
		return rows, err
	}
	list := strings.Join(cols, ", ")
	for _, p := range parts {
		q := fmt.Sprintf("INSERT INTO %s.%s (%s) SELECT %s FROM %s.%s WHERE _partition_id = %s SETTINGS max_threads = 2, max_insert_threads = 1, max_block_size = 65536",
			chIdent(cur), chIdent(t), list, list, chIdent(cur), chIdent(tmp), chStr(p))
		if err := conn.Exec(ctx, q); err != nil {
			if !memoryLimitErr(err) {
				return rows, fmt.Errorf("bölüm %s: %w", p, err)
			}
			if err := copyPartitionSliced(ctx, conn, cur, t, tmp, list, p); err != nil {
				return rows, fmt.Errorf("bölüm %s (dilimli kopya): %w", p, err)
			}
		}
	}
	if err := conn.QueryRow(ctx, "SELECT count() FROM "+chIdent(cur)+"."+chIdent(t)+final).Scan(&rows); err != nil {
		return rows, err
	}
	if rows != want && hasTTL(ctx, conn, t) {
		// A table with TTL (e.g. "TTL hour + 120 days" in the summaries): when writing to the target the expired rows are dropped, while in the temporary table opened from the backup they
		// stay until a merge. The comparison is made after TTL has been applied to both tables.
		for _, x := range []string{tmp, t} {
			if err := conn.Exec(ctx, "OPTIMIZE TABLE "+chIdent(cur)+"."+chIdent(x)+" FINAL"); err != nil {
				return rows, fmt.Errorf("TTL uygulanamadı: %w", err)
			}
		}
		if err := conn.QueryRow(ctx, "SELECT count() FROM "+chIdent(cur)+"."+chIdent(tmp)+final).Scan(&want); err != nil {
			return rows, err
		}
		if err := conn.QueryRow(ctx, "SELECT count() FROM "+chIdent(cur)+"."+chIdent(t)+final).Scan(&rows); err != nil {
			return rows, err
		}
	}
	if rows != want {
		return rows, fmt.Errorf("satır sayısı uyuşmuyor: yedekte %d, geri yüklenen %d%s", want, rows, final)
	}
	return rows, nil
}

func hasTTL(ctx context.Context, conn driver.Conn, table string) bool {
	var full string
	if err := conn.QueryRow(ctx, `SELECT engine_full FROM system.tables WHERE database = currentDatabase() AND name = ?`, table).Scan(&full); err != nil {
		return false
	}
	return strings.Contains(full, " TTL ")
}

// runRestore runs a RESTORE as an asynchronous operation observed from here (internal/chbackup): the server never waits for it, the wait is bounded by ctx and by
// QUBESIGHT_CH_BACKUP_WAIT_SEC, and an operation that outlives the wait is cancelled on the server. An error is a *chbackup.Error (bilingual through Texts); a RESTORE is not
// transactional, so after any error the target table is half-filled and the callers drop it (temporary tables) or redo it (resumable restore).
func runRestore(ctx context.Context, conn driver.Conn, spec chbackup.Spec) error {
	spec.Verb = "RESTORE"
	_, err := chbackup.Run(ctx, conn, spec, chbackup.Options{})
	return err
}

func commonColumns(ctx context.Context, conn driver.Conn, a, b string) ([]string, error) {
	rows, err := conn.Query(ctx, `SELECT name FROM system.columns WHERE database = currentDatabase() AND table = ? AND default_kind NOT IN ('MATERIALIZED','ALIAS','EPHEMERAL')
		AND name IN (SELECT name FROM system.columns WHERE database = currentDatabase() AND table = ?) ORDER BY position`, a, b)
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
		out = append(out, chIdent(n))
	}
	return out, rows.Err()
}

// FolderTables gives the tables of the source database from the list LatestClickHouse returned.
func FolderTables(tables map[string][]string, sourceDB string) []string {
	out := append([]string(nil), tables[sourceDB]...)
	sort.Strings(out)
	return out
}

// TableDefinition reads the CREATE definition of a table in the ClickHouse backup (metadata/<db>/<table>.sql); in an incremental backup a definition that did not change
// is not in the folder but in the base (baseKey). Keys end with "/".
func TableDefinition(ctx context.Context, cl *s3lite.Client, bucket, folderKey, baseKey, db, table string) (string, error) {
	rel := "metadata/" + escapeCH(db) + "/" + escapeCH(table) + ".sql"
	var lastErr error
	for _, k := range []string{folderKey, baseKey} {
		if k == "" {
			continue
		}
		body, err := cl.Get(ctx, bucket, k+rel)
		if err != nil {
			lastErr = err
			continue
		}
		raw, err := io.ReadAll(io.LimitReader(body, 4<<20))
		body.Close()
		if err != nil {
			return "", err
		}
		return string(raw), nil
	}
	return "", fmt.Errorf("yedekte %s.%s tanımı bulunamadı: %v", db, table, lastErr)
}

// escapeCH is the name escaping in ClickHouse backup paths (bytes outside [A-Za-z0-9_] become %XX).
func escapeCH(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '_' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// RestoreTableData restores the data of a table in the backup into an unreplicated temporary table: the table is first created from the definition in the backup (with the
// replication part dropped), then only the data is restored (create_table=0). Restoring a replicated table under another name causes a replica conflict on the same Keeper
// path, and it cannot be built at all on a server without Keeper. src: "S3('...', '...', '...')" (if needed the base_backup setting is added to
// settings).
func RestoreTableData(ctx context.Context, conn driver.Conn, def, srcDB, table, dstDB, dstTable, src, extraSettings string) error {
	create, err := chschema.LocalCreate(def, dstDB, dstTable)
	if err != nil {
		return err
	}
	// The definition comes from the backup store (S3/MinIO): someone who can write there could change it (the S3 sibling of SEC-02 #11, SEC-05 #1). Before it is run it is
	// checked in full by splitting it into tokens: a single MergeTree table; no subquery, table function, second command, or other engine.
	// Tiered storage in the product's own tables (storage_policy, TTL ... TO VOLUME) is accepted.
	if _, err := chddl.Check(create, chddl.Options{AllowTiering: true}); err != nil {
		return fmt.Errorf("%s.%s: %w", srcDB, table, err)
	}
	if err := conn.Exec(ctx, create); err != nil {
		return fmt.Errorf("geçici tablo oluşturulamadı: %w", err)
	}
	settings := []string{"create_table = 0", "allow_different_table_def = 1"}
	if extraSettings != "" {
		settings = append(settings, extraSettings)
	}
	return runRestore(ctx, conn, chbackup.Spec{
		What:     fmt.Sprintf("TABLE %s.%s AS %s.%s", chIdent(srcDB), chIdent(table), chIdent(dstDB), chIdent(dstTable)),
		Location: src,
		Settings: settings,
	})
}

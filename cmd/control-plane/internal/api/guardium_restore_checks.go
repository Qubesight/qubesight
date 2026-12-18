// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"
)

// File verification after restore (2026-11-17, the lightweight form of the independent verifier taken into the product; scripts/verify/guardium_restore_verify.py
// is the full and independent version). After each archive file is restored, the following are counted with only that file's rows:
//
//	counter:<TABLE>   Guardium's own counter written into the archive (AGG_EXPORT_INFO.RECORDS_INSERTED) <= the rows we read
//	                  (guardium_restore_mirror_stats.rows_read). If fewer were read, there are rows in the archive that did not enter the mirror (finding class E1).
//	report:EXCEPTION  whether all the error records in the mirror (this file) are in the report table with their own identity (log_id).
//	report:POLICY_VIOLATION  the same, for policy violations.
//	report:DB_SQL     Full SQL rows: whether there are as many report rows (source_file = file) as GDM_CONSTRUCT_TEXT rows in the mirror (this file).
//	columns:EXCEPTION number of rows where the error's own fields (client IP/port, server port, server type) are filled in the mirror but empty in the report.
//	columns:POLICY_VIOLATION  number of rows where the violation's application user is filled in the mirror but empty in the report.
//
// The result is kept in the guardium_restore_file_checks table; a mismatch triggers the "guardium-restore-mismatch" alarm (health_restore_failed type,
// check=mismatch) and is shown in the file detail on the Restore screen. The queries are limited by the file's _archive_file / source_file filter and
// the event time range (lab: a few hundred ms per file).

const restoreChecksDDL = `CREATE TABLE IF NOT EXISTS guardium_restore_file_checks (
	env_id String,
	file_name String,
	check_name String,
	expected UInt64,
	found UInt64,
	missing UInt64,
	status LowCardinality(String),
	detail String,
	checked_at DateTime64(3)
) ENGINE = ReplacingMergeTree(checked_at) ORDER BY (env_id, file_name, check_name)`

// RestoreFileCheck is a single verification row of a file.
type RestoreFileCheck struct {
	Check     string `json:"check"`
	Expected  uint64 `json:"expected"`
	Found     uint64 `json:"found"`
	Missing   uint64 `json:"missing"`
	Status    string `json:"status"` // ok | mismatch | error
	Detail    string `json:"detail,omitempty"`
	CheckedAt string `json:"checked_at,omitempty"`
}

func (gm *GuardiumManager) ensureRestoreChecksTable(ctx context.Context) error {
	return gm.Repo.Conn.Exec(ctx, restoreChecksDDL)
}

// restoreCheckStatus: ok if nothing is missing; error if it was a query error; otherwise mismatch.
func restoreCheckStatus(missing uint64, err error) string {
	if err != nil {
		return "error"
	}
	if missing > 0 {
		return "mismatch"
	}
	return "ok"
}

// counterChecks compares the Guardium counter with the rows read. Counter > read -> missing. In GDM_SESSION the read count may exceed the counter
// (the archive also carries the updated sessions of earlier days); this is not a loss.
//
// aggregator = central manager/aggregator archive (format 110, ".agg.110."): there the counter is not the real row count but the GDMS_FILES.NUM_ROWS /
// information_schema TABLE_ROWS estimate, and the import drops duplicates with INSERT IGNORE (F8, docs/testing/2.0.100/guardium-f8-counter.md:
// counter 2,404, physical rows of the archive 2,386, its mirror 2,386). In these archives a counter difference is only a WARNING (it raises no alarm); the real criterion is
// physicalChecks (rows physically read from the archive <-> mirror).
func counterChecks(counters map[string]uint64, read map[string]uint64, aggregator bool) []RestoreFileCheck {
	var out []RestoreFileCheck
	for _, t := range sortedCheckKeys(counters) {
		exp := counters[t]
		if exp == 0 {
			continue
		}
		got := read[t]
		var missing uint64
		if got < exp {
			missing = exp - got
		}
		ch := RestoreFileCheck{Check: "counter:" + t, Expected: exp, Found: got, Missing: missing, Status: restoreCheckStatus(missing, nil)}
		if aggregator && missing > 0 {
			ch.Status = "warning"
			ch.Detail = "aggregator arşivi: Guardium sayacı tahmini (GDMS_FILES.NUM_ROWS/TABLE_ROWS, INSERT IGNORE öncesi); asıl ölçüt fiziksel satır ↔ ayna"
		}
		out = append(out, ch)
	}
	return out
}

// isAggregatorArchive tells whether the file name is a central manager/aggregator export (format 110):
// "<id>-<device>-w<date>.<time>-d<day>.agg.110.tar.gz.enc". Collector archives carry another format number (e.g. .agg.120.).
func isAggregatorArchive(fileName string) bool {
	return strings.Contains(strings.ToLower(fileName), ".agg.110.")
}

// mirrorTableStat is one file x table row of guardium_restore_mirror_stats.
type mirrorTableStat struct {
	read, inserted, ignored, updated, stored uint64
	digest, errText                          string
}

// physicalChecks compares the rows physically read from the archive (read row by row from the restore MySQL, the same as COUNT(*)) with the rows computed for the mirror.
// If the integrity evidence was computed (archive_digest filled) the rows found in ClickHouse by archive keys (stored_rows) are used,
// otherwise the loader's accounting (added + ignored + updated). A transfer error is always a mismatch.
func physicalChecks(stats map[string]mirrorTableStat) []RestoreFileCheck {
	var out []RestoreFileCheck
	keys := make(map[string]uint64, len(stats))
	for k := range stats {
		keys[k] = 0
	}
	for _, t := range sortedCheckKeys(keys) {
		st := stats[t]
		if st.read == 0 && st.errText == "" {
			continue
		}
		found := st.inserted + st.ignored + st.updated
		basis := "eklenen+yok sayılan+güncellenen"
		if st.digest != "" {
			found = st.stored
			basis = "bütünlük kanıtı: ClickHouse'ta arşiv anahtarlarıyla bulunan satır"
		}
		var missing uint64
		if found < st.read {
			missing = st.read - found
		}
		ch := RestoreFileCheck{Check: "physical:" + t, Expected: st.read, Found: found, Missing: missing, Status: restoreCheckStatus(missing, nil), Detail: basis}
		if st.errText != "" {
			ch.Status = "mismatch"
			ch.Detail = trunc("aktarım hatası: "+st.errText, 200)
		}
		out = append(out, ch)
	}
	return out
}

func sortedCheckKeys(m map[string]uint64) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && keys[j] < keys[j-1]; j-- {
			keys[j], keys[j-1] = keys[j-1], keys[j]
		}
	}
	return keys
}

// checkRestoredFile computes and stores the file's verifications. An error does not affect the restore.
func (gm *GuardiumManager) checkRestoredFile(ctx context.Context, envID, fileName string) []RestoreFileCheck {
	if gm.Repo == nil || gm.Repo.Conn == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if err := gm.ensureRestoreChecksTable(ctx); err != nil {
		log.Printf("[restore-check] %s: table: %v", fileName, err)
		return nil
	}
	t0 := time.Now()
	var checks []RestoreFileCheck

	// 1. Guardium counter <-> rows read.
	if gm.mirrorTableExists(ctx, "ga_agg_export_info") {
		counters := map[string]uint64{}
		read := map[string]uint64{}
		rows, err := gm.Repo.Conn.Query(ctx, `SELECT upper(ifNull(NAME, '')), max(toUInt64OrZero(RECORDS_INSERTED)) FROM ga_agg_export_info
			WHERE _archive_file = ? AND ifNull(nullIf(DATE_COLUMN_NAME, 'ᴺᵁᴸᴸ'), '') != '' GROUP BY 1`, fileName)
		if err == nil {
			for rows.Next() {
				var n string
				var c uint64
				if rows.Scan(&n, &c) == nil && n != "" {
					counters[n] = c
				}
			}
			rows.Close()
			aggregator := isAggregatorArchive(fileName)
			stats := map[string]mirrorTableStat{}
			rs, rErr := gm.Repo.Conn.Query(ctx, `SELECT upper(table_name), argMax(rows_read, updated_at), argMax(inserted, updated_at), argMax(ignored, updated_at),
				argMax(updated, updated_at), argMax(stored_rows, updated_at), argMax(archive_digest, updated_at), argMax(error, updated_at)
				FROM guardium_restore_mirror_stats WHERE env_id = ? AND file_name = ? GROUP BY 1`, envID, fileName)
			if rErr == nil {
				for rs.Next() {
					var n string
					var st mirrorTableStat
					if rs.Scan(&n, &st.read, &st.inserted, &st.ignored, &st.updated, &st.stored, &st.digest, &st.errText) == nil {
						read[n] = st.read
						stats[n] = st
					}
				}
				rs.Close()
				checks = append(checks, counterChecks(counters, read, aggregator)...)
				if aggregator {
					checks = append(checks, physicalChecks(stats)...)
				}
			} else {
				checks = append(checks, RestoreFileCheck{Check: "counter", Status: "error", Detail: trunc(rErr.Error(), 200)})
			}
		} else {
			checks = append(checks, RestoreFileCheck{Check: "counter", Status: "error", Detail: trunc(err.Error(), 200)})
		}
	}

	file := "'" + escapeCH(fileName) + "'"
	// 2. Mirror -> report: errors and violations per identity (log_id); the time range filter uses the primary key.
	idChecks := []struct {
		name, table, alias, kind string
		idExpr, tsExpr           string
	}{
		{"report:EXCEPTION", "ga_gdm_exception", "e", "EXCEPTION", eventUUID(4, "e.EXCEPTION_ID", utcTS("e.TIMESTAMP"), "e.COLLECTOR_ID"), utcTS("e.TIMESTAMP")},
		{"report:POLICY_VIOLATION", "ga_gdm_policy_violations_log", "v", "POLICY_VIOLATION", eventUUID(3, "v.POLICY_VIOLATION_LOG_ID", utcTS("v.TIMESTAMP"), "v.COLLECTOR_ID"), utcTS("v.TIMESTAMP")},
	}
	for _, c := range idChecks {
		if !gm.mirrorTableExists(ctx, c.table) {
			continue
		}
		q := fmt.Sprintf(`WITH m AS (SELECT %[1]s AS id, %[2]s AS ts FROM %[3]s AS %[4]s WHERE %[4]s._archive_file = %[5]s),
			bounds AS (SELECT min(ts) - INTERVAL 1 DAY AS lo, max(ts) + INTERVAL 1 DAY AS hi FROM m)
			SELECT (SELECT count() FROM m),
				(SELECT count() FROM m WHERE id IN (SELECT log_id FROM global_db_activity_logs WHERE request_type = '%[6]s'
					AND sql_timestamp BETWEEN (SELECT lo FROM bounds) AND (SELECT hi FROM bounds)))`,
			c.idExpr, c.tsExpr, c.table, c.alias, file, c.kind)
		var exp, found uint64
		err := gm.Repo.Conn.QueryRow(ctx, q).Scan(&exp, &found)
		if err == nil && exp == 0 {
			continue
		}
		var missing uint64
		if err == nil && found < exp {
			missing = exp - found
		}
		ch := RestoreFileCheck{Check: c.name, Expected: exp, Found: found, Missing: missing, Status: restoreCheckStatus(missing, err)}
		if err != nil {
			ch.Detail = trunc(err.Error(), 200)
		}
		checks = append(checks, ch)
	}

	// 3. Full SQL: as many report rows (written from this file) as rows in the mirror. Report >= mirror is possible (mirror INSERT IGNORE: a row
	// seen in the previous file is not counted in this file's mirror but the report row is rewritten); only the missing direction is a mismatch.
	if gm.mirrorTableExists(ctx, "ga_gdm_construct_text") {
		var exp, found uint64
		err := gm.Repo.Conn.QueryRow(ctx, `SELECT (SELECT count() FROM ga_gdm_construct_text WHERE _archive_file = ?),
			(SELECT uniqExact(log_id) FROM global_db_activity_logs WHERE request_type = 'DB_SQL' AND source_file = ?)`, fileName, fileName).Scan(&exp, &found)
		if err != nil || exp > 0 {
			var missing uint64
			if err == nil && found < exp {
				missing = exp - found
			}
			ch := RestoreFileCheck{Check: "report:DB_SQL", Expected: exp, Found: found, Missing: missing, Status: restoreCheckStatus(missing, err)}
			if err != nil {
				ch.Detail = trunc(err.Error(), 200)
			}
			checks = append(checks, ch)
		}
	}

	// 4. Column coverage: filled in the mirror, empty in the report.
	if gm.mirrorTableExists(ctx, "ga_gdm_exception") {
		checks = append(checks, gm.columnCoverageCheck(ctx, "columns:EXCEPTION", "ga_gdm_exception", "e", "EXCEPTION",
			eventUUID(4, "e.EXCEPTION_ID", utcTS("e.TIMESTAMP"), "e.COLLECTOR_ID"), utcTS("e.TIMESTAMP"), file,
			[][2]string{{"SOURCE_IP", "client_ip"}, {"SOURCE_PORT", "client_port"}, {"TARGET_PORT", "server_port"}, {"DB_PROTOCOL", "server_type"}})...)
	}
	if gm.mirrorTableExists(ctx, "ga_gdm_policy_violations_log") && gm.mirrorHasColumn(ctx, "ga_gdm_policy_violations_log", "APP_USER_NAME") {
		checks = append(checks, gm.columnCoverageCheck(ctx, "columns:POLICY_VIOLATION", "ga_gdm_policy_violations_log", "v", "POLICY_VIOLATION",
			eventUUID(3, "v.POLICY_VIOLATION_LOG_ID", utcTS("v.TIMESTAMP"), "v.COLLECTOR_ID"), utcTS("v.TIMESTAMP"), file,
			[][2]string{{"APP_USER_NAME", "app_user_name"}})...)
	}

	// 5. SQL metadata (guardium_restore_sqlmeta.go): every row written from this file that has SQL text must have query_category filled; a row
	// where a table was found must not have empty objects. A table the parser did not find is not a mismatch (coverage, not correctness).
	if ch := gm.sqlMetaCoverageCheck(ctx, fileName); ch.Expected > 0 || ch.Status != "ok" {
		checks = append(checks, ch)
	}

	now := time.Now().UTC()
	if len(checks) > 0 {
		batch, err := gm.Repo.Conn.PrepareBatch(ctx, "INSERT INTO guardium_restore_file_checks (env_id, file_name, check_name, expected, found, missing, status, detail, checked_at)")
		if err == nil {
			for _, c := range checks {
				_ = batch.Append(envID, fileName, c.Check, c.Expected, c.Found, c.Missing, c.Status, c.Detail, now)
			}
			if err := batch.Send(); err != nil {
				log.Printf("[restore-check] %s: could not write: %v", fileName, err)
			}
		}
	}
	bad := 0
	for _, c := range checks {
		if c.Status != "ok" && c.Status != "warning" {
			bad++
		}
	}
	log.Printf("[restore-check] %s: %d verifications, %d mismatches/errors (%s)", fileName, len(checks), bad, time.Since(t0).Round(time.Millisecond))
	return checks
}

// columnCoverageCheck counts, over the given (mirror column -> report column) pairs, the rows that are filled in the mirror but empty in the report. Port 0
// (Guardium's internal errors) counts as empty: it staying empty/0 in the report is not a mismatch.
func (gm *GuardiumManager) columnCoverageCheck(ctx context.Context, name, table, alias, kind, idExpr, tsExpr, file string, pairs [][2]string) []RestoreFileCheck {
	var mirrorSel, reportSel, conds []string
	for i, p := range pairs {
		if !gm.mirrorHasColumn(ctx, table, p[0]) {
			continue
		}
		mirrorSel = append(mirrorSel, fmt.Sprintf("%s AS m%d", nz(alias+"."+p[0]), i))
		reportSel = append(reportSel, fmt.Sprintf("%s AS r%d", p[1], i))
		conds = append(conds, fmt.Sprintf("(m.m%[1]d NOT IN ('', '0') AND r.r%[1]d IN ('', '0'))", i))
	}
	if len(conds) == 0 {
		return nil
	}
	q := fmt.Sprintf(`WITH m AS (SELECT %[1]s AS id, %[2]s AS ts, %[3]s FROM %[4]s AS %[5]s WHERE %[5]s._archive_file = %[6]s),
		bounds AS (SELECT min(ts) - INTERVAL 1 DAY AS lo, max(ts) + INTERVAL 1 DAY AS hi FROM m)
		SELECT count(), countIf(%[7]s) FROM m
		INNER JOIN (SELECT log_id, %[8]s FROM global_db_activity_logs FINAL WHERE request_type = '%[9]s'
			AND sql_timestamp BETWEEN (SELECT lo FROM bounds) AND (SELECT hi FROM bounds)) AS r ON r.log_id = m.id`,
		idExpr, tsExpr, strings.Join(mirrorSel, ", "), table, alias, file, strings.Join(conds, " OR "), strings.Join(reportSel, ", "), kind)
	var total, empty uint64
	err := gm.Repo.Conn.QueryRow(ctx, q).Scan(&total, &empty)
	if err == nil && total == 0 {
		return nil
	}
	c := RestoreFileCheck{Check: name, Expected: total, Found: total - empty, Missing: empty, Status: restoreCheckStatus(empty, err)}
	if err != nil {
		c.Detail = trunc(err.Error(), 200)
		c.Expected, c.Found, c.Missing = 0, 0, 0
	}
	return []RestoreFileCheck{c}
}

// loadRestoreFileChecks returns the latest verification results of the file (Restore screen).
func (gm *GuardiumManager) loadRestoreFileChecks(ctx context.Context, envID, fileName string) []RestoreFileCheck {
	out := []RestoreFileCheck{}
	if gm.ensureRestoreChecksTable(ctx) != nil {
		return out
	}
	rows, err := gm.Repo.Conn.Query(ctx, `SELECT check_name, expected, found, missing, status, detail, toString(checked_at) FROM guardium_restore_file_checks FINAL
		WHERE env_id = ? AND file_name = ? ORDER BY check_name`, envID, fileName)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var c RestoreFileCheck
		if rows.Scan(&c.Check, &c.Expected, &c.Found, &c.Missing, &c.Status, &c.Detail, &c.CheckedAt) == nil {
			out = append(out, c)
		}
	}
	return out
}

// restoreMismatchFiles returns the files whose verification mismatched in the recent window (alarm).
func (gm *GuardiumManager) restoreMismatchFiles(ctx context.Context, hours int) (files []map[string]string, total uint64, err error) {
	var exists uint64
	if err := gm.Repo.Conn.QueryRow(ctx, `SELECT count() FROM system.tables WHERE database = currentDatabase() AND name = 'guardium_restore_file_checks'`).Scan(&exists); err != nil || exists == 0 {
		return nil, 0, nil
	}
	where := fmt.Sprintf("status = 'mismatch' AND checked_at > now() - toIntervalHour(%d)", hours)
	rows, err := gm.Repo.Conn.Query(ctx, `SELECT file_name, groupArray(concat(check_name, ' ', toString(missing))) FROM guardium_restore_file_checks FINAL
		WHERE `+where+` GROUP BY file_name ORDER BY max(checked_at) DESC LIMIT 20`)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var f string
		var cs []string
		if rows.Scan(&f, &cs) == nil {
			files = append(files, map[string]string{"file": f, "checks": strings.Join(cs, ", ")})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	_ = gm.Repo.Conn.QueryRow(ctx, `SELECT uniqExact(file_name) FROM guardium_restore_file_checks FINAL WHERE `+where).Scan(&total)
	return files, total, nil
}

// sqlMetaCoverageCheck counts the SQL metadata coverage in the file's database event rows (Full SQL, error, violation, execution; Guardium's own audit records
// GUARDIUM_ACTIVITY/LOGIN excluded: their text is not database SQL and is not parsed - 2026-11-18 lab: false mismatch in 103 old archives):
// expected = rows with SQL text, found = rows with a filled category
// and (if it has tables) a filled object. Restore identity/version over its latest state (the newest version of the same log_id).
func (gm *GuardiumManager) sqlMetaCoverageCheck(ctx context.Context, fileName string) RestoreFileCheck {
	var exp, found uint64
	err := gm.Repo.Conn.QueryRow(ctx, `SELECT count(), countIf(qc != '' AND NOT (notEmpty(tabs) AND objs = ''))
		FROM (SELECT log_id, argMax(query_category, received_at) AS qc, argMax(affected_tables, received_at) AS tabs, argMax(objects, received_at) AS objs,
			argMax(sql_query, received_at) AS q
			FROM global_db_activity_logs WHERE source_file = ? AND startsWith(source, 'restore:')
				AND request_type IN ('DB_SQL', 'EXCEPTION', 'POLICY_VIOLATION', 'DB_ACCESS') GROUP BY log_id)
		WHERE trimBoth(q) != ''`, fileName).Scan(&exp, &found)
	var missing uint64
	if err == nil && found < exp {
		missing = exp - found
	}
	ch := RestoreFileCheck{Check: "columns:SQLMETA", Expected: exp, Found: found, Missing: missing, Status: restoreCheckStatus(missing, err)}
	if err != nil {
		ch.Detail = trunc(err.Error(), 200)
	}
	return ch
}

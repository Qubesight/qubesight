// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/lib/pq"

	"github.com/qubesight/control-plane/internal/chmem"
	"github.com/qubesight/control-plane/internal/coldtier"
)

// Archive day verification (2.0.139, migration 100). See migrations/postgres/100_cold_day_verification.sql.
//
// Problem: report pruning trusts an archive day only if the total of the summary (dash_facts_hourly) EQUALS cold_days.rows. The summary keeps the day's events as FINAL (duplicate
// versions not counted); the archive file may also carry unmerged versions left from the restore duplication. Lab: 2026-09-06 summary 3470, archive 3747,
// distinct keys 3470; 09-07 summary 6,452,814, archive 6,456,264. The summary was correct; the equality broke for no reason and the day was read in full (report 16.8 s).
//
// Verification: from the day's files ONLY the key (sql_timestamp, log_id) and the summary's dimension columns are read once:
//   - distinct_keys: the number of distinct keys;
//   - dims_agree: whether the dimension hash of all versions of each key is the same (the same event has the same dimensions regardless of which version the summary was built from).
//
// Pruning trusts a day in this state: summary total == distinct_keys AND dims_agree AND the record signature (cold_days batch/data_key/digest) still valid AND
// the file row count matched cold_days.rows. If any is missing the day stays "unverifiable" as today. The strength of equality is the same as today's
// (count equality); only the number compared is free of duplicate versions. Days that cannot be verified are queued on the first request where the day is read IN FULL;
// verification is not on the request path, it runs in a single background worker, throttled and with a per-day time limit.

const dayVerifyDimsVersion = "dims-v1"

// dayDimsHashExpr: the GROUP BY dimensions of dash_facts_hourly (including cls: the verb and the first word of the query). The column names are the same as in the archive file.
const dayDimsHashExpr = `cityHash64(toStartOfHour(sql_timestamp), request_type, db_user, client_ip, db_name, source, log_source, verb, succeeded,
	if(request_type = 'POLICY_VIOLATION', rule_description, ''), if(request_type = 'POLICY_VIOLATION', policy_name, ''), if(request_type = 'POLICY_VIOLATION', severity, ''),
	` + sqlFirstWord + `)`

// dayVerifySQL: over the source (a subquery or table expression) (rows, distinct keys, the number of keys whose dimensions diverge).
func dayVerifySQL(source string) string {
	return `SELECT sum(c), count(), countIf(nd > 1) FROM (
		SELECT sql_timestamp, log_id, count() AS c, uniqExact(` + dayDimsHashExpr + `) AS nd FROM ` + source + ` GROUP BY sql_timestamp, log_id)`
}

type dayVerification struct {
	signature    string
	fileRows     int64
	distinctKeys int64
	dimsAgree    bool
}

// daySignatures: the archive identity of the days (dump of the cold_days rows); if the record does not match it, it is invalid.
func daySignatures(ctx context.Context, db *sql.DB, days []string) (map[string]string, error) {
	out := map[string]string{}
	if len(days) == 0 {
		return out, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT day, string_agg(batch::text || ':' || data_key || ':' || digest, ',' ORDER BY batch, data_key) FROM cold_days
		WHERE day = ANY($1) GROUP BY day`, pq.Array(days))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var d, sig string
		if err := rows.Scan(&d, &sig); err != nil {
			return nil, err
		}
		h := sha256.Sum256([]byte(sig))
		out[strings.TrimSpace(d)] = hex.EncodeToString(h[:])[:24]
	}
	return out, rows.Err()
}

// verifiedKeyCounts: for days whose facts total differs from the archive rows, the distinct key count of the days whose verification record is current;
// the others are returned second (they are queued for verification). A day whose record says "archive rows > distinct keys" is looked at even when the
// facts equal the raw rows: facts that counted the repeated version too are not what FINAL returns, so the equality would mislead.
func (s *ColdTierService) verifiedKeyCounts(ctx context.Context, archived, totals map[string]uint64) (map[string]uint64, []string) {
	verified := map[string]uint64{}
	if len(archived) == 0 || s.db() == nil {
		return verified, nil
	}
	var unsure []string
	for d, n := range archived {
		if t, known := totals[d]; known && t != n {
			unsure = append(unsure, d)
		}
	}
	type rec struct {
		sig, ver       string
		fileRows, keys int64
		agree          bool
	}
	recs := map[string]rec{}
	rows, err := s.db().QueryContext(ctx, `SELECT day, signature, dims_version, file_rows, distinct_keys, dims_agree FROM cold_day_verification
		WHERE day = ANY($1) OR file_rows > distinct_keys`, pq.Array(unsure))
	if err != nil {
		return verified, nil // the record could not be read: today's behaviour
	}
	for rows.Next() {
		var d string
		var r rec
		if rows.Scan(&d, &r.sig, &r.ver, &r.fileRows, &r.keys, &r.agree) == nil {
			recs[strings.TrimSpace(d)] = r
		}
	}
	rows.Close()
	if rows.Err() != nil {
		return verified, nil
	}
	cand := map[string]bool{}
	for _, d := range unsure {
		cand[d] = true
	}
	for d, r := range recs {
		if _, known := totals[d]; known && r.fileRows > r.keys && archived[d] > 0 {
			cand[d] = true
		}
	}
	if len(cand) == 0 {
		return verified, nil
	}
	days := make([]string, 0, len(cand))
	for d := range cand {
		days = append(days, d)
	}
	sigs, err := daySignatures(ctx, s.db(), days)
	if err != nil {
		return verified, nil
	}
	var todo []string
	for _, d := range days {
		r, have := recs[d]
		if have && sigs[d] == r.sig && r.ver == dayVerifyDimsVersion && r.agree && uint64(r.fileRows) == archived[d] && r.keys >= 0 {
			verified[d] = uint64(r.keys)
			continue
		}
		// Only days whose facts total differs from the archive rows are queued (as before); a day found through its record alone stays as it is.
		if t, known := totals[d]; known && t != archived[d] && sigs[d] != "" {
			todo = append(todo, d)
		}
	}
	return verified, todo
}

var dayVerifyState = struct {
	sync.Mutex
	queued  map[string]bool
	running bool
	// proveQueued: days awaiting table proof (coldtier_tableread.go); processed in the same worker after verification, in order.
	proveQueued map[string]bool
}{queued: map[string]bool{}, proveQueued: map[string]bool{}}

// queueDayVerification: queues the days that cannot be verified to the background worker (the request does not wait).
func (s *ColdTierService) queueDayVerification(days []string) {
	if len(days) == 0 {
		return
	}
	dayVerifyState.Lock()
	for _, d := range days {
		dayVerifyState.queued[d] = true
	}
	start := !dayVerifyState.running
	dayVerifyState.running = true
	dayVerifyState.Unlock()
	if start {
		go func() {
			time.Sleep(dayVerifyStartDelay) // let the report that triggered the request finish; verification does not run during the request
			s.dayVerifyWorker()
		}()
	}
}

var dayVerifyStartDelay = 30 * time.Second
var dayVerifyPause = 5 * time.Second // wait between days (throttling)

func (s *ColdTierService) dayVerifyWorker() {
	for {
		dayVerifyState.Lock()
		var day string
		for d := range dayVerifyState.queued {
			day = d
			break
		}
		if day == "" {
			dayVerifyState.Unlock()
			// No day left to verify: the table proof queue (the same worker, the same rate: two heavy scans do not run concurrently).
			if s.proveNext() {
				time.Sleep(dayVerifyPause)
				continue
			}
			dayVerifyState.Lock()
			if len(dayVerifyState.queued) == 0 && len(dayVerifyState.proveQueued) == 0 {
				dayVerifyState.running = false
				dayVerifyState.Unlock()
				return
			}
			dayVerifyState.Unlock()
			continue
		}
		delete(dayVerifyState.queued, day)
		dayVerifyState.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
		if err := s.VerifyDay(ctx, day); err != nil {
			log.Printf("[cold] day verification %s: %v (an unverifiable day stays unverified)", day, err)
		}
		cancel()
		time.Sleep(dayVerifyPause)
	}
}

// VerifyDay: extracts the record from the day's archive files and writes it. A day that has unmerged block files is not verified.
func (s *ColdTierService) VerifyDay(ctx context.Context, day string) error {
	if !s.chReady() || s.db() == nil {
		return errLf("depo hazır değil", "the store is not ready")
	}
	cfg, _, err := s.Config(ctx)
	if err != nil || !cfg.Enabled() {
		return errLf("arşiv kapalı", "the archive is disabled")
	}
	if d := s.reachCheck(ctx, cfg, true); !d.Up {
		return archiveDownError(d) // waiting: archive unreachable (the day stays unverifiable, retried when the store becomes visible)
	}
	st, err := coldtier.Open(cfg)
	if err != nil {
		return err
	}
	sigs, err := daySignatures(ctx, s.db(), []string{day})
	if err != nil || sigs[day] == "" {
		return errLf("günün arşiv kaydı yok", "the day has no archive record")
	}
	var wantRows int64
	if err := s.db().QueryRowContext(ctx, `SELECT coalesce(sum(rows), 0) FROM cold_days WHERE day = $1`, day).Scan(&wantRows); err != nil {
		return err
	}
	files, err := s.coldDayFiles(ctx, day, day, nil)
	if err != nil || len(files) == 0 {
		return errLf("günün dosyaları okunamadı: %v", "the day's files could not be read: %v", err)
	}
	var blocks int
	if err := s.db().QueryRowContext(ctx, `SELECT count(*) FROM (SELECT unnest(days) AS d, merged_days FROM cold_blocks WHERE rows > 0 AND purged_at IS NULL AND NOT (merged_days @> days)) x
		WHERE NOT (d = ANY(merged_days)) AND d = $1`, day).Scan(&blocks); err != nil || blocks > 0 {
		return errLf("günün birleşmemiş blok dosyası var", "the day has unmerged block files")
	}
	cols, err := loadColdColumns(ctx, s)
	if err != nil {
		return err
	}
	src := coldUnionSource(st, files, cols)
	v, err := s.runDayVerify(ctx, archSQL(dayVerifySQL(src)))
	if err != nil {
		return err
	}
	v.signature = sigs[day]
	if err := s.storeDayVerification(ctx, day, v, wantRows); err != nil {
		return err
	}
	// 2.0.140: if there are duplicate keys in the files, the detail (content same/different, cause) is recorded; readers read that day deduplicated (coldtier_dedup.go).
	if err := s.measureDayDups(ctx, day, v.fileRows, v.distinctKeys); err != nil {
		log.Printf("[cold] day %s: could not write the duplicate key details: %v", day, err)
	}
	return nil
}

func (s *ColdTierService) runDayVerify(ctx context.Context, q string) (dayVerification, error) {
	var rows, keys, disagree uint64
	err := s.a.GM.Repo.Conn.QueryRow(chmem.Threads(chmem.WithLevel(ctx, chmem.MaxLevel), 2), q).Scan(&rows, &keys, &disagree)
	return dayVerification{fileRows: int64(rows), distinctKeys: int64(keys), dimsAgree: disagree == 0}, err
}

// storeDayVerification: if the file row count does not match cold_days.rows the record is NOT WRITTEN (the file was read different from expected).
func (s *ColdTierService) storeDayVerification(ctx context.Context, day string, v dayVerification, wantRows int64) error {
	if v.fileRows != wantRows {
		return errLf("dosya satırı %d, cold_days %d: kayıt yazılmadı", "file rows %d, cold_days %d: no record written", v.fileRows, wantRows)
	}
	_, err := s.db().ExecContext(ctx, `INSERT INTO cold_day_verification (day, signature, dims_version, file_rows, distinct_keys, dims_agree, verified_at)
		VALUES ($1, $2, $3, $4, $5, $6, NOW())
		ON CONFLICT (day) DO UPDATE SET signature = EXCLUDED.signature, dims_version = EXCLUDED.dims_version, file_rows = EXCLUDED.file_rows,
		distinct_keys = EXCLUDED.distinct_keys, dims_agree = EXCLUDED.dims_agree, verified_at = EXCLUDED.verified_at`,
		day, v.signature, dayVerifyDimsVersion, v.fileRows, v.distinctKeys, v.dimsAgree)
	return err
}

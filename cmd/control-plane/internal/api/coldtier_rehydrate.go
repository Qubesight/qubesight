// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/coldtier"
)

// Return from disaster: on a new installation, after the PostgreSQL backup (the settings and the record of the files in the locked store) is restored, the activity events of the last N days
// are restored from the locked store into ClickHouse (the hot tier); older ones are read in reports from the locked store.
// The restore starts from the beginning of the month: the hot tier's boundary is kept month by month (cold_hot_floor); if half a month counted as hot the days at the start of that month
// would vanish from queries.

// RehydrateReport is the result of the restore.
type RehydrateReport struct {
	FromDay   string  `json:"from_day"`
	ToDay     string  `json:"to_day"`
	Days      int     `json:"days"`
	Files     int     `json:"files"`
	Rows      uint64  `json:"rows"`
	Seconds   float64 `json:"seconds"`
	HotFloor  string  `json:"hot_floor"`
	EmptyDays int     `json:"empty_days"`
}

// RehydrateHot loads the last hotDays days (rounded to the start of a month) from the locked store into ClickHouse and pulls the hot boundary to that month. It is written day by day;
// rows already in ClickHouse (log_id) are skipped: the views that feed the summary tables do not count a row twice.
func (s *ColdTierService) RehydrateHot(ctx context.Context, hotDays int) (RehydrateReport, error) {
	cfg, _, err := s.Config(ctx)
	if err != nil {
		return RehydrateReport{}, err
	}
	if hotDays < 1 {
		hotDays = cfg.HotDays
	}
	from := s.now().UTC().AddDate(0, 0, -hotDays)
	return s.rehydrate(ctx, time.Date(from.Year(), from.Month(), 1, 0, 0, 0, 0, time.UTC), rehydrateOpts{floor: floorSet})
}

// RehydrateRange loads the days [from, to] (UTC, from the start of the month) in the locked store into ClickHouse: when the hot boundary moves to disk mode or the
// number of days is increased, old months that had earlier dropped from hot are brought back in one go. The hot boundary is pulled down only once the job has completely finished and only
// downward: while loading continues those months keep being read from the locked store (half a month does not count as hot). It can be run again:
// a row already in ClickHouse is not rewritten; since the views count uniquely by log_id and the summaries process only the newly taken (received_at) rows no number is counted twice.
func (s *ColdTierService) RehydrateRange(ctx context.Context, from, to time.Time, progress func(RehydrateReport, string)) (RehydrateReport, error) {
	from = time.Date(from.Year(), from.Month(), 1, 0, 0, 0, 0, time.UTC)
	to = time.Date(to.Year(), to.Month(), to.Day(), 0, 0, 0, 0, time.UTC)
	if to.Before(from) {
		return RehydrateReport{}, errors.New("bitiş günü başlangıçtan önce")
	}
	// The boundary is pulled down only if the range extends up to the hot boundary (to the day before the boundary month): if unloaded months are left in between, when the boundary
	// goes down those months would be read from neither hot nor cold and would look empty in reports.
	floor := floorLower
	if fm, err := s.hotFloorMonth(ctx); err == nil && fm != "" {
		if f, err := time.Parse("200601", fm); err == nil && to.Before(f.AddDate(0, 0, -1)) {
			floor = floorKeep
		}
	}
	return s.rehydrate(ctx, from, rehydrateOpts{to: to, floor: floor, progress: progress})
}

// Hot boundary (cold_hot_floor) when loading finishes: untouched | written to the first loaded month | pulled to the first loaded month only if older.
const (
	floorKeep = iota
	floorSet
	floorLower
)

type rehydrateOpts struct {
	to       time.Time // zero: today
	extra    []time.Time
	floor    int
	progress func(RehydrateReport, string) // after each day (day YYYYMMDD)
}

// RehydrateReceivedSince runs after a disaster restore: it fills the event days from `since` on and also every event day
// of the blocks the locked store RECEIVED after `since`. Guardium archives bring old events late: a row written to the store after the
// ClickHouse backup can belong to any earlier day and would be missed by the event-day window alone. Rows already in ClickHouse are not
// written again.
func (s *ColdTierService) RehydrateReceivedSince(ctx context.Context, since time.Time) (RehydrateReport, error) {
	since = since.UTC()
	db := s.db()
	if db == nil {
		return RehydrateReport{}, errNoDB
	}
	rows, err := db.QueryContext(ctx, `SELECT DISTINCT d FROM (SELECT unnest(days) AS d FROM cold_blocks WHERE block_start >= $1 AND rows > 0) x ORDER BY d`, since)
	if err != nil {
		return RehydrateReport{}, err
	}
	var extra []time.Time
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			rows.Close()
			return RehydrateReport{}, err
		}
		if t, err := time.Parse("20060102", strings.TrimSpace(d)); err == nil {
			extra = append(extra, t)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return RehydrateReport{}, err
	}
	return s.rehydrate(ctx, time.Date(since.Year(), since.Month(), since.Day(), 0, 0, 0, 0, time.UTC), rehydrateOpts{extra: extra})
}

func (s *ColdTierService) rehydrate(ctx context.Context, from time.Time, o rehydrateOpts) (RehydrateReport, error) {
	invalidateFlagScope() // rows are written from the archive to the table: the flag scope and oldest hot month caches are dropped
	defer func() { invalidateFlagScope(); s.invalidateHotMeta() }()
	started := time.Now()
	var rep RehydrateReport
	cfg, _, err := s.Config(ctx)
	if err != nil {
		return rep, err
	}
	if !cfg.Enabled() {
		return rep, errors.New("kilitli depo (soğuk katman) ayarı yok: önce PostgreSQL yedeği geri yüklenmeli")
	}
	if !s.chReady() {
		return rep, errors.New("ClickHouse bağlantısı yok")
	}
	now := s.now().UTC()
	end := now
	if !o.to.IsZero() && o.to.Before(now) {
		end = o.to
	}
	var days []time.Time
	seen := map[string]bool{}
	for d := from; !d.After(end); d = d.AddDate(0, 0, 1) {
		days, seen[d.Format("20060102")] = append(days, d), true
	}
	for _, d := range o.extra {
		if k := d.Format("20060102"); !seen[k] {
			days, seen[k] = append(days, d), true
		}
	}
	sort.Slice(days, func(i, j int) bool { return days[i].Before(days[j]) })
	if len(days) > 0 {
		from = days[0]
	}
	rep.FromDay, rep.ToDay = from.Format("20060102"), end.Format("20060102")
	cols, err := loadColdColumns(ctx, s)
	if err != nil {
		return rep, err
	}
	st, err := coldtier.Open(cfg)
	if err != nil {
		return rep, err
	}
	conn := s.a.GM.Repo.Conn
	// Computed (MATERIALIZED/ALIAS) columns cannot be written: ClickHouse produces them itself.
	computed := map[string]bool{}
	if rows, err := conn.Query(ctx, `SELECT name FROM system.columns WHERE database = currentDatabase() AND table = ? AND default_kind IN ('MATERIALIZED', 'ALIAS')`, coldActivityTbl); err == nil {
		for rows.Next() {
			var n string
			if rows.Scan(&n) == nil {
				computed[n] = true
			}
		}
		rows.Close()
	}
	var names, casts []string
	for _, c := range cols {
		if computed[c.Name] {
			continue
		}
		names = append(names, coldQuote(c.Name))
		switch {
		case c.Type == "UUID":
			casts = append(casts, "toUUID("+coldQuote(c.Name)+")")
		case coldFileType(c.Type) != c.Type:
			casts = append(casts, "CAST("+coldQuote(c.Name)+" AS "+c.Type+")")
		default:
			casts = append(casts, coldQuote(c.Name))
		}
	}
	defer InvalidateReportExecCache() // the loaded days (even if left half done what was written) change report results
	for _, d := range days {
		if err := ctx.Err(); err != nil {
			return rep, err
		}
		day := d.Format("20060102")
		s.InvalidateTableProofs(ctx, day) // rows are being written to this day: until the proof is rebuilt the day is read from the archive
		files, err := s.coldDayFiles(ctx, day, day, nil)
		if err != nil {
			return rep, err
		}
		rep.Days++
		if len(files) == 0 {
			rep.EmptyDays++
			if o.progress != nil {
				o.progress(rep, day)
			}
			continue
		}
		var before uint64
		_ = conn.QueryRow(ctx, `SELECT count() FROM global_db_activity_logs WHERE toDate(sql_timestamp, 'UTC') = toDate(?)`, d).Scan(&before)
		// A row already in ClickHouse is not rewritten (returned from a ClickHouse backup or a duplicate restore).
		srcSQL := coldUnionSource(st, files, cols)
		if dd := s.dupDaySet(ctx, day, day); dd[day] {
			srcSQL = coldDedupSource(srcSQL) // a duplicate key is not written to the table twice
		}
		q := "INSERT INTO global_db_activity_logs (" + strings.Join(names, ", ") + ") SELECT " + strings.Join(casts, ", ") + " FROM " + srcSQL +
			" WHERE log_id NOT IN (SELECT toString(log_id) FROM global_db_activity_logs WHERE toDate(sql_timestamp, 'UTC') = toDate(?))" +
			" SETTINGS input_format_parquet_allow_missing_columns = 1, max_threads = 1, max_insert_threads = 1"
		if err := execColdDay(ctx, conn.Exec, archSQL(q), d); err != nil {
			return rep, fmt.Errorf("%s günü yüklenemedi: %w", day, err)
		}
		var after uint64
		_ = conn.QueryRow(ctx, `SELECT count() FROM global_db_activity_logs WHERE toDate(sql_timestamp, 'UTC') = toDate(?)`, d).Scan(&after)
		rep.Files += len(files)
		if after > before {
			rep.Rows += after - before
		}
		log.Printf("[coldtier] locked store to hot: day %s loaded (%d rows)", day, after-before)
		if o.progress != nil {
			o.progress(rep, day)
		}
	}
	rep.Seconds = time.Since(started).Seconds()
	if o.floor == floorKeep {
		return rep, nil
	}
	// Hot boundary: the first loaded month. Older ones are read from the locked store in queries. floorLower: the boundary is pulled only downward.
	floor := from.Format("200601")
	b, _ := json.Marshal(floor)
	upsert := `ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`
	if o.floor == floorLower {
		upsert = `ON CONFLICT (key) DO UPDATE SET value = CASE WHEN system_settings.value #>> '{}' > EXCLUDED.value #>> '{}' THEN EXCLUDED.value ELSE system_settings.value END, updated_at = NOW()`
	}
	if db := s.db(); db != nil {
		if _, err := db.ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW()) `+upsert, settingColdFloor, string(b)); err != nil {
			return rep, err
		}
	}
	rep.HotFloor = floor
	rep.Seconds = time.Since(started).Seconds()
	return rep, nil
}

// coldDayRetryWaits: in installations with a small total memory limit in ClickHouse (the materialized views attached to the event table and the background
// merges share the same limit) loading a day can be left half done by a memory error. Loading is repeatable: a row already in ClickHouse is not rewritten, the views see each row once.
// So it waits and is retried with small blocks.
var coldDayRetryWaits = []time.Duration{5 * time.Second, 15 * time.Second, 30 * time.Second}

func execColdDay(ctx context.Context, exec func(context.Context, string, ...any) error, q string, d time.Time) error {
	err := exec(ctx, q, d)
	for i := 0; err != nil && chMemoryLimitErr(err) && i < len(coldDayRetryWaits); i++ {
		log.Printf("[coldtier] %s: ClickHouse memory limit, retrying with small blocks after %s", d.Format("20060102"), coldDayRetryWaits[i])
		select {
		case <-ctx.Done():
			return err
		case <-time.After(coldDayRetryWaits[i]):
		}
		err = exec(ctx, q+", max_block_size = 8192, min_insert_block_size_rows = 8192, min_insert_block_size_bytes = 16777216", d)
	}
	return err
}

func chMemoryLimitErr(err error) bool {
	m := err.Error()
	return strings.Contains(m, "code: 241") || strings.Contains(m, "MEMORY_LIMIT_EXCEEDED") || strings.Contains(m, "Memory limit")
}

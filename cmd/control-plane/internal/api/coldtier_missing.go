// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/capabilities"
	"github.com/qubesight/control-plane/internal/chmem"
	"github.com/qubesight/control-plane/internal/coldtier"
	"github.com/qubesight/control-plane/internal/lifecycle"
	"github.com/qubesight/control-plane/internal/restoremode"
)

// "Restore missing days from the archive" (2.0.140, backlog 4). The product does not fill ClickHouse by itself; this button is the answer.
//
// The existing mechanism: RehydrateRange (coldtier_rehydrate.go; month by month, manual POST /coldtier/rehydrate, it had no UI). The step that adds rows at 01:00 UTC at night, however, is
// the automatic restore that processes the Guardium collector's own archive files (agg.tar.gz.enc), NOT the archive (Guardium restore; source 'restore:<collector>').
// This feature uses RehydrateRange's day-by-day core (rehydrate): there is no second loading mechanism.
//
// Missing day: a UTC day inside the hot window (month >= the hot boundary month) whose FINAL row count in the table is less than the unique row count in the archive (entirely absent = "missing",
// partly = "partial"). Days OLDER than the hot boundary are already read from the archive in reports: they do not count as missing, they are only listed as information (loading them does not change the boundary
// and disk protection/retention would drop them again).
//
// Repeatability (no duplicate rows): rehydrate adds only log_ids that are not in the table (WHERE log_id NOT IN (the day's existing log_ids)); for days with duplicate keys the
// source is deduplicated first (coldDedupSource). In the table ReplacingMergeTree(received_at) already merges the same key; so running again does not change the count.
// Verification: before loading, the digest (count, sum, xor) of the day's archive files is compared with the recorded cold_days digest (mismatch -> the day is not loaded, the job stops);
// after loading the day's table proof is built (ProveDay): the table FINAL digest = the deduplicated archive digest. The summaries (dash_*) rebuild the day with markDashRepair.

// missingDay: a missing (or informational) day.
type missingDay struct {
	Day         string `json:"day"` // YYYY-MM-DD
	ArchiveRows int64  `json:"archive_rows"`
	TableRows   int64  `json:"table_rows"`
	MissingRows int64  `json:"missing_rows"`
	State       string `json:"state"`    // missing | partial | archive_only (archive_only: below the hot window; only in the archive by retention, not counted as missing)
	Offer       bool   `json:"offer"`    // selectable (stays if loaded)
	Dup         int64  `json:"dup_rows"` // duplicate-key rows in the archive (not included in the deduplicated count)
	Unverified  bool   `json:"unverified,omitempty"`
	NeedBytes   uint64 `json:"need_bytes"`
	Why         string `json:"why,omitempty"`
	WhyEN       string `json:"why_en,omitempty"`
}

type restoreDisk struct {
	TotalBytes uint64  `json:"total_bytes"`
	UsedBytes  uint64  `json:"used_bytes"`
	BeforePct  float64 `json:"before_percent"`
	AfterPct   float64 `json:"after_percent"`
	LimitPct   float64 `json:"limit_percent"`
	Known      bool    `json:"known"`
}

type missingPlan struct {
	Days          []missingDay `json:"days"`
	OfferedDays   int          `json:"offered_days"`
	OfferedRows   int64        `json:"offered_rows"`
	NeedBytes     uint64       `json:"need_bytes"`
	Disk          restoreDisk  `json:"disk"`
	Refuse        bool         `json:"refuse"`
	RefuseWhy     string       `json:"refuse_why,omitempty"`
	RefuseWhyEN   string       `json:"refuse_why_en,omitempty"`
	Rule          string       `json:"rule"`
	RuleEN        string       `json:"rule_en"`
	HotFloor      string       `json:"hot_floor"`
	ArchiveReady  bool         `json:"archive_ready"`
	BytesPerRow   float64      `json:"bytes_per_row"`
	CheckedAt     time.Time    `json:"checked_at"`
	ArchiveOnlyN  int          `json:"archive_only_days"`
	MissingN      int          `json:"missing_days"` // the number of missing/short days in the hot window (presented and not presented); the card's "N missing days" count is this
	DupKnownDays  int          `json:"dup_days"`
	UnverifiedN   int          `json:"unverified_days"`
	JobRunning    bool         `json:"job_running"`
	JobRunningWho string       `json:"job_running_by,omitempty"`
	// internal: for the summary screen (does not go into the JSON)
	completeDays map[string]bool
	archiveRows  map[string]int64
}

// restoreDiskHook: test only; gives the disk state (total, used bytes).
var restoreDiskHook func(ctx context.Context) (total, used uint64, ok bool)

// restoreLimitPercent: the disk fullness the load must not exceed: in disk mode the hot data disk limit, in day mode the disk protection threshold (95% if off).
func (s *ColdTierService) restoreLimitPercent(ctx context.Context, cfg coldtier.Config) float64 {
	if cfg.HotMode == coldtier.HotModeDisk && cfg.HotDiskPercent > 0 {
		return float64(cfg.HotDiskPercent)
	}
	if s.a != nil && s.a.Lifecycle != nil {
		if g := s.a.Lifecycle.Config(ctx).DiskGuard; g.Enabled && g.ThresholdPercent > 0 {
			return float64(g.ThresholdPercent)
		}
	}
	return 95
}

func (s *ColdTierService) restoreDiskNow(ctx context.Context) (total, used uint64, ok bool) {
	if restoreDiskHook != nil {
		return restoreDiskHook(ctx)
	}
	if s.a == nil || s.a.Lifecycle == nil || !s.a.Lifecycle.ready() {
		return 0, 0, false
	}
	disks, err := s.a.Lifecycle.disks(ctx)
	if err != nil {
		return 0, 0, false
	}
	pr, err := lifecycle.Pressures(disks)
	if err != nil || len(pr) == 0 {
		return 0, 0, false
	}
	w := pr[0]
	used = w.Used
	if used > w.Pending {
		used -= w.Pending
	}
	return w.Total, used, true
}

// diskAfter: the estimated fullness if need bytes are loaded.
func (s *ColdTierService) restoreDiskPlan(ctx context.Context, cfg coldtier.Config, need uint64) restoreDisk {
	d := restoreDisk{LimitPct: s.restoreLimitPercent(ctx, cfg)}
	total, used, ok := s.restoreDiskNow(ctx)
	if !ok || total == 0 {
		return d
	}
	d.Known, d.TotalBytes, d.UsedBytes = true, total, used
	d.BeforePct = 100 * float64(used) / float64(total)
	d.AfterPct = 100 * float64(used+need) / float64(total)
	return d
}

// bytesPerRow: the average on-disk row size of the activity parts in the hot window.
func (s *ColdTierService) bytesPerRow(ctx context.Context) float64 {
	var b, r uint64
	if err := s.a.GM.Repo.Conn.QueryRow(ctx, `SELECT sum(bytes_on_disk), sum(rows) FROM system.parts WHERE active AND database = currentDatabase() AND table = ?`, coldActivityTbl).Scan(&b, &r); err == nil && r > 0 && b > 0 {
		return float64(b) / float64(r)
	}
	return 600 // a conservative default if it cannot be measured (bytes/row)
}

// hotWindowRule: whether the hot tier would drop these days again: in day mode a month is dropped if the month's last moment is older than HotDays; in disk mode the oldest months are dropped at the disk limit.
func hotMonthWouldDrop(cfg coldtier.Config, monthStart, now time.Time) bool {
	if cfg.HotMode == coldtier.HotModeDisk || cfg.HotDays <= 0 {
		return false
	}
	cut := now.AddDate(0, 0, -cfg.HotDays)
	return !monthStart.AddDate(0, 1, 0).After(cut)
}

func restoreRuleText(cfg coldtier.Config, limit float64) (string, string) {
	if cfg.HotMode == coldtier.HotModeDisk {
		return fmt.Sprintf("Kural: sıcak veri disk kipinde; disk %%%.0f doluluğa ulaşınca en eski aylar sıcaktan tekrar düşer (arşivde kalır). Yükleme diskin %%%.0f sınırını aşıyorsa reddedilir.", limit, limit),
			fmt.Sprintf("Rule: hot data is in disk mode; when the disk reaches %.0f%% the oldest months are dropped from hot data again (they stay in the archive). A load that would pass the %.0f%% limit is refused.", limit, limit)
	}
	return fmt.Sprintf("Kural: sıcak katman %d gün tutulur; ayın son anı %d günden eskiyse ay sıcaktan tekrar düşer. Bu yüzden yalnız sıcak pencerede kalacak günler sunulur. Disk koruması %%%.0f'de eskiyi düşürür; yükleme bu sınırı aşıyorsa reddedilir.",
			cfg.HotDays, cfg.HotDays, limit),
		fmt.Sprintf("Rule: hot data keeps %d days; a month whose last moment is older than %d days is dropped from hot data again. Only days that would stay in the hot window are offered. The disk guard drops the oldest months at %.0f%%; a load that would pass that limit is refused.",
			cfg.HotDays, cfg.HotDays, limit)
}

type missingCacheT struct {
	sync.Mutex
	at   time.Time
	plan *missingPlan
}

var missingCache missingCacheT

// MissingDays: the plan of days that are in the archive but missing from the hot table (60 s cache; invalidated when a job starts/ends).
func (s *ColdTierService) MissingDays(ctx context.Context, fresh bool) (*missingPlan, error) {
	missingCache.Lock()
	if !fresh && missingCache.plan != nil && time.Since(missingCache.at) < 60*time.Second {
		p := *missingCache.plan
		missingCache.Unlock()
		return &p, nil
	}
	missingCache.Unlock()
	cfg, _, err := s.Config(ctx)
	if err != nil {
		return nil, err
	}
	if !cfg.Enabled() {
		return nil, errLf("kilitli depo (soğuk katman) kapalı", "the locked archive is disabled")
	}
	if !s.chReady() || s.db() == nil {
		return nil, errLf("ClickHouse bağlantısı yok", "no ClickHouse connection")
	}
	db := s.db()
	now := s.now().UTC()
	plan := &missingPlan{CheckedAt: now, Days: []missingDay{}, completeDays: map[string]bool{}, archiveRows: map[string]int64{}}
	if floor, err := s.hotFloorMonth(ctx); err == nil {
		plan.HotFloor = floor
	}
	d := s.reachCheck(ctx, cfg, false)
	plan.ArchiveReady = d.Up
	plan.Rule, plan.RuleEN = restoreRuleText(cfg, s.restoreLimitPercent(ctx, cfg))

	// Rows per archive day (raw) and verified unique rows.
	type arch struct {
		raw, distinct int64
		verified      bool
	}
	am := map[string]*arch{}
	rows, err := db.QueryContext(ctx, `SELECT trim(day), sum(rows) FROM cold_days GROUP BY day`)
	if err != nil {
		return nil, err
	}
	var days []string
	for rows.Next() {
		var day string
		var n int64
		if rows.Scan(&day, &n) == nil {
			am[day] = &arch{raw: n, distinct: n}
			days = append(days, day)
		}
	}
	rows.Close()
	sigs, _ := daySignatures(ctx, db, days)
	if vr, err := db.QueryContext(ctx, `SELECT trim(day), signature, file_rows, distinct_keys FROM cold_day_verification WHERE dims_version = $1`, dayVerifyDimsVersion); err == nil {
		for vr.Next() {
			var day, sig string
			var fr, dk int64
			if vr.Scan(&day, &sig, &fr, &dk) == nil {
				if a := am[day]; a != nil && sigs[day] == sig && fr == a.raw {
					a.distinct, a.verified = dk, true
				}
			}
		}
		vr.Close()
	}
	dups, _ := s.dupDaysAll(ctx)
	plan.DupKnownDays = len(dups)

	// Table (FINAL) UTC day counts: for EVERY day from the OLDEST day in the archive. (It used to be counted only from the hot boundary; days below the boundary
	// showed "0 rows" even if actually full in the table and entered the "missing" list.) The table count is the truth for every listed day.
	floorStart := time.Time{}
	if plan.HotFloor != "" {
		if f, err := time.Parse("200601", plan.HotFloor); err == nil {
			floorStart = f
		}
	}
	tbl := map[string]int64{}
	if len(days) > 0 {
		sort.Strings(days)
		first, perr := time.Parse("20060102", days[0])
		if perr != nil {
			first = time.Time{}
		}
		qr, err := s.a.GM.Repo.Conn.Query(ctx, `SELECT toYYYYMMDD(sql_timestamp, 'UTC') AS d, count() FROM `+coldActivityTbl+` FINAL WHERE sql_timestamp >= toDateTime64(?, 3, 'UTC') GROUP BY d`,
			first.AddDate(0, 0, -1).Format("2006-01-02 15:04:05"))
		if err != nil {
			return nil, err
		}
		for qr.Next() {
			var dd uint32
			var n uint64
			if qr.Scan(&dd, &n) == nil {
				tbl[fmt.Sprintf("%08d", dd)] = int64(n)
			}
		}
		qr.Close()
	}
	sort.Strings(days)
	bpr := s.bytesPerRow(ctx)
	plan.BytesPerRow = bpr
	for _, day := range days {
		a := am[day]
		t, terr := time.Parse("20060102", day)
		if terr != nil {
			continue
		}
		plan.archiveRows[day] = a.distinct
		md := missingDay{Day: t.Format("2006-01-02"), ArchiveRows: a.distinct, TableRows: tbl[day], Dup: a.raw - a.distinct, Unverified: !a.verified}
		if md.Dup < 0 {
			md.Dup = 0
		}
		inWindow := !floorStart.IsZero() && !t.Before(floorStart)
		if md.TableRows >= md.ArchiveRows {
			plan.completeDays[day] = true
			continue // complete (or more in the table: rows arriving later); not missing even below the hot boundary
		}
		md.MissingRows = md.ArchiveRows - md.TableRows
		if !inWindow {
			// Outside the hot window: read from the archive in reports; loading is pointless (the next hot drop would delete it again, the API also returns 409).
			// It does not count as "missing" and has no action; it is listed only as information, "only in the archive by retention". If the boundary is unknown nothing is said.
			if floorStart.IsZero() || (!a.verified && md.TableRows > 0) {
				continue // the boundary is unknown or the difference may come from a duplicate key (not yet measured): no false claim
			}
			md.State = "archive_only"
			md.Why, md.WhyEN = "Sıcak pencerenin altında (saklama gereği yalnız arşivde): raporlarda arşivden okunur. Yüklense de disk koruması ya da saklama tekrar düşürürdü.", "Below the hot window (archive only by retention): reports read it from the archive. If loaded, the disk guard or retention would drop it again."
			plan.Days = append(plan.Days, md)
			plan.ArchiveOnlyN++
			continue
		}
		md.State = "partial"
		if md.TableRows == 0 {
			md.State = "missing"
		}
		md.NeedBytes = uint64(float64(md.MissingRows) * bpr)
		plan.MissingN++
		switch {
		case !a.verified && md.TableRows > 0 && a.raw > md.TableRows:
			// Whether there is a duplicate key has not been measured yet: the difference may come from duplicates.
			md.Unverified = true
			md.Why, md.WhyEN = "Arşiv günü henüz denetlenmedi (yinelenen anahtar ölçülüyor); birkaç dakika sonra sunulur.", "The archive day has not been checked yet (duplicate keys are being measured); it will be offered in a few minutes."
			plan.UnverifiedN++
		case hotMonthWouldDrop(cfg, time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC), now):
			md.Why, md.WhyEN = fmt.Sprintf("Bu ay sıcak katman süresini (%d gün) aştı: yüklense tekrar düşerdi.", cfg.HotDays), fmt.Sprintf("This month is past the hot-tier period (%d days): it would be dropped again.", cfg.HotDays)
		default:
			md.Offer = true
			plan.OfferedDays++
			plan.OfferedRows += md.MissingRows
			plan.NeedBytes += md.NeedBytes
		}
		plan.Days = append(plan.Days, md)
	}
	plan.Disk = s.restoreDiskPlan(ctx, cfg, plan.NeedBytes)
	plan.Refuse, plan.RefuseWhy, plan.RefuseWhyEN = diskRefusal(plan.Disk)
	if cur, _ := s.currentRestoreJob(ctx); cur != nil && cur.State == "running" {
		plan.JobRunning, plan.JobRunningWho = true, cur.StartedBy
	}
	missingCache.Lock()
	missingCache.at, missingCache.plan = time.Now(), plan
	missingCache.Unlock()
	return plan, nil
}

func diskRefusal(d restoreDisk) (bool, string, string) {
	if d.Known && d.AfterPct > d.LimitPct {
		return true, fmt.Sprintf("Yükleme diski %%%.1f'den %%%.1f'e çıkarırdı (sınır %%%.0f): reddedildi. Önce yer açın ya da daha az gün seçin.", d.BeforePct, d.AfterPct, d.LimitPct),
			fmt.Sprintf("The load would raise disk use from %.1f%% to %.1f%% (limit %.0f%%): refused. Free space first or select fewer days.", d.BeforePct, d.AfterPct, d.LimitPct)
	}
	return false, "", ""
}

func invalidateMissingCache() {
	missingCache.Lock()
	missingCache.plan = nil
	missingCache.Unlock()
}

// ---- job ----

type restoreDayState struct {
	Day          string `json:"day"` // YYYY-MM-DD
	RowsExpected int64  `json:"rows_expected"`
	RowsLoaded   int64  `json:"rows_loaded"`
	State        string `json:"state"` // pending | running | done | unproven | failed | skipped
	Error        string `json:"error,omitempty"`
	ErrorEN      string `json:"error_en,omitempty"`
}

// ColdRestoreJob: the persistent job record (cold_restore_jobs).
type ColdRestoreJob struct {
	ID              int64             `json:"id"`
	State           string            `json:"state"` // idle | running | done | failed | cancelled
	Days            []restoreDayState `json:"days"`
	StartedBy       string            `json:"started_by"`
	StartedAt       time.Time         `json:"started_at"`
	HeartbeatAt     time.Time         `json:"heartbeat_at"`
	FinishedAt      *time.Time        `json:"finished_at,omitempty"`
	CancelRequested bool              `json:"cancel_requested"`
	EstBytes        int64             `json:"est_bytes"`
	DiskBefore      float64           `json:"disk_before"`
	DiskAfter       float64           `json:"disk_after"`
	RowsLoaded      int64             `json:"rows_loaded"`
	Error           string            `json:"error,omitempty"`
	ErrorEN         string            `json:"error_en,omitempty"`
}

const restoreJobStaleAfter = 3 * time.Minute

// MarshalJSON: the English of the error texts is built when reading (2.0.140 lab4). In an old record (or a raw Go error) error_en is a copy of the Turkish; no Turkish text
// appears in the English UI: a known pattern is translated, for one that cannot be translated a neutral English label is shown.
func (j ColdRestoreJob) MarshalJSON() ([]byte, error) {
	type plain ColdRestoreJob
	p := plain(j)
	p.ErrorEN = moveTextEN(j.Error, j.ErrorEN, "The job failed (details are in the audit log)")
	p.Days = make([]restoreDayState, len(j.Days))
	copy(p.Days, j.Days)
	for i := range p.Days {
		p.Days[i].ErrorEN = moveTextEN(p.Days[i].Error, p.Days[i].ErrorEN, "This day could not be loaded (details are in the audit log)")
	}
	return json.Marshal(p)
}

func scanRestoreJob(sc interface{ Scan(...any) error }) (*ColdRestoreJob, error) {
	var j ColdRestoreJob
	var raw []byte
	var fin sql.NullTime
	if err := sc.Scan(&j.ID, &j.State, &raw, &j.StartedBy, &j.StartedAt, &j.HeartbeatAt, &fin, &j.CancelRequested, &j.EstBytes, &j.DiskBefore, &j.DiskAfter, &j.RowsLoaded, &j.Error, &j.ErrorEN); err != nil {
		return nil, err
	}
	if fin.Valid {
		t := fin.Time.UTC()
		j.FinishedAt = &t
	}
	_ = json.Unmarshal(raw, &j.Days)
	if j.Days == nil {
		j.Days = []restoreDayState{}
	}
	return &j, nil
}

const restoreJobCols = `id, state, days, started_by, started_at, heartbeat_at, finished_at, cancel_requested, est_bytes, disk_before, disk_after, rows_loaded, error, error_en`

// currentRestoreJob: the running job (if any), otherwise the latest job.
func (s *ColdTierService) currentRestoreJob(ctx context.Context) (*ColdRestoreJob, error) {
	db := s.db()
	if db == nil {
		return nil, errNoDB
	}
	j, err := scanRestoreJob(db.QueryRowContext(ctx, `SELECT `+restoreJobCols+` FROM cold_restore_jobs ORDER BY (state = 'running') DESC, id DESC LIMIT 1`))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return j, err
}

func (s *ColdTierService) saveRestoreJobDays(ctx context.Context, id int64, days []restoreDayState, rows int64) {
	b, _ := json.Marshal(days)
	_, _ = s.db().ExecContext(ctx, `UPDATE cold_restore_jobs SET days = $2::jsonb, rows_loaded = $3, heartbeat_at = NOW() WHERE id = $1`, id, string(b), rows)
}

var restoreJobCancels sync.Map // id -> context.CancelFunc (those running in this process)

// StartRestoreMissing: validates the days, tests disk protection and starts the job. If it refuses it returns a bilingual error (no job is written).
func (s *ColdTierService) StartRestoreMissing(ctx context.Context, requested []string, all bool, actor string) (*ColdRestoreJob, error) {
	cfg, _, err := s.Config(ctx)
	if err != nil {
		return nil, err
	}
	if !cfg.Enabled() {
		return nil, errLf("kilitli depo (soğuk katman) kapalı", "the locked archive is disabled")
	}
	if d := s.reachCheck(ctx, cfg, true); !d.Up {
		return nil, archiveDownError(d) // reachability gate closed: the job does not start
	}
	if restoremode.Active(ctx, s.db()) {
		return nil, errLf("felaket kurtarma geri yüklemesi sürüyor: bitince yeniden deneyin", "a disaster-recovery restore is running: try again when it ends")
	}
	if coldRehydrateSnapshot().State == "running" {
		return nil, errLf("ay ay geri yükleme işi sürüyor: bitince yeniden deneyin", "the month-level restore job is running: try again when it ends")
	}
	if cur, _ := s.currentRestoreJob(ctx); cur != nil && cur.State == "running" && time.Since(cur.HeartbeatAt) < restoreJobStaleAfter {
		return nil, errLf("başka bir yükleme işi sürüyor (%s başlattı)", "another load job is running (started by %s)", cur.StartedBy)
	}
	plan, err := s.MissingDays(ctx, true) // a fresh server-side preview: the current state, not what the client saw
	if err != nil {
		return nil, err
	}
	offered := map[string]missingDay{}
	for _, d := range plan.Days {
		if d.Offer {
			offered[d.Day] = d
		}
	}
	var pick []missingDay
	if all {
		for _, d := range plan.Days {
			if d.Offer {
				pick = append(pick, d)
			}
		}
	} else {
		seen := map[string]bool{}
		for _, r := range requested {
			r = strings.TrimSpace(r)
			if seen[r] {
				continue
			}
			seen[r] = true
			d, ok := offered[r]
			if !ok {
				return nil, errLf("%s günü yüklenemez (eksik değil, sıcak pencerenin dışında ya da henüz denetlenmedi)", "day %s cannot be loaded (not missing, outside the hot window or not checked yet)", r)
			}
			pick = append(pick, d)
		}
	}
	if len(pick) == 0 {
		return nil, errLf("yüklenecek eksik gün yok", "there are no missing days to load")
	}
	var need uint64
	var days []restoreDayState
	for _, d := range pick {
		need += d.NeedBytes
		days = append(days, restoreDayState{Day: d.Day, RowsExpected: d.MissingRows, State: "pending"})
	}
	disk := s.restoreDiskPlan(ctx, cfg, need)
	if refuse, why, whyEN := diskRefusal(disk); refuse {
		return nil, errLfLang("%s", []any{why}, "%s", []any{whyEN})
	}
	b, _ := json.Marshal(days)
	var id int64
	if err := s.db().QueryRowContext(ctx, `INSERT INTO cold_restore_jobs (days, started_by, est_bytes, disk_before, disk_after) VALUES ($1::jsonb, $2, $3, $4, $5) RETURNING id`,
		string(b), actor, int64(need), disk.BeforePct, disk.AfterPct).Scan(&id); err != nil {
		return nil, err
	}
	invalidateMissingCache()
	job, err := s.loadRestoreJob(ctx, id)
	if err != nil {
		return nil, err
	}
	go s.runRestoreJob(id)
	return job, nil
}

func (s *ColdTierService) loadRestoreJob(ctx context.Context, id int64) (*ColdRestoreJob, error) {
	return scanRestoreJob(s.db().QueryRowContext(ctx, `SELECT `+restoreJobCols+` FROM cold_restore_jobs WHERE id = $1`, id))
}

// CancelRestoreMissing: the cancel marker; the running process looks between days and every 2 s, and cuts the statement in progress.
func (s *ColdTierService) CancelRestoreMissing(ctx context.Context, id int64) error {
	res, err := s.db().ExecContext(ctx, `UPDATE cold_restore_jobs SET cancel_requested = TRUE WHERE id = $1 AND state = 'running'`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errLf("çalışan iş yok", "there is no running job")
	}
	if c, ok := restoreJobCancels.Load(id); ok {
		c.(context.CancelFunc)()
	}
	return nil
}

// ResumeStaleRestoreJobs: if the running process has died (heartbeat 3 min old) the job continues in this process where it left off; a loaded day is skipped.
func (s *ColdTierService) ResumeStaleRestoreJobs(ctx context.Context) {
	db := s.db()
	if db == nil {
		return
	}
	var id int64
	err := db.QueryRowContext(ctx, `UPDATE cold_restore_jobs SET heartbeat_at = NOW() WHERE id = (SELECT id FROM cold_restore_jobs WHERE state = 'running' AND heartbeat_at < NOW() - $1::interval ORDER BY id LIMIT 1 FOR UPDATE SKIP LOCKED) RETURNING id`,
		fmt.Sprintf("%d seconds", int(restoreJobStaleAfter.Seconds()))).Scan(&id)
	if err == nil && id > 0 {
		log.Printf("[coldtier] no process is running the missing day load job %d: resuming it in this process", id)
		go s.runRestoreJob(id)
	}
}

// StartRestoreResumeLoop: looks for an orphan job once a minute.
func (s *ColdTierService) StartRestoreResumeLoop(ctx context.Context) {
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.ResumeStaleRestoreJobs(ctx)
			}
		}
	}()
}

func (s *ColdTierService) finishRestoreJob(id int64, state string, errTR, errEN string, days []restoreDayState, rows int64) {
	b, _ := json.Marshal(days)
	_, _ = s.db().ExecContext(context.Background(), `UPDATE cold_restore_jobs SET state = $2, error = $3, error_en = $4, days = $5::jsonb, rows_loaded = $6, finished_at = NOW(), heartbeat_at = NOW() WHERE id = $1`,
		id, state, errTR, errEN, string(b), rows)
	invalidateMissingCache()
	s.invalidateHotMeta()
	InvalidateReportExecCache()
	bumpTableGen()
	if s.a != nil {
		out := "success"
		if state != "done" {
			out = "failure"
		}
		s.a.auditEnqueue(AuditEvent{Category: AuditCatIntegrity, Action: "cold_restore_missing_finished", Outcome: out, Actor: "system", ActorRole: "system", AuthMethod: "job", Severity: "medium",
			TargetType: "cold_tier", TargetID: fmt.Sprint(id), Details: map[string]any{"state": state, "rows": rows, "days": len(days), "error": trunc(errTR, 300)}})
	}
}

// runRestoreJob: runs the job day by day. The context is independent of the request.
func (s *ColdTierService) runRestoreJob(id int64) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	restoreJobCancels.Store(id, context.CancelFunc(cancel))
	defer restoreJobCancels.Delete(id)
	// Cancel flag and heartbeat.
	go func() {
		t := time.NewTicker(2 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				var c bool
				if s.db().QueryRowContext(context.Background(), `UPDATE cold_restore_jobs SET heartbeat_at = NOW() WHERE id = $1 RETURNING cancel_requested`, id).Scan(&c) == nil && c {
					cancel()
					return
				}
			}
		}
	}()
	job, err := s.loadRestoreJob(context.Background(), id)
	if err != nil {
		log.Printf("[coldtier] could not read load job %d: %v", id, err)
		return
	}
	days := job.Days
	rows := job.RowsLoaded
	cancelled := func() bool {
		var c bool
		_ = s.db().QueryRowContext(context.Background(), `SELECT cancel_requested FROM cold_restore_jobs WHERE id = $1`, id).Scan(&c)
		return c || ctx.Err() != nil
	}
	unproven := 0
	for i := range days {
		if days[i].State == "done" || days[i].State == "unproven" {
			continue // in a resumed job a loaded day is skipped
		}
		if cancelled() {
			s.finishRestoreJob(id, "cancelled", "Kullanıcı durdurdu.", "Stopped by the user.", days, rows)
			return
		}
		days[i].State = "running"
		s.saveRestoreJobDays(context.Background(), id, days, rows)
		n, proven, derr := s.restoreOneMissingDay(ctx, days[i].Day)
		if derr != nil {
			if ctx.Err() != nil && cancelled() {
				days[i].State = "pending"
				s.finishRestoreJob(id, "cancelled", "Kullanıcı durdurdu.", "Stopped by the user.", days, rows)
				return
			}
			days[i].State, days[i].Error = "failed", derr.Error()
			days[i].ErrorEN = moveTextEN(derr.Error(), locOfErr(derr).EN, "This day could not be loaded (details are in the audit log)")
			rows += n
			days[i].RowsLoaded = n
			s.finishRestoreJob(id, "failed", derr.Error(), days[i].ErrorEN, days, rows)
			return
		}
		days[i].RowsLoaded, rows = n, rows+n
		days[i].State = "done"
		if !proven {
			days[i].State = "unproven"
			unproven++
		}
		s.saveRestoreJobDays(context.Background(), id, days, rows)
	}
	if unproven > 0 {
		log.Printf("[coldtier] missing day load finished: %d days are waiting for table proof (built in the background)", unproven)
	}
	s.finishRestoreJob(id, "done", "", "", days, rows)
}

// restoreOneMissingDay: loads a single day. Order: re-test disk protection -> verify the archive digest against the recorded digest -> load (NOT IN, safe to repeat) -> prove -> queue the summaries.
func (s *ColdTierService) restoreOneMissingDay(ctx context.Context, dayDashed string) (loaded int64, proven bool, err error) {
	t, perr := time.Parse("2006-01-02", dayDashed)
	if perr != nil {
		return 0, false, perr
	}
	day := t.Format("20060102")
	cfg, _, err := s.Config(ctx)
	if err != nil {
		return 0, false, err
	}
	if d := s.reachCheck(ctx, cfg, true); !d.Up {
		return 0, false, archiveDownError(d)
	}
	// How missing the day is now (another path may have filled it while the job runs) and the disk.
	plan, err := s.MissingDays(ctx, true)
	if err != nil {
		return 0, false, err
	}
	var md *missingDay
	for i := range plan.Days {
		if plan.Days[i].Day == dayDashed {
			md = &plan.Days[i]
		}
	}
	if md == nil || md.State == "archive_only" {
		return 0, true, nil // no longer missing: nothing to do (running again is safe)
	}
	if d := s.restoreDiskPlan(ctx, cfg, md.NeedBytes); true {
		if refuse, why, whyEN := diskRefusal(d); refuse {
			return 0, false, errLfLang("%s", []any{why}, "%s", []any{whyEN})
		}
	}
	// Digest verification: are the files the same as the recorded digest.
	arch, err := s.archiveDays(ctx, []string{day})
	if err != nil {
		return 0, false, err
	}
	a := arch[day]
	if a == nil || a.colsDiffer || len(a.cols) == 0 {
		return 0, false, errLf("%s günü arşiv kaydı özet doğrulamasına uygun değil", "the archive record of %s cannot be digest-verified", dayDashed)
	}
	n, sum, x, derr := s.archiveRawDigest(ctx, day, a.cols)
	if derr != nil {
		return 0, false, derr
	}
	if n != a.n || sum != a.sum || x != a.x {
		return 0, false, errLf("%s günü arşiv dosyalarının özeti kayıtlı özetle tutmuyor (%d ≠ %d satır): yüklenmedi", "the digest of the archive files of %s does not match the recorded digest (%d ≠ %d rows): not loaded", dayDashed, n, a.n)
	}
	var before uint64
	_ = s.a.GM.Repo.Conn.QueryRow(ctx, `SELECT count() FROM `+coldActivityTbl+` FINAL WHERE toDate(sql_timestamp, 'UTC') = toDate(?)`, t).Scan(&before)
	rep, err := s.rehydrate(ctx, t, rehydrateOpts{to: t, floor: floorKeep})
	if err != nil {
		return int64(rep.Rows), false, err
	}
	var after uint64
	_ = s.a.GM.Repo.Conn.QueryRow(ctx, `SELECT count() FROM `+coldActivityTbl+` FINAL WHERE toDate(sql_timestamp, 'UTC') = toDate(?)`, t).Scan(&after)
	if after > before {
		loaded = int64(after - before)
	}
	// The summaries (dash_*) rebuild the day from the raw table.
	if s.a.GM != nil {
		if err := s.a.GM.markDashRepair(ctx, "restore_missing", "toDate(sql_timestamp) = toDate(?)", t); err != nil {
			log.Printf("[coldtier] could not queue day %s for summary repair: %v", dayDashed, err)
		}
	}
	// Table proof: the table's FINAL digest = the (deduplicated) archive digest.
	if perr := s.ProveDay(ctx, day); perr != nil {
		s.queueTableProof([]string{day})
		return loaded, false, nil
	}
	if p, _ := s.loadProofs(ctx, s.tableStateNow(ctx, true).node, []string{day}); p[day].proven {
		return loaded, true, nil
	}
	return loaded, false, nil
}

// archiveRawDigest: the raw digest of the day's files (compared with the recorded cold_days digest). Duplicate rows are included: the recorded digest is also the raw total.
func (s *ColdTierService) archiveRawDigest(ctx context.Context, day string, cols []coldCol) (n, sum, x uint64, err error) {
	cfg, _, e := s.Config(ctx)
	if e != nil || !cfg.Enabled() {
		return 0, 0, 0, errLf("arşiv kapalı", "the archive is disabled")
	}
	st, e := coldtier.Open(cfg)
	if e != nil {
		return 0, 0, 0, e
	}
	files, e := s.coldDayFiles(ctx, day, day, nil)
	if e != nil || len(files) == 0 {
		return 0, 0, 0, errLf("günün dosyaları okunamadı", "the day's files could not be read")
	}
	q := `SELECT count(), sum(h), groupBitXor(h) FROM (SELECT ` + coldRowHash(cols) + ` AS h FROM ` + coldUnionSource(st, files, cols) + `) SETTINGS input_format_parquet_allow_missing_columns = 1, max_threads = 2`
	err = s.a.GM.Repo.Conn.QueryRow(chmem.Threads(chmem.WithLevel(ctx, chmem.MaxLevel), 2), archSQL(q)).Scan(&n, &sum, &x)
	return
}

// ---- HTTP ----

func (a *Assurance) registerColdMissingRoutes(mux *http.ServeMux, cap func(capabilities.CapabilityID, http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("GET /api/v1/assurance/coldtier/missing-days", cap(capabilities.CapAuditLogs, a.handleColdMissingGet))
	mux.HandleFunc("POST /api/v1/assurance/coldtier/restore-missing/preflight", cap(capabilities.CapAuditLogs, a.handleColdMissingPreflight))
	mux.HandleFunc("POST /api/v1/assurance/coldtier/restore-missing", cap(capabilities.CapAuditLogs, a.handleColdMissingStart))
	mux.HandleFunc("GET /api/v1/assurance/coldtier/restore-missing/job", cap(capabilities.CapAuditLogs, a.handleColdMissingJob))
	mux.HandleFunc("POST /api/v1/assurance/coldtier/restore-missing/job/cancel", cap(capabilities.CapAuditLogs, a.handleColdMissingCancel))
}

func (a *Assurance) handleColdMissingGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, coldReaderRoles...); !ok {
		return
	}
	a.ColdTier.RecheckUnprovenOnOpen() // 2.0.140 lab5 (B2)
	p, err := a.ColdTier.MissingDays(r.Context(), r.URL.Query().Get("fresh") == "1")
	if err != nil {
		writeJSONErrorFrom(w, http.StatusServiceUnavailable, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

type missingSelect struct {
	Days []string `json:"days"`
	All  bool     `json:"all"`
}

// handleColdMissingPreflight: the before/after disk estimate and refusal reason for the selected days (does not start a job).
func (a *Assurance) handleColdMissingPreflight(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, auth.RoleAdmin); !ok {
		return
	}
	var in missingSelect
	if err := decodeJSONOptional(r, &in); err != nil {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("geçersiz istek gövdesi", "invalid request body"))
		return
	}
	ctx := r.Context()
	p, err := a.ColdTier.MissingDays(ctx, true)
	if err != nil {
		writeJSONErrorFrom(w, http.StatusServiceUnavailable, err)
		return
	}
	sel := map[string]bool{}
	for _, d := range in.Days {
		sel[strings.TrimSpace(d)] = true
	}
	var need uint64
	var rows int64
	n := 0
	for _, d := range p.Days {
		if d.Offer && (in.All || sel[d.Day]) {
			need += d.NeedBytes
			rows += d.MissingRows
			n++
		}
	}
	cfg, _, _ := a.ColdTier.Config(ctx)
	disk := a.ColdTier.restoreDiskPlan(ctx, cfg, need)
	refuse, why, whyEN := diskRefusal(disk)
	if !p.ArchiveReady {
		refuse, why, whyEN = true, "Arşiv şu an erişilemiyor: yükleme başlamaz.", "The archive is unreachable right now: the load does not start."
	}
	writeJSON(w, http.StatusOK, map[string]any{"days": n, "rows": rows, "need_bytes": need, "disk": disk, "refuse": refuse, "refuse_why": why, "refuse_why_en": whyEN, "rule": p.Rule, "rule_en": p.RuleEN})
}

func (a *Assurance) handleColdMissingStart(w http.ResponseWriter, r *http.Request) {
	u, ok := requireRole(w, r, auth.RoleAdmin)
	if !ok {
		return
	}
	var in missingSelect
	if err := decodeJSONOptional(r, &in); err != nil {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("geçersiz istek gövdesi", "invalid request body"))
		return
	}
	if !in.All && len(in.Days) == 0 {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("gün seçilmedi", "no days selected"))
		return
	}
	job, err := a.ColdTier.StartRestoreMissing(r.Context(), in.Days, in.All, u.Username)
	if err != nil {
		a.auditReq(r, AuditCatIntegrity, "cold_restore_missing_refused", "failure", "cold_tier", "", map[string]any{"error": trunc(err.Error(), 300), "days": len(in.Days), "all": in.All})
		writeJSONErrorFrom(w, http.StatusConflict, err)
		return
	}
	days := make([]string, 0, len(job.Days))
	for _, d := range job.Days {
		days = append(days, d.Day)
	}
	a.auditReq(r, AuditCatIntegrity, "cold_restore_missing_started", "success", "cold_tier", fmt.Sprint(job.ID), map[string]any{"days": days, "est_bytes": job.EstBytes, "disk_before": job.DiskBefore, "disk_after": job.DiskAfter})
	writeJSON(w, http.StatusAccepted, job)
}

func (a *Assurance) handleColdMissingJob(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, coldReaderRoles...); !ok {
		return
	}
	j, err := a.ColdTier.currentRestoreJob(r.Context())
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	if j == nil {
		writeJSON(w, http.StatusOK, ColdRestoreJob{State: "idle", Days: []restoreDayState{}})
		return
	}
	writeJSON(w, http.StatusOK, j)
}

func (a *Assurance) handleColdMissingCancel(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, auth.RoleAdmin); !ok {
		return
	}
	j, err := a.ColdTier.currentRestoreJob(r.Context())
	if err != nil || j == nil || j.State != "running" {
		writeJSONErrorLoc(w, http.StatusConflict, L("çalışan yükleme işi yok", "there is no running load job"))
		return
	}
	if err := a.ColdTier.CancelRestoreMissing(r.Context(), j.ID); err != nil {
		writeJSONErrorFrom(w, http.StatusConflict, err)
		return
	}
	a.auditReq(r, AuditCatIntegrity, "cold_restore_missing_cancelled", "success", "cold_tier", fmt.Sprint(j.ID), nil)
	writeJSON(w, http.StatusAccepted, map[string]any{"id": j.ID, "cancel_requested": true})
}

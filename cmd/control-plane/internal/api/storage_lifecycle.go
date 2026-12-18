// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/coldtier"
	"github.com/qubesight/control-plane/internal/lifecycle"
	"github.com/qubesight/control-plane/internal/notify"
)

// Data lifecycle (Data and Backup -> Retention): retention period and disk protection. This is the only place that makes the decision (a round every minute);
// the worker only applies the "drop incoming" flag in storage_lifecycle_state. Details: internal/lifecycle.

// LifecycleService is the lifecycle engine.
type LifecycleService struct {
	a   *Assurance
	now func() time.Time
	// disks measures ClickHouse's local disks (replaced in tests).
	disks func(ctx context.Context) ([]lifecycle.Disk, error)
	// coldConfig and coldDroppable: the cold tier setting and whether a month can be dropped from hot (replaced in tests).
	coldConfig    func(ctx context.Context) coldtier.Config
	coldDroppable func(ctx context.Context, cfg coldtier.Config, month string) bool
	// preDrop: the last check right before DROP (sync the replicas + re-test HotDropAllowed); if an error is returned the partition is not dropped. Replaced in tests.
	preDrop func(ctx context.Context, cfg coldtier.Config, month string) (replicaPeers, error)

	cycleMu sync.Mutex // a second round does not start before one finishes (so that Save + the minute loop do not delete at the same time)

	mu        sync.Mutex
	hold      string    // lifecycle.Hold*: hold / drop the incoming (lasts until it falls ReleaseMargin below the threshold)
	lastFreed time.Time // the last disk protection delete (also read from the persistent record: a restart does not reset the wait time)
	status    LifecycleStatus
}

// FreeCooldown: the shortest time between disk protection deletes. Since the decisions also count parts that were deleted but not yet removed as "to be freed"
// (Pressure.EffectivePercent) the wait is not the only guarantee.
const FreeCooldown = 10 * time.Minute

// LifecycleStatus is the summary of the last round (the UI and the alarm read it).
type LifecycleStatus struct {
	CheckedAt        time.Time `json:"checked_at"`
	TotalBytes       uint64    `json:"total_bytes"`
	FreeBytes        uint64    `json:"free_bytes"`
	PendingBytes     uint64    `json:"pending_bytes"` // deleted, will be freed within a few minutes
	UsedPercent      float64   `json:"used_percent"`
	EffectivePercent float64   `json:"effective_percent"`
	Disks            []string  `json:"disks"` // en dolu dosya sistemindeki ClickHouse diskleri
	Hold             string    `json:"hold"`  // "" | pause (lossless hold) | drop
	Reason           string    `json:"reason"`
	Error            string    `json:"error,omitempty"`
	ManagedBytes     uint64    `json:"managed_bytes"`
	OldestMonth      string    `json:"oldest_month"`
	// ReasonEN / ErrorEN: their English (only in the response; storage_lifecycle_i18n.go).
	ReasonEN string `json:"reason_en,omitempty"`
	ErrorEN  string `json:"error_en,omitempty"`
}

// NewLifecycleService creates the engine.
func NewLifecycleService(a *Assurance) *LifecycleService {
	s := &LifecycleService{a: a, now: time.Now}
	s.disks = func(ctx context.Context) ([]lifecycle.Disk, error) { return lifecycle.LoadDisks(ctx, s.a.GM.Repo.Conn) }
	s.coldConfig = func(ctx context.Context) coldtier.Config {
		if s.a.ColdTier == nil {
			return coldtier.Defaults()
		}
		c, _, _ := s.a.ColdTier.Config(ctx)
		return c
	}
	s.coldDroppable = func(ctx context.Context, cfg coldtier.Config, month string) bool {
		ok, _ := s.a.ColdTier.HotDropAllowed(ctx, cfg, month)
		return ok
	}
	s.preDrop = func(ctx context.Context, cfg coldtier.Config, month string) (replicaPeers, error) {
		return s.a.ColdTier.preDropCheckPeers(ctx, cfg, month)
	}
	return s
}

// Config returns the saved setting; the default if absent or invalid (a hand-corrupted record).
func (s *LifecycleService) Config(ctx context.Context) lifecycle.Config {
	c := lifecycle.Default()
	if db := s.a.pg(); db != nil {
		var raw string
		if err := db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, lifecycle.SettingKey).Scan(&raw); err == nil {
			var stored lifecycle.Config
			if json.Unmarshal([]byte(raw), &stored) == nil && stored.Validate() == nil {
				c = stored
			} else {
				log.Printf("[lifecycle] the stored setting is invalid, using the default")
			}
		}
	}
	return c
}

// SaveConfig validates and saves the setting.
func (s *LifecycleService) SaveConfig(ctx context.Context, c lifecycle.Config) error {
	if err := c.Validate(); err != nil {
		return err
	}
	db := s.a.pg()
	if db == nil {
		return errNoDB
	}
	b, _ := json.Marshal(c)
	_, err := db.ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, lifecycle.SettingKey, string(b))
	return err
}

// Status returns the summary of the last round.
func (s *LifecycleService) Status() LifecycleStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status
}

func (s *LifecycleService) ready() bool {
	return s.a.GM != nil && s.a.GM.Repo != nil && s.a.GM.Repo.Conn != nil
}

// Start runs a round every minute.
func (s *LifecycleService) Start(ctx context.Context) {
	if !s.ready() {
		return
	}
	go func() {
		if err := lifecycle.EnsureTables(ctx, s.a.GM.Repo.Conn); err != nil {
			log.Printf("[lifecycle] could not prepare the tables: %v", err)
		}
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			if _, err := s.Cycle(ctx); err != nil && ctx.Err() == nil {
				log.Printf("[lifecycle] tur: %v", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
}

// CycleResult is what was done in a round.
type CycleResult struct {
	Status  LifecycleStatus       `json:"status"`
	Deleted []lifecycle.Partition `json:"deleted"`
	// Skipped: the round did not run on this replica (another replica holds the lock).
	Skipped string `json:"skipped,omitempty"`
}

func (s *LifecycleService) lastDiskGuardDeletion(ctx context.Context) time.Time {
	var at time.Time
	_ = s.a.GM.Repo.Conn.QueryRow(ctx, `SELECT max(at) FROM storage_lifecycle_log WHERE reason = 'disk_guard'`).Scan(&at)
	return at.UTC()
}

// Cycle: measures the disk, deletes the partitions whose time has expired, applies disk protection and writes the state the worker reads. Rounds run in sequence.
func (s *LifecycleService) Cycle(ctx context.Context) (CycleResult, error) {
	if !s.ready() {
		return CycleResult{}, errors.New("ClickHouse yok")
	}
	s.cycleMu.Lock()
	defer s.cycleMu.Unlock()
	// While a restore is filling the disk, disk protection deletes no month and makes no decision to hold events (ingest is already waiting).
	if restoreHold(ctx, s.a.pg(), "disk guard") {
		return CycleResult{Skipped: "restore"}, nil
	}
	// A single round across replicas (blue/green patch, cluster): if disk protection runs on two replicas at the same time it may delete an extra month.
	unlock, ok, err := clusterTryLock(ctx, s.a.pg(), lockLifecycle)
	if err != nil {
		return CycleResult{}, err
	}
	if !ok {
		return CycleResult{Skipped: "başka bir control-plane kopyası bu turu yürütüyor"}, nil
	}
	defer unlock()

	conn := s.a.GM.Repo.Conn
	cfg := s.Config(ctx)
	g := cfg.DiskGuard
	now := s.now().UTC()
	var res CycleResult

	s.mu.Lock()
	hold, lastFreed := s.hold, s.lastFreed
	s.mu.Unlock()
	if t := s.lastDiskGuardDeletion(ctx); t.After(lastFreed) {
		lastFreed = t
	}

	st := LifecycleStatus{CheckedAt: now}
	disks, err := s.disks(ctx)
	var pressures []lifecycle.Pressure
	if err == nil {
		pressures, err = lifecycle.Pressures(disks)
	}
	if err != nil {
		// On a disk that cannot be measured no delete decision is made; the previous write decision is kept and renewed (with a visible error).
		st.Error, st.Hold, st.Reason = fmt.Sprintf("disk ölçülemedi: %v", err), hold, "disk ölçülemediği için önceki karar korunuyor"
		s.finish(ctx, st, hold, lastFreed, g)
		res.Status = st
		return res, errors.New(st.Error)
	}
	worst := pressures[0]
	st.TotalBytes, st.FreeBytes, st.PendingBytes = worst.Total, worst.Total-worst.Used, worst.Pending
	st.UsedPercent, st.EffectivePercent, st.Disks = worst.UsedPercent, worst.EffectivePercent, worst.Disks

	loc := lifecycle.ServerLocation(ctx, conn)
	parts, partErr := lifecycle.LoadPartitions(ctx, conn, loc)
	if partErr != nil {
		st.Error = fmt.Sprintf("bölümler okunamadı: %v", partErr)
	}

	// If the cold tier is on, the activity table is kept for the "hot days" and a month is dropped only after being transferred to the locked store and verified
	// (retention and disk protection in that table follow this rule; nothing is ever deleted without being transferred). Other tables follow the old rule.
	cold := s.coldConfig(ctx).Normalize()
	coldOn := cold.Enabled()
	coldOK := map[string]bool{}
	activityDroppable := func(p lifecycle.Partition) bool {
		if p.Table != coldActivityTbl || !coldOn {
			return true
		}
		ok, seen := coldOK[p.ID]
		if !seen {
			ok = s.coldDroppable(ctx, cold, p.ID)
			coldOK[p.ID] = ok
		}
		return ok
	}

	// 1) Retention period (if the partitions could be read)
	gone := map[string]bool{}
	if partErr == nil {
		var expired []lifecycle.Partition
		for _, p := range lifecycle.ExpiredPartitions(parts, cfg.RetentionDays, now) {
			if !(coldOn && p.Table == coldActivityTbl) {
				expired = append(expired, p)
			}
		}
		if coldOn && cold.HotMode != coldtier.HotModeDisk {
			for _, p := range lifecycle.ExpiredPartitions(parts, cold.HotDays, now) {
				if p.Table == coldActivityTbl && activityDroppable(p) {
					expired = append(expired, p)
				}
			}
		}
		for _, p := range expired {
			reason, detail := "retention", fmt.Sprintf("saklama süresi %d gün", cfg.RetentionDays)
			if coldOn && p.Table == coldActivityTbl {
				reason, detail = "hot_tier", fmt.Sprintf("sıcak katman %d gün; ay kilitli depoya aktarıldı ve doğrulandı (%s)", cold.HotDays, cold.Endpoint)
			}
			if err := s.drop(ctx, p, reason, worst.UsedPercent, detail); err != nil {
				log.Printf("[lifecycle] could not delete %s/%s: %v", p.Table, p.ID, err)
				continue
			}
			res.Deleted = append(res.Deleted, p)
			gone[p.Table+"/"+p.ID] = true
		}
	}
	var remaining []lifecycle.Partition
	for _, p := range parts {
		if gone[p.Table+"/"+p.ID] {
			continue
		}
		remaining = append(remaining, p)
		st.ManagedBytes += p.Bytes
		if st.OldestMonth == "" || p.ID < st.OldestMonth {
			st.OldestMonth = p.ID
		}
	}

	// 1b) Disk limit of hot data when the cold tier is on: HotDiskPercent in disk mode, the disk protection threshold in day mode. When the limit is exceeded the oldest activity months
	// transferred to the locked store and verified are dropped from hot (the data stays in cold, no loss). If there is no month left to drop the disk protection
	// setting below is applied.
	if coldOn && partErr == nil && (g.Enabled || cold.HotMode == coldtier.HotModeDisk) {
		limit := float64(g.ThresholdPercent)
		if cold.HotMode == coldtier.HotModeDisk {
			limit = float64(cold.HotDiskPercent)
		}
		if worst.EffectivePercent >= limit && len(res.Deleted) == 0 && now.Sub(lastFreed) >= FreeCooldown {
			onDisk := map[string]bool{}
			for _, d := range worst.Disks {
				onDisk[d] = true
			}
			freeable := func(p lifecycle.Partition) uint64 {
				var n uint64
				for d, b := range p.DiskBytes {
					if onDisk[d] {
						n += b
					}
				}
				return n
			}
			target := uint64((limit - lifecycle.ReleaseMargin - 1) / 100 * float64(worst.Total))
			need := uint64(0)
			if used := worst.Used - worst.Pending; used > target {
				need = used - target
			}
			var candidates []lifecycle.Partition
			for _, p := range remaining {
				if p.Table == coldActivityTbl && activityDroppable(p) {
					candidates = append(candidates, p)
				}
			}
			if sel, _ := lifecycle.OldestToFree(candidates, need, now, freeable); len(sel) > 0 {
				lastFreed = now
				kept := remaining[:0:0]
				dropped := map[string]bool{}
				for _, p := range sel {
					detail := fmt.Sprintf("sıcak veri disk sınırı %%%.0f (disk %%%.1f); ay kilitli depoya aktarıldı ve doğrulandı, soğukta kalır (%s)", limit, worst.UsedPercent, cold.Endpoint)
					if err := s.drop(ctx, p, "hot_tier", worst.UsedPercent, detail); err != nil {
						log.Printf("[lifecycle] could not delete %s/%s: %v", p.Table, p.ID, err)
						continue
					}
					res.Deleted = append(res.Deleted, p)
					dropped[p.Table+"/"+p.ID] = true
				}
				for _, p := range remaining {
					if !dropped[p.Table+"/"+p.ID] {
						kept = append(kept, p)
					}
				}
				remaining = kept
			}
		}
	}

	// 2) Disk protection. The decision is made with the fullness (eff) with deleted-but-not-yet-removed parts subtracted. Live events are lost only if the customer
	// chose "drop incoming"; in every other case (including while waiting for space to free when deleting the oldest) events are held at the source.
	thr := float64(g.ThresholdPercent)
	release := thr - lifecycle.ReleaseMargin
	eff := worst.EffectivePercent
	reason := ""
	pause := func(r string) { hold, reason = lifecycle.HoldPause, r }
	switch {
	case !g.Enabled:
		hold = lifecycle.HoldNone
	case eff >= thr && g.Action == lifecycle.ActionDropNew:
		hold, reason = lifecycle.HoldDrop, fmt.Sprintf("disk %%%.1f dolu (eşik %%%d): gelen olaylar yazılmıyor ve kaydedilmiyor (yalnızca sayılıyor)", worst.UsedPercent, g.ThresholdPercent)
	case eff >= thr && g.Action == lifecycle.ActionPauseNew:
		pause(fmt.Sprintf("disk %%%.1f dolu (eşik %%%d): gelen olaylar kaynakta bekletiliyor (kayıp yok); yer açılınca yazılır", worst.UsedPercent, g.ThresholdPercent))
	case eff >= thr: // en eskiyi sil
		switch {
		case partErr != nil:
			pause("disk dolu ve veri bölümleri okunamadı: gelen olaylar kaynakta bekletiliyor")
		case len(res.Deleted) > 0 || now.Sub(lastFreed) < FreeCooldown:
			// In this round retention deleted, or a delete was done recently: before deleting again it waits for the space to free; if at that time the disk
			// is still above the threshold the incoming are held at the source.
			pause("silinen verinin alanı bekleniyor: gelen olaylar kaynakta bekletiliyor")
		default:
			onDisk := map[string]bool{}
			for _, d := range worst.Disks {
				onDisk[d] = true
			}
			freeable := func(p lifecycle.Partition) uint64 {
				var n uint64
				for d, b := range p.DiskBytes {
					if onDisk[d] {
						n += b
					}
				}
				return n
			}
			target := uint64((release - 1) / 100 * float64(worst.Total)) // one point below the release level: so that we leave the hysteresis
			need := uint64(0)
			if used := worst.Used - worst.Pending; used > target {
				need = used - target
			}
			candidates := remaining
			if coldOn {
				// Even if the disk is full, activity data not transferred to the locked store is not deleted: those months are removed from the candidates.
				candidates = nil
				for _, p := range remaining {
					if activityDroppable(p) {
						candidates = append(candidates, p)
					}
				}
			}
			sel, freed := lifecycle.OldestToFree(candidates, need, now, freeable)
			if len(sel) == 0 {
				pause(fmt.Sprintf("disk %%%.1f dolu ve dolu diskte silinebilecek eski ay kalmadı: gelen olaylar kaynakta bekletiliyor", worst.UsedPercent))
				break
			}
			lastFreed = now // BEFORE deleting: a failed delete also starts the wait time
			ok := 0
			for _, p := range sel {
				if err := s.drop(ctx, p, "disk_guard", worst.UsedPercent, fmt.Sprintf("disk %%%.1f dolu (eşik %%%d)", worst.UsedPercent, g.ThresholdPercent)); err != nil {
					log.Printf("[lifecycle] could not delete %s/%s: %v", p.Table, p.ID, err)
					continue
				}
				ok++
				res.Deleted = append(res.Deleted, p)
			}
			// The files of the deleted partitions are removed within a few minutes; until then the disk is above the threshold: events are held (lossless).
			pause(fmt.Sprintf("disk %%%.1f dolu: en eski %d bölüm silindi (%.1f GB); alan boşalana kadar gelen olaylar kaynakta bekletiliyor", worst.UsedPercent, ok, float64(freed)/1e9))
		}
	case eff < release:
		hold = lifecycle.HoldNone
	default:
		if hold != lifecycle.HoldNone {
			reason = fmt.Sprintf("disk %%%.1f: koruma %%%.0f altına inene kadar sürer", worst.UsedPercent, release)
		}
	}
	st.Hold, st.Reason = hold, reason
	s.finish(ctx, st, hold, lastFreed, g)
	res.Status = s.Status()
	return res, nil
}

// finish writes the state the worker reads, records in the audit trail that the drop started and ended, and stores the summary.
func (s *LifecycleService) finish(ctx context.Context, st LifecycleStatus, hold string, lastFreed time.Time, g lifecycle.DiskGuard) {
	now := st.CheckedAt
	if err := lifecycle.WriteState(ctx, s.a.GM.Repo.Conn, lifecycle.State{Hold: hold, UsedPercent: st.UsedPercent, Reason: st.Reason, UpdatedAt: now, ExpiresAt: now.Add(lifecycle.StateTTL)}); err != nil {
		if st.Error != "" {
			st.Error += "; "
		}
		st.Error += fmt.Sprintf("durum yazılamadı: %v", err)
	}
	s.mu.Lock()
	if hold != s.hold {
		if s.hold != lifecycle.HoldNone {
			s.auditSystem(ctx, "storage_hold_stopped", map[string]any{"hold": s.hold, "used_percent": st.UsedPercent})
		}
		if hold != lifecycle.HoldNone {
			s.auditSystem(ctx, "storage_hold_started", map[string]any{"hold": hold, "used_percent": st.UsedPercent, "threshold_percent": g.ThresholdPercent, "reason": st.Reason})
		}
	}
	s.hold, s.lastFreed, s.status = hold, lastFreed, st
	s.mu.Unlock()
}

func (s *LifecycleService) drop(ctx context.Context, p lifecycle.Partition, reason string, used float64, detail string) error {
	conn := s.a.GM.Repo.Conn
	// When the cold tier is on, right before an activity month is dropped: all replicas are synchronised and "every hot row is in the archive or in the sealed quarantine" is re-tested. Rows that arrive/are rewritten on another
	// node between the decision and the DROP cannot pass this test; if they cannot the month is not dropped (retried in the next round).
	var peers replicaPeers
	var detailEN string
	if p.Table == coldActivityTbl && (reason == "hot_tier" || reason == "disk_guard") && s.a.ColdTier != nil && s.preDrop != nil {
		if cfg := s.coldConfig(ctx); cfg.Enabled() {
			var err error
			if peers, err = s.preDrop(ctx, cfg, p.ID); err != nil {
				return wrapL("düşürmeden önceki son denetim geçmedi, bölüm düşürülmedi: ", "the final check before the drop did not pass, the partition was not dropped: ", err)
			}
		}
	}
	// N2: with the peer replica down the drop is not rejected (docs/IMMUTABLE_ARCHIVE.md "Final audit round (N1-N4, 2.0.138)", N2) but the record says this EXPLICITLY.
	if n := peers.Down(); n > 0 {
		tr := fmt.Sprintf("eş replika ulaşılamıyordu (%d/%d etkin): bu düğüm Keeper günlüğünü eşitledi ve düşürdü; eş döndüğünde aynı aralığı kendisi düşürür", peers.Active, peers.Total)
		en := fmt.Sprintf("the peer replica was unreachable (%d of %d active): this node synced the Keeper log and dropped; the peer applies the same drop when it returns", peers.Active, peers.Total)
		detail += "; " + tr
		detailEN = en
	}
	if p.Table == coldActivityTbl && s.a.ColdTier != nil {
		s.a.ColdTier.InvalidateTableProofsMonth(ctx, p.ID) // BEFORE the drop: the proof is invalidated + the generation increases, table mode closes immediately
	}
	if err := lifecycle.DropPartition(ctx, conn, p); err != nil {
		return err
	}
	InvalidateReportExecCache() // so that the rows of the deleted month do not remain in the cached report counts and results
	if p.Table == coldActivityTbl && s.a.ColdTier != nil {
		s.a.ColdTier.InvalidateTableProofsMonth(ctx, p.ID) // the days of the deleted month can no longer be read from the table (for any reason: retention, disk protection, manual)
	}
	if p.Table == coldActivityTbl && (reason == "hot_tier" || reason == "disk_guard") && s.a.ColdTier != nil {
		// When the cold tier is on, an activity month is dropped only after being transferred to the locked store and merged: anything older than that month is now read from cold.
		if cfg := s.coldConfig(ctx); cfg.Enabled() {
			s.a.ColdTier.NoteHotDrop(ctx, p.ID)
		}
	}
	if err := lifecycle.WriteLog(ctx, conn, lifecycle.LogEntry{At: s.now().UTC(), Action: "delete", Reason: reason, Table: p.Table, PartitionID: p.ID, Rows: p.Rows, Bytes: p.Bytes, UsedPercent: used, Detail: detail}); err != nil {
		log.Printf("[lifecycle] could not write the record: %v", err)
	}
	s.auditSystem(ctx, "storage_partition_deleted", map[string]any{"reason": reason, "table": p.Table, "partition": p.ID, "rows": p.Rows, "bytes": p.Bytes, "used_percent": used, "detail": detail, "peer_unreachable": peers.Down() > 0, "detail_en": detailEN, "replicas_total": peers.Total, "replicas_active": peers.Active})
	log.Printf("[lifecycle] deleted (%s): %s %s, %d rows, %d bytes", reason, p.Table, p.ID, p.Rows, p.Bytes)
	return nil
}

func (s *LifecycleService) auditSystem(ctx context.Context, action string, details map[string]any) {
	if s.a.Audit == nil {
		return
	}
	sev := "warning"
	if action == "storage_hold_started" {
		sev = "critical"
	}
	s.a.Audit.RecordBestEffort(ctx, AuditEvent{Category: AuditCatSystem, Action: action, Outcome: "success", Severity: sev, Actor: "system",
		AuthMethod: "system", TargetType: "storage_lifecycle", TargetID: lifecycle.SettingKey, Details: details})
}

// DroppedSummary is the count per DB user of the events dropped in the last N hours.
type DroppedSummary struct {
	DBUser string    `json:"db_user"`
	Source string    `json:"source"`
	Events uint64    `json:"events"`
	First  time.Time `json:"first"`
	Last   time.Time `json:"last"`
}

func (s *LifecycleService) dropped(ctx context.Context, hours int) ([]DroppedSummary, uint64, error) {
	rows, err := s.a.GM.Repo.Conn.Query(ctx, `SELECT db_user, source, sum(events), min(minute), max(minute) FROM storage_dropped_events
		WHERE minute >= now() - toIntervalHour(?) GROUP BY db_user, source ORDER BY sum(events) DESC LIMIT 200`, hours)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []DroppedSummary
	var total uint64
	for rows.Next() {
		var d DroppedSummary
		if err := rows.Scan(&d.DBUser, &d.Source, &d.Events, &d.First, &d.Last); err != nil {
			return nil, 0, err
		}
		total += d.Events
		out = append(out, d)
	}
	return out, total, rows.Err()
}

func (s *LifecycleService) history(ctx context.Context, limit int) ([]lifecycle.LogEntry, error) {
	rows, err := s.a.GM.Repo.Conn.Query(ctx, `SELECT at, action, reason, table_name, partition_id, rows, bytes, used_percent, detail FROM storage_lifecycle_log ORDER BY at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []lifecycle.LogEntry
	for rows.Next() {
		var e lifecycle.LogEntry
		var used float32
		if err := rows.Scan(&e.At, &e.Action, &e.Reason, &e.Table, &e.PartitionID, &e.Rows, &e.Bytes, &used, &e.Detail); err != nil {
			return nil, err
		}
		e.UsedPercent = float64(used)
		out = append(out, e)
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------- HTTP (administrator only)

// RegisterLifecycleRoutes sets up the /api/v1/admin/storage-lifecycle endpoints.
func (a *Assurance) RegisterLifecycleRoutes(mux *http.ServeMux) {
	if a.Lifecycle == nil {
		a.Lifecycle = NewLifecycleService(a)
	}
	s := a.Lifecycle
	admin := func(h http.HandlerFunc) http.Handler { return auth.RequireRole(auth.RoleAdmin)(h) }
	mux.Handle("GET /api/v1/admin/storage-lifecycle", admin(func(w http.ResponseWriter, r *http.Request) {
		out := map[string]any{"config": s.Config(r.Context()), "status": localizeLifecycleStatus(s.Status()), "managed_tables": lifecycle.ManagedTables,
			"release_margin_percent": lifecycle.ReleaseMargin}
		if s.ready() {
			if d, total, err := s.dropped(r.Context(), 24); err == nil {
				out["dropped_24h"], out["dropped_24h_total"] = d, total
			}
			if h, err := s.history(r.Context(), 50); err == nil {
				out["history"] = h
			}
		}
		writeJSON(w, http.StatusOK, out)
	}))
	mux.Handle("PUT /api/v1/admin/storage-lifecycle", admin(func(w http.ResponseWriter, r *http.Request) {
		var c lifecycle.Config
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&c); err != nil {
			writeErrorLoc(w, http.StatusBadRequest, Loc{TR: "geçersiz istek: " + err.Error(), EN: "invalid request: " + err.Error()})
			return
		}
		before := s.Config(r.Context())
		if err := s.SaveConfig(r.Context(), c); err != nil {
			a.auditReq(r, AuditCatSystem, "storage_lifecycle_update", "failure", "storage_lifecycle", lifecycle.SettingKey, map[string]any{"error": err.Error()})
			writeErrorLoc(w, http.StatusBadRequest, locOfErr(err))
			return
		}
		a.auditReq(r, AuditCatSystem, "storage_lifecycle_update", "success", "storage_lifecycle", lifecycle.SettingKey, map[string]any{"before": before, "after": c, "operator": operatorOf(r)})
		// the new setting is applied immediately; a context independent of the request so that the delete is not left half done even if the client disconnects
		cctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		res, err := s.Cycle(cctx)
		cancel()
		out := map[string]any{"config": c, "status": localizeLifecycleStatus(res.Status), "deleted": res.Deleted}
		if err != nil {
			out["cycle_error"] = err.Error()
		}
		writeJSON(w, http.StatusOK, out)
	}))
}

// ---------------------------------------------------------------- alarm

// lifecycleTablesReady: once per connection so that the alarm evaluation does not run DDL every round.
var lifecycleTablesReady sync.Map

// evalHealthStorageLifecycle: produces an alarm if disk protection is holding or dropping incoming events (critical) or if the oldest data was deleted in the last 24 hours.
func evalHealthStorageLifecycle(ctx context.Context, e *AlertEngine, ec evalContext) (evalResult, error) {
	if e.gm == nil || e.gm.Repo == nil || e.gm.Repo.Conn == nil {
		return stateful(nil), nil
	}
	conn := e.gm.Repo.Conn
	if _, done := lifecycleTablesReady.Load(conn); !done {
		if err := lifecycle.EnsureTables(ctx, conn); err != nil {
			return evalResult{}, err
		}
		lifecycleTablesReady.Store(conn, true)
	}
	var ms []Match
	now := ec.Now // the alarm engine's clock (fixed in the test; the evaluation and the state's age are by the same clock)
	if now.IsZero() {
		now = time.Now()
	}
	st, err := lifecycle.ReadState(ctx, conn, now)
	if err != nil {
		return evalResult{}, err
	}
	switch st.Hold {
	case lifecycle.HoldPause:
		ms = append(ms, Match{Fingerprint: "lifecycle|hold", Title: fmt.Sprintf("Disk dolu: gelen olaylar bekletiliyor (%%%.0f)", st.UsedPercent),
			Summary:   fmt.Sprintf("%s. Olaylar kaybolmadı, Kafka/Redpanda tamponunda bekliyor ve yer açılınca sırayla yazılacak; ama bu sürede ekranlara ve gerçek zamanlı DB_ALERT kurallarına ulaşmazlar. Tampon süresi (varsayılan 7 gün) ve Redpanda'nın diski dolmadan yer açın: diski büyütün, saklama süresi belirleyin ya da disk dolunca en eskiyi silmeyi seçin (Veri ve Yedekleme → Saklama).", st.Reason),
			TitleEN:   fmt.Sprintf("Disk full: incoming events on hold (%.0f%%)", st.UsedPercent),
			SummaryEN: fmt.Sprintf("%s. No events are lost: they wait in the Kafka/Redpanda buffer and will be written in order once space is freed, but until then they do not reach the screens or the real-time DB_ALERT rules. Free up space before the buffer period (default 7 days) runs out and before Redpanda's disk fills up: grow the disk, set a retention period, or choose to delete the oldest data when the disk is full (Data and Backup → Retention).", orTR(lifecycleTextEN(st.Reason), st.Reason)),
			Count:     1, Evidence: map[string]any{"hold": st.Hold, "used_percent": st.UsedPercent, "reason": st.Reason},
			Fields: []notify.Field{{Name: "Doluluk", Value: fmt.Sprintf("%%%.1f", st.UsedPercent), ValueEN: fmt.Sprintf("%.1f%%", st.UsedPercent)}, {Name: "Durum", Value: "olaylar bekletiliyor (kayıpsız)", ValueEN: "events on hold (lossless)"}}})
	case lifecycle.HoldDrop:
		var dropped, users uint64
		if err := conn.QueryRow(ctx, `SELECT sum(events), uniqExact(db_user) FROM storage_dropped_events WHERE minute >= ?`, now.Add(-time.Hour).UTC()).Scan(&dropped, &users); err != nil {
			return evalResult{}, err
		}
		ms = append(ms, Match{Fingerprint: "lifecycle|hold", Title: fmt.Sprintf("Disk dolu: gelen olaylar düşürülüyor (%%%.0f)", st.UsedPercent),
			Summary:   fmt.Sprintf("%s. Son bir saatte %s olay yazılmadı ve kayboldu (%s DB kullanıcısı; ayrıntı: Veri ve Yedekleme → Saklama); gerçek zamanlı DB_ALERT kuralları da bu olayları görmez.", st.Reason, nTR(int64(dropped)), nTR(int64(users))),
			TitleEN:   fmt.Sprintf("Disk full: incoming events are being dropped (%.0f%%)", st.UsedPercent),
			SummaryEN: fmt.Sprintf("%s. In the last hour %s not written and %s lost (%s; details: Data and Backup → Retention); the real-time DB_ALERT rules do not see these events either.", orTR(lifecycleTextEN(st.Reason), st.Reason), enCount(dropped, "event was", "events were"), pluralWord(dropped, "is", "are"), enCount(users, "DB user", "DB users")),
			Count:     1, Evidence: map[string]any{"hold": st.Hold, "used_percent": st.UsedPercent, "dropped_last_hour": dropped, "db_users": users, "reason": st.Reason},
			Fields: []notify.Field{{Name: "Doluluk", Value: fmt.Sprintf("%%%.1f", st.UsedPercent), ValueEN: fmt.Sprintf("%.1f%%", st.UsedPercent)}, {Name: "Düşürülen olay (1 sa)", Value: fmt.Sprint(dropped)}}})
	}
	// The windows are by the alarm engine's clock (the state is also read with this clock); if the database clock were used the two would diverge.
	var parts, rows, bytes uint64
	if err := conn.QueryRow(ctx, `SELECT count(), sum(rows), sum(bytes) FROM storage_lifecycle_log WHERE reason = 'disk_guard' AND at >= ?`, now.Add(-24*time.Hour).UTC()).Scan(&parts, &rows, &bytes); err != nil {
		return evalResult{}, err
	}
	if parts > 0 {
		ms = append(ms, Match{Fingerprint: "lifecycle|disk_guard_deleted", Title: "Disk koruması en eski veriyi sildi",
			Summary:   fmt.Sprintf("Son 24 saatte disk dolduğu için %s aylık bölüm (%s olay, %s GB) silindi. Ayrıntı: Veri ve Yedekleme → Saklama.", nTR(int64(parts)), nTR(int64(rows)), decTR(float64(bytes)/1e9, 1)),
			TitleEN:   "Disk guard deleted the oldest data",
			SummaryEN: fmt.Sprintf("In the last 24 hours %s (%s, %s GB) %s deleted because the disk was full. Details: Data and Backup → Retention.", enCount(parts, "monthly partition", "monthly partitions"), enCount(rows, "event", "events"), decEN(float64(bytes)/1e9, 1), pluralWord(parts, "was", "were")),
			Count:     int64(parts), Evidence: map[string]any{"partitions": parts, "rows": rows, "bytes": bytes},
			Fields: []notify.Field{{Name: "Silinen bölüm", Value: fmt.Sprint(parts)}, {Name: "Silinen olay", Value: fmt.Sprint(rows)}}})
	}
	return stateful(ms), nil
}

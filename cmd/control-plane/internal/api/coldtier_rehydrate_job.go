// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
)

// Cold-to-hot restore job: when the hot data boundary moves to disk mode (or the number of days is increased) old days that had earlier dropped from hot
// are brought back from the locked store into ClickHouse in one go (RehydrateRange). It can take long: it runs in the background, its state is queried.
// Only one job at a time. If it is cut short (the process restarted, an error) it can be restarted: loaded rows are skipped.
//
//	 POST /api/v1/assurance/coldtier/rehydrate  <- {from?, to?} (YYYY-MM-DD; empty: the oldest day in the locked store -> the day before the hot boundary)
//	 GET  /api/v1/assurance/coldtier/rehydrate  -> ColdRehydrateJob

// ColdRehydrateJob is the state of the last restore job.
type ColdRehydrateJob struct {
	State      string          `json:"state"` // idle | running | done | failed
	From       string          `json:"from,omitempty"`
	To         string          `json:"to,omitempty"`
	CurrentDay string          `json:"current_day,omitempty"`
	TotalDays  int             `json:"total_days"`
	Report     RehydrateReport `json:"report"`
	StartedAt  *time.Time      `json:"started_at,omitempty"`
	FinishedAt *time.Time      `json:"finished_at,omitempty"`
	StartedBy  string          `json:"started_by,omitempty"`
	Error      string          `json:"error,omitempty"`
}

var coldRehydrate = struct {
	sync.Mutex
	job ColdRehydrateJob
}{job: ColdRehydrateJob{State: "idle"}}

func coldRehydrateSnapshot() ColdRehydrateJob {
	coldRehydrate.Lock()
	defer coldRehydrate.Unlock()
	return coldRehydrate.job
}

// rehydrateDefaultRange: the oldest day in the locked store -> the day before the hot tier's first month. ok=false if there is no old day that is not in hot.
func (s *ColdTierService) rehydrateDefaultRange(ctx context.Context) (from, to time.Time, ok bool, err error) {
	db := s.db()
	if db == nil {
		return from, to, false, errNoDB
	}
	var oldest sql.NullString
	// The days merged into daily files (cold_days) and the days of blocks not yet merged (cold_blocks.days).
	if err := db.QueryRowContext(ctx, `SELECT min(d) FROM (SELECT day::text AS d FROM cold_days UNION ALL SELECT unnest(days) FROM cold_blocks WHERE rows > 0) x`).Scan(&oldest); err != nil {
		return from, to, false, err
	}
	if !oldest.Valid || oldest.String == "" {
		return from, to, false, nil
	}
	from, err = time.Parse("20060102", strings.TrimSpace(oldest.String))
	if err != nil {
		return from, to, false, err
	}
	floor, err := s.hotFloorMonth(ctx)
	if err != nil {
		return from, to, false, err
	}
	if floor == "" {
		return from, s.now().UTC(), true, nil
	}
	fm, err := time.Parse("200601", floor)
	if err != nil {
		return from, to, false, err
	}
	to = fm.AddDate(0, 0, -1)
	return from, to, !to.Before(from), nil
}

func (a *Assurance) handleColdRehydrateGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, auth.RoleAdmin); !ok {
		return
	}
	writeJSON(w, http.StatusOK, coldRehydrateSnapshot())
}

func (a *Assurance) handleColdRehydrateStart(w http.ResponseWriter, r *http.Request) {
	u, ok := requireRole(w, r, auth.RoleAdmin)
	if !ok {
		return
	}
	var in struct {
		From string `json:"from"`
		To   string `json:"to"`
	}
	if err := decodeJSONOptional(r, &in); err != nil {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("geçersiz istek gövdesi", "invalid request body"))
		return
	}
	ctx := r.Context()
	cfg, _, err := a.ColdTier.Config(ctx)
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	if !cfg.Enabled() {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("kilitli depo devre dışı", "the locked store is disabled"))
		return
	}
	if derr := a.archiveDownErr(ctx); derr != nil {
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, locOfErr(derr))
		return
	}
	from, to, have, err := a.ColdTier.rehydrateDefaultRange(ctx)
	defFrom := from
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	parse := func(s string, def time.Time) (time.Time, bool) {
		if strings.TrimSpace(s) == "" {
			return def, true
		}
		t, err := time.Parse("2006-01-02", strings.TrimSpace(s))
		return t, err == nil
	}
	var okF, okT bool
	if from, okF = parse(in.From, from); !okF {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("from YYYY-MM-DD olmalı", "from must be YYYY-MM-DD"))
		return
	}
	if to, okT = parse(in.To, to); !okT {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("to YYYY-MM-DD olmalı", "to must be YYYY-MM-DD"))
		return
	}
	if !have && in.From == "" && in.To == "" {
		writeJSONErrorLoc(w, http.StatusConflict, L("sıcakta olmayan eski gün yok", "there are no old days outside the hot tier"))
		return
	}
	if to.Before(from) {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("bitiş günü başlangıçtan önce", "the end day is before the start day"))
		return
	}
	// The start cannot be earlier than the oldest day in the locked store (so that hundreds of thousands of loops do not run for empty days).
	if have && from.Before(defFrom) {
		from = defFrom
	}
	if to.Before(from) {
		writeJSONErrorLoc(w, http.StatusConflict, L("bu aralıkta kilitli depoda gün yok", "the locked store has no days in this range"))
		return
	}
	if cur, _ := a.ColdTier.currentRestoreJob(ctx); cur != nil && cur.State == "running" {
		writeJSONErrorLoc(w, http.StatusConflict, L("eksik gün yükleme işi sürüyor", "the missing-days load job is running"))
		return
	}
	coldRehydrate.Lock()
	if coldRehydrate.job.State == "running" {
		job := coldRehydrate.job
		coldRehydrate.Unlock()
		writeJSON(w, http.StatusConflict, job)
		return
	}
	now := time.Now().UTC()
	monthStart := time.Date(from.Year(), from.Month(), 1, 0, 0, 0, 0, time.UTC)
	coldRehydrate.job = ColdRehydrateJob{State: "running", From: monthStart.Format("2006-01-02"), To: to.Format("2006-01-02"), StartedAt: &now, StartedBy: u.Username,
		TotalDays: int(to.Sub(monthStart).Hours()/24) + 1}
	job := coldRehydrate.job
	coldRehydrate.Unlock()
	details := map[string]any{"from": job.From, "to": job.To, "days": job.TotalDays}
	a.auditReq(r, AuditCatIntegrity, "cold_rehydrate_started", "success", "cold_tier", cfg.Bucket, details)

	go func(actor, bucket string) {
		// Independent of the request: the job continues when the request ends. If cut short while the process stops it can be restarted.
		rep, err := a.ColdTier.RehydrateRange(context.Background(), from, to, func(rep RehydrateReport, day string) {
			coldRehydrate.Lock()
			coldRehydrate.job.Report, coldRehydrate.job.CurrentDay = rep, day
			coldRehydrate.Unlock()
		})
		a.invalidateCold()
		fin := time.Now().UTC()
		coldRehydrate.Lock()
		coldRehydrate.job.Report, coldRehydrate.job.FinishedAt, coldRehydrate.job.CurrentDay = rep, &fin, ""
		outcome := "success"
		if err != nil {
			coldRehydrate.job.State, coldRehydrate.job.Error, outcome = "failed", err.Error(), "failure"
		} else {
			coldRehydrate.job.State = "done"
		}
		coldRehydrate.Unlock()
		d := map[string]any{"from": rep.FromDay, "to": rep.ToDay, "days": rep.Days, "empty_days": rep.EmptyDays, "rows": rep.Rows, "files": rep.Files,
			"seconds": int(rep.Seconds), "hot_floor": rep.HotFloor}
		if err != nil {
			d["error"] = trunc(err.Error(), 300)
			log.Printf("[coldtier] the cold-to-hot restore was interrupted (it can be restarted): %v", err)
		} else {
			log.Printf("[coldtier] the cold-to-hot restore finished: %d days, %d rows, %.0f s, hot boundary %s", rep.Days, rep.Rows, rep.Seconds, rep.HotFloor)
		}
		a.auditEnqueue(AuditEvent{Category: AuditCatIntegrity, Action: "cold_rehydrate_finished", Outcome: outcome, Actor: actor, ActorRole: "admin",
			AuthMethod: "session", Severity: "medium", TargetType: "cold_tier", TargetID: bucket, Details: d})
	}(u.Username, cfg.Bucket)
	writeJSON(w, http.StatusAccepted, job)
}

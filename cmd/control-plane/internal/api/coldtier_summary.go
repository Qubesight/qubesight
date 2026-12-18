// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"github.com/lib/pq"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/capabilities"
	"github.com/qubesight/control-plane/internal/coldtier"
	"github.com/qubesight/control-plane/internal/lifecycle"
)

// Archive screen summary (2.0.140): how many days are read from the table, how many from the archive; which days are missing in the table; which months are not suitable for disk protection and why; the number of days that
// exist only in the archive (neither in hot nor in the SFTP remote copy: single-copy risk) and the positioning row.
//
//	 GET /api/v1/assurance/coldtier/summary

type summaryMonth struct {
	Month    string `json:"month"` // YYYYMM
	Eligible bool   `json:"eligible"`
	Why      string `json:"why,omitempty"`
	WhyEN    string `json:"why_en,omitempty"`
	Rows     uint64 `json:"rows"`
}

type singleCopy struct {
	Days       int    `json:"days"`
	Rows       int64  `json:"rows"`
	First      string `json:"first_day,omitempty"`
	Last       string `json:"last_day,omitempty"`
	Offsite    bool   `json:"offsite_configured"`
	OffsiteDay int    `json:"offsite_days"`
	Warn       bool   `json:"warn"`
	Text       string `json:"text,omitempty"`
	TextEN     string `json:"text_en,omitempty"`
}

// unprovenDay: an archive day the table cannot be read for (unproven) and its reason (2.0.140 lab5, B2): the reason is the current text of the recorded evaluation;
// the day is evaluated again when the admin opens the screen and every day (coldtier_tableread.go).
type unprovenDay struct {
	Day        string    `json:"day"` // YYYY-MM-DD
	Reason     string    `json:"reason"`
	ReasonEN   string    `json:"reason_en"`
	VerifiedAt time.Time `json:"verified_at"`
}

type archiveSummary struct {
	DaysTotal              int            `json:"days_total"`
	DaysFromTable          int            `json:"days_from_table"`
	DaysFromArchive        int            `json:"days_from_archive"`
	MissingInTable         []missingDay   `json:"missing_in_table"`          // only days missing/short in the hot window (state missing|partial)
	MissingDays            int            `json:"missing_days"`              // = len(missing_in_table) = missing-days.missing_days (the card, the list and the API give the same count)
	ArchiveOnlyByRetention []missingDay   `json:"archive_only_by_retention"` // below the hot boundary, missing in the table: not counted as missing, no load action
	Months                 []summaryMonth `json:"months"`
	NotEligible            int            `json:"months_not_eligible"`
	SingleCopy             singleCopy     `json:"single_copy"`
	Position               string         `json:"position"`
	PositionEN             string         `json:"position_en"`
	MoveAnchor             string         `json:"move_anchor"` // the id of the move card in the UI (r140-archmove)
	Duplicates             []dupDay       `json:"duplicates"`
	UnprovenDays           []unprovenDay  `json:"unproven_days"`  // unproven days (read from the archive) and their reasons; at most unprovenListMax listed
	UnprovenTotal          int            `json:"unproven_total"` // the TRUE number of unproven days (not capped); the list above shows at most unprovenListMax of them. Archive-only days (below the hot window, table rows gone) are not counted: see archive_only_by_retention
	CheckedAt              time.Time      `json:"checked_at"`
}

const (
	archiveMoveAnchor  = "archive-move-card"
	singleCopyTextTR   = "Arşiv tek kopyadır. Tanığın diski kaybolursa sıcak veride olmayan günler de gider: SFTP'ye uzak kopya önerilir."
	singleCopyTextEN   = "The archive is a single copy. If the witness disk is lost, days no longer in hot data are lost too: an offsite SFTP copy is recommended."
	archivePositionTR  = "Arşiv için ilk tercih şirketinizin kendi S3 deposudur. Ürünün yönettiği arşiv, böyle bir depo olmayan tek sunuculu kurulumlar içindir ve sonradan şirket S3'üne taşınabilir."
	archivePositionEN  = "The first choice for the archive is your company's own S3 store. The product-managed archive is for all-in-one installs without such a store, and it can be moved to company S3 later."
	summaryCacheMonths = 2 * time.Minute
)

var summaryMonthsCache = struct {
	sync.Mutex
	at time.Time
	v  []summaryMonth
}{}

// monthEligibility: for hot months whether disk protection/retention can drop them (HotDropAllowed) and if not why.
func (s *ColdTierService) monthEligibility(ctx context.Context) []summaryMonth {
	summaryMonthsCache.Lock()
	if summaryMonthsCache.v != nil && time.Since(summaryMonthsCache.at) < summaryCacheMonths {
		v := summaryMonthsCache.v
		summaryMonthsCache.Unlock()
		return v
	}
	summaryMonthsCache.Unlock()
	cfg, _, err := s.Config(ctx)
	if err != nil || !cfg.Enabled() || !s.chReady() {
		return nil
	}
	rows, err := s.a.GM.Repo.Conn.Query(ctx, `SELECT partition_id, sum(rows) FROM system.parts WHERE active AND database = currentDatabase() AND table = ? GROUP BY partition_id ORDER BY partition_id`, coldActivityTbl)
	if err != nil {
		return nil
	}
	var out []summaryMonth
	for rows.Next() {
		var m summaryMonth
		if rows.Scan(&m.Month, &m.Rows) == nil {
			out = append(out, m)
		}
	}
	rows.Close()
	loc := lifecycle.ServerLocation(ctx, s.a.GM.Repo.Conn)
	now := s.now()
	for i := range out {
		mt, ok := lifecycle.MonthOf(out[i].Month, loc)
		if ok && !mt.AddDate(0, 1, 0).Add(lifecycle.CurrentMonthMargin).Before(now) {
			out[i].Why, out[i].WhyEN = "İçinde bulunulan ay: disk koruması bu ayı hiç düşürmez.", "The current month: the disk guard never drops it."
			continue
		}
		okDrop, why := s.HotDropAllowed(ctx, cfg, out[i].Month)
		out[i].Eligible = okDrop
		if !okDrop {
			out[i].Why, out[i].WhyEN = why, coldTextEN(why)
		}
	}
	summaryMonthsCache.Lock()
	summaryMonthsCache.at, summaryMonthsCache.v = time.Now(), out
	summaryMonthsCache.Unlock()
	return out
}

// ArchiveSummary: the data of the summary screen.
func (a *Assurance) ArchiveSummary(ctx context.Context) (*archiveSummary, error) {
	s := a.ColdTier
	plan, err := s.MissingDays(ctx, false)
	if err != nil {
		return nil, err
	}
	sum := &archiveSummary{CheckedAt: time.Now().UTC(), MissingInTable: []missingDay{}, ArchiveOnlyByRetention: []missingDay{}, Position: archivePositionTR, PositionEN: archivePositionEN, MoveAnchor: archiveMoveAnchor}
	// "Missing" are only the days missing/short in the hot window; days below the hot boundary are listed separately as "only in the archive by retention" and do not count as missing.
	for _, d := range plan.Days {
		if d.State == "archive_only" {
			sum.ArchiveOnlyByRetention = append(sum.ArchiveOnlyByRetention, d)
		} else {
			sum.MissingInTable = append(sum.MissingInTable, d)
		}
	}
	sum.MissingDays = plan.MissingN
	// Read from the table = proven days (this node's proof is valid and its signature is current); the rest from the archive.
	days := make([]string, 0, len(plan.archiveRows))
	for d := range plan.archiveRows {
		days = append(days, d)
	}
	sort.Strings(days)
	sum.DaysTotal = len(days)
	if len(days) > 0 {
		node := s.tableStateNow(ctx, false).node
		if m, err := s.loadProofs(ctx, node, days); err == nil {
			sigs, _ := daySignatures(ctx, s.db(), days)
			for _, d := range days {
				if p, ok := m[d]; ok && p.proven && p.ver == tableProofVersion && p.sig == sigs[d] {
					sum.DaysFromTable++
				}
			}
		}
	}
	sum.DaysFromArchive = sum.DaysTotal - sum.DaysFromTable
	archiveOnly := make(map[string]bool, len(sum.ArchiveOnlyByRetention))
	for _, d := range sum.ArchiveOnlyByRetention {
		archiveOnly[strings.ReplaceAll(d.Day, "-", "")] = true
	}
	sum.UnprovenDays, sum.UnprovenTotal = s.unprovenDays(ctx, days, archiveOnly)
	sum.Months = s.monthEligibility(ctx)
	for _, m := range sum.Months {
		if !m.Eligible {
			sum.NotEligible++
		}
	}
	sum.Duplicates = []dupDay{}
	if d, err := s.dupDaysAll(ctx); err == nil {
		for _, v := range d {
			sum.Duplicates = append(sum.Duplicates, v)
		}
		sort.Slice(sum.Duplicates, func(i, j int) bool { return sum.Duplicates[i].Day < sum.Duplicates[j].Day })
	}
	// Single copy: days that are not complete in the table and are not in the SFTP remote copy either.
	sc := singleCopy{}
	copied := map[string]bool{}
	if a.Backup != nil {
		if cfg := a.Backup.Config(ctx); cfg.Method == BackupMethodSFTP {
			sc.Offsite = true
			if rows, err := s.db().QueryContext(ctx, `SELECT DISTINCT trim(day) FROM backup_log_copies WHERE dest = $1 AND deleted_at IS NULL`, offsiteDestID(cfg)); err == nil {
				for rows.Next() {
					var d string
					if rows.Scan(&d) == nil {
						copied[d] = true
					}
				}
				rows.Close()
			}
			sc.OffsiteDay = len(copied)
		}
	}
	for _, d := range days {
		if plan.completeDays[d] || copied[d] {
			continue
		}
		sc.Days++
		sc.Rows += plan.archiveRows[d]
		if sc.First == "" {
			sc.First = d
		}
		sc.Last = d
	}
	// The warning is only for the product-managed archive (the local MinIO or the witness node); the replication assurance of the company's own S3 is the company's.
	managed := false
	if cfg, _, err := s.Config(ctx); err == nil {
		managed = cfg.Mode == coldtier.ModeLocal || cfg.Placement == "witness"
	}
	if sc.Days > 0 && !sc.Offsite && managed {
		sc.Warn, sc.Text, sc.TextEN = true, singleCopyTextTR, singleCopyTextEN
	}
	sum.SingleCopy = sc
	return sum, nil
}

func (a *Assurance) handleColdSummary(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, coldReaderRoles...); !ok {
		return
	}
	a.ColdTier.RecheckUnprovenOnOpen() // 2.0.140 lab5 (B2): stale unproven days are evaluated again in the background when the screen is opened
	sum, err := a.ArchiveSummary(r.Context())
	if err != nil {
		writeJSONErrorFrom(w, http.StatusServiceUnavailable, err)
		return
	}
	writeJSON(w, http.StatusOK, sum)
}

func (a *Assurance) registerColdSummaryRoute(mux *http.ServeMux, cap func(capabilities.CapabilityID, http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("GET /api/v1/assurance/coldtier/summary", cap(capabilities.CapAuditLogs, a.handleColdSummary))
}

// unprovenListMax: the most unproven days the summary lists (the true total is in unproven_total).
const unprovenListMax = 100

// unprovenRec: a stored unproven record (day YYYYMMDD).
type unprovenRec struct {
	day       string
	reason    string
	at        time.Time
	tableRows int64
}

// selectUnproven: a day that is archive-only (below the hot window, the table holds no row of it: retention or the disk guard dropped the month) is NOT unproven: it is sealed and verified in the archive
// and reports read it from there. It leaves the list only when its record says "table 0 rows"; a day whose table holds rows that differ from the archive stays listed with its mismatch wording.
// Returns the list (capped at max) and the TRUE count (not capped).
func selectUnproven(recs []unprovenRec, archiveOnly map[string]bool, max int) ([]unprovenDay, int) {
	out := []unprovenDay{}
	total := 0
	for _, r := range recs {
		if archiveOnly[r.day] && isArchiveOnlyRecord(false, r.tableRows) {
			continue
		}
		total++
		if len(out) >= max {
			continue
		}
		u := unprovenDay{Day: r.day, Reason: r.reason, ReasonEN: tableProofReasonEN(r.reason), VerifiedAt: r.at.UTC()}
		if t, err := time.Parse("20060102", r.day); err == nil {
			u.Day = t.Format("2006-01-02")
		}
		out = append(out, u)
	}
	return out, total
}

// unprovenDays: of the given archive days, those unproven on this node and their reasons (a day with no record or a proven day is not listed; archive-only days are not unproven, see selectUnproven).
func (s *ColdTierService) unprovenDays(ctx context.Context, days []string, archiveOnly map[string]bool) ([]unprovenDay, int) {
	if len(days) == 0 || s.db() == nil {
		return []unprovenDay{}, 0
	}
	node := s.tableStateNow(ctx, false).node
	rows, err := s.db().QueryContext(ctx, `SELECT trim(day), reason, verified_at, table_rows FROM cold_day_table_proof WHERE node = $1 AND NOT proven AND day = ANY($2) ORDER BY day`, node, pq.Array(days))
	if err != nil {
		return []unprovenDay{}, 0
	}
	defer rows.Close()
	var recs []unprovenRec
	for rows.Next() {
		var r unprovenRec
		if rows.Scan(&r.day, &r.reason, &r.at, &r.tableRows) == nil {
			recs = append(recs, r)
		}
	}
	return selectUnproven(recs, archiveOnly, unprovenListMax)
}

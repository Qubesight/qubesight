// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"log"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/coldtier"
)

// Cold query: if the report range extends behind the hot tier (the oldest month remaining in ClickHouse) the activity table in the query is replaced by the union
// of "hot rows + Parquet files in the locked store". The split is by event time: rows newer than the cutoff are read only from ClickHouse, older ones only from the locked files (no double counting). Since the files are laid out by event day
// only the days of the range are read.

type coldQueryKey struct{}

// coldQueryState is a request's cold source usage.
type coldQueryState struct {
	sub    string
	hotSub string // only the hot part of the union (see hotOnlyContext)
	// hotOnly: this context reads only the hot part; the cold source does not count as "used".
	hotOnly bool
	// parent: the union the cold-only context was derived from; a cold read is written to it as "used" too (the response says the archive was read).
	parent *coldQueryState
	// tableOnly: the union's cold arm reads no file (proven days are read from the table); the archive does not count as "used".
	tableOnly bool
	mu        sync.Mutex
	used      bool
	armRan    bool // the union's cold arm (table arm / archive arm) was run in this request (a hot-only context does not count)
}

// coldHotSep is the union that separates SourceSQL's hot and cold parts (the hot part comes first and does not contain this separator).
const coldHotSep = "\nUNION ALL\n"

var coldFromRe = regexp.MustCompile(`\bFROM\s+global_db_activity_logs(\s+FINAL)?\b`)

// withColdRange puts a rewriter in the context if the range extends into the cold tier.
func (gm *GuardiumManager) withColdRange(ctx context.Context, fromStr, toStr string) context.Context {
	from, err1 := time.Parse("2006-01-02 15:04:05", strings.TrimSpace(fromStr))
	to, err2 := time.Parse("2006-01-02 15:04:05", strings.TrimSpace(toStr))
	if err1 != nil || err2 != nil {
		return ctx
	}
	acct := &sourceAcct{from: from, to: to}
	ctx = context.WithValue(ctx, srcAcctKey{}, acct) // the response's "source" object (sourceInfo)
	if gm.ColdSource == nil {
		return ctx
	}
	// Table mode (coldtier_tableread.go): report path only; proven archive days are read from the table. The decision is written to dec.
	var dec *tableDecision
	srcCtx := ctx
	{
		dec = &tableDecision{}
		acct.dec = dec
		srcCtx = context.WithValue(ctx, tableModeKey{}, dec)
	}
	sub, ok := gm.ColdSource(srcCtx, from, to)
	if !ok {
		// The range is entirely hot: if there is pruning the table is read only with the days a match may be on (the cold source is not used).
		if hc := hotPruneFrom(ctx); hc != "" {
			// The pruned hot-only source also selects the flag columns explicitly ("SELECT *" does not include MATERIALIZED columns; B1).
			flagHot := ""
			if gm.flagColumns(ctx) {
				flagHot = flagUnionHot()
			}
			return context.WithValue(ctx, coldQueryKey{}, &coldQueryState{sub: "SELECT *" + flagHot + " FROM global_db_activity_logs FINAL WHERE " + hc, hotOnly: true})
		}
		return ctx
	}
	hot, _, _ := strings.Cut(sub, coldHotSep)
	st := &coldQueryState{sub: sub, hotSub: hot}
	acct.root = st
	if dec != nil && len(dec.days) > 0 {
		st.tableOnly = !dec.archiveFiles
	}
	// Daily: the counts come from the SAME computation as the response's "source" object (footer chip) (sourceInfo): the decision scope carries a 1-day margin at both ends of the range and the cutoff day passes in both the hot
	// and the table arm; adding up the raw counts counted the same day twice (lab: chip 94, daily 39 + 57 = 96).
	if dec != nil && (len(dec.days) > 0 || dec.archiveDays > 0) {
		if si := sourceInfo(context.WithValue(ctx, coldQueryKey{}, st), true); si != nil {
			log.Printf("[cold] report source: live %v days (hot tier + days proven from the table; the cut and range boundary days once), %v days from the archive; days proven from the table (decision scope) %d",
				si["live_days"], si["archive_days"], len(dec.days))
		}
	}
	return context.WithValue(ctx, coldQueryKey{}, st)
}

// coldCtxHasFlags: whether the rewriter in the context (if any) explicitly selects the four flag columns. A flag column can be used only in the base table or in a subquery
// that selects them; "SELECT *" does not return MATERIALIZED columns. If there is no rewriter FROM is the base table (true).
func coldCtxHasFlags(ctx context.Context) bool {
	st, _ := ctx.Value(coldQueryKey{}).(*coldQueryState)
	return st == nil || coldSubSelectsFlags(st.sub)
}

// coldSubSelectsFlags: whether every arm of the subquery (hot and cold) selects the flag columns.
func coldSubSelectsFlags(sub string) bool {
	for _, part := range strings.Split(sub, coldHotSep) {
		if !strings.Contains(part, "SELECT *"+flagUnionHot()+" FROM") && !strings.Contains(part, flagUnionCold()) {
			return false
		}
	}
	return true
}

// hotOnlyContext produces a context that reads only the hot part (rows newer than the cutoff) from a context where the cold union has been built. If the first page in
// descending time order fills from the hot part there is no need to read the cold files: all the cold rows are older than the cutoff.
func hotOnlyContext(ctx context.Context) (context.Context, bool) {
	st, _ := ctx.Value(coldQueryKey{}).(*coldQueryState)
	if st == nil || st.hotOnly || st.hotSub == "" {
		return ctx, false
	}
	return context.WithValue(ctx, coldQueryKey{}, &coldQueryState{sub: st.hotSub, hotOnly: true}), true
}

// coldSQL replaces the activity table with the combined source if there is a rewriter in the context.
// coldCandidateTable: the table in the report page's candidate key query (read without FINAL). Candidate selection may include old versions too,
// the page query applies the filter again with FINAL. The source without FINAL is used in the cold/hot context too: the hot part
// is written with "FINAL" and the candidate scan exceeded 50 s when reading 24 M rows with FINAL (2.0.56 lab).
const coldCandidateTable = "global_db_activity_logs_qs_candidates"

func coldSQL(ctx context.Context, q string) string {
	st, _ := ctx.Value(coldQueryKey{}).(*coldQueryState)
	if st != nil && coldFromRe.MatchString(q) {
		q = coldFromRe.ReplaceAllLiteralString(q, "FROM ("+st.sub+") AS global_db_activity_logs")
		st.markUsed()
		st.markArm()
	}
	// The candidate table is replaced last: so that the added subquery does not enter the rewrite above again.
	if strings.Contains(q, coldCandidateTable) {
		src := "global_db_activity_logs"
		if st != nil {
			src = "(" + strings.ReplaceAll(st.sub, "FROM global_db_activity_logs FINAL", "FROM global_db_activity_logs") + ") AS global_db_activity_logs"
			st.markUsed()
			st.markArm()
		}
		q = strings.ReplaceAll(q, coldCandidateTable, src)
	}
	return q
}

// markUsed: the cold source was read (except in a hot-only context); it is also written to the union it was derived from.
func (st *coldQueryState) markUsed() {
	if st.hotOnly || st.tableOnly {
		return
	}
	for x := st; x != nil; x = x.parent {
		x.mu.Lock()
		x.used = true
		x.mu.Unlock()
	}
}

// markArm: the cold arm was run (except in a hot-only context); it is also written to the union it was derived from.
func (st *coldQueryState) markArm() {
	if st.hotOnly {
		return
	}
	for x := st; x != nil; x = x.parent {
		x.mu.Lock()
		x.armRan = true
		x.mu.Unlock()
	}
}

// coldOnlyContext is the counterpart of hotOnlyContext: it reads only the cold part (rows older than the cutoff). If the first page in ascending time order fills from the cold
// part the hot tier is not read: all the hot rows are newer than the cutoff (2.0.52 lab: the oldest event of a client with 18 M rows
// exceeded 60 s with the union).
func coldOnlyContext(ctx context.Context) (context.Context, bool) {
	st, _ := ctx.Value(coldQueryKey{}).(*coldQueryState)
	if st == nil || st.hotOnly || st.hotSub == "" {
		return ctx, false
	}
	_, cold, ok := strings.Cut(st.sub, coldHotSep)
	if !ok || cold == "" {
		return ctx, false
	}
	return context.WithValue(ctx, coldQueryKey{}, &coldQueryState{sub: cold, parent: st, tableOnly: st.tableOnly}), true
}

// coldUsed says whether the request read from the cold source.
func coldUsed(ctx context.Context) bool {
	st, _ := ctx.Value(coldQueryKey{}).(*coldQueryState)
	if st == nil {
		return false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.used
}

// hotCutoff: the moment the hot tier starts (the start of the oldest month remaining in ClickHouse, in the server time zone); now if the hot tier is empty.
func (s *ColdTierService) hotCutoff(ctx context.Context) (time.Time, bool) {
	type res struct {
		t  time.Time
		ok bool
	}
	r := memoDo(ctx, "hotCutoff", func() res {
		t, ok := s.hotCutoffUncached(ctx)
		return res{t, ok}
	})
	return r.t, r.ok
}

func (s *ColdTierService) hotCutoffUncached(ctx context.Context) (time.Time, bool) {
	month, err := s.hotFloorMonthWith(ctx, s.oldestHotMonthCached)
	if err != nil {
		return time.Time{}, false
	}
	if month == "" {
		return s.now(), true // the hot tier is empty: all cold
	}
	tz := s.serverTimezone(ctx)
	loc, lerr := time.LoadLocation(tz)
	if lerr != nil {
		loc = time.UTC
	}
	cutoff, err := time.ParseInLocation("200601", month, loc)
	return cutoff, err == nil
}

// enabledHotCutoff: the moment the hot tier starts (hotCutoff) if the archive is on; ok=false if it is off.
func (s *ColdTierService) enabledHotCutoff(ctx context.Context) (time.Time, bool) {
	if cfg, _, err := s.Config(ctx); err != nil || !cfg.Enabled() || !s.chReady() {
		return time.Time{}, false
	}
	return s.hotCutoff(ctx)
}

// SourceSQL produces the combined source subquery for the event range [from, to]; ok=false if the range is entirely hot. The cold side reads only
// the daily files recorded in PostgreSQL and the block files not yet merged, by their explicit names.
func (s *ColdTierService) SourceSQL(ctx context.Context, from, to time.Time) (string, bool) {
	cfg, _, err := s.Config(ctx)
	if err != nil || !cfg.Enabled() || !s.chReady() {
		return "", false
	}
	cutoff, ok := s.hotCutoff(ctx)
	if ok {
		if d, _ := ctx.Value(tableModeKey{}).(*tableDecision); d != nil {
			d.cutoff = cutoff
		}
	}
	if !ok || !from.Before(cutoff) {
		return "", false
	}
	cols, err := loadColdColumns(ctx, s)
	if err != nil {
		return "", false
	}
	st, err := coldtier.Open(cfg)
	if err != nil {
		return "", false
	}
	coldTo := to
	if coldTo.After(cutoff) {
		coldTo = cutoff
	}
	// Event days are UTC; the days at both ends of the range are read too (time zone margin).
	fromDay, toDay := from.Add(-24*time.Hour).UTC().Format("20060102"), coldTo.Add(24*time.Hour).UTC().Format("20060102")
	allowed := coldDaysFrom(ctx)
	// Table mode: days proven to have the same row set in the table as the archive are read from the table, not from the files (only withColdRange turns it on, when the kill switch is on).
	// The decision comes only from the in-memory watcher snapshot: no ClickHouse query.
	var tblDays map[string]bool
	dec, _ := ctx.Value(tableModeKey{}).(*tableDecision)
	if dec != nil && s.tableReadEnabled(ctx) {
		if t, tok := s.tableDaysFor(fromDay, toDay, allowed); tok && len(t) > 0 {
			tblDays = t
		}
	}
	// Days with duplicate keys (coldtier_dedup.go): read with a separate arm that reads the newest version per key instead of the raw file (the same count as the table's FINAL).
	dupDays := s.dupDaySet(ctx, fromDay, toDay)
	skip := tblDays
	if len(dupDays) > 0 {
		skip = map[string]bool{}
		for d := range tblDays {
			skip[d] = true
		}
		for d := range dupDays {
			skip[d] = true
		}
	}
	files, archDays, blockDays, err := s.coldDayFilesEx(ctx, fromDay, toDay, allowed, skip)
	if err != nil {
		return "", false
	}
	// If an unmerged block file later arrived for a proven day (a late row) that day is read from the archive, not the table (files are always read; so that it is not double counted).
	if len(tblDays) > 0 {
		dropped := false
		for d := range blockDays {
			if tblDays[d] {
				delete(tblDays, d)
				dropped = true
			}
		}
		if dropped {
			if files, archDays, _, err = s.coldDayFilesEx(ctx, fromDay, toDay, allowed, skipWith(tblDays, dupDays)); err != nil {
				return "", false
			}
		}
	}
	// If a duplicate day is read from the table (proven) or has an unmerged block (not yet final) the raw read path is kept; the rest are read deduplicated.
	var dedupFiles [][]string
	if len(dupDays) > 0 {
		var plain []string
		for d := range dupDays {
			if tblDays[d] || (allowed != nil && !allowed[d]) {
				continue
			}
			if blockDays[d] {
				plain = append(plain, d)
				continue
			}
			df, derr := s.coldDailyBatchFiles(ctx, d, d, allowed)
			if derr != nil {
				return "", false
			}
			if len(df) > 0 {
				dedupFiles = append(dedupFiles, df)
				archDays++
			}
		}
		if len(plain) > 0 { // duplicate days that have a block file are read raw (the file is always read; not double counted)
			ex := skipWith(tblDays, dupDays)
			for _, d := range plain {
				delete(ex, d)
			}
			if files, archDays, _, err = s.coldDayFilesEx(ctx, fromDay, toDay, allowed, ex); err != nil {
				return "", false
			}
			archDays += len(dedupFiles)
		}
	}
	// Reachability gate (2.0.140): if archive files are to be read but the store is not visible from this process the archive arm is NOT BUILT: the statement is never sent (ClickHouse 24.3 hung for hours on a dead
	// store, lab jobs 11/12/30), the response returns quickly with live data and an explicit notice (source.archive_unreachable).
	if len(files) > 0 || len(dedupFiles) > 0 {
		if d := s.reachCheck(ctx, cfg, true); !d.Up {
			if dec != nil {
				dec.unreach = s.newArchiveUnreachable(cfg, d, archDays)
			}
			files, dedupFiles = nil, nil
		}
	}
	if dec != nil {
		dec.archiveDays = archDays
		if len(tblDays) > 0 {
			dec.days = tblDays
		}
	}
	cut := cutoff.UTC().Format("2006-01-02 15:04:05")
	// Stored flag columns (report_flag_columns.go) are also in the union: the hot side takes the stored value, the cold side computes the same meaning with the effective value.
	flagHot, flagCold := "", ""
	if s.a.GM.flagColumns(ctx) {
		flagHot, flagCold = flagUnionHot(), flagUnionCold()
	}
	hot := "SELECT *" + flagHot + " FROM global_db_activity_logs FINAL WHERE sql_timestamp >= toDateTime64('" + cut + "', 3, 'UTC')"
	if hc := hotPruneFrom(ctx); hc != "" { // report pruning: only the days of the hot tier where a match may be
		hot += " AND " + hc
	}
	if len(files) == 0 && len(dedupFiles) == 0 && len(tblDays) == 0 {
		return "", false // there is no locked data in the cold part of the range
	}
	if dec != nil {
		dec.archiveFiles = len(files) > 0 || len(dedupFiles) > 0
	}
	casts := make([]string, len(cols))
	for i, c := range cols {
		switch {
		case c.Type == "UUID":
			casts[i] = "toUUID(" + coldQuote(c.Name) + ") AS " + coldQuote(c.Name)
		case coldFileType(c.Type) != c.Type:
			casts[i] = "CAST(" + coldQuote(c.Name) + " AS " + c.Type + ") AS " + coldQuote(c.Name)
		default:
			casts[i] = coldQuote(c.Name)
		}
	}
	parts := []string{hot}
	if len(tblDays) > 0 {
		parts = append(parts, tableSection(flagHot, cut, tblDays))
	}
	var archArms []string
	for _, df := range dedupFiles {
		archArms = append(archArms, "SELECT "+strings.Join(casts, ", ")+flagCold+" FROM "+coldDedupSource(coldUnionSource(st, df, cols))+
			"\nWHERE sql_timestamp < toDateTime64('"+cut+"', 3, 'UTC')")
	}
	if len(files) > 0 {
		archArms = append(archArms, "SELECT "+strings.Join(casts, ", ")+flagCold+" FROM "+coldUnionSource(st, files, cols)+
			"\nWHERE sql_timestamp < toDateTime64('"+cut+"', 3, 'UTC')")
	}
	if n := len(archArms); n > 0 { // a query-level setting is written to the last arm (applies to the whole union)
		archArms[n-1] += archArmSettings(len(dedupFiles) > 0)
		parts = append(parts, archArms...)
	}
	return strings.Join(parts, coldHotSep), true
}

// ---- the response's "source" object ----

type srcAcctKey struct{}

// sourceAcct: the data source accounting of a request (withColdRange builds, sourceInfo reads).
type sourceAcct struct {
	from, to time.Time
	dec      *tableDecision
	root     *coldQueryState // whether the union was built (is there a cold arm); nil if not
}

// sourceInfo: the stable "source" object in report responses (the old cold_source flag stays separately for compatibility):
//
//	live_days       the number of days of the range read from the ClickHouse table: the hot range + (if the cold arm ran) the proven archive days read from the table
//	archive_days    the number of days covered by archive files (proven days read from the table are not counted)
//	archive_read    whether archive files were really read for this response
//	archive_pending the response was given from live data only (the first page was filled with the hot-only context) and the old archive/table days in the range have NOT YET been searched
//	live_from       the oldest day served from the table without a break up to the end of the range (YYYY-MM-DD); "" if not unbroken
//
// count=true: a count response; the count covers the whole range (archive_pending always false, archive_read the file read in scope).
func sourceInfo(ctx context.Context, count bool) map[string]interface{} {
	a, _ := ctx.Value(srcAcctKey{}).(*sourceAcct)
	if a == nil {
		return nil
	}
	dayOf := func(t time.Time) time.Time {
		t = t.UTC()
		return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	}
	from, to := dayOf(a.from), dayOf(a.to)
	hotStart := from
	var tbl map[string]bool
	archDays, filesInScope := 0, false
	if d := a.dec; d != nil {
		if !d.cutoff.IsZero() && d.cutoff.After(a.from) {
			hotStart = dayOf(d.cutoff)
		}
		tbl, archDays, filesInScope = d.days, d.archiveDays, d.archiveFiles
	}
	coldArm := a.root != nil && strings.Contains(a.root.sub, coldHotSep)
	armRan := count
	archRead := filesInScope
	if a.root != nil && !count {
		a.root.mu.Lock()
		armRan, archRead = a.root.armRan, a.root.used
		a.root.mu.Unlock()
	}
	live := map[string]bool{}
	for d := hotStart; !d.After(to); d = d.AddDate(0, 0, 1) {
		live[d.Format("20060102")] = true
	}
	if coldArm && armRan {
		for d := range tbl {
			if t, err := time.Parse("20060102", d); err == nil && !t.Before(from) && !t.After(to) {
				live[d] = true // proven archive days read from the table (the scope carries a 1-day margin at both ends of the range: days outside the range are not counted)
			}
		}
	}
	liveFrom := ""
	if live[to.Format("20060102")] {
		d := to
		for !d.Before(from.AddDate(0, 0, -1)) && live[d.Format("20060102")] {
			liveFrom = d.Format("2006-01-02")
			d = d.AddDate(0, 0, -1)
		}
	}
	out := map[string]interface{}{
		"live_days": len(live), "archive_days": archDays, "archive_read": archRead,
		"archive_pending": coldArm && !armRan, "live_from": liveFrom,
	}
	// The archive store is not visible: the response contains only the live part (partial) and carries the reason; the archive does not count as "read" and is not "pending" either.
	if a.dec != nil && a.dec.unreach != nil {
		out["partial"], out["archive_read"], out["archive_pending"], out["archive_unreachable"] = true, false, false, a.dec.unreach
	}
	return out
}

// withSourceInfo: adds the "source" object to the response map (does not add if there is no accounting in the context).
func withSourceInfo(ctx context.Context, m map[string]interface{}, count bool) map[string]interface{} {
	if si := sourceInfo(ctx, count); si != nil {
		m["source"] = si
	}
	return m
}

// withCountSource: ALWAYS writes "source" to a count response. If there is accounting, from the same decision as the page (sourceInfo); archiveExtra: if the count had an archive contribution through the summary or another path
// archive_read is written correctly. If there is no accounting the source cannot be known: {"partial": true, "archive_read": archiveExtra} (the field is never omitted).
func withCountSource(ctx context.Context, m map[string]interface{}, archiveExtra bool) map[string]interface{} {
	si := sourceInfo(ctx, true)
	if si == nil {
		si = map[string]interface{}{"partial": true, "live_days": 0, "archive_days": 0, "archive_read": archiveExtra, "archive_pending": false, "live_from": ""}
	} else if archiveExtra {
		si["archive_read"] = true
	}
	m["source"] = si
	return m
}

// emptyReportMessage: the sentence of the empty-result card. The phrase "(Qubesight Archive Store)" is written only if archive days are really included in the range
// (the response's "source" block: archive_days > 0 or archive_read); it is not written if only live data was searched (e.g. the last 24 hours) (2.0.140, item 20).
func emptyReportMessage(src map[string]interface{}) (tr, en string) {
	tr = "Seçilen tarih aralığında ve filtre kriterlerinde kayıt bulunamadı."
	en = "No records found for the selected date range and filter criteria."
	archive := false
	if src != nil {
		if n, ok := src["archive_days"].(int); ok && n > 0 {
			archive = true
		}
		if b, ok := src["archive_read"].(bool); ok && b {
			archive = true
		}
		if src["archive_unreachable"] != nil {
			archive = false // the archive could not be read: an empty result does not mean "not in the archive either"; the notice is in the response's source object
		}
	}
	if archive {
		tr = strings.TrimSuffix(tr, ".") + " (Qubesight Arşiv Deposu)."
		en = strings.TrimSuffix(en, ".") + " (Qubesight archive store)."
	}
	return tr, en
}

// skipWith: the union of two day sets (a new set).
func skipWith(a, b map[string]bool) map[string]bool {
	out := map[string]bool{}
	for d := range a {
		out[d] = true
	}
	for d := range b {
		out[d] = true
	}
	return out
}

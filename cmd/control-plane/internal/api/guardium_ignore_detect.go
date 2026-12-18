// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/notify"
	"github.com/qubesight/control-plane/internal/sensitive"
)

// The excessive Guardium activity detector (EE-13): finds the activity buckets that previously did not fill the disk but have started, in the last few hours or in a day, to write excessive
// records to Guardium (hence to the Guardium disk). The data is read from the hourly bucket summary (dash_tuple_hourly) instead of the raw table.
//
// A bucket is counted "excessive" only if all of these hold together:
//   - in the last window its hourly volume exceeds an absolute floor (min_events_per_hour),
//   - it is more than ratio times its average per active hour in the previous days (baseline_days),
//   - it is more than peak_factor times its busiest hour in the previous days (so that an already-fluctuating source is not flagged),
//   - it produces more than min_share_percent of the total records written to Guardium (it is the one that really fills the disk).
// For a bucket never seen before (no baseline), being new suffices instead of the ratio condition.

type ignoreDetectParams struct {
	WindowHours      []int
	BaselineDays     int
	MinEventsPerHour float64
	Ratio            float64
	PeakFactor       float64
	MinSharePercent  float64
	MaxCandidates    int
	IntervalMinutes  int
	DiskWarnPercent  float64
	DiskGrowthPoints float64
}

func defaultIgnoreDetectParams() ignoreDetectParams {
	return ignoreDetectParams{WindowHours: []int{3, 24}, BaselineDays: 7, MinEventsPerHour: 20000, Ratio: 5, PeakFactor: 2, MinSharePercent: 10, MaxCandidates: 10,
		IntervalMinutes: 10, DiskWarnPercent: 85, DiskGrowthPoints: 5}
}

func pFloat(p map[string]any, k string, def float64) float64 {
	switch v := p[k].(type) {
	case float64:
		return v
	case int:
		return float64(v)
	case int64:
		return float64(v)
	case string:
		var f float64
		if _, err := fmt.Sscan(v, &f); err == nil {
			return f
		}
	}
	return def
}

func pInts(p map[string]any, k string, def []int) []int {
	raw, ok := p[k].([]any)
	if !ok {
		if ints, ok2 := p[k].([]int); ok2 && len(ints) > 0 {
			return ints
		}
		return def
	}
	var out []int
	for _, v := range raw {
		switch n := v.(type) {
		case float64:
			out = append(out, int(n))
		case int:
			out = append(out, n)
		}
	}
	if len(out) == 0 {
		return def
	}
	return out
}

func ignoreDetectParamsOf(p map[string]any) ignoreDetectParams {
	d := defaultIgnoreDetectParams()
	d.WindowHours = pInts(p, "window_hours", d.WindowHours)
	d.BaselineDays = pInt(p, "baseline_days", d.BaselineDays)
	d.MinEventsPerHour = pFloat(p, "min_events_per_hour", d.MinEventsPerHour)
	d.Ratio = pFloat(p, "ratio", d.Ratio)
	d.PeakFactor = pFloat(p, "peak_factor", d.PeakFactor)
	d.MinSharePercent = pFloat(p, "min_share_percent", d.MinSharePercent)
	d.MaxCandidates = pInt(p, "max_candidates", d.MaxCandidates)
	d.IntervalMinutes = pInt(p, "interval_minutes", d.IntervalMinutes)
	d.DiskWarnPercent = pFloat(p, "disk_warn_percent", d.DiskWarnPercent)
	d.DiskGrowthPoints = pFloat(p, "disk_growth_points", d.DiskGrowthPoints)
	return d
}

func (d ignoreDetectParams) validate() error {
	if len(d.WindowHours) == 0 || len(d.WindowHours) > 4 {
		return fmt.Errorf("window_hours 1-4 değer içermeli")
	}
	for _, w := range d.WindowHours {
		if w < 1 || w > 72 {
			return fmt.Errorf("window_hours değerleri 1-72 arasında olmalı")
		}
	}
	switch {
	case d.BaselineDays < 1 || d.BaselineDays > 60:
		return fmt.Errorf("baseline_days 1-60 olmalı")
	case d.MinEventsPerHour < 1:
		return fmt.Errorf("min_events_per_hour >= 1 olmalı")
	case d.Ratio < 1.5:
		return fmt.Errorf("ratio >= 1.5 olmalı")
	case d.PeakFactor < 1:
		return fmt.Errorf("peak_factor >= 1 olmalı")
	case d.MinSharePercent < 0 || d.MinSharePercent > 100:
		return fmt.Errorf("min_share_percent 0-100 olmalı")
	case d.MaxCandidates < 1 || d.MaxCandidates > 50:
		return fmt.Errorf("max_candidates 1-50 olmalı")
	case d.IntervalMinutes < 1 || d.IntervalMinutes > 240:
		return fmt.Errorf("interval_minutes 1-240 olmalı")
	}
	return nil
}

// tupleActivity is a bucket's activity in a window.
type tupleActivity struct {
	IgnoreTuple
	WindowHours   int     `json:"window_hours"`
	BaselineDays  int     `json:"baseline_days"`
	RecentEvents  uint64  `json:"recent_events"`
	RecentPerHour float64 `json:"recent_per_hour"`
	BaselineAvg   float64 `json:"baseline_avg_per_active_hour"`
	BaselinePeak  float64 `json:"baseline_peak_per_hour"`
	BaselineHours int     `json:"baseline_active_hours"`
	SharePercent  float64 `json:"share_percent"`
	Ratio         float64 `json:"ratio"`
	Violations    uint64  `json:"violations"`
	FailedLogins  uint64  `json:"failed_logins"`
	SQLBytes      uint64  `json:"sql_bytes"`
	NewTuple      bool    `json:"new_tuple"`
	Excessive     bool    `json:"excessive"`
	WhyNot        string  `json:"why_not,omitempty"`
}

// diskPoint, bir Guardium biriminin /var disk durumudur (SNMP).
type diskPoint struct {
	Host      string   `json:"host"`
	IP        string   `json:"ip,omitempty"`
	VarPct    *float64 `json:"var_percent,omitempty"`
	RootPct   *float64 `json:"root_percent,omitempty"`
	GrowthPts *float64 `json:"var_growth_points_24h,omitempty"`
}

// tupleDetection, bir tarama turunun sonucudur.
type tupleDetection struct {
	Items []tupleActivity
	// DataSeen: the summary table had data in the window AND the summary is current (the cursor at most 30 min behind). If there is no data or the summary is stalled (Guardium quiet, ClickHouse just opened, backfill
	// running) the result "there is no excessive bucket any more" cannot be drawn: the pending suggestions are not closed.
	DataSeen bool
	// LagMinutes: the lag of the summary cursor (minutes); -1: no cursor (the summary has not been built yet).
	LagMinutes int
	// Truncated: some of the eligible buckets were left out because of the limit.
	Truncated bool
}

// detectPageSize / detectMaxPages: the eligible rows in a window are read page by page; excluded (deferred / ignored) buckets DO NOT COUNT TOWARD THE LIMIT. (A variable
// so that tests can shrink the page.)
var (
	detectPageSize = 50
	detectMaxPages = 10
)

// detectTuples returns the bucket activity per window. all=true: also those that do not pass the thresholds (with why they did not), the first `limit` buckets by volume.
// all=false: only the excessive ones; the ratio/peak/share conditions are applied in SQL (HAVING), so the limit works only on eligible rows (stable busy buckets do not
// leave a new excessive bucket out). exclude: the bucket keys to be excluded (deferred, ignored); applied BEFORE the limit.
func (s *IgnoreService) detectTuples(ctx context.Context, p ignoreDetectParams, all bool, limit int, exclude map[string]bool) (tupleDetection, error) {
	det := tupleDetection{LagMinutes: -1}
	conn := s.a.GM.Repo.Conn
	var nowUnix uint32
	if err := conn.QueryRow(ctx, `SELECT toUnixTimestamp(now())`).Scan(&nowUnix); err != nil {
		return det, err
	}
	if limit <= 0 {
		limit = p.MaxCandidates
	}
	now := time.Unix(int64(nowUnix), 0).UTC()
	into := float64(now.Minute())/60 + float64(now.Second())/3600 // the elapsed part of the current hour
	fresh := false
	if wm, werr := s.a.GM.tupleWatermark(ctx); werr == nil && wm > 0 {
		det.LagMinutes = int((now.UnixMilli() - wm) / 60000)
		fresh = det.LagMinutes <= 30
	}

	byKey := map[string]*tupleActivity{}
	for _, w := range p.WindowHours {
		covered := float64(w-1) + into
		if covered < 0.25 {
			covered = 0.25
		}
		recentFrom := now.Truncate(time.Hour).Add(-time.Duration(w-1) * time.Hour)
		baseFrom := recentFrom.Add(-time.Duration(p.BaselineDays) * 24 * time.Hour)

		var total uint64
		_ = conn.QueryRow(ctx, `SELECT sum(live_events + live_folded) FROM dash_tuple_hourly WHERE hour >= ?`, recentFrom).Scan(&total)
		if total == 0 {
			continue
		}
		det.DataSeen = true
		minRecent := uint64(p.MinEventsPerHour * covered)
		having := `HAVING recent >= ?`
		args := []any{recentFrom, recentFrom, recentFrom, recentFrom, recentFrom, recentFrom, recentFrom, baseFrom}
		if all {
			minRecent = 1
			args = append(args, minRecent)
		} else {
			// The excess conditions in SQL: the share, the multiple of the baseline and the multiple of the busiest hour (the same formulas as judgeActivity). A new bucket (base_hours = 0) is exempt from the ratio conditions.
			having += ` AND recent >= ? AND (base_hours = 0 OR (recent >= ? * greatest(base / base_hours, 1) AND recent >= ? * base_peak))`
			args = append(args, minRecent, float64(total)*p.MinSharePercent/100, covered*p.Ratio, covered*p.PeakFactor)
		}
		kept := 0
		lastPageFull := false
		for page := 0; page < detectMaxPages; page++ {
			rows, err := conn.Query(ctx, `
				SELECT db_user, source_program, client_ip, server_ip, service_name, argMax(coll, h_live) AS collector,
				       sumIf(h_live, hour >= ?) AS recent, sumIf(h_live, hour < ?) AS base, maxIf(h_live, hour < ?) AS base_peak,
				       uniqExactIf(hour, hour < ? AND h_live > 0) AS base_hours,
				       sumIf(h_viol, hour >= ?) AS viol, sumIf(h_fail, hour >= ?) AS fail, sumIf(h_bytes, hour >= ?) AS bytes
				FROM (
					SELECT hour, db_user, source_program, client_ip, server_ip, service_name, sum(live_events + live_folded) AS h_live, sum(violations) AS h_viol,
					       sum(failed_logins) AS h_fail, sum(sql_bytes) AS h_bytes, argMax(collector, live_events) AS coll
					FROM dash_tuple_hourly WHERE hour >= ? GROUP BY hour, db_user, source_program, client_ip, server_ip, service_name)
				GROUP BY db_user, source_program, client_ip, server_ip, service_name
				`+having+`
				ORDER BY recent DESC, db_user, source_program, client_ip, server_ip, service_name
				LIMIT ? OFFSET ?`,
				append(append([]any{}, args...), detectPageSize, page*detectPageSize)...)
			if err != nil {
				return det, err
			}
			n := 0
			for rows.Next() {
				n++
				var a tupleActivity
				var recent, base, basePeak, baseHours, viol, fail, bytes uint64
				if err := rows.Scan(&a.DBUser, &a.SourceProgram, &a.ClientIP, &a.ServerIP, &a.ServiceName, &a.Collector, &recent, &base, &basePeak, &baseHours, &viol, &fail, &bytes); err != nil {
					rows.Close()
					return det, err
				}
				key := a.IgnoreTuple.key()
				if exclude[key] {
					continue
				}
				a.WindowHours = w
				a.BaselineDays = p.BaselineDays
				a.RecentEvents = recent
				a.RecentPerHour = float64(recent) / covered
				a.BaselineHours = int(baseHours)
				if baseHours > 0 {
					a.BaselineAvg = float64(base) / float64(baseHours)
				}
				a.BaselinePeak = float64(basePeak)
				a.SharePercent = 100 * float64(recent) / float64(total)
				a.Violations, a.FailedLogins, a.SQLBytes = viol, fail, bytes
				a.NewTuple = baseHours == 0
				if !a.NewTuple { // for a bucket with no baseline the ratio is undefined (0; an infinite value cannot be written in JSON): the new_tuple marker is used
					a.Ratio = a.RecentPerHour / math.Max(a.BaselineAvg, 1)
				}
				a.Excessive, a.WhyNot = judgeActivity(a, p)
				if !all && !a.Excessive {
					continue // floating-point differences between SQL and Go: the exact decision is in judgeActivity
				}
				kept++
				// The same bucket can be in several windows: the excessive (and higher-ratio) window is kept.
				if cur, ok := byKey[key]; !ok || (a.Excessive && !cur.Excessive) || (a.Excessive == cur.Excessive && a.RecentPerHour > cur.RecentPerHour) {
					c := a
					byKey[key] = &c
				}
			}
			err = rows.Err()
			rows.Close()
			if err != nil {
				return det, err
			}
			lastPageFull = n >= detectPageSize
			if n < detectPageSize || kept > limit {
				break
			}
		}
		// The page limit was reached and the last page was full: unread eligible rows may remain (at least detectMaxPages x detectPageSize rows were excluded/eligible).
		if lastPageFull && kept <= limit {
			det.Truncated = true
		}
	}
	det.DataSeen = det.DataSeen && fresh
	for _, a := range byKey {
		det.Items = append(det.Items, *a)
	}
	sort.SliceStable(det.Items, func(i, j int) bool {
		if det.Items[i].RecentPerHour != det.Items[j].RecentPerHour {
			return det.Items[i].RecentPerHour > det.Items[j].RecentPerHour
		}
		return det.Items[i].IgnoreTuple.key() < det.Items[j].IgnoreTuple.key()
	})
	if len(det.Items) > limit {
		det.Items = det.Items[:limit]
		det.Truncated = true
	}
	return det, nil
}

// tupleSignals are the security-relevant signals of a bucket.
type tupleSignals struct {
	Events           uint64
	Violations       uint64
	FailedLogins     uint64
	SensitiveObjects int
}

// manualSignals reads a bucket's signals for the last `hours` hours from the summary table: the fields the bucket leaves empty count as wildcards (everything an ignore would hide is taken into account).
// ok=false: the signals could NOT be computed safely - no ClickHouse / the query failed / the summary cursor could not be read or is more than 60 minutes behind (missing data does not mean "no signal").
// If the cursor has never been written (the summary is just being built) the table is also empty; in that case the signal is treated as none.
func (s *IgnoreService) manualSignals(ctx context.Context, t IgnoreTuple, hours int) (tupleSignals, bool) {
	if s == nil || s.a == nil || s.a.GM == nil || s.a.GM.Repo == nil || s.a.GM.Repo.Conn == nil {
		return tupleSignals{}, false
	}
	wm, werr := s.a.GM.tupleWatermark(ctx)
	if werr != nil || (wm > 0 && time.Since(time.UnixMilli(wm)) > 60*time.Minute) {
		return tupleSignals{}, false
	}
	n := t.normalized()
	q := `SELECT sum(live_events + live_folded), sum(violations), sum(failed_logins) FROM dash_tuple_hourly WHERE hour >= ? AND lower(db_user) = lower(?)`
	args := []any{time.Now().UTC().Add(-time.Duration(hours) * time.Hour).Truncate(time.Hour), n.DBUser}
	for _, f := range []struct{ col, v string }{{"client_ip", n.ClientIP}, {"source_program", n.SourceProgram}, {"server_ip", n.ServerIP}, {"service_name", n.ServiceName}} {
		if f.v != "" {
			q += ` AND lower(` + f.col + `) = lower(?)`
			args = append(args, f.v)
		}
	}
	var sig tupleSignals
	if err := s.a.GM.Repo.Conn.QueryRow(ctx, q, args...).Scan(&sig.Events, &sig.Violations, &sig.FailedLogins); err != nil {
		return tupleSignals{}, false
	}
	sig.SensitiveObjects = s.sensitiveAccess(ctx, []string{n.DBUser})[n.DBUser]
	return sig, true
}

// signalReasons produces the "needs review" reasons from a bucket's signals in the last 24 hours (including the scope widened by wildcards). If the signals cannot be computed safely it returns
// "signals_unavailable": an unknown state is not counted as "clean".
func (s *IgnoreService) signalReasons(ctx context.Context, set IgnoreSettings, t IgnoreTuple) (reasons []string, sig tupleSignals, ok bool) {
	sig, ok = s.manualSignals(ctx, t, 24)
	if !ok {
		return []string{"signals_unavailable"}, sig, false
	}
	if set.BlockOnViolations && sig.Violations > 0 {
		reasons = append(reasons, "policy_violations")
	}
	if set.BlockOnViolations && sig.FailedLogins > 0 {
		reasons = append(reasons, "failed_logins")
	}
	if set.BlockOnSensitive && sig.SensitiveObjects > 0 {
		reasons = append(reasons, "sensitive_access")
	}
	return reasons, sig, true
}

// unionStrings merges slices preserving order and dropping duplicates.
func unionStrings(lists ...[]string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, l := range lists {
		for _, v := range l {
			if !seen[v] {
				seen[v] = true
				out = append(out, v)
			}
		}
	}
	return out
}

// judgeActivity says whether a bucket passes the thresholds (if not, the first failing condition).
func judgeActivity(a tupleActivity, p ignoreDetectParams) (bool, string) {
	switch {
	case a.RecentPerHour < p.MinEventsPerHour:
		return false, fmt.Sprintf("saatlik hacim %.0f < %.0f", a.RecentPerHour, p.MinEventsPerHour)
	case a.SharePercent < p.MinSharePercent:
		return false, fmt.Sprintf("toplamdaki pay %%%.1f < %%%.1f", a.SharePercent, p.MinSharePercent)
	case !a.NewTuple && a.RecentPerHour < p.Ratio*math.Max(a.BaselineAvg, 1):
		return false, fmt.Sprintf("taban çizgisinin %.1f katı < %.1f kat", a.Ratio, p.Ratio)
	case !a.NewTuple && a.RecentPerHour < p.PeakFactor*a.BaselinePeak:
		return false, fmt.Sprintf("önceki en yoğun saatin %.1f katı < %.1f kat", a.RecentPerHour/math.Max(a.BaselinePeak, 1), p.PeakFactor)
	}
	return true, ""
}

// diskContext returns the Guardium units' /var disk state and its change in the last 24 hours (from the SNMP history).
func (s *IgnoreService) diskContext(ctx context.Context) []diskPoint {
	conn := s.a.GM.Repo.Conn
	latest := func(key string) string {
		return "argMaxIf(toNullable(JSONExtractFloat(metrics_json, '" + key + "')), collected_at, JSONHas(metrics_json, '" + key + "'))"
	}
	oldest := "argMinIf(toNullable(JSONExtractFloat(metrics_json, 'var_disk_used_percent')), collected_at, JSONHas(metrics_json, 'var_disk_used_percent') AND collected_at > now() - INTERVAL 24 HOUR)"
	rows, err := conn.Query(ctx, `SELECT host, argMax(ip, collected_at), `+latest("var_disk_used_percent")+`, `+latest("root_disk_used_percent")+`, `+oldest+`
		FROM guardium_snmp_health_history WHERE collected_at > now() - INTERVAL 2 DAY GROUP BY host ORDER BY host`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []diskPoint
	for rows.Next() {
		var host, ip string
		var v, r, o *float64
		if rows.Scan(&host, &ip, &v, &r, &o) != nil {
			continue
		}
		pt := diskPoint{Host: host, IP: ip}
		if v != nil && !math.IsNaN(*v) {
			x := math.Round(*v*10) / 10
			pt.VarPct = &x
			if o != nil && !math.IsNaN(*o) {
				g := math.Round((*v-*o)*10) / 10
				pt.GrowthPts = &g
			}
		}
		if r != nil && !math.IsNaN(*r) {
			x := math.Round(*r*10) / 10
			pt.RootPct = &x
		}
		out = append(out, pt)
	}
	return out
}

func (s *IgnoreService) sensitiveAccess(ctx context.Context, users []string) map[string]int {
	out := map[string]int{}
	if len(users) == 0 {
		return out
	}
	conn := s.a.GM.Repo.Conn
	rank := sensitive.LevelRank(sensitive.LevelHigh)
	rows, err := conn.Query(ctx, `SELECT db_user, uniqExact(db_name, obj) FROM dash_object_access
		WHERE day >= toDate(now() - INTERVAL 1 DAY) AND db_user IN (?) AND `+sensitiveJoin+` GROUP BY db_user`, users, rank)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var u string
		var n uint64
		if rows.Scan(&u, &n) == nil {
			out[u] = int(n)
		}
	}
	return out
}

// reviewReasonsFor collects a bucket's "needs review" and "not applicable" reasons (according to the settings).
func reviewReasonsFor(a tupleActivity, set IgnoreSettings, sensitiveObjs int) ignoreVerdict {
	v := checkTuple(a.IgnoreTuple, set.protectedRe(), set.MemberSeparator)
	if set.BlockOnViolations && a.Violations > 0 {
		v.Review = append(v.Review, "policy_violations")
	}
	if set.BlockOnViolations && a.FailedLogins > 0 {
		v.Review = append(v.Review, "failed_logins")
	}
	if set.BlockOnSensitive && sensitiveObjs > 0 {
		v.Review = append(v.Review, "sensitive_access")
	}
	return v
}

// ---- alarm rule ----

type ignoreDetectCache struct {
	at     time.Time
	result evalResult
}

// evaluate is the evaluator of the "guardium_excessive" rule kind (a state rule: all the excessive buckets that currently apply).
func (s *IgnoreService) evaluate(ctx context.Context, ec evalContext) (evalResult, error) {
	res := evalResult{Stateful: true}
	if s == nil || s.a == nil || s.a.GM == nil || s.a.GM.Repo == nil || s.a.GM.Repo.Conn == nil {
		return res, nil
	}
	p := ignoreDetectParamsOf(ec.Rule.Params)
	if err := p.validate(); err != nil {
		return res, err
	}
	if !ec.DryRun {
		s.mu.Lock()
		c, ok := s.cache[ec.Rule.ID]
		s.mu.Unlock()
		if ok && time.Since(c.at) < time.Duration(p.IntervalMinutes)*time.Minute {
			return c.result, nil
		}
	}
	set, err := s.store.settings(ctx)
	if err != nil {
		return res, err
	}
	snoozed, _ := s.store.snoozed(ctx)
	ignored, _ := s.store.recentlyIgnoredKeys(ctx, set.GraceHours)
	exclude := make(map[string]bool, len(snoozed)+len(ignored))
	for k := range snoozed {
		exclude[k] = true
	}
	for k := range ignored {
		exclude[k] = true
	}
	det, err := s.detectTuples(ctx, p, false, p.MaxCandidates, exclude)
	if err != nil {
		return res, err
	}
	cands := det.Items
	disks := s.diskContext(ctx)
	diskSev, diskNote := diskSeverity(disks, p)

	users := make([]string, 0, len(cands))
	for _, c := range cands {
		users = append(users, c.DBUser)
	}
	sens := s.sensitiveAccess(ctx, users)

	var keys []string
	for _, c := range cands {
		key := c.IgnoreTuple.key()
		keys = append(keys, key)
		verdict := reviewReasonsFor(c, set, sens[c.DBUser])
		// The detector sees only the counts of the full bucket (5 fields); if the ignore member makes an empty server IP / service name a wildcard, the scope to be hidden is wider: the signals
		// are also computed over the wildcard scope (if they cannot be computed, "signals_unavailable").
		if extra, _, _ := s.signalReasons(ctx, set, c.IgnoreTuple); len(extra) > 0 {
			verdict.Review = unionStrings(verdict.Review, extra)
		}
		reasons := append(append([]string{}, verdict.Hard...), verdict.Review...)
		evidence := detectEvidence(c, disks, verdict, sens[c.DBUser])
		m := Match{
			Fingerprint: "guardium_excess|" + key[:24],
			Title:       fmt.Sprintf("Guardium: aşırı aktivite — %s", c.IgnoreTuple.display()),
			TitleEN:     fmt.Sprintf("Guardium: excessive activity — %s", c.IgnoreTuple.display()),
			Summary:     excessSummary(c, diskNote),
			SummaryEN:   excessSummaryEN(c, diskNote),
			Severity:    diskSev,
			Count:       int64(c.RecentEvents),
			Evidence:    evidence,
			Fields:      excessFields(c, disks, reasons),
		}
		if !ec.DryRun {
			pid, err := s.ensureProposal(ctx, ec.Rule.ID, c, verdict, set, evidence)
			if err != nil {
				return res, err
			}
			m.Evidence["proposal_id"] = pid
			m.Actions = s.notificationActions(pid, verdict)
		}
		res.Matches = append(res.Matches, m)
	}
	if !ec.DryRun {
		// Pending suggestions that are no longer excessive are closed (no decision needed) - only this rule's suggestions and only if data was SEEN in the summary table and the result was not
		// truncated by the limit: if the summary has stalled or the list was truncated, the result "no longer excessive" cannot be drawn.
		if det.DataSeen && !det.Truncated {
			if _, err := s.store.closeStale(ctx, ec.Rule.ID, keys, "etkinlik normale döndü ya da demet başka yoldan ignore edildi"); err != nil {
				return res, err
			}
		}
		s.mu.Lock()
		s.cache[ec.Rule.ID] = ignoreDetectCache{at: time.Now(), result: res}
		s.mu.Unlock()
	}
	return res, nil
}

func diskSeverity(disks []diskPoint, p ignoreDetectParams) (severity, note string) {
	severity = "" // empty: the rule's severity
	var parts []string
	for _, d := range disks {
		if d.VarPct == nil {
			continue
		}
		part := fmt.Sprintf("%s /var %%%.0f", d.Host, *d.VarPct)
		if d.GrowthPts != nil {
			part += fmt.Sprintf(" (%+.0f puan/24 saat)", *d.GrowthPts)
		}
		if *d.VarPct >= p.DiskWarnPercent || (d.GrowthPts != nil && *d.GrowthPts >= p.DiskGrowthPoints) {
			severity = notify.SeverityCritical
		}
		parts = append(parts, part)
	}
	return severity, strings.Join(parts, "; ")
}

func detectEvidence(c tupleActivity, disks []diskPoint, v ignoreVerdict, sensitiveObjs int) map[string]any {
	e := map[string]any{
		"tuple": c.IgnoreTuple.normalized(), "tuple_key": c.IgnoreTuple.key(), "window_hours": c.WindowHours,
		"recent_events": c.RecentEvents, "recent_per_hour": math.Round(c.RecentPerHour), "baseline_avg_per_active_hour": math.Round(c.BaselineAvg),
		"baseline_peak_per_hour": c.BaselinePeak, "baseline_active_hours": c.BaselineHours, "share_percent": math.Round(c.SharePercent*10) / 10,
		"new_tuple": c.NewTuple, "violations": c.Violations, "failed_logins": c.FailedLogins, "sql_bytes": c.SQLBytes,
		"sensitive_objects": sensitiveObjs, "hard": nonNilStrings(v.Hard), "review": nonNilStrings(v.Review), "disks": disks,
	}
	if !c.NewTuple {
		e["ratio"] = math.Round(c.Ratio*10) / 10
	}
	return e
}

func excessSummary(c tupleActivity, diskNote string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s son %d saatte saatte ortalama %s kayıt üretiyor", c.IgnoreTuple.display(), c.WindowHours, humanCount(c.RecentPerHour))
	if c.NewTuple {
		b.WriteString(" (daha önce bu demet hiç görülmemişti)")
	} else {
		fmt.Fprintf(&b, " (önceki %d günde etkin saat başına ortalama %s: %.0f kat)", c.BaselineDays, humanCount(c.BaselineAvg), c.Ratio)
	}
	fmt.Fprintf(&b, "; Guardium'a yazılan toplam kaydın %%%.0f'ini oluşturuyor", c.SharePercent)
	if diskNote != "" {
		b.WriteString(". Disk: " + diskNote)
	}
	b.WriteString(".")
	return b.String()
}

// excessSummaryEN is the English of excessSummary (the alarm summary when the UI language is English).
func excessSummaryEN(c tupleActivity, diskNote string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s produced on average %s records per hour in the last %d hours", c.IgnoreTuple.display(), humanCountEN(c.RecentPerHour), c.WindowHours)
	if c.NewTuple {
		b.WriteString(" (this tuple had never been seen before)")
	} else {
		fmt.Fprintf(&b, " (average per active hour over the previous %d days: %s, %.0f times more)", c.BaselineDays, humanCountEN(c.BaselineAvg), c.Ratio)
	}
	fmt.Fprintf(&b, "; it makes up %.0f%% of all records written to Guardium", c.SharePercent)
	if diskNote != "" {
		b.WriteString(". Disk: " + excessDiskNoteEN(diskNote))
	}
	b.WriteString(".")
	return b.String()
}

// humanCountEN is the English of humanCount.
func humanCountEN(v float64) string {
	switch {
	case v >= 1e6:
		return fmt.Sprintf("%.1f million", v/1e6)
	case v >= 1e3:
		return fmt.Sprintf("%.0f thousand", v/1e3)
	}
	return fmt.Sprintf("%.0f", v)
}

func humanCount(v float64) string {
	switch {
	case v >= 1e6:
		return fmt.Sprintf("%.1f milyon", v/1e6)
	case v >= 1e3:
		return fmt.Sprintf("%.0f bin", v/1e3)
	}
	return fmt.Sprintf("%.0f", v)
}

func excessFields(c tupleActivity, disks []diskPoint, reasons []string) []notify.Field {
	// The values come from the DB client: they are sanitised before being put in mail/notification text (so that line breaks cannot be added to write fake content).
	n := c.IgnoreTuple.normalized()
	f := []notify.Field{
		{Name: "DB kullanıcısı", Value: cleanDisplay(n.DBUser)}, {Name: "İstemci IP", Value: firstNonEmpty(cleanDisplay(n.ClientIP), "—")}, {Name: "Kaynak program", Value: firstNonEmpty(cleanDisplay(n.SourceProgram), "—")},
	}
	if n.ServerIP != "" {
		f = append(f, notify.Field{Name: "Sunucu IP", Value: cleanDisplay(n.ServerIP)})
	}
	if n.ServiceName != "" {
		f = append(f, notify.Field{Name: "Servis adı", Value: cleanDisplay(n.ServiceName)})
	}
	if c.Collector != "" {
		f = append(f, notify.Field{Name: "Kolektör", Value: cleanDisplay(c.Collector)})
	}
	f = append(f,
		notify.Field{Name: fmt.Sprintf("Son %d saat", c.WindowHours), Value: fmt.Sprintf("%s kayıt (saatte %s)", humanCount(float64(c.RecentEvents)), humanCount(c.RecentPerHour)),
			ValueEN: fmt.Sprintf("%s records (%s per hour)", humanCountEN(float64(c.RecentEvents)), humanCountEN(c.RecentPerHour))},
	)
	if c.NewTuple {
		f = append(f, notify.Field{Name: "Önceki günler", Value: "bu demet daha önce görülmedi", ValueEN: "this tuple has not been seen before"})
	} else {
		f = append(f, notify.Field{Name: "Önceki günler", Value: fmt.Sprintf("etkin saat başına ortalama %s, en yoğun saat %s (%.0f kat artış)", humanCount(c.BaselineAvg), humanCount(c.BaselinePeak), c.Ratio),
			ValueEN: fmt.Sprintf("average %s per active hour, busiest hour %s (%.0f× increase)", humanCountEN(c.BaselineAvg), humanCountEN(c.BaselinePeak), c.Ratio)})
	}
	f = append(f, notify.Field{Name: "Toplam içindeki pay", Value: fmt.Sprintf("%%%.0f", c.SharePercent), ValueEN: fmt.Sprintf("%.0f%%", c.SharePercent)})
	for _, d := range disks {
		if d.VarPct != nil {
			v, vEN := fmt.Sprintf("%%%.0f", *d.VarPct), fmt.Sprintf("%.0f%%", *d.VarPct)
			if d.GrowthPts != nil {
				v += fmt.Sprintf(" (%+.0f puan / 24 saat)", *d.GrowthPts)
				vEN += fmt.Sprintf(" (%+.0f points / 24 h)", *d.GrowthPts)
			}
			f = append(f, notify.Field{Name: "/var diski — " + d.Host, Value: v, ValueEN: vEN})
		}
	}
	if c.Violations > 0 {
		f = append(f, notify.Field{Name: "Politika ihlali", Value: fmt.Sprint(c.Violations)})
	}
	if c.FailedLogins > 0 {
		f = append(f, notify.Field{Name: "Başarısız giriş", Value: fmt.Sprint(c.FailedLogins)})
	}
	if len(reasons) > 0 {
		f = append(f, notify.Field{Name: "İnceleme gerekir", Value: strings.Join(reasonLabels(reasons), "; "), ValueEN: strings.Join(reasonLabelsEN(reasons), "; ")})
	}
	return f
}

// reasonLabels converts the reason codes to text a human reads.
func reasonLabels(codes []string) []string {
	labels := map[string]string{
		"protected_user": "korumalı bir DB kullanıcısı", "policy_violations": "politika ihlali üretmiş", "failed_logins": "başarısız giriş var",
		"sensitive_access": "hassas nesnelere erişmiş", "db_user_missing": "DB kullanıcısı yok", "too_broad": "demet çok geniş (istemci IP ve program yok)",
		"bad_chars": "değerlerde desteklenmeyen karakter", "bad_client_ip": "istemci adresi geçersiz",
		"incomplete_tuple":    "demet eksik (istemci IP ya da kaynak program yok): o kullanıcının tüm istemcilerini / programlarını kapsar",
		"aws_managed_user":    "rdsadmin (Oracle'da RDSSEC) ve azuresu, Amazon RDS/Aurora'nın ve Azure PostgreSQL'in kendi yönetim kullanıcısıdır; bazı denetimler etkinliğinin kaydını ister, bu yüzden kendiliğinden özetlenmez ya da yoksayılmaz",
		"signals_unavailable": "ihlal / başarısız giriş / hassas erişim işaretleri doğrulanamadı (özet tablo yok, geride ya da okunamadı)",
	}
	out := make([]string, 0, len(codes))
	for _, c := range codes {
		if l, ok := labels[c]; ok {
			out = append(out, l)
		} else {
			out = append(out, c)
		}
	}
	return out
}

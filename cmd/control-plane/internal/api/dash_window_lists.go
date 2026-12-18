// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"
)

// The "Top Errors" and "Accessed Objects" lists (Dashboards, Optimization, the "All" window) used to come from the daily summary (dash_errors_daily / dash_objects_daily):
// the daily summary splits by UTC day, while the "Last 24 hours" window is hour-aligned. The whole of the previous UTC day was counted (lab: usera01 login failures 123 in the list, 99 in the failed logins card
// for the same window; sys.columns 13 instead of 26). The number must equal the database count of the window shown.
//
// If the window does not exceed dashExactListMaxSpan (24 hours, 48 hours, short custom ranges) the list is read from the raw table with the window's own hour bounds (the same
// From/To as the other cards): only rows with an error/object filled in (PREWHERE), the newest version per event. For longer windows (7 days, 30 days, 1 year) a raw read is expensive:
// the daily summary stays and the response carries day_lists=true; the UI shows the hint "whole UTC days are counted". If the raw table is empty for that range (retention deleted the raw month,
// a locked archive day) it falls back to the daily summary; the same hint is shown.
const dashExactListMaxSpan = 50 * time.Hour

// dashListsExact: pencerenin hata/nesne listeleri ham tablodan okunabilir mi.
func (gm *GuardiumManager) dashListsExact(ctx context.Context, rg dashRange) bool {
	if rg.To.Sub(rg.From) > dashExactListMaxSpan {
		return false
	}
	if gm.HotCutoff != nil {
		if cutoff, ok := gm.HotCutoff(ctx); ok && rg.From.Before(cutoff) {
			return false // the window extends behind the hot tier: old days are only in the summary
		}
	}
	return true
}

// dashRawListSQL: a subquery with (name, count) columns; window rg.From-rg.To, the newest version per event (log_id). The row definition is the same as the summary feed (dashInsertFrom):
// objects = the first 200 characters of DB_SQL/DB_ACCESS rows, weighted by event count; errors = the first 160 characters of the error text, excluding Guardium's own rows.
func dashRawListSQL(kind string, rg dashRange) (string, bool) {
	switch kind {
	case "objects":
		return `(SELECT obj AS name, sum(ec) AS cnt FROM (SELECT log_id, argMax(substring(objects, 1, 200), received_at) AS obj, max(event_count) AS ec
			FROM global_db_activity_logs PREWHERE objects != '' WHERE ` + rg.tw("sql_timestamp") + ` AND ` + secSQLScope + ` GROUP BY log_id) GROUP BY obj)`, true
	case "errors":
		return `(SELECT err AS name, count() AS cnt FROM (SELECT log_id, argMax(substring(error, 1, 160), received_at) AS err
			FROM global_db_activity_logs PREWHERE error != '' WHERE ` + rg.tw("sql_timestamp") + ` AND request_type NOT LIKE 'GUARDIUM_%' GROUP BY log_id) GROUP BY err)`, true
	}
	return "", false
}

// dashDayListSQL: the (name, count) subquery from the daily summary (whole UTC days).
func dashDayListSQL(kind string, rg dashRange) string {
	if kind == "errors" {
		return `(SELECT err AS name, sum(cnt) AS cnt FROM dash_errors_daily WHERE ` + rg.dw() + ` GROUP BY err)`
	}
	return `(SELECT obj AS name, sum(cnt) AS cnt FROM dash_objects_daily WHERE ` + rg.dw() + ` GROUP BY obj)`
}

// dashTopList: the first `limit` rows of the kind list; if the raw read returns empty it falls back to the daily summary (day: anyDay is marked for the UI hint).
func (gm *GuardiumManager) dashTopList(ctx context.Context, p *dashPar, kind string, rg dashRange, limit int, anyDay *atomic.Bool) []dashNameCount {
	q := func(src string) string {
		return fmt.Sprintf("SELECT name, cnt FROM %s ORDER BY cnt DESC, name LIMIT %d", src, limit)
	}
	if raw, ok := dashRawListSQL(kind, rg); ok && gm.dashListsExact(ctx, rg) {
		var probe dashPar // a raw read error does not mark the dashboard "incomplete": falls back to the summary
		if out := gm.dashNameCounts(ctx, &probe, "liste", q(raw)); len(out) > 0 && len(probe.errs) == 0 {
			return out
		}
	}
	if anyDay != nil {
		anyDay.Store(true)
	}
	return gm.dashNameCounts(ctx, p, "liste", q(dashDayListSQL(kind, rg)))
}

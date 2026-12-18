// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/capabilities"
	"github.com/qubesight/control-plane/internal/notify"
)

// The "Report" alarm kind: a saved report is run, relative to the evaluation moment, over the last window_minutes minutes, with the report's saved filters and
// columns (the same handler as the Reports screen and the scheduled delivery). Condition:
//
//	not_empty  the report returns at least min_rows rows
//	empty      the report returns no rows at all
//
// It is a state rule: while the condition lasts the single open alarm is updated (renotification with renotify_minutes), when the condition goes away the alarm resolves. The report does not run
// every 30-second round but at an interval of interval_minutes (cursor = the ClickHouse time of the last run, ms). The number of rows read is bounded:
// at most max(min_rows, 100)+1 rows are requested; this is enough for the "not empty" decision, the row count and the sample rows in the e-mail.

const (
	alertReportTimeout   = 90 * time.Second
	alertReportMaxSample = 20
	alertReportCellMax   = 120
	alertReportRowMax    = 600
	alertReportCountRows = 100
)

// alertReportSpec is the resolved definition of the report the rule will run.
type alertReportSpec struct {
	Name       string
	Params     []GuardiumReportParamItem
	Search     string
	Columns    []string
	SortColumn string
	SortOrder  string
}

// alertReportResult is the bounded-read form of the report.
type alertReportResult struct {
	Cols []string
	Rows [][]string
	// Total: the total reported by the report handler (if known); -1 if unknown.
	Total int64
	// More: there are more rows than the page read.
	More bool
}

type alertReportRunner func(ctx context.Context, spec alertReportSpec, from, to time.Time, limit int) (*alertReportResult, error)

// resolveAlertReport resolves the report name with its saved form in the catalogue (filters, search, columns, sort). A deleted or unknown report is an error.
func (e *AlertEngine) resolveAlertReport(ctx context.Context, name string) (alertReportSpec, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return alertReportSpec{}, errL("rapor seçilmeli (report_name)", "a report must be selected (report_name)")
	}
	if e.resolveReportFn != nil {
		return e.resolveReportFn(ctx, name)
	}
	gm := e.gm
	if gm == nil || gm.ReportCatalog == nil {
		return alertReportSpec{}, errL("rapor kataloğu hazır değil", "the report catalog is not ready")
	}
	deleted, err := gm.ReportCatalog.Deleted(ctx)
	if err != nil {
		return alertReportSpec{}, err
	}
	if deleted[reportNameKey(name)] {
		return alertReportSpec{}, errLf("rapor silinmiş: %q", "the report was deleted: %q", name)
	}
	spec, found, err := reportSavedSpec(ctx, gm, name)
	if err != nil {
		return alertReportSpec{}, err
	}
	if !found {
		return alertReportSpec{}, errLf("rapor bulunamadı: %q", "report not found: %q", name)
	}
	return spec, nil
}

// reportSavedSpec reads the report's saved definition (filters, search, columns, sort) from the catalogue or the core report list. found=false:
// there is no report by this name. The report alarm and the scheduled delivery use the same resolution (a delivery cannot go below the report's own filters).
func reportSavedSpec(ctx context.Context, gm *GuardiumManager, name string) (alertReportSpec, bool, error) {
	name = strings.TrimSpace(name)
	if gm == nil || gm.ReportCatalog == nil {
		return alertReportSpec{}, false, errL("rapor kataloğu hazır değil", "the report catalog is not ready")
	}
	spec := alertReportSpec{Name: name}
	var saved []GuardiumReportParamItem
	if def, err := gm.ReportCatalog.Find(ctx, name); err != nil {
		return alertReportSpec{}, false, err
	} else if def != nil {
		spec.Name = def.Name
		saved = def.SavedParams
		spec.Columns = def.Columns
		spec.SortColumn, spec.SortOrder = def.Sort.Column, def.Sort.Order
	} else {
		found := false
		for _, core := range coreReportItems() {
			if strings.EqualFold(core.ReportName, name) {
				found = true
				spec.Name = core.ReportName
				spec.Columns = core.Columns
				var err error
				if saved, err = gm.getReportParams(ctx, core.ReportName); err != nil {
					return alertReportSpec{}, false, err
				}
				break
			}
		}
		if !found {
			return alertReportSpec{}, false, nil
		}
	}
	// The same parsing as the Reports screen: "search" free search, "group_by" view mode (a row list is used in the alarm), "_columns_order"
	// column order; the rest is filters.
	for _, p := range saved {
		switch p.Key {
		case "search":
			spec.Search = p.Value
		case "group_by":
		case "_columns_order":
			var cols []string
			if json.Unmarshal([]byte(p.Value), &cols) == nil && len(cols) > 0 {
				spec.Columns = cols
			}
		default:
			if strings.TrimSpace(p.Key) != "" {
				spec.Params = append(spec.Params, p)
			}
		}
	}
	return spec, true, nil
}

// runAlertReport runs the report as a single page (limit rows) with the report handler.
func (e *AlertEngine) runAlertReport(ctx context.Context, spec alertReportSpec, from, to time.Time, limit int) (*alertReportResult, error) {
	if e.reportRunFn != nil {
		return e.reportRunFn(ctx, spec, from, to, limit)
	}
	if e.gm == nil {
		return nil, errL("rapor motoru hazır değil", "the report engine is not ready")
	}
	params := map[string]interface{}{}
	for _, p := range spec.Params {
		params[p.Key] = p.Value
	}
	req := GuardiumReportExecuteRequest{
		TargetIP: "qubesight", DatasourceType: "qubesight", DatasourceName: "QubeSight Cluster (ClickHouse)",
		ReportName: spec.Name, FromDate: from.UTC().Format(time.RFC3339), ToDate: to.UTC().Format(time.RFC3339),
		FetchSize: limit, IndexFrom: 1, Parameters: params, Search: spec.Search, SortColumn: spec.SortColumn, SortOrder: spec.SortOrder,
	}
	payload, _ := json.Marshal(req)
	sub, err := http.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/guardium/reports/execute", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	sub.Header.Set("Content-Type", "application/json")
	rec := &pageRecorder{header: http.Header{}, status: http.StatusOK}
	e.gm.GuardiumReportsExecuteHandler(rec, sub)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	var page struct {
		Columns    []string                 `json:"columns"`
		Data       []map[string]interface{} `json:"data"`
		HasMore    bool                     `json:"has_more"`
		TotalCount *int64                   `json:"total_count"`
		Exact      bool                     `json:"total_count_exact"`
		Error      string                   `json:"error"`
	}
	decErr := json.Unmarshal(rec.buf.Bytes(), &page)
	if rec.status != http.StatusOK || decErr != nil || page.Error != "" {
		msg := page.Error
		if msg == "" {
			msg = fmt.Sprintf("rapor çalıştırılamadı (HTTP %d)", rec.status)
		}
		return nil, errors.New(msg)
	}
	cols := pickColumns(page.Columns, spec.Columns)
	res := &alertReportResult{Cols: cols, Total: -1, More: page.HasMore}
	for _, row := range page.Data {
		cells := make([]string, len(cols))
		for i, c := range cols {
			cells[i] = exportValue(row[c])
		}
		res.Rows = append(res.Rows, cells)
	}
	if page.TotalCount != nil && page.Exact {
		res.Total = *page.TotalCount
	}
	return res, nil
}

func reportsEnabled(e *AlertEngine) bool {
	if e.assurance == nil || e.assurance.capReg == nil {
		return true
	}
	return e.assurance.capReg.IsEnabled(capabilities.CapReports)
}

// windowText writes the window in minutes readably (15 minutes, 1 hour, 7 days).
func windowText(minutes int) (string, string) {
	switch {
	case minutes%1440 == 0:
		return fmt.Sprintf("%d gün", minutes/1440), plural(minutes/1440, "day")
	case minutes%60 == 0:
		return fmt.Sprintf("%d saat", minutes/60), plural(minutes/60, "hour")
	}
	return fmt.Sprintf("%d dakika", minutes), plural(minutes, "minute")
}

func plural(n int, unit string) string {
	if n == 1 {
		return "1 " + unit
	}
	return fmt.Sprintf("%d %ss", n, unit)
}

// evalReport is the evaluator of the "report" kind.
func evalReport(ctx context.Context, e *AlertEngine, ec evalContext) (evalResult, error) {
	p := ec.Rule.Params
	nowMs := ec.Hi
	if nowMs <= 0 {
		nowMs = time.Now().UnixMilli()
	}
	interval := pInt(p, "interval_minutes", 15)
	if interval < 1 {
		interval = 1
	}
	// If the interval has not elapsed this round is skipped: the state, the open alarm and the last run time stay as they are. The measure is the last real run (successful or
	// failed): a report that errors is also retried at the interval, not every 30 seconds. 10 s margin: so that the 30 s rounds do not miss the interval.
	if !ec.DryRun && ec.State.LastRunAt != nil {
		if since := ec.Now.Sub(*ec.State.LastRunAt); since >= 0 && since < time.Duration(interval)*time.Minute-10*time.Second {
			return evalResult{Skip: true}, nil
		}
	}
	if !reportsEnabled(e) {
		return evalResult{Stateful: true, NewWatermark: nowMs}, nil
	}
	spec, err := e.resolveAlertReport(ctx, pStr(p, "report_name", ""))
	if err != nil {
		return evalResult{}, err
	}
	window := pInt(p, "window_minutes", 60)
	if window < 1 {
		window = 60
	}
	cond := pStr(p, "condition", "not_empty")
	minRows := pInt(p, "min_rows", 1)
	if minRows < 1 {
		minRows = 1
	}
	sample := pInt(p, "sample_rows", 5)
	if sample < 0 {
		sample = 0
	}
	if sample > alertReportMaxSample {
		sample = alertReportMaxSample
	}
	// At least alertReportCountRows rows are read for the row count (cheap; the "row count" in the e-mail is exact for most reports), more is written as "at least N".
	limit := alertReportCountRows
	if cond == "not_empty" && minRows > limit {
		limit = minRows
	}
	limit++ // one more: the "there is more" information
	to := time.UnixMilli(nowMs).UTC()
	from := to.Add(-time.Duration(window) * time.Minute)
	rctx, cancel := context.WithTimeout(ctx, alertReportTimeout)
	defer cancel()
	res, err := e.runAlertReport(rctx, spec, from, to, limit)
	if err != nil {
		return evalResult{}, fmt.Errorf("rapor %q: %w", spec.Name, err)
	}
	got := int64(len(res.Rows))
	count := got
	if res.Total >= 0 && res.Total > count {
		count = res.Total
	}
	atLeast := res.Total < 0 && (res.More || got >= int64(limit))
	fire := false
	switch cond {
	case "empty":
		fire = got == 0 && count == 0
	default:
		fire = count >= int64(minRows)
	}
	out := evalResult{Stateful: true, NewWatermark: nowMs}
	if !fire {
		return out, nil
	}
	loc := time.UTC
	if l, lerr := e.gm.bufferUsageLocation(ctx); lerr == nil && l != nil {
		loc = l
	}
	wTR, wEN := windowText(window)
	span, spanEN := raWindowText(from, to, loc, "tr"), raWindowText(from, to, loc, "en")
	countTR, countEN, rowsEN := nTR(count), nEN(count), enCount(count, "row", "rows")
	if atLeast {
		countTR, countEN, rowsEN = "en az "+countTR, "at least "+countEN, "at least "+rowsEN
	}
	m := Match{Fingerprint: "report|" + cond, Count: 1}
	if cond == "empty" {
		m.Title = fmt.Sprintf("Rapor boş: %q son %s içinde satır döndürmedi", spec.Name, wTR)
		m.TitleEN = fmt.Sprintf("Report empty: %q returned no rows in the last %s", spec.Name, wEN)
		m.Summary = fmt.Sprintf("%q raporu %s aralığında hiç satır döndürmedi (koşul: rapor boş gelirse). Beklenen etkinlik görülmüyor olabilir.", spec.Name, span)
		m.SummaryEN = fmt.Sprintf("The %q report returned no rows for %s (condition: report comes back empty). Expected activity may be missing.", spec.Name, spanEN)
	} else {
		m.Title = fmt.Sprintf("Rapor dolu: %q son %s içinde %s satır döndürdü", spec.Name, wTR, countTR)
		m.TitleEN = fmt.Sprintf("Report has rows: %q returned %s in the last %s", spec.Name, rowsEN, wEN)
		m.Summary = fmt.Sprintf("%q raporu %s aralığında %s satır döndürdü (koşul: en az %s satır).", spec.Name, span, countTR, nTR(int64(minRows)))
		m.SummaryEN = fmt.Sprintf("The %q report returned %s for %s (condition: at least %s).", spec.Name, rowsEN, spanEN, enCount(minRows, "row", "rows"))
	}
	condTR, condEN := "Rapor dolu gelirse (en az "+nTR(int64(minRows))+" satır)", "Report returns rows (at least "+nEN(int64(minRows))+")"
	if cond == "empty" {
		condTR, condEN = "Rapor boş gelirse", "Report comes back empty"
	}
	m.Fields = []notify.Field{
		{Name: "Rapor", NameEN: "Report", Value: spec.Name},
		{Name: "Koşul", NameEN: "Condition", Value: condTR, ValueEN: condEN},
		{Name: "Zaman aralığı", NameEN: "Time window", Value: "son " + wTR + " (" + span + ")", ValueEN: "last " + wEN + " (" + spanEN + ")"},
		{Name: "Satır sayısı", NameEN: "Row count", Value: countTR, ValueEN: countEN},
	}
	shown := 0
	for i, row := range res.Rows {
		if i >= sample {
			break
		}
		var parts []string
		for j, c := range res.Cols {
			v := strings.TrimSpace(row[j])
			if v == "" {
				continue
			}
			parts = append(parts, c+": "+trunc(strings.Join(strings.Fields(v), " "), alertReportCellMax))
		}
		line := trunc(strings.Join(parts, " · "), alertReportRowMax)
		m.Fields = append(m.Fields, notify.Field{Name: fmt.Sprintf("Satır %d", i+1), NameEN: fmt.Sprintf("Row %d", i+1), Value: line})
		shown++
	}
	if rest := count - int64(shown); shown > 0 && rest > 0 {
		more, moreEN := fmt.Sprintf("+%d", rest), fmt.Sprintf("+%d", rest)
		if atLeast {
			more, moreEN = more+" ya da daha fazla", moreEN+" or more"
		}
		m.Fields = append(m.Fields, notify.Field{Name: "Diğer satırlar", NameEN: "More rows", Value: more + " (tamamı Raporlar ekranında)", ValueEN: moreEN + " (see the Reports page)"})
	}
	m.Evidence = map[string]any{"report_name": spec.Name, "condition": cond, "min_rows": minRows, "row_count": count, "row_count_at_least": atLeast,
		"window_minutes": window, "from": from.Format(time.RFC3339), "to": to.Format(time.RFC3339), "columns": res.Cols, "sample_rows": shown}
	out.Matches = []Match{m}
	return out, nil
}

// validateReportRule checks the report selected by the report rule and the permission at save.
func (e *AlertEngine) validateReportRule(ctx context.Context, r AlertRule) error {
	if !reportsEnabled(e) {
		return errL("rapor özelliği bu kurulumda devre dışı", "the reports feature is disabled on this installation")
	}
	_, err := e.resolveAlertReport(ctx, pStr(r.Params, "report_name", ""))
	return err
}

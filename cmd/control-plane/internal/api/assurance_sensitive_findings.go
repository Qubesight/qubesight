// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Sensitive Data > Sensitive data: all the sensitive columns found by the two discovery methods in a single list. The methods are separate and write to separate tables:
//   - Active scan (scan_findings): connects to the database with credentials and looks at the column names and sample values.
//   - Discovery from the logs (log_findings): derives from the column names and values in the monitored SQL texts; does not connect to the database.
// The list gives each finding's source, how it was found (the rule and the evidence kind) and when it was found (first and last seen); it is paged and
// all the rows that match the filter can be exported as CSV (it contains not the value but the masked shape or the matching word).

// SensitiveFinding is a row of the combined list.
type SensitiveFinding struct {
	Source      string    `json:"source"`   // scan | log
	Location    string    `json:"location"` // the scan target (name or server) or the asset in the log
	Engine      string    `json:"engine"`
	DB          string    `json:"db_name"`
	Object      string    `json:"object"` // schema.table (scan) or the object name in the log
	Column      string    `json:"column"` // "*": the value could not be bound to a column (log)
	RuleID      string    `json:"rule_id"`
	Rule        string    `json:"rule"`
	Label       string    `json:"label"`
	Level       string    `json:"level"`
	Score       int       `json:"score"`
	How         string    `json:"how"` // name | value | context
	Sampled     int       `json:"sampled"`
	Matches     int       `json:"matches"`
	Ratio       float64   `json:"ratio"`
	Matched     string    `json:"matched"`
	Regulations []string  `json:"regulations"`
	FirstSeen   time.Time `json:"first_seen"`
	LastSeen    time.Time `json:"last_seen"`
}

// SensitiveFindingFilter is the combined list filter.
type SensitiveFindingFilter struct {
	Q, Label, Level, How, Source, Sort string
	Dir                                string // asc | desc (if empty the column's natural direction: score and times descending, texts ascending)
	Limit, Offset                      int
	// From/To: the period in which the finding was seen intersects the window (last_seen >= From, first_seen <= To); if empty that end is not filtered.
	From, To time.Time
}

const sensitiveFindingsUnion = `SELECT 'scan' AS source, COALESCE(NULLIF(t.display_name, ''), t.host) AS location, t.engine AS engine, f.db_name AS db_name,
		CASE WHEN f.schema_name <> '' THEN f.schema_name || '.' || f.table_name ELSE f.table_name END AS object, f.column_name AS column_name,
		f.rule_id, f.rule_name, f.label, f.level, f.score, f.how, f.sampled, f.matches, f.ratio, f.matched, f.regulations, f.first_seen, f.last_seen
	FROM scan_findings f JOIN scan_targets t ON t.id = f.target_id WHERE f.column_name <> '' AND t.status <> 'ignored'
	UNION ALL
	SELECT 'log', COALESCE((SELECT NULLIF(st.display_name, '') FROM scan_targets st WHERE st.engine = log_findings.engine AND lower(st.asset) = lower(log_findings.asset) AND st.status <> 'ignored' ORDER BY st.id LIMIT 1), asset), engine, db_name, obj, column_name, rule_id, rule_name, label, level, score, how, sampled, matches, ratio, matched, regulations, first_seen, last_seen
	FROM log_findings`

// sensitiveFindingsSort: the sortable columns (clicking the table header) -> SQL expression and its natural direction. Only the keys in this list are accepted
// (the expression enters the query from here, not from the client).
var sensitiveFindingsSort = map[string]struct {
	expr string
	desc bool
}{
	"score":      {"score", true},
	"level":      {"score", true},
	"source":     {"source", false},
	"location":   {"lower(location)", false},
	"object":     {"lower(db_name || '.' || object)", false},
	"column":     {"lower(column_name)", false},
	"label":      {"label", false},
	"rule":       {"lower(rule_name)", false},
	"how":        {"how", false},
	"first_seen": {"first_seen", true},
	"last_seen":  {"last_seen", true},
}

// sensitiveFindingsOrder: the requested column and direction; a stable order on ties (so that rows do not shift between pages).
func sensitiveFindingsOrder(key, dir string) (string, bool) {
	if key == "" {
		key = "score"
	}
	c, ok := sensitiveFindingsSort[key]
	if !ok {
		return "", false
	}
	desc := c.desc
	switch dir {
	case "":
	case "asc":
		desc = false
	case "desc":
		desc = true
	default:
		return "", false
	}
	d := " ASC"
	if desc {
		d = " DESC"
	}
	return c.expr + d + ", score DESC, db_name, object, column_name, source, rule_id", true
}

func (f SensitiveFindingFilter) where() (string, []any, error) {
	var conds []string
	var args []any
	add := func(cond string, v any) {
		args = append(args, v)
		conds = append(conds, strings.ReplaceAll(cond, "?", "$"+strconv.Itoa(len(args))))
	}
	switch f.Source {
	case "", "scan", "log":
		if f.Source != "" {
			add("source = ?", f.Source)
		}
	default:
		return "", nil, fmt.Errorf("kaynak scan ya da log olmalı")
	}
	if f.Label != "" {
		add("label = ?", f.Label)
	}
	if f.Level != "" {
		add("level = ?", f.Level)
	}
	if f.How != "" {
		add("how = ?", f.How)
	}
	if !f.From.IsZero() {
		add("last_seen >= ?", f.From.UTC())
	}
	if !f.To.IsZero() {
		add("first_seen <= ?", f.To.UTC())
	}
	if q := strings.TrimSpace(f.Q); q != "" {
		args = append(args, "%"+strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(q)+"%")
		n := "$" + strconv.Itoa(len(args))
		conds = append(conds, "(object ILIKE "+n+" OR column_name ILIKE "+n+" OR db_name ILIKE "+n+" OR location ILIKE "+n+" OR rule_name ILIKE "+n+")")
	}
	if len(conds) == 0 {
		return "", args, nil
	}
	return " WHERE " + strings.Join(conds, " AND "), args, nil
}

// listSensitiveFindings returns the rows that match the filter and the total.
func (a *Assurance) listSensitiveFindings(ctx context.Context, f SensitiveFindingFilter) ([]SensitiveFinding, int64, error) {
	db := a.pg()
	if db == nil {
		return nil, 0, errScanNoDB
	}
	where, args, err := f.where()
	if err != nil {
		return nil, 0, sensitiveFindingsInputError{err}
	}
	order, ok := sensitiveFindingsOrder(f.Sort, f.Dir)
	if !ok {
		return nil, 0, sensitiveFindingsInputError{fmt.Errorf("geçersiz sıralama: sort (score, level, source, location, object, column, label, rule, how, first_seen, last_seen) ve dir (asc, desc)")}
	}
	if f.Limit <= 0 || f.Limit > 1000 {
		f.Limit = 100
	}
	if f.Offset < 0 {
		f.Offset = 0
	}
	from := " FROM (" + sensitiveFindingsUnion + ") AS u"
	var total int64
	if err := db.QueryRowContext(ctx, "SELECT count(*)"+from+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := db.QueryContext(ctx, fmt.Sprintf(`SELECT source, location, engine, db_name, object, column_name, rule_id, rule_name, label, level, score, how, sampled, matches, ratio, matched,
		regulations, first_seen, last_seen%s%s ORDER BY %s LIMIT %d OFFSET %d`, from, where, order, f.Limit, f.Offset), args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []SensitiveFinding{}
	for rows.Next() {
		var x SensitiveFinding
		var regs []byte
		if err := rows.Scan(&x.Source, &x.Location, &x.Engine, &x.DB, &x.Object, &x.Column, &x.RuleID, &x.Rule, &x.Label, &x.Level, &x.Score, &x.How, &x.Sampled, &x.Matches,
			&x.Ratio, &x.Matched, &regs, &x.FirstSeen, &x.LastSeen); err != nil {
			return nil, 0, err
		}
		_ = json.Unmarshal(regs, &x.Regulations)
		if x.Regulations == nil {
			x.Regulations = []string{}
		}
		x.FirstSeen, x.LastSeen = x.FirstSeen.UTC(), x.LastSeen.UTC()
		out = append(out, x)
	}
	return out, total, rows.Err()
}

type sensitiveFindingsInputError struct{ error }

func sensitiveFindingFilterFromRequest(r *http.Request) SensitiveFindingFilter {
	q := r.URL.Query()
	return SensitiveFindingFilter{Q: q.Get("q"), Label: q.Get("label"), Level: q.Get("level"), How: q.Get("how"), Source: q.Get("source"), Sort: q.Get("sort"), Dir: q.Get("dir"),
		Limit: queryInt(r, "limit", 100), Offset: queryInt(r, "offset", 0), From: parseTimeParam(q.Get("from")), To: parseTimeParam(q.Get("to"))}
}

func (a *Assurance) sensitiveFindingsErr(w http.ResponseWriter, err error) {
	var ie sensitiveFindingsInputError
	if errors.As(err, &ie) {
		writeJSONErrorFrom(w, http.StatusBadRequest, ie.error)
		return
	}
	log.Printf("[sensitive-findings] request failed: %v", err) // database details do not go to the client
	writeJSONErrorLoc(w, http.StatusInternalServerError, L("iç hata; ayrıntılar denetim düzlemi günlüğünde", "internal error; details are in the control-plane log"))
}

func (a *Assurance) handleSensitiveFindings(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, alertReaderRoles...); !ok {
		return
	}
	list, total, err := a.listSensitiveFindings(r.Context(), sensitiveFindingFilterFromRequest(r))
	if err != nil {
		a.sensitiveFindingsErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"total": total, "findings": list})
}

// sensitiveFindingsExportMax: the upper bound of the export (rows).
const sensitiveFindingsExportMax = 200000

// handleSensitiveFindingsExport streams all the rows that match the filter as CSV (no page limit) and writes the export to the audit record.
func (a *Assurance) handleSensitiveFindingsExport(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, alertReaderRoles...); !ok {
		return
	}
	f := sensitiveFindingFilterFromRequest(r)
	f.Limit, f.Offset = 1000, 0
	// The first page is read before writing: a filter error returns 400 without sending the header.
	page, total, err := a.listSensitiveFindings(r.Context(), f)
	if err != nil {
		a.sensitiveFindingsErr(w, err)
		return
	}
	name := fmt.Sprintf("qubesight_sensitive_data_%s.csv", time.Now().UTC().Format("20060102T150405Z"))
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, name))
	_, _ = w.Write([]byte("\xef\xbb\xbf"))
	cw := csv.NewWriter(w)
	_ = cw.Write([]string{"source", "location", "engine", "db_name", "object", "column", "label", "level", "score", "how", "rule_id", "rule", "matched", "sampled", "matches", "ratio",
		"regulations", "first_seen", "last_seen"})
	fs := csvFormulaSafe // object/column names come from the monitored systems
	written := 0
	for len(page) > 0 && written < sensitiveFindingsExportMax {
		for _, x := range page {
			_ = cw.Write([]string{x.Source, fs(x.Location), fs(x.Engine), fs(x.DB), fs(x.Object), fs(x.Column), x.Label, x.Level, strconv.Itoa(x.Score), x.How, fs(x.RuleID), fs(x.Rule),
				fs(x.Matched), strconv.Itoa(x.Sampled), strconv.Itoa(x.Matches), strconv.FormatFloat(x.Ratio, 'f', 1, 64), strings.Join(x.Regulations, " "),
				x.FirstSeen.Format(time.RFC3339), x.LastSeen.Format(time.RFC3339)})
			written++
		}
		cw.Flush()
		if len(page) < f.Limit {
			break
		}
		f.Offset += f.Limit
		if page, _, err = a.listSensitiveFindings(r.Context(), f); err != nil {
			log.Printf("[sensitive-findings] export was interrupted (%d rows): %v", written, err)
			break
		}
	}
	cw.Flush()
	if a.Audit != nil {
		a.auditReq(r, AuditCatExport, "sensitive_findings_exported", "success", "sensitive_findings", "", map[string]any{"rows": written, "total": total,
			"source": f.Source, "label": f.Label, "level": f.Level, "how": f.How, "q": f.Q})
	}
}

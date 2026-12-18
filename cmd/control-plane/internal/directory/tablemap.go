// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package directory

// Person sync from the database: maps the query result (columns + text rows) to account rows, compares it with the existing entries and applies it in a single
// transaction. The mapping rules are THE SAME as the CSV people list (header aliases, each identity a separate row, manager registry number/user name/e-mail).

import (
	"context"
	"errors"
	"sort"
	"strings"

	"github.com/lib/pq"
)

// MappingFields are the fields that can be mapped (the order is the order in the UI). There is no server / database type / client IP: the sync writes entries with a general scope.
var MappingFields = []string{"employee_no", "username", "db_user", "name", "first_name", "last_name", "mail", "department", "manager_ref", "manager_name", "manager_mail", "kind", "note"}

func isMappingField(f string) bool {
	for _, m := range MappingFields {
		if m == f {
			return true
		}
	}
	return false
}

// AutoMapping derives a field -> column mapping from the result column names (the same TR/EN header aliases as CSV); the first matching column goes into each field.
func AutoMapping(columns []string) map[string]string {
	out := map[string]string{}
	for _, c := range columns {
		f, ok := csvAliases[headerKey(c)]
		if !ok || !isMappingField(f) {
			continue
		}
		if _, dup := out[f]; !dup {
			out[f] = c
		}
	}
	return out
}

// EffectiveMapping applies the administrator's changes on top of the automatic mapping: an empty value means "do not use this field". An unknown field or a column
// not in the result is a ValidationError.
func EffectiveMapping(columns []string, override map[string]string) (map[string]string, error) {
	m := AutoMapping(columns)
	have := map[string]string{}
	for _, c := range columns {
		if _, ok := have[strings.ToLower(c)]; !ok {
			have[strings.ToLower(c)] = c
		}
	}
	for f, c := range override {
		if !isMappingField(f) {
			return nil, verr("mapping", "bilinmeyen eşleme alanı: "+f, "unknown mapping field: "+f)
		}
		c = strings.TrimSpace(c)
		if c == "" {
			delete(m, f)
			continue
		}
		real, ok := have[strings.ToLower(c)]
		if !ok {
			return nil, verr("mapping", "eşlemedeki sütun sorgu sonucunda yok: "+c, "the mapped column is not in the query result: "+c)
		}
		m[f] = real
	}
	_, a := m["employee_no"]
	_, b := m["username"]
	_, c := m["db_user"]
	if !a && !b && !c {
		return nil, verr("mapping", "sicil, kullanıcı adı ya da hesap sütunu bulunamadı: eşlemede en az birini seçin", "no employee number, username or account column found: map at least one")
	}
	return m, nil
}

// RowsFromTable converts the result rows to account rows (source "db"). The row number starts from 1 (the first data row is 1). Manager references
// are matched with the people in the same result.
func RowsFromTable(columns []string, data [][]string, mapping map[string]string) []CSVRow {
	idx := map[string]int{}
	for f, c := range mapping {
		for i, col := range columns {
			if strings.EqualFold(col, c) {
				idx[f] = i
				break
			}
		}
	}
	var rows []CSVRow
	for n, rec := range data {
		rec := rec
		get := func(f string) string {
			if i, ok := idx[f]; ok && i < len(rec) {
				return strings.TrimSpace(rec[i])
			}
			return ""
		}
		rows = append(rows, recordRows(n+1, SourceDB, get)...)
	}
	resolveManagers(rows)
	return rows
}

// SyncCounts are the counts of a sync.
type SyncCounts struct {
	Read      int  `json:"read"` // row in the result
	Create    int  `json:"create"`
	Update    int  `json:"update"`
	Unchanged int  `json:"unchanged"`
	Protected int  `json:"protected"` // an entry from manual/another source: not overwritten
	Errors    int  `json:"errors"`
	Removed   int  `json:"removed"` // NEWLY disappeared from the source, will be marked "gone"
	Truncated bool `json:"truncated"`
}

// SyncPlan is the preview of the sync and the apply input (computed with the same code).
type SyncPlan struct {
	Rows    []SyncRow  `json:"rows"`
	Counts  SyncCounts `json:"counts"`
	Removed []Account  `json:"removed"`
	// changes: the create/update/unchanged rows to be applied (error-free, not protected).
	changes []SyncChange
	gone    []Account
}

// SyncRow is a row of the preview table.
type SyncRow struct {
	Line    int     `json:"line"`
	Action  string  `json:"action"` // create | update | unchanged | protected | error
	Account Account `json:"account"`
	Error   string  `json:"error,omitempty"`
	ErrorEN string  `json:"error_en,omitempty"`
	Field   string  `json:"field,omitempty"`
}

// PlanSync compares the rows with the existing entries. srcID is the identity of this source: a db entry of another source (or without a source) is protected like "manual".
// Those that disappeared are marked only if the result was not truncated and at least one valid row arrived (so that a broken view does not make the whole directory "lost");
// the identity of a faulty row exists in the source, it is not counted as lost.
func PlanSync(rows []CSVRow, existing map[string]Account, srcID int64, sourceWins, truncated bool) SyncPlan {
	var p SyncPlan
	p.Counts.Read, p.Counts.Truncated = len(rows), truncated
	adj := make(map[string]Account, len(existing))
	for k, cur := range existing {
		if cur.Source == SourceDB && (cur.SourceID == nil || *cur.SourceID != srcID) {
			cur.Source = SourceManual // an entry of another source: this source does not overwrite it (except sourceWins)
		}
		adj[k] = cur
	}
	var valid []Account
	seen := map[string]int{}
	errKeys := map[string]bool{}
	byKey := map[string]int{} // the SyncRow index of the valid account
	for _, r := range rows {
		sr := SyncRow{Line: r.Line, Account: r.Account}
		k := r.Account.ScopeKey()
		switch {
		case r.Err != nil:
			sr.Action, sr.Error, sr.ErrorEN, sr.Field = ActionError, r.Err.TR, r.Err.EN, r.Err.Field
			if strings.TrimSpace(r.Account.DBUser) != "" {
				errKeys[r.Account.ScopeKey()] = true
			}
		default:
			if first, dup := seen[k]; dup {
				sr.Action = ActionError
				sr.Error = "aynı kimlik sonuçta daha önce geçti (satır " + itoa(first) + ")"
				sr.ErrorEN = "the same identity appeared earlier in the result (row " + itoa(first) + ")"
				sr.Field = "db_user"
				break
			}
			seen[k] = r.Line
			valid = append(valid, r.Account)
			sr.Action = "pending"
			byKey[r.Account.ScopeKey()] = len(p.Rows)
		}
		p.Rows = append(p.Rows, sr)
	}
	d := DiffSync(valid, adj, sourceWins)
	for _, ch := range d.Changes {
		i := byKey[ch.Account.ScopeKey()]
		p.Rows[i].Action = ch.Action
		p.Rows[i].Account = ch.Account
		if ch.Before != nil {
			p.Rows[i].Account.ID = ch.Before.ID
		}
		if ch.Action != "protected" {
			p.changes = append(p.changes, ch)
		}
	}
	p.Counts.Create, p.Counts.Update, p.Counts.Unchanged, p.Counts.Protected = d.Create, d.Update, d.Unchanged, d.Protected
	for _, sr := range p.Rows {
		if sr.Action == ActionError {
			p.Counts.Errors++
		}
	}
	if !truncated && len(valid) > 0 {
		for _, cur := range d.Removed {
			if errKeys[cur.ScopeKey()] || cur.SourceState == "gone" {
				continue
			}
			p.gone = append(p.gone, cur)
		}
	}
	sort.Slice(p.gone, func(i, j int) bool { return strings.ToLower(p.gone[i].DBUser) < strings.ToLower(p.gone[j].DBUser) })
	p.Counts.Removed = len(p.gone)
	p.Removed = p.gone
	if p.Removed == nil {
		p.Removed = []Account{}
	}
	if p.Rows == nil {
		p.Rows = []SyncRow{}
	}
	return p
}

// ApplySync applies the plan in a single transaction: new entries are added, changed ones updated (source "db", source_id this source), the source state of the unchanged ones becomes "ok"
// (a person who comes back leaves "gone"), the disappeared ones are marked "gone" (not deleted). Manual entries are not touched (they are not in the plan anyway).
func (s *Store) ApplySync(ctx context.Context, srcID int64, p SyncPlan, actor string) (ImportOutcome, int, error) {
	var out ImportOutcome
	gone := 0
	db, err := s.conn()
	if err != nil {
		return out, 0, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return out, 0, err
	}
	defer tx.Rollback() //nolint:errcheck
	var touch []int64
	for _, ch := range p.changes {
		a := ch.Account
		a.Source, a.SourceID = SourceDB, &srcID
		if err := Normalize(&a); err != nil {
			return out, 0, err
		}
		switch ch.Action {
		case ActionCreate:
			if _, err := insertAccount(ctx, tx, a, actor); err != nil {
				return out, 0, err
			}
			out.Created++
		case ActionUpdate:
			if ch.Before == nil {
				return out, 0, errors.New("directory: update without a current row")
			}
			if _, err := updateAccount(ctx, tx, ch.Before.ID, a, actor); err != nil {
				return out, 0, err
			}
			out.Updated++
		case ActionUnchanged:
			if ch.Before != nil {
				touch = append(touch, ch.Before.ID)
			}
			out.Unchanged++
		}
	}
	if len(touch) > 0 {
		if _, err := tx.ExecContext(ctx, `UPDATE account_directory SET source_state='ok', source_checked_at=NOW() WHERE id = ANY($1) AND deleted_at IS NULL`, pq.Array(touch)); err != nil {
			return out, 0, err
		}
	}
	for _, g := range p.gone {
		res, err := tx.ExecContext(ctx, `UPDATE account_directory SET source_state='gone', source_checked_at=NOW() WHERE id=$1 AND deleted_at IS NULL AND source='db' AND source_id=$2`, g.ID, srcID)
		if err != nil {
			return out, 0, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			gone++
			g.SourceState = "gone"
			if err := recordEvent(ctx, tx, g.ID, "source_gone", actor, &g, &g); err != nil {
				return out, 0, err
			}
		}
	}
	return out, gone, tx.Commit()
}

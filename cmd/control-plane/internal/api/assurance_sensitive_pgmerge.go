// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/sensitive"
)

// PostgreSQL default-schema duplicates (2.0.111, finding F6).
//
// Before 2.0.111 a PostgreSQL table appeared under two catalog keys: "public.customers" (pgaudit DDL lines carry the schema) and
// "customers" (names parsed from DML/SELECT). Reads now map every PostgreSQL name to the canonical key (sensitive.CanonicalObject /
// canonObjSQL), so new state is written once. mergePGSchemaDuplicates folds the state that already exists under the legacy key into
// the canonical key. It is idempotent and runs at the start of every Reclassify (no migration, schema unchanged); once nothing is
// left under a legacy key it only costs one ClickHouse and one PostgreSQL lookup.
//
// Which keys are legacy: (db, "public.x") seen in dash_object_access ONLY with engine POSTGRESQL, plus log_findings rows whose engine
// is POSTGRESQL. Names seen on any other engine are never touched.
//
// Merge rules (nothing is dropped that carries a decision):
//   - sensitive_catalog: higher level/score, union of labels/regulations/evidence; a manual label (source=manual) wins over
//     automatic ones and keeps its note/author; first_seen = earliest, last_seen = latest, events summed.
//   - qs_group_objects (per group): a pinned member (source=manual) wins; still "new" only if both were new; the latest review is
//     kept; higher level, union of labels/regulations.
//   - qs_group_exclusions (false positive): kept under the canonical key. If the same group then has both a member and an
//     exclusion for the table: a pinned member wins over the exclusion, the exclusion wins over a rule (catalog) member.
//   - sens_ai_verdicts (source=log): the row with a user decision wins (latest decision if both); otherwise the latest review.
//     sens_ai_run_items (source=log) are renamed.
//   - log_findings: the stronger evidence per (column, rule) is kept.
//   - sensitivity_rule_exceptions for log findings: renamed (source=log) or copied for log findings (source='*', the original
//     still applies to scan findings, which are schema-qualified by design).
//   - qs_group_history is an audit trail and is not rewritten.

// pgMergeResult counts what mergePGSchemaDuplicates changed.
type pgMergeResult struct {
	Keys        int `json:"keys"`
	Catalog     int `json:"catalog"`
	Groups      int `json:"groups"`
	Exclusions  int `json:"exclusions"`
	Verdicts    int `json:"verdicts"`
	LogFindings int `json:"log_findings"`
	Exceptions  int `json:"exceptions"`
}

func (r pgMergeResult) changed() bool {
	return r.Catalog+r.Groups+r.Exclusions+r.Verdicts+r.LogFindings+r.Exceptions > 0
}

// canonicalPGKey maps a name a caller passes in (API client, older UI page) to the catalog key: "public.x" becomes "x" when the
// object is known as PostgreSQL (seen only with engine POSTGRESQL in dash_object_access, or in a PostgreSQL log finding). Anything
// else, and any lookup error, returns the name unchanged.
func (s *SensitiveService) canonicalPGKey(ctx context.Context, dbName, obj string) string {
	c := sensitive.StripPGDefaultSchema(obj)
	if c == obj {
		return obj
	}
	if s.gm != nil && s.gm.Repo != nil && s.gm.Repo.Conn != nil {
		var pgN, otherN uint64
		if err := s.gm.Repo.Conn.QueryRow(ctx, `SELECT countIf(engine = 'POSTGRESQL'), countIf(engine != 'POSTGRESQL') FROM dash_object_access WHERE db_name = ? AND obj = ?`,
			dbName, obj).Scan(&pgN, &otherN); err == nil && pgN > 0 && otherN == 0 {
			return c
		}
	}
	if db := s.pg(); db != nil {
		var ok bool
		if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM log_findings WHERE db_name=$1 AND obj IN ($2, $3) AND upper(engine) IN ('POSTGRESQL','POSTGRES'))`,
			dbName, obj, c).Scan(&ok); err == nil && ok {
			return c
		}
	}
	return obj
}

type pgLegacyKey struct{ db, legacy, canon string }

// pgLegacyKeys lists (db, "public.x") keys that belong to PostgreSQL.
func (s *SensitiveService) pgLegacyKeys(ctx context.Context, db *sql.DB) ([]pgLegacyKey, error) {
	seen := map[[2]string]bool{}
	var out []pgLegacyKey
	add := func(d, o string) {
		c := sensitive.StripPGDefaultSchema(o)
		if c == o || c == "" || seen[[2]string{d, o}] {
			return
		}
		seen[[2]string{d, o}] = true
		out = append(out, pgLegacyKey{db: d, legacy: o, canon: c})
	}
	if s.gm != nil && s.gm.Repo != nil && s.gm.Repo.Conn != nil {
		rows, err := s.gm.Repo.Conn.Query(ctx, `SELECT db_name, obj FROM dash_object_access WHERE match(obj, ?)
			GROUP BY db_name, obj HAVING countIf(engine != 'POSTGRESQL') = 0`, sensitive.PGDefaultSchemaPattern)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var d, o string
			if err := rows.Scan(&d, &o); err != nil {
				rows.Close()
				return nil, err
			}
			add(d, o)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	rows, err := db.QueryContext(ctx, `SELECT DISTINCT db_name, obj FROM log_findings WHERE upper(engine) IN ('POSTGRESQL','POSTGRES') AND obj ILIKE '%public%.%'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var d, o string
		if err := rows.Scan(&d, &o); err != nil {
			return nil, err
		}
		add(d, o)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, nil
	}
	// Keep only keys that still have state under the legacy name (the legacy names stay in dash_object_access history, so without
	// this filter every Reclassify would walk all of them).
	present := map[[2]string]bool{}
	pr, err := db.QueryContext(ctx, `SELECT db_name, obj FROM sensitive_catalog WHERE obj ILIKE '%public%.%'
		UNION SELECT db_name, obj FROM qs_group_objects WHERE obj ILIKE '%public%.%'
		UNION SELECT db_name, obj FROM qs_group_exclusions WHERE obj ILIKE '%public%.%'
		UNION SELECT db_name, obj FROM log_findings WHERE obj ILIKE '%public%.%'
		UNION SELECT db_name, object FROM sens_ai_verdicts WHERE source='log' AND object ILIKE '%public%.%'
		UNION SELECT db_name, object FROM sens_ai_run_items WHERE source='log' AND object ILIKE '%public%.%'
		UNION SELECT db_name, object FROM sensitivity_rule_exceptions WHERE source IN ('log','*') AND object ILIKE '%public%.%'`)
	if err != nil {
		return nil, err
	}
	for pr.Next() {
		var d, o string
		if err := pr.Scan(&d, &o); err != nil {
			pr.Close()
			return nil, err
		}
		present[[2]string{strings.ToLower(d), strings.ToLower(o)}] = true
	}
	pr.Close()
	if err := pr.Err(); err != nil {
		return nil, err
	}
	kept := out[:0]
	for _, k := range out {
		if present[[2]string{strings.ToLower(k.db), strings.ToLower(k.legacy)}] {
			kept = append(kept, k)
		}
	}
	out = kept
	sort.Slice(out, func(i, j int) bool {
		if out[i].db != out[j].db {
			return out[i].db < out[j].db
		}
		return out[i].legacy < out[j].legacy
	})
	return out, nil
}

// mergePGSchemaDuplicates folds legacy "public.x" PostgreSQL state into the canonical key (see the file comment). One transaction.
func (s *SensitiveService) mergePGSchemaDuplicates(ctx context.Context) (pgMergeResult, error) {
	var res pgMergeResult
	db := s.pg()
	if db == nil {
		return res, errSensitiveNoDB
	}
	keys, err := s.pgLegacyKeys(ctx, db)
	if err != nil || len(keys) == 0 {
		return res, err
	}
	res.Keys = len(keys)
	s.groupMu.Lock()
	defer s.groupMu.Unlock()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return res, err
	}
	defer tx.Rollback()
	for _, k := range keys {
		steps := []struct {
			name string
			fn   func(context.Context, *sql.Tx, pgLegacyKey) (int, error)
			n    *int
		}{
			{"sensitive_catalog", pgMergeCatalog, &res.Catalog},
			{"qs_group_objects", pgMergeGroups, &res.Groups},
			{"qs_group_exclusions", pgMergeExclusions, &res.Exclusions},
			{"sens_ai_verdicts", pgMergeVerdicts, &res.Verdicts},
			{"log_findings", pgMergeLogFindings, &res.LogFindings},
			{"sensitivity_rule_exceptions", pgMergeExceptions, &res.Exceptions},
		}
		for _, st := range steps {
			n, err := st.fn(ctx, tx, k)
			if err != nil {
				return res, fmt.Errorf("%s %s.%s: %w", st.name, k.db, k.legacy, err)
			}
			*st.n += n
		}
	}
	if err := tx.Commit(); err != nil {
		return res, err
	}
	if res.changed() {
		log.Printf("[sensitive] PostgreSQL public-schema duplicates merged: %+v", res)
	}
	return res, nil
}

type pgCatRow struct {
	level, source, objType, setBy, note string
	score                               int
	labels, regs                        []string
	basis                               []sensitive.Evidence
	first, last                         sql.NullTime
	events                              int64
}

func pgLoadCatRow(ctx context.Context, tx *sql.Tx, dbName, obj string) (*pgCatRow, error) {
	var r pgCatRow
	var lab, reg, bas []byte
	err := tx.QueryRowContext(ctx, `SELECT level, score, labels, regulations, basis, source, object_type, set_by, note, first_seen, last_seen, events
		FROM sensitive_catalog WHERE db_name=$1 AND obj=$2 FOR UPDATE`, dbName, obj).
		Scan(&r.level, &r.score, &lab, &reg, &bas, &r.source, &r.objType, &r.setBy, &r.note, &r.first, &r.last, &r.events)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(lab, &r.labels)
	_ = json.Unmarshal(reg, &r.regs)
	_ = json.Unmarshal(bas, &r.basis)
	return &r, nil
}

func catalogSourceRank(src string) int {
	switch src {
	case "manual":
		return 4
	case "scan":
		return 3
	case "log":
		return 2
	case "auto":
		return 1
	}
	return 0
}

func minNullTime(a, b sql.NullTime) sql.NullTime {
	if !a.Valid || (b.Valid && b.Time.Before(a.Time)) {
		return b
	}
	return a
}

func maxNullTime(a, b sql.NullTime) sql.NullTime {
	if !a.Valid || (b.Valid && b.Time.After(a.Time)) {
		return b
	}
	return a
}

// mergeCatRows combines the legacy row into the canonical one (pure; unit-tested).
func mergeCatRows(c, l pgCatRow) pgCatRow {
	ra := sensitive.Result{Level: c.level, Score: c.score, Labels: c.labels, Regulations: c.regs, Basis: c.basis}
	rb := sensitive.Result{Level: l.level, Score: l.score, Labels: l.labels, Regulations: l.regs, Basis: l.basis}
	m := mergeResults(ra, rb)
	out := c
	out.level, out.score, out.labels, out.regs, out.basis = m.Level, m.Score, m.Labels, m.Regulations, m.Basis
	// Source: manual > scan > log > auto. A manual label keeps its author and note.
	win := c
	if catalogSourceRank(l.source) > catalogSourceRank(c.source) ||
		(l.source == c.source && sensitive.LevelRank(l.level) > sensitive.LevelRank(c.level)) {
		win = l
	}
	out.source, out.setBy, out.note = win.source, win.setBy, win.note
	if c.source == "manual" && l.source == "manual" && c.note != l.note && c.note != "" && l.note != "" {
		other := c.note
		if win.note == c.note {
			other = l.note
		}
		out.note = win.note + " | " + other
	}
	if out.objType == "" {
		out.objType = l.objType
	}
	out.first, out.last = minNullTime(c.first, l.first), maxNullTime(c.last, l.last)
	out.events = c.events + l.events
	return out
}

func pgMergeCatalog(ctx context.Context, tx *sql.Tx, k pgLegacyKey) (int, error) {
	l, err := pgLoadCatRow(ctx, tx, k.db, k.legacy)
	if err != nil || l == nil {
		return 0, err
	}
	c, err := pgLoadCatRow(ctx, tx, k.db, k.canon)
	if err != nil {
		return 0, err
	}
	if c == nil {
		_, err := tx.ExecContext(ctx, `UPDATE sensitive_catalog SET obj=$3, updated_at=NOW() WHERE db_name=$1 AND obj=$2`, k.db, k.legacy, k.canon)
		return 1, err
	}
	m := mergeCatRows(*c, *l)
	lab, _ := json.Marshal(nonNilStrings(m.labels))
	reg, _ := json.Marshal(nonNilStrings(m.regs))
	if m.basis == nil {
		m.basis = []sensitive.Evidence{}
	}
	bas, _ := json.Marshal(m.basis)
	if _, err := tx.ExecContext(ctx, `UPDATE sensitive_catalog SET level=$3, score=$4, labels=$5, regulations=$6, basis=$7, source=$8, object_type=$9, set_by=$10, note=$11,
		first_seen=$12, last_seen=$13, events=$14, updated_at=NOW() WHERE db_name=$1 AND obj=$2`,
		k.db, k.canon, m.level, m.score, string(lab), string(reg), string(bas), m.source, m.objType, m.setBy, m.note, m.first, m.last, m.events); err != nil {
		return 0, err
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM sensitive_catalog WHERE db_name=$1 AND obj=$2`, k.db, k.legacy)
	return 1, err
}

type pgGroupMember struct {
	source, level, addedBy, reviewedBy string
	labels, regs                       []string
	addedAt                            time.Time
	reviewedAt                         sql.NullTime
	isNew                              bool
}

func pgLoadMembers(ctx context.Context, tx *sql.Tx, dbName, obj string) (map[int64]pgGroupMember, error) {
	rows, err := tx.QueryContext(ctx, `SELECT group_id, source, level, labels, regulations, added_at, added_by, is_new, reviewed_by, reviewed_at
		FROM qs_group_objects WHERE db_name=$1 AND obj=$2 FOR UPDATE`, dbName, obj)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]pgGroupMember{}
	for rows.Next() {
		var id int64
		var m pgGroupMember
		var lab, reg []byte
		if err := rows.Scan(&id, &m.source, &m.level, &lab, &reg, &m.addedAt, &m.addedBy, &m.isNew, &m.reviewedBy, &m.reviewedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(lab, &m.labels)
		_ = json.Unmarshal(reg, &m.regs)
		out[id] = m
	}
	return out, rows.Err()
}

// mergeGroupMembers combines two memberships of the same group (pure; unit-tested).
func mergeGroupMembers(c, l pgGroupMember) pgGroupMember {
	out := c
	if l.source == groupSourceManual && c.source != groupSourceManual {
		out.source, out.addedBy = l.source, l.addedBy
	}
	if l.addedAt.Before(c.addedAt) && out.source == l.source {
		out.addedAt = l.addedAt
	}
	out.isNew = c.isNew && l.isNew
	if l.reviewedAt.Valid && (!c.reviewedAt.Valid || l.reviewedAt.Time.After(c.reviewedAt.Time)) {
		out.reviewedAt, out.reviewedBy = l.reviewedAt, l.reviewedBy
	}
	if sensitive.LevelRank(l.level) > sensitive.LevelRank(c.level) {
		out.level = l.level
	}
	out.labels = unionStrings(c.labels, l.labels)
	out.regs = unionStrings(c.regs, l.regs)
	return out
}

func pgMergeGroups(ctx context.Context, tx *sql.Tx, k pgLegacyKey) (int, error) {
	legacy, err := pgLoadMembers(ctx, tx, k.db, k.legacy)
	if err != nil || len(legacy) == 0 {
		return 0, err
	}
	canon, err := pgLoadMembers(ctx, tx, k.db, k.canon)
	if err != nil {
		return 0, err
	}
	n := 0
	for gid, l := range legacy {
		c, ok := canon[gid]
		if !ok {
			if _, err := tx.ExecContext(ctx, `UPDATE qs_group_objects SET obj=$4 WHERE group_id=$1 AND db_name=$2 AND obj=$3`, gid, k.db, k.legacy, k.canon); err != nil {
				return n, err
			}
			n++
			continue
		}
		m := mergeGroupMembers(c, l)
		lab, _ := json.Marshal(nonNilStrings(m.labels))
		reg, _ := json.Marshal(nonNilStrings(m.regs))
		if _, err := tx.ExecContext(ctx, `UPDATE qs_group_objects SET source=$4, level=$5, labels=$6, regulations=$7, added_at=$8, added_by=$9, is_new=$10, reviewed_by=$11, reviewed_at=$12
			WHERE group_id=$1 AND db_name=$2 AND obj=$3`, gid, k.db, k.canon, m.source, m.level, string(lab), string(reg), m.addedAt, m.addedBy, m.isNew, m.reviewedBy, m.reviewedAt); err != nil {
			return n, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM qs_group_objects WHERE group_id=$1 AND db_name=$2 AND obj=$3`, gid, k.db, k.legacy); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

func pgMergeExclusions(ctx context.Context, tx *sql.Tx, k pgLegacyKey) (int, error) {
	rows, err := tx.QueryContext(ctx, `SELECT group_id FROM qs_group_exclusions WHERE db_name=$1 AND obj=$2`, k.db, k.legacy)
	if err != nil {
		return 0, err
	}
	var gids []int64
	for rows.Next() {
		var g int64
		if err := rows.Scan(&g); err != nil {
			rows.Close()
			return 0, err
		}
		gids = append(gids, g)
	}
	rows.Close()
	n := 0
	for _, gid := range gids {
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM qs_group_exclusions WHERE group_id=$1 AND db_name=$2 AND obj=$3)`, gid, k.db, k.canon).Scan(&exists); err != nil {
			return n, err
		}
		if exists {
			_, err = tx.ExecContext(ctx, `DELETE FROM qs_group_exclusions WHERE group_id=$1 AND db_name=$2 AND obj=$3`, gid, k.db, k.legacy)
		} else {
			_, err = tx.ExecContext(ctx, `UPDATE qs_group_exclusions SET obj=$4 WHERE group_id=$1 AND db_name=$2 AND obj=$3`, gid, k.db, k.legacy, k.canon)
		}
		if err != nil {
			return n, err
		}
		n++
		// Member and exclusion for the same table in one group: a pinned member wins; otherwise the false-positive decision wins.
		var src string
		err := tx.QueryRowContext(ctx, `SELECT source FROM qs_group_objects WHERE group_id=$1 AND db_name=$2 AND obj=$3`, gid, k.db, k.canon).Scan(&src)
		if err == sql.ErrNoRows {
			continue
		}
		if err != nil {
			return n, err
		}
		if src == groupSourceManual {
			_, err = tx.ExecContext(ctx, `DELETE FROM qs_group_exclusions WHERE group_id=$1 AND db_name=$2 AND obj=$3`, gid, k.db, k.canon)
		} else {
			_, err = tx.ExecContext(ctx, `DELETE FROM qs_group_objects WHERE group_id=$1 AND db_name=$2 AND obj=$3`, gid, k.db, k.canon)
		}
		if err != nil {
			return n, err
		}
	}
	return n, nil
}

type pgVerdict struct {
	decision             string
	decidedAt, reviewdAt sql.NullTime
}

// verdictPreferLegacy: which of two AI verdicts for the same finding to keep (pure; unit-tested). A user decision wins; the latest
// decision if both have one; otherwise the latest review.
func verdictPreferLegacy(c, l pgVerdict) bool {
	cd, ld := c.decision != "", l.decision != ""
	switch {
	case ld && !cd:
		return true
	case cd && !ld:
		return false
	case cd && ld:
		return l.decidedAt.Valid && (!c.decidedAt.Valid || l.decidedAt.Time.After(c.decidedAt.Time))
	}
	return l.reviewdAt.Valid && (!c.reviewdAt.Valid || l.reviewdAt.Time.After(c.reviewdAt.Time))
}

func pgMergeVerdicts(ctx context.Context, tx *sql.Tx, k pgLegacyKey) (int, error) {
	if _, err := tx.ExecContext(ctx, `UPDATE sens_ai_run_items SET object=$3 WHERE source='log' AND db_name=$1 AND object=$2`, k.db, k.legacy, k.canon); err != nil {
		return 0, err
	}
	load := func(obj string) (map[[2]string]pgVerdict, error) {
		rows, err := tx.QueryContext(ctx, `SELECT column_name, rule_id, decision, decided_at, reviewed_at FROM sens_ai_verdicts WHERE source='log' AND db_name=$1 AND object=$2 FOR UPDATE`, k.db, obj)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := map[[2]string]pgVerdict{}
		for rows.Next() {
			var col, rule string
			var v pgVerdict
			if err := rows.Scan(&col, &rule, &v.decision, &v.decidedAt, &v.reviewdAt); err != nil {
				return nil, err
			}
			out[[2]string{col, rule}] = v
		}
		return out, rows.Err()
	}
	legacy, err := load(k.legacy)
	if err != nil || len(legacy) == 0 {
		return 0, err
	}
	canon, err := load(k.canon)
	if err != nil {
		return 0, err
	}
	n := 0
	for ck, l := range legacy {
		if c, ok := canon[ck]; ok {
			if verdictPreferLegacy(c, l) {
				if _, err := tx.ExecContext(ctx, `DELETE FROM sens_ai_verdicts WHERE source='log' AND db_name=$1 AND object=$2 AND column_name=$3 AND rule_id=$4`, k.db, k.canon, ck[0], ck[1]); err != nil {
					return n, err
				}
			} else {
				if _, err := tx.ExecContext(ctx, `DELETE FROM sens_ai_verdicts WHERE source='log' AND db_name=$1 AND object=$2 AND column_name=$3 AND rule_id=$4`, k.db, k.legacy, ck[0], ck[1]); err != nil {
					return n, err
				}
				n++
				continue
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE sens_ai_verdicts SET object=$3 WHERE source='log' AND db_name=$1 AND object=$2 AND column_name=$4 AND rule_id=$5`, k.db, k.legacy, k.canon, ck[0], ck[1]); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

const pgLevelRankSQL = `CASE %s WHEN 'critical' THEN 4 WHEN 'high' THEN 3 WHEN 'medium' THEN 2 WHEN 'low' THEN 1 ELSE 0 END`

func pgMergeLogFindings(ctx context.Context, tx *sql.Tx, k pgLegacyKey) (int, error) {
	if _, err := tx.ExecContext(ctx, `UPDATE log_findings c SET score=GREATEST(c.score, l.score), sampled=GREATEST(c.sampled, l.sampled), matches=GREATEST(c.matches, l.matches),
		ratio=GREATEST(c.ratio, l.ratio), statements=GREATEST(c.statements, l.statements),
		level=CASE WHEN `+fmt.Sprintf(pgLevelRankSQL, "l.level")+` > `+fmt.Sprintf(pgLevelRankSQL, "c.level")+` THEN l.level ELSE c.level END,
		regulations=(SELECT COALESCE(jsonb_agg(DISTINCT v), '[]'::jsonb) FROM jsonb_array_elements(c.regulations || l.regulations) v),
		first_seen=LEAST(c.first_seen, l.first_seen), last_seen=GREATEST(c.last_seen, l.last_seen)
		FROM log_findings l WHERE l.db_name=$1 AND l.obj=$2 AND c.db_name=$1 AND c.obj=$3 AND c.column_name=l.column_name AND c.rule_id=l.rule_id`, k.db, k.legacy, k.canon); err != nil {
		return 0, err
	}
	r1, err := tx.ExecContext(ctx, `DELETE FROM log_findings l WHERE l.db_name=$1 AND l.obj=$2 AND EXISTS (SELECT 1 FROM log_findings c WHERE c.db_name=$1 AND c.obj=$3
		AND c.column_name=l.column_name AND c.rule_id=l.rule_id)`, k.db, k.legacy, k.canon)
	if err != nil {
		return 0, err
	}
	r2, err := tx.ExecContext(ctx, `UPDATE log_findings SET obj=$3 WHERE db_name=$1 AND obj=$2`, k.db, k.legacy, k.canon)
	if err != nil {
		return 0, err
	}
	a, _ := r1.RowsAffected()
	b, _ := r2.RowsAffected()
	return int(a + b), nil
}

func pgMergeExceptions(ctx context.Context, tx *sql.Tx, k pgLegacyKey) (int, error) {
	// source='*': a log-only copy under the canonical name (the original keeps matching schema-qualified scan findings).
	r1, err := tx.ExecContext(ctx, `INSERT INTO sensitivity_rule_exceptions (rule_id, source, db_name, object, column_name, reason, matched, created_by, created_at)
		SELECT rule_id, 'log', db_name, $3, column_name, reason, matched, created_by, created_at FROM sensitivity_rule_exceptions
		WHERE source='*' AND lower(db_name)=lower($1) AND lower(object)=lower($2)
		ON CONFLICT (rule_id, source, db_name, object, column_name) DO NOTHING`, k.db, k.legacy, k.canon)
	if err != nil {
		return 0, err
	}
	r2, err := tx.ExecContext(ctx, `DELETE FROM sensitivity_rule_exceptions e WHERE e.source='log' AND lower(e.db_name)=lower($1) AND lower(e.object)=lower($2)
		AND EXISTS (SELECT 1 FROM sensitivity_rule_exceptions c WHERE c.rule_id=e.rule_id AND c.source='log' AND c.db_name=e.db_name AND lower(c.object)=lower($3) AND c.column_name=e.column_name)`,
		k.db, k.legacy, k.canon)
	if err != nil {
		return 0, err
	}
	r3, err := tx.ExecContext(ctx, `UPDATE sensitivity_rule_exceptions SET object=$3 WHERE source='log' AND lower(db_name)=lower($1) AND lower(object)=lower($2)`, k.db, k.legacy, k.canon)
	if err != nil {
		return 0, err
	}
	a, _ := r1.RowsAffected()
	b, _ := r2.RowsAffected()
	c, _ := r3.RowsAffected()
	return int(a + b + c), nil
}

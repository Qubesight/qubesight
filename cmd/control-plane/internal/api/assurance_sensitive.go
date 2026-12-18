// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lib/pq"
	"github.com/qubesight/control-plane/internal/sensitive"
)

// Sensitive data catalogue: the sensitivity of the monitored database objects (tables/collections), together with the evidence of "on what basis"
// it was found. Automatic classification (rule-based) and manual labelling work
// together; the manual label always takes priority. The catalogue is kept in PostgreSQL and mirrored in ClickHouse
// (qs_sensitive_objects) for the alarm rules.

// CatalogEntry is a row of the catalogue.
type CatalogEntry struct {
	DBName      string               `json:"db_name"`
	Object      string               `json:"object"`
	Level       string               `json:"level"`
	Score       int                  `json:"score"`
	Labels      []string             `json:"labels"`
	Regulations []string             `json:"regulations"`
	Basis       []sensitive.Evidence `json:"basis"`
	Source      string               `json:"source"` // auto | manual | scan | log
	ObjectType  string               `json:"object_type"`
	SetBy       string               `json:"set_by"`
	Note        string               `json:"note"`
	FirstSeen   *time.Time           `json:"first_seen"`
	LastSeen    *time.Time           `json:"last_seen"`
	Events      int64                `json:"events"`
	UpdatedAt   time.Time            `json:"updated_at"`
}

// SensitiveService manages the catalogue.
type SensitiveService struct {
	gm   *GuardiumManager
	mu   sync.Mutex
	scan *ScanService // scan findings are merged in the catalogue (nil: no scan)
	// discovery findings from the logs are merged in the catalogue (nil: no log discovery)
	logmine *LogMiner
	// groupMu serialises the membership update (SyncGroups) of the sensitive data groups.
	groupMu sync.Mutex
	// nd: the timed cache of the set of objects that hold no data (assurance_sensitive_nondata.go).
	ndMu sync.Mutex
	nd   *nonDataCache
}

func NewSensitiveService(gm *GuardiumManager) *SensitiveService { return &SensitiveService{gm: gm} }

var errSensitiveNoDB = errors.New("hassas veri kataloğu için PostgreSQL gerekli")

// RuleInfo is a rule list row.
type RuleInfo struct {
	sensitive.Rule
	Enabled bool `json:"enabled"`
	BuiltIn bool `json:"built_in"`
	// Overridden: the content of a built-in rule was changed by the administrator (the saved content is in effect instead of the code definition; deleted with "return to default").
	Overridden bool `json:"overridden"`
	// Exceptions: the columns/tables to which the rule is not applied (from false alarm marking). Filled only in the rule list.
	Exceptions []RuleException `json:"exceptions,omitempty"`
}

func (s *SensitiveService) pg() *sql.DB { return s.gm.getDB() }

// Rules returns the enabled rule set: built-ins (excluding the disabled ones) + custom rules.
func (s *SensitiveService) Rules(ctx context.Context) ([]sensitive.Rule, error) {
	infos, err := s.RuleList(ctx)
	if err != nil {
		return nil, err
	}
	var out []sensitive.Rule
	for _, r := range infos {
		if r.Enabled {
			out = append(out, r.Rule)
		}
	}
	return out, nil
}

// RuleList gives all the rules (built-in + custom) with their enabled state.
func (s *SensitiveService) RuleList(ctx context.Context) ([]RuleInfo, error) {
	db := s.pg()
	if db == nil {
		return nil, errSensitiveNoDB
	}
	disabled := map[string]bool{}
	overrides := map[string]sensitive.Rule{}
	var custom []RuleInfo
	rows, err := db.QueryContext(ctx, `SELECT id, name, label, weight, tokens, prefixes, regulations, description, enabled, built_in,
		target, kind, pattern, list_values, validator, min_ratio, min_matches, name_hints, match_mode, overridden FROM sensitivity_rules ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var ri RuleInfo
		var tok, pre, reg, vals, hints []byte
		if err := rows.Scan(&ri.ID, &ri.Name, &ri.Label, &ri.Weight, &tok, &pre, &reg, &ri.Description, &ri.Enabled, &ri.BuiltIn,
			&ri.Target, &ri.Kind, &ri.Pattern, &vals, &ri.Validator, &ri.MinRatio, &ri.MinMatches, &hints, &ri.Match, &ri.Overridden); err != nil {
			return nil, err
		}
		if ri.BuiltIn {
			if !ri.Enabled {
				disabled[ri.ID] = true
			}
			if ri.Overridden {
				var o sensitive.Rule
				o.Weight, o.Pattern, o.MinRatio, o.MinMatches, o.Match = ri.Weight, ri.Pattern, ri.MinRatio, ri.MinMatches, ri.Match
				_ = json.Unmarshal(tok, &o.Tokens)
				_ = json.Unmarshal(pre, &o.Prefixes)
				_ = json.Unmarshal(vals, &o.Values)
				_ = json.Unmarshal(hints, &o.NameHints)
				overrides[ri.ID] = o
			}
			continue
		}
		_ = json.Unmarshal(tok, &ri.Tokens)
		_ = json.Unmarshal(pre, &ri.Prefixes)
		_ = json.Unmarshal(reg, &ri.Regulations)
		_ = json.Unmarshal(vals, &ri.Values)
		_ = json.Unmarshal(hints, &ri.NameHints)
		ri.Rule = ri.Rule.Normalize()
		custom = append(custom, ri)
	}
	var out []RuleInfo
	for _, b := range sensitive.AllBuiltinRules() {
		ri := RuleInfo{Rule: b, Enabled: !disabled[b.ID], BuiltIn: true}
		if o, ok := overrides[b.ID]; ok {
			ri.Rule, ri.Overridden = applyBuiltinOverride(b, o), true
		}
		out = append(out, ri)
	}
	return append(out, custom...), rows.Err()
}

// SetBuiltinRuleEnabled turns a built-in rule on/off.
func (s *SensitiveService) SetBuiltinRuleEnabled(ctx context.Context, id string, enabled bool) error {
	db := s.pg()
	if db == nil {
		return errSensitiveNoDB
	}
	found := false
	for _, b := range sensitive.AllBuiltinRules() {
		if b.ID == id {
			found = true
		}
	}
	if !found {
		return errors.New("yerleşik kural bulunamadı")
	}
	_, err := db.ExecContext(ctx, `INSERT INTO sensitivity_rules (id, name, label, built_in, enabled) VALUES ($1, $1, 'x', TRUE, $2)
		ON CONFLICT (id) DO UPDATE SET enabled = $2, updated_at = NOW()`, id, enabled)
	return err
}

// SaveRule adds/updates a custom rule. Table and column name rules are defined with a word/prefix list, value rules with a regex or a value
// list; the regex is compiled, the list and the validator are tested.
func (s *SensitiveService) SaveRule(ctx context.Context, r sensitive.Rule, enabled bool, by string) (RuleInfo, error) {
	db := s.pg()
	if db == nil {
		return RuleInfo{}, errSensitiveNoDB
	}
	r.Name = strings.TrimSpace(r.Name)
	if r.Name == "" {
		return RuleInfo{}, errors.New("kural adı zorunlu")
	}
	switch r.Label {
	case sensitive.LabelPCI, sensitive.LabelPII, sensitive.LabelPHI, sensitive.LabelFIN, sensitive.LabelCRED:
	default:
		return RuleInfo{}, errors.New("etiket PCI, PII, PHI, FIN veya CRED olmalı")
	}
	if r.Weight < 1 || r.Weight > 100 {
		return RuleInfo{}, errors.New("ağırlık 1-100 arasında olmalı")
	}
	clean := func(in []string) []string {
		var out []string
		for _, v := range in {
			v = strings.ToLower(strings.TrimSpace(v))
			if v != "" {
				out = append(out, v)
			}
		}
		return out
	}
	r = r.Normalize()
	r.Tokens, r.Prefixes, r.NameHints = clean(r.Tokens), clean(r.Prefixes), clean(r.NameHints)
	var vals []string
	for _, v := range r.Values {
		if v = strings.TrimSpace(v); v != "" {
			vals = append(vals, v)
		}
	}
	r.Values = vals
	r.Pattern = strings.TrimSpace(r.Pattern)
	r.Validator = strings.ToLower(strings.TrimSpace(r.Validator))
	if r.Match != "" && r.Match != "exact" && r.Match != "token" {
		return RuleInfo{}, errors.New("eşleşme türü exact ya da token olmalı")
	}
	if r.MinRatio < 0 || r.MinRatio > 100 || r.MinMatches < 0 || r.MinMatches > 1000 {
		return RuleInfo{}, errors.New("en az oran 0-100, en az eşleşme 0-1000 arasında olmalı")
	}
	if err := sensitive.ValidateRule(r); err != nil {
		return RuleInfo{}, err
	}
	if r.ID == "" {
		r.ID = "custom_" + strconv.FormatInt(time.Now().UnixNano()/1000, 36)
	} else if !strings.HasPrefix(r.ID, "custom_") {
		return RuleInfo{}, errors.New("yerleşik kurallar yalnız açılıp kapatılabilir")
	}
	tok := jsonOrEmpty(r.Tokens, "[]")
	pre := jsonOrEmpty(r.Prefixes, "[]")
	reg := jsonOrEmpty(r.Regulations, "[]")
	val := jsonOrEmpty(r.Values, "[]")
	hin := jsonOrEmpty(r.NameHints, "[]")
	if _, err := db.ExecContext(ctx, `INSERT INTO sensitivity_rules (id, name, label, weight, tokens, prefixes, regulations, description, enabled, built_in, created_by,
		target, kind, pattern, list_values, validator, min_ratio, min_matches, name_hints, match_mode)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,FALSE,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19)
		ON CONFLICT (id) DO UPDATE SET name=$2, label=$3, weight=$4, tokens=$5, prefixes=$6, regulations=$7, description=$8, enabled=$9,
		target=$11, kind=$12, pattern=$13, list_values=$14, validator=$15, min_ratio=$16, min_matches=$17, name_hints=$18, match_mode=$19, updated_at=NOW()`,
		r.ID, r.Name, r.Label, r.Weight, string(tok), string(pre), string(reg), r.Description, enabled, by,
		r.Target, r.Kind, r.Pattern, string(val), r.Validator, r.MinRatio, r.MinMatches, string(hin), r.Match); err != nil {
		return RuleInfo{}, err
	}
	return RuleInfo{Rule: r, Enabled: enabled}, nil
}

// SetCustomRuleEnabled enables/disables a custom rule without touching its content.
func (s *SensitiveService) SetCustomRuleEnabled(ctx context.Context, id string, enabled bool) error {
	db := s.pg()
	if db == nil {
		return errSensitiveNoDB
	}
	res, err := db.ExecContext(ctx, `UPDATE sensitivity_rules SET enabled=$2, updated_at=NOW() WHERE id=$1 AND built_in=FALSE`, id, enabled)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// DeleteRule deletes a custom rule.
func (s *SensitiveService) DeleteRule(ctx context.Context, id string) error {
	db := s.pg()
	if db == nil {
		return errSensitiveNoDB
	}
	res, err := db.ExecContext(ctx, `DELETE FROM sensitivity_rules WHERE id = $1 AND built_in = FALSE`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// ReclassifyResult is the result of the classification round.
type ReclassifyResult struct {
	Inventory  int            `json:"inventory"`
	Classified int            `json:"classified"`
	Manual     int            `json:"manual"`
	FromScan   int            `json:"from_scan"` // catalogue row with scan evidence
	ScanOnly   int            `json:"scan_only"` // a table not seen in the logs, found only in the scan
	FromLog    int            `json:"from_log"`  // catalogue row with discovery-from-logs evidence
	LogOnly    int            `json:"log_only"`  // an object in the catalogue only with log evidence, not found by the name rule or the scan
	Removed    int            `json:"removed"`
	ByLevel    map[string]int `json:"by_level"`
	// Groups: the membership update of the sensitive data groups (added/removed).
	Groups     *GroupSyncResult `json:"groups,omitempty"`
	DurationMS int64            `json:"duration_ms"`
}

type inventoryItem struct {
	db, obj     string
	events      int64
	first, last time.Time
	assets      []string // servers where the object was seen (the daily asset key)
}

func (s *SensitiveService) loadInventory(ctx context.Context) ([]inventoryItem, error) {
	rows, err := s.gm.Repo.Conn.Query(ctx, `SELECT db_name, obj, sum(events), min(first_ts), max(last_ts), groupUniqArray(asset) FROM `+sensAccessFrom+` GROUP BY db_name, obj`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []inventoryItem
	for rows.Next() {
		var it inventoryItem
		var ev uint64
		if err := rows.Scan(&it.db, &it.obj, &ev, &it.first, &it.last, &it.assets); err != nil {
			return nil, err
		}
		it.events = int64(ev)
		out = append(out, it)
	}
	return out, rows.Err()
}

// objectTypes loads the object kinds in the Guardium archive mirror (GDM_OBJECT) as a name -> kind set.
func (s *SensitiveService) objectTypes(ctx context.Context) map[string]string {
	out := map[string]string{}
	var exists uint64
	if err := s.gm.Repo.Conn.QueryRow(ctx, `SELECT count() FROM system.tables WHERE database = currentDatabase() AND name = 'ga_gdm_object'`).Scan(&exists); err != nil || exists == 0 {
		return out
	}
	rows, err := s.gm.Repo.Conn.Query(ctx, `SELECT lower(OBJECT_NAME), groupUniqArray(upper(OBJECT_TYPE)) FROM ga_gdm_object GROUP BY 1`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var types []string
		if rows.Scan(&name, &types) != nil {
			continue
		}
		// The same name can be both a table and a procedure: if there is a table count it as a table.
		chosen := ""
		for _, t := range types {
			if t == "TABLE" || t == "VIEW" || t == "COLLECTION" {
				chosen = t
				break
			}
			if chosen == "" {
				chosen = t
			}
		}
		out[name] = chosen
	}
	return out
}

// Reclassify classifies the inventory (dash_object_access) with the rules; manual labels are kept.
func (s *SensitiveService) Reclassify(ctx context.Context) (ReclassifyResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	started := time.Now()
	res := ReclassifyResult{ByLevel: map[string]int{}}
	db := s.pg()
	if db == nil {
		return res, errSensitiveNoDB
	}
	if err := s.gm.ensureDashTables(ctx); err != nil {
		return res, err
	}
	// PostgreSQL "public.x" and "x" are one table (2.0.111, F6): fold state kept under the legacy key into the canonical key before
	// the catalog is recomputed from the (canonical) inventory. Failing here aborts the round so no reviewer state is dropped.
	if _, err := s.mergePGSchemaDuplicates(ctx); err != nil {
		return res, errLf("PostgreSQL şema yinelemeleri birleştirilemedi: %w", "PostgreSQL schema duplicates could not be merged: %w", err)
	}
	rules, err := s.Rules(ctx)
	if err != nil {
		return res, err
	}
	inv, err := s.loadInventory(ctx)
	if err != nil {
		return res, err
	}
	// Directory names and server parameter names are not sensitive data objects (N3/N4): they are removed from the inventory. Rows that had entered the catalogue earlier are also
	// cleaned in this round by the "automatic rows no longer in the inventory are deleted" step below (manually labelled ones are kept).
	deny := s.nonDataObjects(ctx)
	inv = dropNonData(inv, deny)
	res.Inventory = len(inv)
	types := s.objectTypes(ctx)

	existing := map[string]string{} // key -> source
	rows, err := db.QueryContext(ctx, `SELECT db_name, obj, source FROM sensitive_catalog`)
	if err != nil {
		return res, err
	}
	for rows.Next() {
		var d, o, src string
		if rows.Scan(&d, &o, &src) == nil {
			existing[d+"\x00"+o] = src
		}
	}
	rows.Close()

	type upsert struct {
		it        inventoryItem
		r         sensitive.Result
		typ       string
		source    string // auto | scan | log
		synthetic bool   // not seen in the logs, found only in the scan
	}
	var ups []upsert
	var stats []inventoryItem
	byKey := map[string]inventoryItem{}
	upIdx := map[string]int{}
	for _, it := range inv {
		key := it.db + "\x00" + it.obj
		byKey[key] = it
		if existing[key] == "manual" {
			stats = append(stats, it)
			res.Manual++
			continue
		}
		parts := sensitive.SplitQualified(it.obj)
		typ := ""
		if len(parts) > 0 {
			typ = types[strings.ToLower(parts[len(parts)-1])]
		}
		r := sensitive.ClassifyTyped(it.obj, typ, rules, nil)
		if r.Level == sensitive.LevelNone {
			continue
		}
		upIdx[key] = len(ups)
		ups = append(ups, upsert{it: it, r: r, typ: typ, source: "auto"})
	}

	// Scan findings: evidence is added to the matching objects in the log; sensitive tables never seen in the logs become new rows. Priority: manual > scan > name rule.
	if s.scan != nil {
		overlay, err := s.scan.overlay(ctx, inv)
		if err != nil {
			// Continuing without being able to read the findings would count all scan-sourced catalogue rows as "no longer present" and delete them (and write a delete mark to the ClickHouse mirror).
			return res, fmt.Errorf("tarama bulguları okunamadı: %w", err)
		}
		for _, o := range overlay {
			key := o.DB + "\x00" + o.Obj
			if existing[key] == "manual" {
				continue
			}
			if i, ok := upIdx[key]; ok {
				if o.Result.Level != sensitive.LevelNone {
					ups[i].r, ups[i].source = mergeResults(ups[i].r, o.Result), "scan"
					res.FromScan++
				}
				continue
			}
			it, inInv := byKey[key]
			if !inInv {
				it = inventoryItem{db: o.DB, obj: o.Obj}
			}
			r := o.Result
			if o.Synthetic {
				r = mergeResults(sensitive.ClassifyTyped(o.Obj, o.ObjectType, rules, nil), o.Result)
			}
			if r.Level == sensitive.LevelNone {
				continue
			}
			upIdx[key] = len(ups)
			ups = append(ups, upsert{it: it, r: r, typ: o.ObjectType, source: "scan", synthetic: o.Synthetic})
			res.FromScan++
			if o.Synthetic {
				res.ScanOnly++
			}
		}
	}

	// Log evidence (column names/values in SQL texts): added as evidence to objects already in the catalogue (the source does not change); objects the name rule and the scan did not
	// find become new "log"-sourced rows. Priority: manual > scan > name rule + log evidence > log only.
	if s.logmine != nil {
		items, err := s.logmine.overlay(ctx)
		if err != nil {
			// Continuing without being able to read would count all log-sourced catalogue rows as "no longer present" and delete them.
			return res, fmt.Errorf("log bulguları okunamadı: %w", err)
		}
		for _, o := range items {
			key := o.DB + "\x00" + o.Obj
			if existing[key] == "manual" || o.Result.Level == sensitive.LevelNone || deny[key] {
				continue
			}
			if i, ok := upIdx[key]; ok {
				ups[i].r = mergeResults(ups[i].r, o.Result)
				res.FromLog++
				continue
			}
			typ := ""
			if parts := sensitive.SplitQualified(o.Obj); len(parts) > 0 {
				typ = types[strings.ToLower(parts[len(parts)-1])]
			}
			if !sensitive.IsDataObjectType(typ) {
				continue // objects that hold no data, such as procedures/functions, are not counted as sensitive data stores
			}
			it, inInv := byKey[key]
			if !inInv {
				it = inventoryItem{db: o.DB, obj: o.Obj}
			}
			r := o.Result
			if !inInv {
				r = mergeResults(sensitive.ClassifyTyped(o.Obj, typ, rules, nil), o.Result)
			}
			if r.Level == sensitive.LevelNone {
				continue
			}
			upIdx[key] = len(ups)
			ups = append(ups, upsert{it: it, r: r, typ: typ, source: "log"})
			res.FromLog++
			res.LogOnly++
		}
	}
	for _, u := range ups {
		res.ByLevel[u.r.Level]++
	}
	res.Classified = len(ups)

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return res, err
	}
	defer tx.Rollback()
	const chunk = 400
	for i := 0; i < len(ups); i += chunk {
		end := i + chunk
		if end > len(ups) {
			end = len(ups)
		}
		var sb strings.Builder
		var args []any
		sb.WriteString(`INSERT INTO sensitive_catalog (db_name, obj, level, score, labels, regulations, basis, source, object_type, first_seen, last_seen, events, updated_at) VALUES `)
		for j, u := range ups[i:end] {
			if j > 0 {
				sb.WriteString(",")
			}
			base := len(args)
			lab := jsonOrEmpty(u.r.Labels, "[]")
			reg := jsonOrEmpty(u.r.Regulations, "[]")
			bas := jsonOrEmpty(u.r.Basis, "[]")
			var first, last any
			if !u.it.first.IsZero() {
				first = u.it.first.UTC()
			}
			if !u.it.last.IsZero() {
				last = u.it.last.UTC()
			}
			args = append(args, u.it.db, u.it.obj, u.r.Level, u.r.Score, string(lab), string(reg), string(bas), u.source, u.typ, first, last, u.it.events)
			sb.WriteString(fmt.Sprintf("($%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d,NOW())", base+1, base+2, base+3, base+4, base+5, base+6, base+7, base+8, base+9, base+10, base+11, base+12))
		}
		sb.WriteString(` ON CONFLICT (db_name, obj) DO UPDATE SET level=EXCLUDED.level, score=EXCLUDED.score, labels=EXCLUDED.labels, regulations=EXCLUDED.regulations,
			basis=EXCLUDED.basis, source=EXCLUDED.source, object_type=EXCLUDED.object_type, first_seen=EXCLUDED.first_seen, last_seen=EXCLUDED.last_seen, events=EXCLUDED.events, updated_at=NOW()
			WHERE sensitive_catalog.source IN ('auto','scan','log')`)
		if _, err := tx.ExecContext(ctx, sb.String(), args...); err != nil {
			return res, err
		}
	}
	// The usage statistics of manually labelled objects are updated.
	for _, it := range stats {
		if _, err := tx.ExecContext(ctx, `UPDATE sensitive_catalog SET first_seen=$3, last_seen=$4, events=$5 WHERE db_name=$1 AND obj=$2 AND source='manual'`,
			it.db, it.obj, it.first.UTC(), it.last.UTC(), it.events); err != nil {
			return res, err
		}
	}
	// Automatic rows that are no longer sensitive or no longer in the inventory are deleted.
	keep := map[string]bool{}
	for _, u := range ups {
		keep[u.it.db+"\x00"+u.it.obj] = true
	}
	var stale []string
	for key, src := range existing {
		if (src == "auto" || src == "scan" || src == "log") && !keep[key] {
			stale = append(stale, key)
		}
	}
	for _, key := range stale {
		parts := strings.SplitN(key, "\x00", 2)
		if _, err := tx.ExecContext(ctx, `DELETE FROM sensitive_catalog WHERE db_name=$1 AND obj=$2 AND source IN ('auto','scan','log')`, parts[0], parts[1]); err != nil {
			return res, err
		}
		res.Removed++
	}
	if err := tx.Commit(); err != nil {
		return res, err
	}
	if err := s.mirror(ctx); err != nil {
		return res, err
	}
	// Sensitive data groups: a newly classified object enters the matching dynamic group at once (the alarm scope is updated at once).
	if gs, err := s.SyncGroups(ctx); err != nil {
		log.Printf("[sensitive] could not update the group membership: %v", err)
	} else {
		res.Groups = &gs
	}
	res.DurationMS = time.Since(started).Milliseconds()
	return res, nil
}

// mirror mirrors the catalogue to ClickHouse (qs_sensitive_objects); the alarm rules use it.
func (s *SensitiveService) mirror(ctx context.Context) error {
	db := s.pg()
	rows, err := db.QueryContext(ctx, `SELECT db_name, obj, level, score, labels FROM sensitive_catalog`)
	if err != nil {
		return err
	}
	defer rows.Close()
	type item struct {
		db, obj, level string
		score          uint8
		labels         []string
	}
	var items []item
	for rows.Next() {
		var it item
		var score int
		var lab []byte
		if err := rows.Scan(&it.db, &it.obj, &it.level, &score, &lab); err != nil {
			return err
		}
		it.score = uint8(score)
		_ = json.Unmarshal(lab, &it.labels)
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	conn := s.gm.Repo.Conn
	version := uint64(time.Now().UnixMilli())
	// A "deleted" mark (rank 0) is written for objects that are in ClickHouse but no longer in PostgreSQL.
	live := make(map[string]bool, len(items))
	for _, it := range items {
		live[it.db+"\x00"+it.obj] = true
	}
	var tombstones [][2]string
	if r, err := conn.Query(ctx, `SELECT db_name, obj FROM qs_sensitive_objects FINAL WHERE rank > 0`); err == nil {
		for r.Next() {
			var d, o string
			if r.Scan(&d, &o) == nil && !live[d+"\x00"+o] {
				tombstones = append(tombstones, [2]string{d, o})
			}
		}
		r.Close()
	}
	batch, err := conn.PrepareBatch(ctx, `INSERT INTO qs_sensitive_objects (db_name, obj, level, rank, score, labels, version)`)
	if err != nil {
		return err
	}
	for _, it := range items {
		if it.labels == nil {
			it.labels = []string{}
		}
		if err := batch.Append(it.db, it.obj, it.level, uint8(sensitive.LevelRank(it.level)), it.score, it.labels, version); err != nil {
			return err
		}
	}
	for _, tb := range tombstones {
		if err := batch.Append(tb[0], tb[1], "none", uint8(0), uint8(0), []string{}, version); err != nil {
			return err
		}
	}
	if err := batch.Send(); err != nil {
		return err
	}
	// Merge the old versions (not a mutation): only the newest version remains for each key.
	return conn.Exec(ctx, `OPTIMIZE TABLE qs_sensitive_objects FINAL`)
}

// CatalogFilter is the catalogue listing filter.
type CatalogFilter struct {
	MinLevel string
	Level    string
	Label    string
	Source   string
	Q        string
	Limit    int
	Offset   int
}

// List returns the catalogue rows (starting from the most used).
func (s *SensitiveService) List(ctx context.Context, f CatalogFilter) ([]CatalogEntry, int64, error) {
	db := s.pg()
	if db == nil {
		return nil, 0, errSensitiveNoDB
	}
	var conds []string
	var args []any
	add := func(c string, v any) {
		args = append(args, v)
		conds = append(conds, strings.ReplaceAll(c, "?", "$"+strconv.Itoa(len(args))))
	}
	if f.Level != "" {
		add("level = ?", f.Level)
	}
	if f.MinLevel != "" {
		min := sensitive.LevelRank(f.MinLevel)
		var lv []string
		for _, l := range []string{sensitive.LevelCritical, sensitive.LevelHigh, sensitive.LevelMedium, sensitive.LevelLow} {
			if sensitive.LevelRank(l) >= min {
				lv = append(lv, "'"+l+"'")
			}
		}
		conds = append(conds, "level IN ("+strings.Join(lv, ",")+")")
	}
	if f.Label != "" {
		args = append(args, `["`+f.Label+`"]`)
		conds = append(conds, "labels @> $"+strconv.Itoa(len(args))+"::jsonb")
	}
	if f.Source != "" {
		add("source = ?", f.Source)
	}
	if q := strings.TrimSpace(f.Q); q != "" {
		args = append(args, "%"+strings.ReplaceAll(strings.ReplaceAll(q, "%", `\%`), "_", `\_`)+"%")
		p := "$" + strconv.Itoa(len(args))
		conds = append(conds, "(obj ILIKE "+p+" OR db_name ILIKE "+p+")")
	}
	where := ""
	if len(conds) > 0 {
		where = " WHERE " + strings.Join(conds, " AND ")
	}
	var total int64
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM sensitive_catalog"+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	if f.Limit <= 0 || f.Limit > 1000 {
		f.Limit = 100
	}
	rows, err := db.QueryContext(ctx, fmt.Sprintf(`SELECT db_name, obj, level, score, labels, regulations, basis, source, object_type, set_by, note, first_seen, last_seen, events, updated_at
		FROM sensitive_catalog%s ORDER BY CASE level WHEN 'critical' THEN 4 WHEN 'high' THEN 3 WHEN 'medium' THEN 2 WHEN 'low' THEN 1 ELSE 0 END DESC, events DESC, obj LIMIT %d OFFSET %d`, where, f.Limit, f.Offset), args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []CatalogEntry{}
	for rows.Next() {
		var e CatalogEntry
		var lab, reg, bas []byte
		var fs, ls sql.NullTime
		if err := rows.Scan(&e.DBName, &e.Object, &e.Level, &e.Score, &lab, &reg, &bas, &e.Source, &e.ObjectType, &e.SetBy, &e.Note, &fs, &ls, &e.Events, &e.UpdatedAt); err != nil {
			return nil, 0, err
		}
		_ = json.Unmarshal(lab, &e.Labels)
		_ = json.Unmarshal(reg, &e.Regulations)
		_ = json.Unmarshal(bas, &e.Basis)
		if fs.Valid {
			t := fs.Time.UTC()
			e.FirstSeen = &t
		}
		if ls.Valid {
			t := ls.Time.UTC()
			e.LastSeen = &t
		}
		e.UpdatedAt = e.UpdatedAt.UTC()
		out = append(out, e)
	}
	return out, total, rows.Err()
}

// SetManual labels an object manually (level=none -> reject as "not sensitive").
func (s *SensitiveService) SetManual(ctx context.Context, dbName, obj, level string, labels []string, note, by string) error {
	db := s.pg()
	if db == nil {
		return errSensitiveNoDB
	}
	obj = strings.TrimSpace(obj)
	if obj == "" {
		return errors.New("nesne adı zorunlu")
	}
	obj = s.canonicalPGKey(ctx, dbName, obj)
	switch level {
	case sensitive.LevelCritical, sensitive.LevelHigh, sensitive.LevelMedium, sensitive.LevelLow, sensitive.LevelNone:
	default:
		return errors.New("seviye critical|high|medium|low|none olmalı")
	}
	if labels == nil {
		labels = []string{}
	}
	lab, _ := json.Marshal(labels)
	basis, _ := json.Marshal([]sensitive.Evidence{{RuleID: "manual", Rule: "Elle etiketlendi", Matched: by, Weight: sensitive.LevelRank(level) * 25, Source: "manual"}})
	score := map[string]int{sensitive.LevelCritical: 95, sensitive.LevelHigh: 75, sensitive.LevelMedium: 55, sensitive.LevelLow: 30, sensitive.LevelNone: 0}[level]
	if _, err := db.ExecContext(ctx, `INSERT INTO sensitive_catalog (db_name, obj, level, score, labels, regulations, basis, source, set_by, note, updated_at)
		VALUES ($1,$2,$3,$4,$5,'[]',$6,'manual',$7,$8,NOW())
		ON CONFLICT (db_name, obj) DO UPDATE SET level=$3, score=$4, labels=$5, basis=$6, source='manual', set_by=$7, note=$8, updated_at=NOW()`,
		dbName, obj, level, score, string(lab), string(basis), by, note); err != nil {
		return err
	}
	return s.mirror(ctx)
}

// ClearManual removes the manual label; the object is automatically classified again in the next round.
func (s *SensitiveService) ClearManual(ctx context.Context, dbName, obj string) error {
	db := s.pg()
	if db == nil {
		return errSensitiveNoDB
	}
	obj = s.canonicalPGKey(ctx, dbName, strings.TrimSpace(obj))
	if _, err := db.ExecContext(ctx, `DELETE FROM sensitive_catalog WHERE db_name=$1 AND obj=$2 AND source='manual'`, dbName, obj); err != nil {
		return err
	}
	_, err := s.Reclassify(ctx)
	return err
}

// Start starts the regular classification rounds.
func (s *SensitiveService) Start(ctx context.Context) {
	go func() {
		// A short delay until the summary tables are ready.
		select {
		case <-ctx.Done():
			return
		case <-time.After(45 * time.Second):
		}
		t := time.NewTicker(10 * time.Minute)
		defer t.Stop()
		for {
			if restoreHold(ctx, s.gm.getDB(), "sensitive-data classification") {
				// the catalogue is not recomputed with half data
			} else if res, err := s.Reclassify(ctx); err != nil {
				if ctx.Err() == nil {
					log.Printf("[sensitive] classification error: %v", err)
				}
			} else if res.Classified > 0 {
				log.Printf("[sensitive] catalog updated: %d inventory, %d sensitive, %d manual", res.Inventory, res.Classified, res.Manual)
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
}

// ---- panolar ----

// SensitiveOverview, katalog panosunun verisidir.
type SensitiveOverview struct {
	ByLevel        map[string]int64 `json:"by_level"`
	ByLabel        map[string]int64 `json:"by_label"`
	BySource       map[string]int64 `json:"by_source"` // auto | manual | scan | log
	Manual         int64            `json:"manual"`
	Total          int64            `json:"total"`
	Monitored30d   int64            `json:"monitored_30d"` // sensitive objects with activity in the last 30 days
	Silent30d      int64            `json:"silent_30d"`    // in the catalogue but inactive in the last 30 days
	OpsBreakdown   []NameCount      `json:"ops_breakdown"` // operation distribution on sensitive objects
	TopUsers       []UserAccess     `json:"top_users"`     // those who access sensitive objects the most
	TopObjects     []ObjectAccess   `json:"top_objects"`
	RecentCritical []AccessEvent    `json:"recent_critical"` // son yazma/silme/DDL hareketleri
	DataHorizon    *time.Time       `json:"data_horizon"`    // reference of the last 30 days window (the newest event)
}

// UserAccess is a user's access summary to sensitive objects.
type UserAccess struct {
	User    string           `json:"user"`
	Events  int64            `json:"events"`
	Objects int64            `json:"objects"`
	Ops     map[string]int64 `json:"ops"`
	Failed  int64            `json:"failed"`
	LastTS  *time.Time       `json:"last_ts"`
}

// ObjectAccess is an object's access summary.
type ObjectAccess struct {
	DBName string           `json:"db_name"`
	Object string           `json:"object"`
	Level  string           `json:"level"`
	Events int64            `json:"events"`
	Users  int64            `json:"users"`
	Ops    map[string]int64 `json:"ops"`
	LastTS *time.Time       `json:"last_ts"`
}

// AccessEvent is the summary of an action on a sensitive object (user x object x operation).
type AccessEvent struct {
	Day    string `json:"day"`
	User   string `json:"user"`
	DBName string `json:"db_name"`
	Object string `json:"object"`
	Level  string `json:"level"`
	Op     string `json:"op"`
	Asset  string `json:"asset"`
	Events int64  `json:"events"`
	Failed int64  `json:"failed"`
}

const sensitiveJoin = `(db_name, obj) IN (SELECT db_name, obj FROM qs_sensitive_objects FINAL WHERE rank >= ?)`

// Overview computes the sensitive data dashboard. days: the window (days); the data horizon is used instead of the event time.
func (s *SensitiveService) Overview(ctx context.Context, days int, minLevel string) (SensitiveOverview, error) {
	if days <= 0 {
		days = 30
	}
	ov := SensitiveOverview{ByLevel: map[string]int64{}, ByLabel: map[string]int64{}, BySource: map[string]int64{}, OpsBreakdown: []NameCount{}}
	db := s.pg()
	if db == nil {
		return ov, errSensitiveNoDB
	}
	rows, err := db.QueryContext(ctx, `SELECT level, source, labels FROM sensitive_catalog WHERE level <> 'none'`)
	if err != nil {
		return ov, err
	}
	for rows.Next() {
		var lv, src string
		var lab []byte
		if rows.Scan(&lv, &src, &lab) != nil {
			continue
		}
		ov.ByLevel[lv]++
		ov.BySource[src]++
		ov.Total++
		if src == "manual" {
			ov.Manual++
		}
		var ls []string
		_ = json.Unmarshal(lab, &ls)
		for _, l := range ls {
			ov.ByLabel[l]++
		}
	}
	rows.Close()
	rank := sensitive.LevelRank(minLevel)
	if rank == 0 {
		rank = sensitive.LevelRank(sensitive.LevelMedium)
	}
	conn := s.gm.Repo.Conn
	// Data horizon: the newest event (instead of "now" in archive environments)
	var horizon time.Time
	_ = conn.QueryRow(ctx, `SELECT max(last_ts) FROM dash_object_access`).Scan(&horizon)
	if !horizon.IsZero() {
		h := horizon.UTC()
		ov.DataHorizon = &h
	}
	since := horizon.AddDate(0, 0, -days)
	win := fmt.Sprintf("day >= toDate('%s')", since.Format("2006-01-02"))

	var active uint64
	_ = conn.QueryRow(ctx, `SELECT uniqExact(db_name, obj) FROM `+sensAccessFrom+` WHERE `+win+` AND `+sensitiveJoin, rank).Scan(&active)
	var totalAtRank int64
	_ = db.QueryRowContext(ctx, `SELECT count(*) FROM sensitive_catalog WHERE level IN (SELECT unnest($1::text[]))`, pq.Array(levelsAtLeast(rank))).Scan(&totalAtRank)
	ov.Monitored30d = int64(active)
	ov.Silent30d = totalAtRank - int64(active)
	if ov.Silent30d < 0 {
		ov.Silent30d = 0
	}

	if r, err := conn.Query(ctx, `SELECT op, sum(events) c FROM `+sensAccessFrom+` WHERE `+win+` AND `+sensitiveJoin+` GROUP BY op ORDER BY c DESC`, rank); err == nil {
		for r.Next() {
			var n NameCount
			var c uint64
			if r.Scan(&n.Name, &c) == nil {
				n.Count = int64(c)
				ov.OpsBreakdown = append(ov.OpsBreakdown, n)
			}
		}
		r.Close()
	}
	ov.TopUsers = s.topUsers(ctx, win, rank, 12)
	ov.TopObjects = s.topObjects(ctx, win, rank, 12)
	ov.RecentCritical = s.recentWrites(ctx, win, rank, 20)
	return ov, nil
}

func levelsAtLeast(rank int) []string {
	var out []string
	for _, l := range []string{sensitive.LevelCritical, sensitive.LevelHigh, sensitive.LevelMedium, sensitive.LevelLow} {
		if sensitive.LevelRank(l) >= rank {
			out = append(out, l)
		}
	}
	return out
}

func (s *SensitiveService) topUsers(ctx context.Context, win string, rank, limit int) []UserAccess {
	out := []UserAccess{}
	r, err := s.gm.Repo.Conn.Query(ctx, fmt.Sprintf(`SELECT db_user, sum(events) c, uniqExact(db_name, obj) objs, sumIf(events, op='SELECT'), sumIf(events, op='INSERT'), sumIf(events, op='UPDATE'),
		sumIf(events, op='DELETE'), sumIf(events, op IN ('DDL','TRUNCATE')), sumIf(events, op='DCL'), sum(failed), max(last_ts)
		FROM %s WHERE %s AND %s GROUP BY db_user ORDER BY c DESC LIMIT %d`, sensAccessFrom, win, sensitiveJoin, limit), rank)
	if err != nil {
		return out
	}
	defer r.Close()
	for r.Next() {
		var u UserAccess
		var c, objs, sel, ins, upd, del, ddl, dcl, failed uint64
		var last time.Time
		if r.Scan(&u.User, &c, &objs, &sel, &ins, &upd, &del, &ddl, &dcl, &failed, &last) != nil {
			continue
		}
		u.Events, u.Objects, u.Failed = int64(c), int64(objs), int64(failed)
		u.Ops = map[string]int64{"SELECT": int64(sel), "INSERT": int64(ins), "UPDATE": int64(upd), "DELETE": int64(del), "DDL": int64(ddl), "DCL": int64(dcl)}
		t := last.UTC()
		u.LastTS = &t
		out = append(out, u)
	}
	return out
}

func (s *SensitiveService) topObjects(ctx context.Context, win string, rank, limit int) []ObjectAccess {
	out := []ObjectAccess{}
	r, err := s.gm.Repo.Conn.Query(ctx, fmt.Sprintf(`SELECT a.db_name, a.obj, any(c.level), sum(a.events) e, uniqExact(a.db_user), sumIf(a.events, a.op='SELECT'), sumIf(a.events, a.op='INSERT'),
		sumIf(a.events, a.op='UPDATE'), sumIf(a.events, a.op='DELETE'), sumIf(a.events, a.op IN ('DDL','TRUNCATE')), sumIf(a.events, a.op='DCL'), max(a.last_ts)
		FROM `+sensAccessFrom+` a INNER JOIN (SELECT db_name, obj, level FROM qs_sensitive_objects FINAL WHERE rank >= ?) c ON a.db_name = c.db_name AND a.obj = c.obj
		WHERE a.%s GROUP BY a.db_name, a.obj ORDER BY e DESC LIMIT %d`, win, limit), rank)
	if err != nil {
		return out
	}
	defer r.Close()
	for r.Next() {
		var o ObjectAccess
		var e, users, sel, ins, upd, del, ddl, dcl uint64
		var last time.Time
		if r.Scan(&o.DBName, &o.Object, &o.Level, &e, &users, &sel, &ins, &upd, &del, &ddl, &dcl, &last) != nil {
			continue
		}
		o.Events, o.Users = int64(e), int64(users)
		o.Ops = map[string]int64{"SELECT": int64(sel), "INSERT": int64(ins), "UPDATE": int64(upd), "DELETE": int64(del), "DDL": int64(ddl), "DCL": int64(dcl)}
		t := last.UTC()
		o.LastTS = &t
		out = append(out, o)
	}
	return out
}

func (s *SensitiveService) recentWrites(ctx context.Context, win string, rank, limit int) []AccessEvent {
	out := []AccessEvent{}
	r, err := s.gm.Repo.Conn.Query(ctx, fmt.Sprintf(`SELECT toString(a.day), a.db_user, a.db_name, a.obj, any(c.level), a.op, a.asset, sum(a.events), sum(a.failed)
		FROM `+sensAccessFrom+` a INNER JOIN (SELECT db_name, obj, level FROM qs_sensitive_objects FINAL WHERE rank >= ?) c ON a.db_name = c.db_name AND a.obj = c.obj
		WHERE a.%s AND a.op IN ('INSERT','UPDATE','DELETE','TRUNCATE','DDL','DCL') GROUP BY a.day, a.db_user, a.db_name, a.obj, a.op, a.asset ORDER BY a.day DESC, sum(a.events) DESC LIMIT %d`, win, limit), rank)
	if err != nil {
		return out
	}
	defer r.Close()
	for r.Next() {
		var e AccessEvent
		var ev, fl uint64
		if r.Scan(&e.Day, &e.User, &e.DBName, &e.Object, &e.Level, &e.Op, &e.Asset, &ev, &fl) != nil {
			continue
		}
		e.Events, e.Failed = int64(ev), int64(fl)
		out = append(out, e)
	}
	return out
}

// ObjectAccessMatrix returns who did which operation on a sensitive object.
func (s *SensitiveService) ObjectAccessMatrix(ctx context.Context, dbName, obj string, days int) ([]AccessEvent, error) {
	var horizon time.Time
	conn := s.gm.Repo.Conn
	_ = conn.QueryRow(ctx, `SELECT max(last_ts) FROM dash_object_access`).Scan(&horizon)
	// Catalog keys are canonical (PostgreSQL "public.x" -> "x"); sensAccessFrom maps logged names the same way.
	obj = s.canonicalPGKey(ctx, dbName, obj)
	where := "obj = ?"
	args := []any{obj}
	if dbName != "" {
		where += " AND db_name = ?"
		args = append(args, dbName)
	}
	if days > 0 && !horizon.IsZero() {
		where += fmt.Sprintf(" AND day >= toDate('%s')", horizon.AddDate(0, 0, -days).Format("2006-01-02"))
	}
	r, err := conn.Query(ctx, `SELECT db_user, db_name, op, asset, sum(events), sum(failed), toString(max(day)) FROM `+sensAccessFrom+` WHERE `+where+` GROUP BY db_user, db_name, op, asset ORDER BY sum(events) DESC LIMIT 500`, args...)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var out []AccessEvent
	for r.Next() {
		var e AccessEvent
		var ev, fl uint64
		if err := r.Scan(&e.User, &e.DBName, &e.Op, &e.Asset, &ev, &fl, &e.Day); err != nil {
			return nil, err
		}
		e.Object, e.Events, e.Failed = obj, int64(ev), int64(fl)
		out = append(out, e)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Events > out[j].Events })
	return out, r.Err()
}

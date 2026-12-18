// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/sensitive"
)

// Sensitive data groups (Assurance Center > Groups).
//
// Labels (PII, PCI, PHI, FIN, CRED) and regulations say WHAT the data is and come automatically from the scan; groups say WHERE the policy
// applies. QubeSight comes with ready-made, rule-based (dynamic) groups: class groups, regulation groups and level groups. The user
// creates their own groups: dynamic (their own rule) or static (manual members). The membership of dynamic groups is recomputed from the catalogue after every reclassification (daily scan,
// log discovery, manual label): a new sensitive object enters the matching group IMMEDIATELY (the alarm works at once) and is
// marked "new"; the reviewer removes the mark. Every addition/removal is written to the history (qs_group_history). The membership is
// mirrored to ClickHouse (qs_group_objects); alarm rules can define their scope with groups instead of a "level threshold".

// Group kinds and category.
const (
	GroupDynamic       = "dynamic"
	GroupStatic        = "static"
	GroupCatSensitive  = "sensitive"
	groupTypeObjects   = "OBJECTS"
	groupSourceCatalog = "catalog"
	groupSourceManual  = "manual"
	maxGroupMembersAdd = 500
)

// GroupRule is the membership rule of a dynamic group. A condition left empty is not applied; all the filled conditions must hold ("any of" inside the label and
// regulation lists).
type GroupRule struct {
	Labels      []string `json:"labels,omitempty"`      // nesnenin etiketlerinden en az biri (PII, PCI, PHI, FIN, CRED)
	Regulations []string `json:"regulations,omitempty"` // one of the object's regulations starts with one of these prefixes ("KVKK", "PCI DSS")
	MinLevel    string   `json:"min_level,omitempty"`   // the lowest sensitivity level (low|medium|high|critical)
	DBPattern   string   `json:"db_pattern,omitempty"`  // database name pattern (* and ?; case-insensitive)
	ObjPattern  string   `json:"obj_pattern,omitempty"` // object name pattern
}

// ObjectGroup, bir hassas veri grubudur.
type ObjectGroup struct {
	ID         int64      `json:"id"`
	Key        string     `json:"key,omitempty"`
	Name       string     `json:"name"`
	NameEN     string     `json:"name_en,omitempty"`
	Kind       string     `json:"kind"`
	Builtin    bool       `json:"builtin"`
	Rule       GroupRule  `json:"rule"`
	Notes      string     `json:"notes"`
	Members    int64      `json:"members"`
	NewMembers int64      `json:"new_members"`
	Pinned     int64      `json:"pinned"`  // the number of members added (pinned) manually in a dynamic group
	UsedBy     []string   `json:"used_by"` // alarm rules that use the group as scope
	CreatedBy  string     `json:"created_by"`
	UpdatedAt  *time.Time `json:"updated_at,omitempty"`
}

// GroupMember is an object member of the group.
type GroupMember struct {
	DB          string     `json:"db_name"`
	Obj         string     `json:"object"`
	Source      string     `json:"source"`
	Level       string     `json:"level"`
	Labels      []string   `json:"labels"`
	Regulations []string   `json:"regulations"`
	AddedAt     time.Time  `json:"added_at"`
	AddedBy     string     `json:"added_by"`
	IsNew       bool       `json:"is_new"`
	ReviewedBy  string     `json:"reviewed_by,omitempty"`
	ReviewedAt  *time.Time `json:"reviewed_at,omitempty"`
	// Pinned: added manually in a dynamic group (pinned); stays in the group independently of the rule and the sync. RuleMatch is filled only for a pinned member:
	// whether the object also matches the rule today (whether it stays in the group when the pin is removed).
	Pinned    bool  `json:"pinned"`
	RuleMatch *bool `json:"rule_match,omitempty"`
}

// GroupHistoryEntry is a row of the group history.
type GroupHistoryEntry struct {
	ID        int64  `json:"id"`
	GroupID   int64  `json:"group_id"`
	GroupName string `json:"group_name"`
	// GroupNameEN: the English name of a ready-made group (in a history row the name is stored in the installation language at the time it was written; the ASCII-folded
	// "Duzenleme - SOX" form is recognised too). Empty for a non-ready-made (user) group: the name is shown as it is.
	GroupNameEN string         `json:"group_name_en,omitempty"`
	Action      string         `json:"action"`
	DB          string         `json:"db_name"`
	Obj         string         `json:"object"`
	Source      string         `json:"source"`
	Actor       string         `json:"actor"`
	Details     map[string]any `json:"details"`
	At          time.Time      `json:"at"`
}

type builtinGroup struct {
	key, name, nameEN, notes string
	rule                     GroupRule
}

// builtinGroups are the dynamic groups that come ready at install (the key is fixed; the name and rule are updated with the version).
func builtinGroups() []builtinGroup {
	return []builtinGroup{
		{"sens.all", "Hassas – Tüm hassas veriler (orta ve üstü)", "Sensitive – All sensitive data (medium and above)", "Katalogda orta, yüksek ya da kritik seviyedeki bütün nesneler.", GroupRule{MinLevel: sensitive.LevelMedium}},
		{"sens.high", "Hassas – Yüksek ve kritik", "Sensitive – High and critical", "Yüksek ya da kritik seviyedeki nesneler (hazır hassas tablo alarmlarının varsayılan kapsamı).", GroupRule{MinLevel: sensitive.LevelHigh}},
		{"sens.critical", "Hassas – Kritik", "Sensitive – Critical", "Yalnız kritik seviyedeki nesneler.", GroupRule{MinLevel: sensitive.LevelCritical}},
		{"class.pii", "Sınıf – Kişisel veri (PII)", "Class – Personal data (PII)", "Kişiyi tanımlayan veriler: ad, kimlik no, iletişim, adres, özel nitelikli veriler.", GroupRule{Labels: []string{"PII"}}},
		{"class.pci", "Sınıf – Ödeme kartı (PCI)", "Class – Payment card (PCI)", "Kart numarası ve kart verileri.", GroupRule{Labels: []string{"PCI"}}},
		{"class.phi", "Sınıf – Sağlık verisi (PHI)", "Class – Health data (PHI)", "Tanı, ilaç, tedavi ve diğer sağlık verileri.", GroupRule{Labels: []string{"PHI"}}},
		{"class.fin", "Sınıf – Finansal veri (FIN)", "Class – Financial data (FIN)", "Hesap, IBAN, bakiye, maaş gibi finansal veriler.", GroupRule{Labels: []string{"FIN"}}},
		{"class.cred", "Sınıf – Kimlik bilgisi (CRED)", "Class – Credentials (CRED)", "Parola, gizli anahtar, belirteç.", GroupRule{Labels: []string{"CRED"}}},
		{"reg.kvkk", "Düzenleme – KVKK", "Regulation – KVKK", "KVKK kapsamındaki kişisel veriler (Md.6 özel nitelikli dahil).", GroupRule{Regulations: []string{"KVKK"}}},
		{"reg.gdpr", "Düzenleme – GDPR", "Regulation – GDPR", "GDPR kapsamındaki veriler.", GroupRule{Regulations: []string{"GDPR"}}},
		{"reg.pcidss", "Düzenleme – PCI DSS", "Regulation – PCI DSS", "PCI DSS kapsamındaki veriler.", GroupRule{Regulations: []string{"PCI DSS"}}},
		{"reg.hipaa", "Düzenleme – HIPAA", "Regulation – HIPAA", "HIPAA kapsamındaki sağlık verileri.", GroupRule{Regulations: []string{"HIPAA"}}},
		{"reg.bddk", "Düzenleme – BDDK", "Regulation – BDDK", "BDDK Bilgi Sistemleri Yönetmeliği kapsamındaki veriler.", GroupRule{Regulations: []string{"BDDK"}}},
		{"reg.sox", "Düzenleme – SOX", "Regulation – SOX", "SOX ITGC kapsamındaki finansal veriler.", GroupRule{Regulations: []string{"SOX"}}},
	}
}

func normGroupRule(r GroupRule) GroupRule {
	clean := func(in []string, upper bool) []string {
		seen := map[string]bool{}
		var out []string
		for _, v := range in {
			v = strings.TrimSpace(v)
			if upper {
				v = strings.ToUpper(v)
			}
			if v == "" || seen[strings.ToLower(v)] {
				continue
			}
			seen[strings.ToLower(v)] = true
			out = append(out, v)
		}
		sort.Strings(out)
		return out
	}
	r.Labels = clean(r.Labels, true)
	r.Regulations = clean(r.Regulations, false)
	r.MinLevel = strings.ToLower(strings.TrimSpace(r.MinLevel))
	r.DBPattern = strings.TrimSpace(r.DBPattern)
	r.ObjPattern = strings.TrimSpace(r.ObjPattern)
	return r
}

func validateGroupRule(r GroupRule) error {
	if len(r.Labels) == 0 && len(r.Regulations) == 0 && r.MinLevel == "" && r.DBPattern == "" && r.ObjPattern == "" {
		return errors.New("dinamik grupta en az bir koşul olmalı (etiket, düzenleme, seviye ya da ad deseni)")
	}
	if r.MinLevel != "" && sensitive.LevelRank(r.MinLevel) == 0 {
		return errors.New("seviye low, medium, high ya da critical olmalı")
	}
	for _, l := range r.Labels {
		if len(l) > 32 {
			return fmt.Errorf("etiket çok uzun: %q", l)
		}
	}
	for _, p := range []string{r.DBPattern, r.ObjPattern} {
		if len(p) > 255 {
			return errors.New("ad deseni çok uzun")
		}
		if _, err := path.Match(strings.ToLower(p), ""); err != nil {
			return fmt.Errorf("ad deseni geçersiz: %q", p)
		}
	}
	return nil
}

// globMatch: * and ? patterns, case-insensitive; an empty pattern matches everything.
func globMatch(pattern, s string) bool {
	if pattern == "" {
		return true
	}
	ok, err := path.Match(strings.ToLower(pattern), strings.ToLower(s))
	return err == nil && ok
}

// catalogRow is the row read from the catalogue for rule evaluation.
type catalogRow struct {
	db, obj, level      string
	labels, regulations []string
}

// matches: whether the object matches the dynamic group's rule.
func (r GroupRule) matches(c catalogRow) bool {
	if c.level == "" || sensitive.LevelRank(c.level) == 0 {
		return false // a non-sensitive (none) object does not enter any sensitive group
	}
	if r.MinLevel != "" && sensitive.LevelRank(c.level) < sensitive.LevelRank(r.MinLevel) {
		return false
	}
	if len(r.Labels) > 0 {
		hit := false
		for _, want := range r.Labels {
			for _, have := range c.labels {
				if strings.EqualFold(want, have) {
					hit = true
				}
			}
		}
		if !hit {
			return false
		}
	}
	if len(r.Regulations) > 0 {
		hit := false
		for _, want := range r.Regulations {
			for _, have := range c.regulations {
				if strings.HasPrefix(strings.ToLower(strings.TrimSpace(have)), strings.ToLower(want)) {
					hit = true
				}
			}
		}
		if !hit {
			return false
		}
	}
	return globMatch(r.DBPattern, c.db) && globMatch(r.ObjPattern, c.obj)
}

// ---- database ----

func (s *SensitiveService) groupDB() (*sql.DB, error) {
	db := s.pg()
	if db == nil {
		return nil, errSensitiveNoDB
	}
	return db, nil
}

func nextGroupID(ctx context.Context, tx *sql.Tx) (int64, error) {
	var id int64
	err := tx.QueryRowContext(ctx, `SELECT nextval('qubesight_group_id_seq')`).Scan(&id)
	return id, err
}

func groupHistory(ctx context.Context, ex interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, groupID int64, groupName, action, dbName, obj, source, actor string, details map[string]any) error {
	if details == nil {
		details = map[string]any{}
	}
	b, _ := json.Marshal(details)
	_, err := ex.ExecContext(ctx, `INSERT INTO qs_group_history (group_id, group_name, action, db_name, obj, source, actor, details) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
		groupID, groupName, action, dbName, obj, source, actor, string(b))
	return err
}

// EnsureBuiltinGroups creates the ready-made groups or updates their name/rule (the user's groups do not change).
func (s *SensitiveService) EnsureBuiltinGroups(ctx context.Context) error {
	db, err := s.groupDB()
	if err != nil {
		return err
	}
	for _, b := range builtinGroups() {
		rule, _ := json.Marshal(normGroupRule(b.rule))
		res, err := db.ExecContext(ctx, `UPDATE qubesight_groups SET description=$2, name_en=$3, notes=$4, rule=$5, kind='dynamic', category='sensitive', builtin=true
			WHERE group_key=$1 AND (description<>$2 OR name_en<>$3 OR notes<>$4 OR rule<>$5::jsonb)`, b.key, b.name, b.nameEN, b.notes, string(rule))
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			continue
		}
		var exists bool
		if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM qubesight_groups WHERE group_key=$1)`, b.key).Scan(&exists); err != nil {
			return err
		}
		if exists {
			continue
		}
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		id, err := nextGroupID(ctx, tx)
		if err == nil {
			_, err = tx.ExecContext(ctx, `INSERT INTO qubesight_groups (group_id, description, type, application, tuple_count, source, group_key, kind, category, rule, builtin, name_en, notes, created_by)
				VALUES ($1,$2,$3,'Hassas Veri',1,'qubesight',$4,'dynamic','sensitive',$5,true,$6,$7,'system') ON CONFLICT DO NOTHING`, id, b.name, groupTypeObjects, b.key, string(rule), b.nameEN, b.notes)
		}
		if err == nil {
			err = groupHistory(ctx, tx, id, b.name, "created", "", "", groupSourceCatalog, "system", map[string]any{"builtin": b.key})
		}
		if err != nil {
			_ = tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

func (s *SensitiveService) loadCatalogRows(ctx context.Context, db *sql.DB) ([]catalogRow, error) {
	rows, err := db.QueryContext(ctx, `SELECT db_name, obj, level, labels, regulations FROM sensitive_catalog`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []catalogRow
	for rows.Next() {
		var c catalogRow
		var lab, reg []byte
		if err := rows.Scan(&c.db, &c.obj, &c.level, &lab, &reg); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(lab, &c.labels)
		_ = json.Unmarshal(reg, &c.regulations)
		out = append(out, c)
	}
	return out, rows.Err()
}

// GroupSyncResult is the summary of a membership update.
type GroupSyncResult struct {
	Groups  int `json:"groups"`
	Added   int `json:"added"`
	Removed int `json:"removed"`
	Updated int `json:"updated"`
}

// SyncGroups recomputes the membership of dynamic groups from the catalogue and updates the ClickHouse mirror. A new member is added at once (is_new),
// a catalogue-sourced member that no longer matches the rule is removed; manually added (pinned, source='manual') members are not touched, only their level/labels
// are refreshed from the catalogue. Those marked false positive are not added. Everything is written to the history. The result is the group's resolved membership in qs_group_objects
// (see "Membership resolution" in assurance_groups_pin.go).
func (s *SensitiveService) SyncGroups(ctx context.Context) (GroupSyncResult, error) {
	var res GroupSyncResult
	s.groupMu.Lock()
	defer s.groupMu.Unlock()
	db, err := s.groupDB()
	if err != nil {
		return res, err
	}
	if err := s.EnsureBuiltinGroups(ctx); err != nil {
		return res, err
	}
	cat, err := s.loadCatalogRows(ctx, db)
	if err != nil {
		return res, err
	}
	type grp struct {
		id   int64
		name string
		rule GroupRule
	}
	var groups []grp
	gr, err := db.QueryContext(ctx, `SELECT group_id, description, rule FROM qubesight_groups WHERE category='sensitive' AND kind='dynamic'`)
	if err != nil {
		return res, err
	}
	for gr.Next() {
		var g grp
		var rule []byte
		if err := gr.Scan(&g.id, &g.name, &rule); err != nil {
			gr.Close()
			return res, err
		}
		_ = json.Unmarshal(rule, &g.rule)
		groups = append(groups, g)
	}
	gr.Close()
	for _, g := range groups {
		res.Groups++
		want := map[string]catalogRow{}
		if err := validateGroupRule(g.rule); err == nil {
			for _, c := range cat {
				if g.rule.matches(c) {
					want[c.db+"\x00"+c.obj] = c
				}
			}
		}
		// Members marked false positive (2.0.100) are not added back to the group even if they match the rule.
		excl, err := groupExclusionKeys(ctx, db, g.id)
		if err != nil {
			return res, err
		}
		for k := range excl {
			delete(want, k)
		}
		have := map[string]struct {
			level string
		}{}
		hr, err := db.QueryContext(ctx, `SELECT db_name, obj, level FROM qs_group_objects WHERE group_id=$1 AND source='catalog'`, g.id)
		if err != nil {
			return res, err
		}
		for hr.Next() {
			var d, o, l string
			if err := hr.Scan(&d, &o, &l); err != nil {
				hr.Close()
				return res, err
			}
			have[d+"\x00"+o] = struct{ level string }{l}
		}
		hr.Close()
		// First fill: if the group never had a member before (no "added" in the history) today's members are the starting point, not counted as "new"; only an object that appears in the
		// catalogue later is marked "new" (so the review list is not filled with hundreds of rows at install).
		var populated bool
		if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM qs_group_history WHERE group_id=$1 AND action IN ('populated','added'))`, g.id).Scan(&populated); err != nil {
			return res, err
		}
		baseline := !populated
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return res, err
		}
		fail := func(e error) (GroupSyncResult, error) { _ = tx.Rollback(); return res, e }
		for k, c := range want {
			lab, _ := json.Marshal(nonNilStrings(c.labels))
			reg, _ := json.Marshal(nonNilStrings(c.regulations))
			if h, ok := have[k]; ok {
				if h.level != c.level {
					res.Updated++
				}
				if _, err := tx.ExecContext(ctx, `UPDATE qs_group_objects SET level=$4, labels=$5, regulations=$6 WHERE group_id=$1 AND db_name=$2 AND obj=$3`,
					g.id, c.db, c.obj, c.level, string(lab), string(reg)); err != nil {
					return fail(err)
				}
				continue
			}
			// If the same member was added manually its source is kept (no duplicate record); otherwise a new member from the catalogue.
			r, err := tx.ExecContext(ctx, `INSERT INTO qs_group_objects (group_id, db_name, obj, source, level, labels, regulations, added_by, is_new, reviewed_by, reviewed_at)
				VALUES ($1,$2,$3,'catalog',$4,$5,$6,'system',$7, CASE WHEN $7 THEN '' ELSE 'system (ilk dolum)' END, CASE WHEN $7 THEN NULL ELSE NOW() END)
				ON CONFLICT (group_id, db_name, obj) DO NOTHING`, g.id, c.db, c.obj, c.level, string(lab), string(reg), !baseline)
			if err != nil {
				return fail(err)
			}
			if n, _ := r.RowsAffected(); n == 0 {
				continue
			}
			res.Added++
			if err := groupHistory(ctx, tx, g.id, g.name, "added", c.db, c.obj, groupSourceCatalog, "system", map[string]any{"level": c.level, "labels": nonNilStrings(c.labels), "baseline": baseline}); err != nil {
				return fail(err)
			}
		}
		if baseline {
			// The group's first sync (even without members): every member added from now on counts as "new".
			if err := groupHistory(ctx, tx, g.id, g.name, "populated", "", "", groupSourceCatalog, "system", map[string]any{"members": len(want)}); err != nil {
				return fail(err)
			}
		}
		// Pinned (manually added) members stay independent of the rule; only the level/label information is updated from the catalogue.
		if _, err := tx.ExecContext(ctx, `UPDATE qs_group_objects o SET level=c.level, labels=c.labels, regulations=c.regulations FROM sensitive_catalog c
			WHERE o.group_id=$1 AND o.source='manual' AND c.db_name=o.db_name AND c.obj=o.obj
			AND (o.level<>c.level OR o.labels<>c.labels OR o.regulations<>c.regulations)`, g.id); err != nil {
			return fail(err)
		}
		for k := range have {
			if _, ok := want[k]; ok {
				continue
			}
			parts := strings.SplitN(k, "\x00", 2)
			if _, err := tx.ExecContext(ctx, `DELETE FROM qs_group_objects WHERE group_id=$1 AND db_name=$2 AND obj=$3 AND source='catalog'`, g.id, parts[0], parts[1]); err != nil {
				return fail(err)
			}
			res.Removed++
			if err := groupHistory(ctx, tx, g.id, g.name, "removed", parts[0], parts[1], groupSourceCatalog, "system", map[string]any{"reason": "no_longer_matches"}); err != nil {
				return fail(err)
			}
		}
		if err := tx.Commit(); err != nil {
			return res, err
		}
	}
	if err := s.mirrorGroups(ctx, db); err != nil {
		return res, err
	}
	return res, nil
}

// mirrorGroups mirrors the group memberships to ClickHouse (alarm scope); active=0 is written for members that no longer exist.
func (s *SensitiveService) mirrorGroups(ctx context.Context, db *sql.DB) error {
	if s.gm == nil || s.gm.Repo == nil || s.gm.Repo.Conn == nil {
		return nil
	}
	rows, err := db.QueryContext(ctx, `SELECT o.group_id, o.db_name, o.obj FROM qs_group_objects o JOIN qubesight_groups g ON g.group_id=o.group_id WHERE g.category='sensitive'`)
	if err != nil {
		return err
	}
	type key struct {
		id      int64
		db, obj string
	}
	live := map[key]bool{}
	var items []key
	for rows.Next() {
		var k key
		if err := rows.Scan(&k.id, &k.db, &k.obj); err != nil {
			rows.Close()
			return err
		}
		live[k] = true
		items = append(items, k)
	}
	rows.Close()
	conn := s.gm.Repo.Conn
	var tomb []key
	if r, err := conn.Query(ctx, `SELECT group_id, db_name, obj FROM qs_group_objects FINAL WHERE active = 1`); err == nil {
		for r.Next() {
			var id uint64
			var k key
			if r.Scan(&id, &k.db, &k.obj) == nil {
				k.id = int64(id)
				if !live[k] {
					tomb = append(tomb, k)
				}
			}
		}
		r.Close()
	} else {
		return err
	}
	version := uint64(time.Now().UnixNano())
	batch, err := conn.PrepareBatch(ctx, `INSERT INTO qs_group_objects (group_id, db_name, obj, active, version)`)
	if err != nil {
		return err
	}
	for _, k := range items {
		if err := batch.Append(uint64(k.id), k.db, k.obj, uint8(1), version); err != nil {
			return err
		}
	}
	for _, k := range tomb {
		if err := batch.Append(uint64(k.id), k.db, k.obj, uint8(0), version); err != nil {
			return err
		}
	}
	if err := batch.Send(); err != nil {
		return err
	}
	return conn.Exec(ctx, `OPTIMIZE TABLE qs_group_objects FINAL`)
}

// ---- okuma ----

func scanGroup(sc interface{ Scan(...any) error }) (ObjectGroup, error) {
	var g ObjectGroup
	var key sql.NullString
	var rule []byte
	var upd sql.NullTime
	if err := sc.Scan(&g.ID, &key, &g.Name, &g.NameEN, &g.Kind, &g.Builtin, &rule, &g.Notes, &g.CreatedBy, &upd, &g.Members, &g.NewMembers, &g.Pinned); err != nil {
		return g, err
	}
	g.Key = key.String
	_ = json.Unmarshal(rule, &g.Rule)
	if upd.Valid {
		v := upd.Time.UTC()
		g.UpdatedAt = &v
	}
	g.UsedBy = []string{}
	return g, nil
}

const groupSelect = `SELECT g.group_id, g.group_key, g.description, g.name_en, g.kind, g.builtin, g.rule, g.notes, g.created_by, g.updated_at,
	(SELECT count(*) FROM qs_group_objects o WHERE o.group_id=g.group_id), (SELECT count(*) FROM qs_group_objects o WHERE o.group_id=g.group_id AND o.is_new),
	CASE WHEN g.kind='dynamic' THEN (SELECT count(*) FROM qs_group_objects o WHERE o.group_id=g.group_id AND o.source='manual') ELSE 0 END
	FROM qubesight_groups g WHERE g.category='sensitive'`

// ListGroups returns the sensitive data groups (ready-made first) and the alarm rules that use them as scope.
func (s *SensitiveService) ListGroups(ctx context.Context, rulesUsing map[int64][]string) ([]ObjectGroup, error) {
	db, err := s.groupDB()
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, groupSelect+` ORDER BY g.builtin DESC, g.group_key NULLS LAST, g.description`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ObjectGroup{}
	for rows.Next() {
		g, err := scanGroup(rows)
		if err != nil {
			return nil, err
		}
		if u := rulesUsing[g.ID]; len(u) > 0 {
			g.UsedBy = u
		}
		out = append(out, g)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Ready-made ones in definition order (level -> class -> regulation), then user groups by name.
	order := map[string]int{}
	for i, b := range builtinGroups() {
		order[b.key] = i
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Builtin != b.Builtin {
			return a.Builtin
		}
		if a.Builtin {
			return order[a.Key] < order[b.Key]
		}
		return foldGroupName(a.Name) < foldGroupName(b.Name)
	})
	return out, nil
}

// GetGroup returns a group.
func (s *SensitiveService) GetGroup(ctx context.Context, id int64) (ObjectGroup, error) {
	db, err := s.groupDB()
	if err != nil {
		return ObjectGroup{}, err
	}
	return scanGroup(db.QueryRowContext(ctx, groupSelect+` AND g.group_id=$1`, id))
}

// GroupMembers returns the group's members (new ones first). onlyNew: only those not yet reviewed.
func (s *SensitiveService) GroupMembers(ctx context.Context, id int64, q string, onlyNew bool, limit, offset int) ([]GroupMember, int64, error) {
	return s.GroupMembersQ(ctx, id, GroupMemberQuery{Q: q, OnlyNew: onlyNew, Limit: limit, Offset: offset})
}

// GroupMemberQuery is the filter of the member list. OnlyPinned: only the manually added (pinned in a dynamic group).
type GroupMemberQuery struct {
	Q                   string
	OnlyNew, OnlyPinned bool
	Limit, Offset       int
}

// GroupMembersQ returns the members that match the filter; in a dynamic group pinned members are marked and whether they match the rule today is added.
func (s *SensitiveService) GroupMembersQ(ctx context.Context, id int64, f GroupMemberQuery) ([]GroupMember, int64, error) {
	db, err := s.groupDB()
	if err != nil {
		return nil, 0, err
	}
	limit, offset := f.Limit, f.Offset
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	if offset < 0 {
		offset = 0
	}
	var kind string
	var ruleRaw []byte
	if err := db.QueryRowContext(ctx, `SELECT kind, rule FROM qubesight_groups WHERE group_id=$1`, id).Scan(&kind, &ruleRaw); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, 0, err
	}
	var rule GroupRule
	_ = json.Unmarshal(ruleRaw, &rule)
	ruleOK := kind == GroupDynamic && validateGroupRule(rule) == nil
	q := strings.TrimSpace(f.Q)
	where := `o.group_id=$1 AND ($2='' OR o.db_name ILIKE '%'||$2||'%' OR o.obj ILIKE '%'||$2||'%') AND (NOT $3 OR o.is_new) AND (NOT $4 OR o.source='manual')`
	var total int64
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM qs_group_objects o WHERE `+where, id, q, f.OnlyNew, f.OnlyPinned).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := db.QueryContext(ctx, `SELECT o.db_name, o.obj, o.source, o.level, o.labels, o.regulations, o.added_at, o.added_by, o.is_new, o.reviewed_by, o.reviewed_at,
		c.level, c.labels, c.regulations
		FROM qs_group_objects o LEFT JOIN sensitive_catalog c ON c.db_name=o.db_name AND c.obj=o.obj AND o.source='manual' AND $7
		WHERE `+where+` ORDER BY o.is_new DESC, o.added_at DESC, o.db_name, o.obj LIMIT $5 OFFSET $6`, id, q, f.OnlyNew, f.OnlyPinned, limit, offset, kind == GroupDynamic)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []GroupMember{}
	for rows.Next() {
		var m GroupMember
		var lab, reg, cLab, cReg []byte
		var rev sql.NullTime
		var cLevel sql.NullString
		if err := rows.Scan(&m.DB, &m.Obj, &m.Source, &m.Level, &lab, &reg, &m.AddedAt, &m.AddedBy, &m.IsNew, &m.ReviewedBy, &rev, &cLevel, &cLab, &cReg); err != nil {
			return nil, 0, err
		}
		_ = json.Unmarshal(lab, &m.Labels)
		_ = json.Unmarshal(reg, &m.Regulations)
		m.Labels, m.Regulations = nonNilStrings(m.Labels), nonNilStrings(m.Regulations)
		if rev.Valid {
			v := rev.Time.UTC()
			m.ReviewedAt = &v
		}
		if kind == GroupDynamic && m.Source == groupSourceManual {
			m.Pinned = true
			match := false
			if cLevel.Valid && ruleOK {
				c := catalogRow{db: m.DB, obj: m.Obj, level: cLevel.String}
				_ = json.Unmarshal(cLab, &c.labels)
				_ = json.Unmarshal(cReg, &c.regulations)
				match = rule.matches(c)
			}
			m.RuleMatch = &match
		}
		out = append(out, m)
	}
	return out, total, rows.Err()
}

// GroupHistory returns the history (id 0 = all groups).
func (s *SensitiveService) GroupHistory(ctx context.Context, id int64, limit int) ([]GroupHistoryEntry, error) {
	out, _, err := s.GroupHistoryPage(ctx, GroupHistoryQuery{GroupID: id, Limit: limit})
	return out, err
}

// GroupHistoryQuery is the filter and page of the history list: time range [From, To), action, object/group/person search; page with Offset.
type GroupHistoryQuery struct {
	GroupID  int64
	Limit    int
	Offset   int
	From, To time.Time
	Action   string
	Q        string
}

// GroupHistoryPage returns the history that matches the filter (newest first) as a page, with the total count of records that match the filter.
func (s *SensitiveService) GroupHistoryPage(ctx context.Context, f GroupHistoryQuery) ([]GroupHistoryEntry, int, error) {
	db, err := s.groupDB()
	if err != nil {
		return nil, 0, err
	}
	if f.Limit <= 0 || f.Limit > 1000 {
		f.Limit = 200
	}
	if f.Offset < 0 {
		f.Offset = 0
	}
	var from, to any
	if !f.From.IsZero() {
		from = f.From
	}
	if !f.To.IsZero() {
		to = f.To
	}
	q := strings.TrimSpace(f.Q)
	where := `($1=0 OR group_id=$1) AND ($2::timestamptz IS NULL OR at >= $2) AND ($3::timestamptz IS NULL OR at < $3) AND ($4='' OR action=$4)
		AND ($5='' OR strpos(lower(db_name || '.' || obj || ' ' || group_name || ' ' || actor), lower($5)) > 0)`
	args := []any{f.GroupID, from, to, strings.TrimSpace(f.Action), q}
	var total int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM qs_group_history WHERE `+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := db.QueryContext(ctx, `SELECT id, group_id, group_name, action, db_name, obj, source, actor, details, at FROM qs_group_history
		WHERE `+where+` ORDER BY at DESC, id DESC LIMIT $6 OFFSET $7`, append(args, f.Limit, f.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []GroupHistoryEntry{}
	for rows.Next() {
		var h GroupHistoryEntry
		var det []byte
		if err := rows.Scan(&h.ID, &h.GroupID, &h.GroupName, &h.Action, &h.DB, &h.Obj, &h.Source, &h.Actor, &det, &h.At); err != nil {
			return nil, 0, err
		}
		_ = json.Unmarshal(det, &h.Details)
		h.GroupNameEN = builtinGroupNameEN(h.GroupName)
		out = append(out, h)
	}
	return out, total, rows.Err()
}

// GroupRef is the id and name of a group an object is a member of.
type GroupRef struct {
	ID   int64
	Name string
}

// GroupsForObject are the sensitive data groups an object is a member of: ready-made ones in definition order (level -> class -> regulation), then
// user groups by name (for the alarm field and syslog).
func (s *SensitiveService) GroupsForObject(ctx context.Context, dbName, obj string) []GroupRef {
	db := s.pg()
	if db == nil {
		return nil
	}
	rows, err := db.QueryContext(ctx, `SELECT g.group_id, g.description, COALESCE(g.group_key, ''), g.builtin FROM qs_group_objects o JOIN qubesight_groups g ON g.group_id=o.group_id
		WHERE g.category='sensitive' AND o.db_name=$1 AND o.obj=$2`, dbName, obj)
	if err != nil {
		return nil
	}
	defer rows.Close()
	type row struct {
		ref     GroupRef
		key     string
		builtin bool
	}
	var list []row
	for rows.Next() {
		var r row
		if rows.Scan(&r.ref.ID, &r.ref.Name, &r.key, &r.builtin) == nil {
			list = append(list, r)
		}
	}
	order := map[string]int{}
	for i, b := range builtinGroups() {
		order[b.key] = i
	}
	sort.SliceStable(list, func(i, j int) bool {
		a, b := list[i], list[j]
		if a.builtin != b.builtin {
			return a.builtin
		}
		if a.builtin {
			return order[a.key] < order[b.key]
		}
		return foldGroupName(a.ref.Name) < foldGroupName(b.ref.Name)
	})
	out := make([]GroupRef, len(list))
	for i, r := range list {
		out[i] = r.ref
	}
	return out
}

// GroupNamesForObject are the names of GroupsForObject.
func (s *SensitiveService) GroupNamesForObject(ctx context.Context, dbName, obj string) []string {
	var out []string
	for _, g := range s.GroupsForObject(ctx, dbName, obj) {
		out = append(out, g.Name)
	}
	return out
}

// ---- yazma ----

// GroupInput is the group create/update request.
type GroupInput struct {
	Name   *string    `json:"name"`
	NameEN *string    `json:"name_en"`
	Kind   string     `json:"kind"`
	Rule   *GroupRule `json:"rule"`
	Notes  *string    `json:"notes"`
}

var (
	errGroupBuiltin  = errors.New("hazır grup değiştirilemez ya da silinemez; kendi grubunuzu oluşturun")
	errGroupNotFound = errors.New("grup bulunamadı")
	errGroupNotStat  = errors.New("dinamik grubun üyeleri kuraldan gelir; nesneyi kuraldan bağımsız tutmak için \"Elle ekle (sabitle)\" kullanın")
)

func cleanGroupName(n string) (string, error) {
	n = strings.TrimSpace(n)
	if n == "" || len(n) > 120 {
		return "", errors.New("grup adı zorunlu (en çok 120 karakter)")
	}
	if strings.IndexFunc(n, func(r rune) bool { return r < 32 }) >= 0 {
		return "", errors.New("grup adında denetim karakteri olamaz")
	}
	return n, nil
}

// foldGroupName folds group names for comparison: case and the Turkish I/i (dotted and dotless) difference are ignored ("TABLOLARI" = "tabloları").
func foldGroupName(n string) string {
	return strings.NewReplacer("ı", "i", "İ", "i", "I", "i").Replace(strings.ToLower(strings.Join(strings.Fields(n), " ")))
}

// groupNameTaken: whether another sensitive data group has the same (folded) name (except: itself).
func (s *SensitiveService) groupNameTaken(ctx context.Context, db *sql.DB, name string, except int64) (bool, error) {
	rows, err := db.QueryContext(ctx, `SELECT group_id, description FROM qubesight_groups WHERE category='sensitive'`)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	want := foldGroupName(name)
	for rows.Next() {
		var id int64
		var d string
		if err := rows.Scan(&id, &d); err != nil {
			return false, err
		}
		if id != except && foldGroupName(d) == want {
			return true, nil
		}
	}
	return false, rows.Err()
}

// CreateGroup creates a user group.
func (s *SensitiveService) CreateGroup(ctx context.Context, in GroupInput, actor string) (ObjectGroup, error) {
	db, err := s.groupDB()
	if err != nil {
		return ObjectGroup{}, err
	}
	if in.Name == nil {
		return ObjectGroup{}, errors.New("grup adı zorunlu")
	}
	name, err := cleanGroupName(*in.Name)
	if err != nil {
		return ObjectGroup{}, err
	}
	kind := in.Kind
	if kind == "" {
		kind = GroupStatic
	}
	if kind != GroupStatic && kind != GroupDynamic {
		return ObjectGroup{}, errors.New("grup türü static ya da dynamic olmalı")
	}
	rule := GroupRule{}
	if in.Rule != nil {
		rule = normGroupRule(*in.Rule)
	}
	if kind == GroupDynamic {
		if err := validateGroupRule(rule); err != nil {
			return ObjectGroup{}, err
		}
	} else {
		rule = GroupRule{}
	}
	dup, err := s.groupNameTaken(ctx, db, name, 0)
	if err != nil {
		return ObjectGroup{}, err
	}
	if dup {
		return ObjectGroup{}, fmt.Errorf("bu adla bir grup zaten var: %q", name)
	}
	nameEN, notes := "", ""
	if in.NameEN != nil {
		nameEN = strings.TrimSpace(*in.NameEN)
	}
	if in.Notes != nil {
		notes = strings.TrimSpace(*in.Notes)
	}
	rb, _ := json.Marshal(rule)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return ObjectGroup{}, err
	}
	id, err := nextGroupID(ctx, tx)
	if err == nil {
		_, err = tx.ExecContext(ctx, `INSERT INTO qubesight_groups (group_id, description, type, application, tuple_count, source, kind, category, rule, builtin, name_en, notes, created_by)
			VALUES ($1,$2,$3,'Hassas Veri',1,'qubesight',$4,'sensitive',$5,false,$6,$7,$8)`, id, name, groupTypeObjects, kind, string(rb), nameEN, notes, actor)
	}
	if err == nil {
		err = groupHistory(ctx, tx, id, name, "created", "", "", groupSourceManual, actor, map[string]any{"kind": kind, "rule": rule})
	}
	if err != nil {
		_ = tx.Rollback()
		return ObjectGroup{}, err
	}
	if err := tx.Commit(); err != nil {
		return ObjectGroup{}, err
	}
	if kind == GroupDynamic {
		if _, err := s.SyncGroups(ctx); err != nil {
			return ObjectGroup{}, err
		}
	}
	return s.GetGroup(ctx, id)
}

// UpdateGroup updates the name/note/rule of a user group (the kind does not change).
func (s *SensitiveService) UpdateGroup(ctx context.Context, id int64, in GroupInput, actor string) (ObjectGroup, error) {
	db, err := s.groupDB()
	if err != nil {
		return ObjectGroup{}, err
	}
	g, err := s.GetGroup(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return ObjectGroup{}, errGroupNotFound
	} else if err != nil {
		return ObjectGroup{}, err
	}
	if g.Builtin {
		return ObjectGroup{}, errGroupBuiltin
	}
	name, nameEN, notes, rule := g.Name, g.NameEN, g.Notes, g.Rule
	if in.Name != nil {
		if name, err = cleanGroupName(*in.Name); err != nil {
			return ObjectGroup{}, err
		}
		dup, err := s.groupNameTaken(ctx, db, name, id)
		if err != nil {
			return ObjectGroup{}, err
		}
		if dup {
			return ObjectGroup{}, fmt.Errorf("bu adla bir grup zaten var: %q", name)
		}
	}
	if in.NameEN != nil {
		nameEN = strings.TrimSpace(*in.NameEN)
	}
	if in.Notes != nil {
		notes = strings.TrimSpace(*in.Notes)
	}
	if in.Rule != nil && g.Kind == GroupDynamic {
		rule = normGroupRule(*in.Rule)
		if err := validateGroupRule(rule); err != nil {
			return ObjectGroup{}, err
		}
	}
	rb, _ := json.Marshal(rule)
	if _, err := db.ExecContext(ctx, `UPDATE qubesight_groups SET description=$2, name_en=$3, notes=$4, rule=$5, updated_at=NOW() WHERE group_id=$1`, id, name, nameEN, notes, string(rb)); err != nil {
		return ObjectGroup{}, err
	}
	_ = groupHistory(ctx, db, id, name, "updated", "", "", groupSourceManual, actor, map[string]any{"name_before": g.Name, "rule_before": g.Rule, "rule": rule})
	if g.Kind == GroupDynamic {
		if _, err := s.SyncGroups(ctx); err != nil {
			return ObjectGroup{}, err
		}
	}
	return s.GetGroup(ctx, id)
}

// DeleteGroup deletes a user group. Rejected if an alarm rule uses it (so that the rule is not left without scope).
func (s *SensitiveService) DeleteGroup(ctx context.Context, id int64, usedBy []string, actor string) error {
	db, err := s.groupDB()
	if err != nil {
		return err
	}
	g, err := s.GetGroup(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return errGroupNotFound
	} else if err != nil {
		return err
	}
	if g.Builtin {
		return errGroupBuiltin
	}
	if len(usedBy) > 0 {
		return fmt.Errorf("grup şu alarm kurallarında kapsam olarak kullanılıyor; önce kurallardan çıkarın: %s", strings.Join(usedBy, ", "))
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM qubesight_groups WHERE group_id=$1 AND NOT builtin`, id); err != nil {
		_ = tx.Rollback()
		return err
	}
	if err := groupHistory(ctx, tx, id, g.Name, "deleted", "", "", groupSourceManual, actor, map[string]any{"members": g.Members}); err != nil {
		_ = tx.Rollback()
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return s.mirrorGroups(ctx, db)
}

// GroupObjectRef is a manually added/removed member.
type GroupObjectRef struct {
	DB  string `json:"db_name"`
	Obj string `json:"object"`
}

func cleanObjectRefs(in []GroupObjectRef) ([]GroupObjectRef, error) {
	if len(in) == 0 {
		return nil, errors.New("en az bir nesne gerekli")
	}
	if len(in) > maxGroupMembersAdd {
		return nil, fmt.Errorf("tek seferde en çok %d nesne", maxGroupMembersAdd)
	}
	out := make([]GroupObjectRef, 0, len(in))
	for _, r := range in {
		r.DB, r.Obj = strings.TrimSpace(r.DB), strings.TrimSpace(r.Obj)
		if r.Obj == "" || len(r.Obj) > 255 || len(r.DB) > 255 {
			return nil, errors.New("nesne adı zorunlu (en çok 255 karakter)")
		}
		if strings.IndexFunc(r.DB+r.Obj, func(c rune) bool { return c < 32 }) >= 0 {
			return nil, errors.New("nesne adında denetim karakteri olamaz")
		}
		out = append(out, r)
	}
	return out, nil
}

// AddGroupMembers adds objects manually to a static group (the level/label is copied if there is catalogue information). A manually added member does not count as "new".
func (s *SensitiveService) AddGroupMembers(ctx context.Context, id int64, refs []GroupObjectRef, actor string) (int, error) {
	db, err := s.groupDB()
	if err != nil {
		return 0, err
	}
	g, err := s.GetGroup(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, errGroupNotFound
	} else if err != nil {
		return 0, err
	}
	if g.Kind != GroupStatic {
		return 0, errGroupNotStat
	}
	refs, err = cleanObjectRefs(refs)
	if err != nil {
		return 0, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	added := 0
	for _, r := range refs {
		res, err := tx.ExecContext(ctx, `INSERT INTO qs_group_objects (group_id, db_name, obj, source, level, labels, regulations, added_by, is_new, reviewed_by, reviewed_at)
			SELECT $1, $2, $3, 'manual', COALESCE(c.level, ''), COALESCE(c.labels, '[]'::jsonb), COALESCE(c.regulations, '[]'::jsonb), $4, false, $4, NOW()
			FROM (SELECT 1) one LEFT JOIN sensitive_catalog c ON c.db_name=$2 AND c.obj=$3
			ON CONFLICT (group_id, db_name, obj) DO NOTHING`, id, r.DB, r.Obj, actor)
		if err != nil {
			_ = tx.Rollback()
			return 0, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			added++
			if err := groupHistory(ctx, tx, id, g.Name, "added", r.DB, r.Obj, groupSourceManual, actor, nil); err != nil {
				_ = tx.Rollback()
				return 0, err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return added, s.mirrorGroups(ctx, db)
}

// RemoveGroupMembers removes manual members from a static group.
func (s *SensitiveService) RemoveGroupMembers(ctx context.Context, id int64, refs []GroupObjectRef, actor string) (int, error) {
	db, err := s.groupDB()
	if err != nil {
		return 0, err
	}
	g, err := s.GetGroup(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, errGroupNotFound
	} else if err != nil {
		return 0, err
	}
	if g.Kind != GroupStatic {
		return 0, errGroupNotStat
	}
	refs, err = cleanObjectRefs(refs)
	if err != nil {
		return 0, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	removed := 0
	for _, r := range refs {
		res, err := tx.ExecContext(ctx, `DELETE FROM qs_group_objects WHERE group_id=$1 AND db_name=$2 AND obj=$3`, id, r.DB, r.Obj)
		if err != nil {
			_ = tx.Rollback()
			return 0, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			removed++
			if err := groupHistory(ctx, tx, id, g.Name, "removed", r.DB, r.Obj, groupSourceManual, actor, nil); err != nil {
				_ = tx.Rollback()
				return 0, err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return removed, s.mirrorGroups(ctx, db)
}

// ReviewGroupMembers marks new members as reviewed (all of the group's new ones if refs is empty).
func (s *SensitiveService) ReviewGroupMembers(ctx context.Context, id int64, refs []GroupObjectRef, actor string) (int, error) {
	db, err := s.groupDB()
	if err != nil {
		return 0, err
	}
	g, err := s.GetGroup(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, errGroupNotFound
	} else if err != nil {
		return 0, err
	}
	var res sql.Result
	if len(refs) == 0 {
		res, err = db.ExecContext(ctx, `UPDATE qs_group_objects SET is_new=false, reviewed_by=$2, reviewed_at=NOW() WHERE group_id=$1 AND is_new`, id, actor)
	} else {
		if refs, err = cleanObjectRefs(refs); err != nil {
			return 0, err
		}
		n := 0
		for _, r := range refs {
			rr, e := db.ExecContext(ctx, `UPDATE qs_group_objects SET is_new=false, reviewed_by=$4, reviewed_at=NOW() WHERE group_id=$1 AND db_name=$2 AND obj=$3 AND is_new`, id, r.DB, r.Obj, actor)
			if e != nil {
				return n, e
			}
			if k, _ := rr.RowsAffected(); k > 0 {
				n++
			}
		}
		if n > 0 {
			_ = groupHistory(ctx, db, id, g.Name, "reviewed", "", "", groupSourceManual, actor, map[string]any{"count": n})
		}
		return n, nil
	}
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	if n > 0 {
		_ = groupHistory(ctx, db, id, g.Name, "reviewed", "", "", groupSourceManual, actor, map[string]any{"count": n, "all": true})
	}
	return int(n), nil
}

// parseGroupIDs converts the alarm rule's "groups" parameter to group ids (number or number text).
func parseGroupIDs(p map[string]any) []int64 {
	raw, ok := p["groups"]
	if !ok || raw == nil {
		return nil
	}
	var out []int64
	add := func(v any) {
		switch x := v.(type) {
		case float64:
			out = append(out, int64(x))
		case int:
			out = append(out, int64(x))
		case int64:
			out = append(out, x)
		case string:
			if n, err := strconv.ParseInt(strings.TrimSpace(x), 10, 64); err == nil {
				out = append(out, n)
			}
		case json.Number:
			if n, err := x.Int64(); err == nil {
				out = append(out, n)
			}
		}
	}
	switch x := raw.(type) {
	case []any:
		for _, v := range x {
			add(v)
		}
	case []string:
		for _, v := range x {
			add(v)
		}
	case []int64:
		out = append(out, x...)
	default:
		add(x)
	}
	return out
}

// foldASCIIName folds a name to ASCII and to a single dash/space form ("Düzenleme – SOX" = "Duzenleme - SOX").
func foldASCIIName(n string) string {
	r := strings.NewReplacer("–", "-", "—", "-", "ı", "i", "İ", "i", "ş", "s", "Ş", "s", "ğ", "g", "Ğ", "g", "ü", "u", "Ü", "u", "ö", "o", "Ö", "o", "ç", "c", "Ç", "c")
	return strings.ToLower(strings.Join(strings.Fields(r.Replace(n)), " "))
}

// builtinGroupNameEN gives the English name of a stored group name if it is that of a ready-made group; otherwise "".
func builtinGroupNameEN(name string) string {
	want := foldASCIIName(name)
	if want == "" {
		return ""
	}
	for _, b := range builtinGroups() {
		if foldASCIIName(b.name) == want || foldASCIIName(b.nameEN) == want {
			return b.nameEN
		}
	}
	return ""
}

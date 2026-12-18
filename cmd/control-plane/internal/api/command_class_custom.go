// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/cmdclass"
)

// Command groups (Assurance Center -> Groups -> Command groups, 2.0.100; design: docs/plans/GROUPS_TYPES_2_0_100.md). The reports'
// "Command Class" filter (SELECT/DML/DDL/DCL/TCL/EXEC/SESSION/PROC/ADMIN) derives from the internal/cmdclass table; an administrator can assign a verb to
// the operation class they want. The assignment is put IN FRONT of the built-in rules (the first match wins): a new verb enters that group, a built-in
// verb moves to another group. Deleting an assignment returns the verb to its built-in group. Read-time expressions are rebuilt immediately (on the other cluster nodes
// within 60 s) with the new table; in the hourly summaries the days containing the changed verb are written to the repair queue. The worker's write-time
// query_category column does not change.

const settingCommandOverrides = "command_class_overrides"

// commandOverride: the operation class a verb was assigned to by the administrator.
type commandOverride struct {
	Verb  string    `json:"verb"`
	Class string    `json:"class"` // operation class (SELECT, INSERT, UPDATE, DELETE, TRUNCATE, DCL, DDL, EXEC, TCL, SESSION, PROC, ADMIN)
	By    string    `json:"by"`
	At    time.Time `json:"at"`
}

var commandVerbRe = regexp.MustCompile(`^[A-Z][A-Z0-9_$]{0,63}$`)

// commandOpClasses: the operation classes that can be assigned (the classes in the table).
var commandOpClasses = []string{"SELECT", "INSERT", "UPDATE", "DELETE", "TRUNCATE", "DCL", "DDL", "EXEC", "TCL", "SESSION", "PROC", "ADMIN"}

type classEntry = struct{ class, re string }

var opClassState = struct {
	sync.RWMutex
	table     []classEntry
	verbExpr  string
	overrides []commandOverride
	custom    []cmdclass.Rule
	loadedAt  time.Time
}{}

func init() { applyCommandOverrides(nil) }

// opClassesNow: the current classification table (ClickHouse form).
func opClassesNow() []classEntry {
	opClassState.RLock()
	defer opClassState.RUnlock()
	return opClassState.table
}

// opVerbExprNow: the live row's operation verb expression (with the current table).
func opVerbExprNow() string {
	opClassState.RLock()
	defer opClassState.RUnlock()
	return opClassState.verbExpr
}

// customCommandRules: assignments -> priority rules (one rule per class, verbs sorted).
func customCommandRules(list []commandOverride) []cmdclass.Rule {
	by := map[string][]string{}
	for _, o := range list {
		by[o.Class] = append(by[o.Class], o.Verb)
	}
	var out []cmdclass.Rule
	for _, c := range commandOpClasses {
		if ws := by[c]; len(ws) > 0 {
			sort.Strings(ws)
			out = append(out, cmdclass.Rule{Class: c, Words: ws})
		}
	}
	return out
}

func applyCommandOverrides(list []commandOverride) {
	custom := customCommandRules(list)
	rules := append(append([]cmdclass.Rule{}, custom...), cmdclass.Rules...)
	table := chClassTable(rules)
	verb := opVerbOfWith(table, "verb")
	opClassState.Lock()
	opClassState.table, opClassState.verbExpr, opClassState.overrides, opClassState.custom = table, verb, list, custom
	opClassState.loadedAt = time.Now()
	opClassState.Unlock()
}

func currentCommandOverrides() ([]commandOverride, []cmdclass.Rule) {
	opClassState.RLock()
	defer opClassState.RUnlock()
	return append([]commandOverride(nil), opClassState.overrides...), opClassState.custom
}

func loadCommandOverrides(ctx context.Context, db *sql.DB) ([]commandOverride, error) {
	if db == nil {
		return nil, nil
	}
	var raw []byte
	err := db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, settingCommandOverrides).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var list []commandOverride
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, err
	}
	clean := list[:0]
	for _, o := range list {
		if commandVerbRe.MatchString(o.Verb) && containsStr(commandOpClasses, o.Class) {
			clean = append(clean, o)
		}
	}
	return clean, nil
}

func sameOverrides(a, b []commandOverride) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Verb != b[i].Verb || a[i].Class != b[i].Class {
			return false
		}
	}
	return true
}

// refreshCommandOverrides: loads the assignments from the settings database (rebuilds the table if changed). Cluster nodes call this every 60 s;
// so a change made on one node also takes effect on the others.
func (a *Assurance) refreshCommandOverrides(ctx context.Context) {
	list, err := loadCommandOverrides(ctx, a.pg())
	if err != nil {
		log.Printf("[command-groups] could not read the assignments: %v", err)
		return
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Verb < list[j].Verb })
	cur, _ := currentCommandOverrides()
	if !sameOverrides(cur, list) {
		applyCommandOverrides(list)
	}
}

// StartCommandOverrideSync: loads at startup, then refreshes every 60 s.
func (a *Assurance) StartCommandOverrideSync(ctx context.Context) {
	a.refreshCommandOverrides(ctx)
	go func() {
		t := time.NewTicker(60 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				a.refreshCommandOverrides(ctx)
			}
		}
	}()
}

// ---- read: command groups ----

type commandGroupWord struct {
	Word    string `json:"word"`
	OpClass string `json:"op_class"`
	Kind    string `json:"kind"` // word | prefix | pattern | custom
	MovedTo string `json:"moved_to,omitempty"`
	By      string `json:"by,omitempty"`
	At      string `json:"at,omitempty"`
}

type commandGroup struct {
	Class     string             `json:"class"`
	OpClasses []string           `json:"op_classes"`
	Words     []commandGroupWord `json:"words"`
	Custom    int                `json:"custom"`
	MovedAway int                `json:"moved_away"`
}

// commandGroups: members per command class (built-in words/prefixes/patterns + assignments). A built-in word moved to another group
// is marked with MovedTo (it is no longer counted in that group).
func commandGroups(overrides []commandOverride) []commandGroup {
	ov := map[string]commandOverride{}
	for _, o := range overrides {
		ov[o.Verb] = o
	}
	groups := map[string]*commandGroup{}
	var order []string
	get := func(cls string) *commandGroup {
		g := groups[cls]
		if g == nil {
			g = &commandGroup{Class: cls, OpClasses: []string{}, Words: []commandGroupWord{}}
			groups[cls] = g
			order = append(order, cls)
		}
		return g
	}
	for _, c := range commandClasses {
		get(c)
	}
	seen := map[string]bool{}
	for _, r := range cmdclass.Rules {
		g := get(cmdclass.CommandClass(r.Class))
		if !containsStr(g.OpClasses, r.Class) {
			g.OpClasses = append(g.OpClasses, r.Class)
		}
		for _, w := range r.Words {
			if seen[w] {
				continue // the same word was already counted in the priority rule (the first match wins)
			}
			seen[w] = true
			cw := commandGroupWord{Word: w, OpClass: r.Class, Kind: "word"}
			if o, ok := ov[w]; ok && o.Class != r.Class {
				cw.MovedTo = o.Class
				g.MovedAway++
			}
			g.Words = append(g.Words, cw)
		}
		for _, p := range r.Prefixes {
			g.Words = append(g.Words, commandGroupWord{Word: p + "…", OpClass: r.Class, Kind: "prefix"})
		}
		if r.Pattern != "" {
			g.Words = append(g.Words, commandGroupWord{Word: r.Pattern, OpClass: r.Class, Kind: "pattern"})
		}
	}
	for _, o := range overrides {
		g := get(cmdclass.CommandClass(o.Class))
		g.Words = append(g.Words, commandGroupWord{Word: o.Verb, OpClass: o.Class, Kind: "custom", By: o.By, At: o.At.UTC().Format(time.RFC3339)})
		g.Custom++
	}
	out := make([]commandGroup, 0, len(order))
	for _, c := range order {
		out = append(out, *groups[c])
	}
	return out
}

// GET /api/v1/assurance/command-groups - grup okuyan her rol.
func (a *Assurance) handleCommandGroups(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, groupReaderRoles...); !ok {
		return
	}
	a.refreshCommandOverrides(r.Context())
	ov, _ := currentCommandOverrides()
	writeJSON(w, http.StatusOK, map[string]any{"groups": commandGroups(ov), "op_classes": commandOpClasses, "overrides": ov})
}

// ---- yazma ----

func (a *Assurance) saveCommandOverrides(ctx context.Context, mutate func(map[string]commandOverride) error) ([]commandOverride, error) {
	db := a.pg()
	if db == nil {
		return nil, errSensitiveNoDB
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(73119022)`); err != nil {
		return nil, err
	}
	var raw []byte
	m := map[string]commandOverride{}
	err = tx.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, settingCommandOverrides).Scan(&raw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if len(raw) > 0 {
		var list []commandOverride
		if err := json.Unmarshal(raw, &list); err == nil {
			for _, o := range list {
				m[o.Verb] = o
			}
		}
	}
	if err := mutate(m); err != nil {
		return nil, err
	}
	list := make([]commandOverride, 0, len(m))
	for _, o := range m {
		list = append(list, o)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Verb < list[j].Verb })
	b, _ := json.Marshal(list)
	if _, err := tx.ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, settingCommandOverrides, string(b)); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	applyCommandOverrides(list)
	return list, nil
}

// queueCommandRepair: the hourly summaries of the days containing the changed verb (in the verb field or in the query's first word) are rebuilt.
func (a *Assurance) queueCommandRepair(ctx context.Context, verbs []string) {
	if a.GM == nil || a.GM.Repo == nil || a.GM.Repo.Conn == nil || len(verbs) == 0 {
		return
	}
	cond := "request_type IN ('DB_SQL','DB_ACCESS') AND (upper(trimBoth(toString(verb))) IN ? OR upper(extract(sql_query, '^\\\\s*([A-Za-z_][A-Za-z0-9_$]*)')) IN ?)"
	if err := a.GM.markDashRepair(ctx, "command_class_custom", cond, verbs, verbs); err != nil {
		log.Printf("[command-groups] could not mark the summary repair: %v", err)
	}
}

type commandOverrideBody struct {
	Verb  string `json:"verb"`
	Class string `json:"class"`
}

// PUT /api/v1/assurance/command-groups/overrides {verb, class} - administrator. DELETE ?verb=X - deletes the assignment. POST .../reset - deletes all.
func (a *Assurance) handleCommandOverrideSet(w http.ResponseWriter, r *http.Request) {
	u, ok := requireRole(w, r, auth.RoleAdmin)
	if !ok {
		return
	}
	var body commandOverrideBody
	if !decodeJSON(w, r, &body) {
		return
	}
	verb := strings.ToUpper(strings.TrimSpace(body.Verb))
	class := strings.ToUpper(strings.TrimSpace(body.Class))
	if !commandVerbRe.MatchString(verb) {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("Komut tek bir sözcük olmalı (harf, rakam, _ ya da $; en çok 64 karakter)", "The command must be a single word (letters, digits, _ or $; up to 64 characters)"))
		return
	}
	if !containsStr(commandOpClasses, class) {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("Geçersiz komut grubu", "Invalid command group"))
		return
	}
	builtin := cmdclass.OpClass(verb)
	list, err := a.saveCommandOverrides(r.Context(), func(m map[string]commandOverride) error {
		if builtin == class {
			delete(m, verb) // being assigned to its built-in group: no assignment needed
			return nil
		}
		m[verb] = commandOverride{Verb: verb, Class: class, By: u.Username, At: time.Now().UTC()}
		return nil
	})
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	a.queueCommandRepair(r.Context(), []string{verb})
	a.auditReq(r, AuditCatConfig, "command_class_override", "success", "command", verb, map[string]any{"class": class, "builtin_class": builtin})
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "overrides": list, "groups": commandGroups(list)})
}

func (a *Assurance) handleCommandOverrideDelete(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, auth.RoleAdmin); !ok {
		return
	}
	verb := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("verb")))
	if !commandVerbRe.MatchString(verb) {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("Geçersiz komut", "Invalid command"))
		return
	}
	list, err := a.saveCommandOverrides(r.Context(), func(m map[string]commandOverride) error { delete(m, verb); return nil })
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	a.queueCommandRepair(r.Context(), []string{verb})
	a.auditReq(r, AuditCatConfig, "command_class_override", "success", "command", verb, map[string]any{"removed": true, "builtin_class": cmdclass.OpClass(verb)})
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "overrides": list, "groups": commandGroups(list)})
}

func (a *Assurance) handleCommandOverrideReset(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, auth.RoleAdmin); !ok {
		return
	}
	var verbs []string
	list, err := a.saveCommandOverrides(r.Context(), func(m map[string]commandOverride) error {
		for k := range m {
			verbs = append(verbs, k)
			delete(m, k)
		}
		return nil
	})
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	a.queueCommandRepair(r.Context(), verbs)
	a.auditReq(r, AuditCatConfig, "command_class_override", "success", "command", "*", map[string]any{"reset": true, "verbs": verbs})
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "overrides": list, "groups": commandGroups(list)})
}

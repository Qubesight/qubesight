// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/qubesight/control-plane/internal/cmdclass"
)

// Command class (SELECT/DML/DDL/DCL/TCL/EXEC/SESSION/PROC/ADMIN): the home page's "SQL Command Breakdown", the Audit dashboard's "SQL Class
// Distribution" (both dash_facts_hourly.cls), the reports' "Command Class" column/filter and the security dashboard's read detections
// use this class. The person map and the Assurance Center show the finer operation class (SELECT/INSERT/UPDATE/DELETE/TRUNCATE/DDL/DCL/EXEC/TCL/SESSION/
// PROC/ADMIN). Both derive from the same verb table (internal/cmdclass -> opClassesNow()) and the same verb normalisation (opVerbOf):
// the command class is a coarse grouping of the operation class (INSERT/UPDATE/DELETE -> DML, TRUNCATE -> DDL). So the same MongoDB "find" event is counted as a
// read (SELECT) on every screen, and the same "BEGIN" as TCL on every screen. OTHER is only a theoretical fallback (unrecognised multi-word text):
// every command observed in the lab with v3 (SET/USE/IF/DECLARE/DBCC/BACKUP/__CB/hello...) falls into a class. A row with an empty verb and empty query text
// (an access record without a command) has an empty class; the dashboards show this separately as "no command text".

// commandClasses: the fixed list of command classes (OTHER is the theoretical fallback; a row without command text has an empty class).
var commandClasses = []string{"SELECT", "DML", "DDL", "DCL", "TCL", "EXEC", "SESSION", "PROC", "ADMIN"}

// commandVerbExpr: the verb the command class is based on. For restore rows the effective verb is used (GDM_SENTENCE mapping, resolved metadata);
// for live rows the effective verb is the raw verb column, i.e. the same as the person map's verb (opVerbExprNow()).
func commandVerbExpr() string { return opVerbOf(guardiumEffectiveVerbExpr) }

// commandClassExpr converts the effective verb to a command class: SELECT, DML, DDL, DCL, TCL, EXEC, SESSION, PROC, ADMIN or OTHER (empty if the verb and
// the query text are empty). The verb is case-insensitive and can be multi-word (create event session).
func commandClassExpr() string { return commandClassExprWith(guardiumEffectiveVerbExpr) }

// commandClassExprWith: the same class, with the given verb expression (in the analysis summary's patterns the verb column is "verb" and the query text is "sql_query").
func commandClassExprWith(verb string) string {
	return "arrayElement(arrayMap(_qs_v -> " + commandClassOf("_qs_v", opClassesNow()) + ", [" + opVerbOf(verb) + "]), 1)"
}

// commandClassTokens: the words that must appear in the verb, or in the first word of the query text, of a row that falls into one of the classes
// (cmdclass.Rule.PrefilterTokens). nil for the unrecognised class (OTHER).
func commandClassTokens(classes []string) []string {
	want := map[string]bool{}
	for _, c := range classes {
		if !containsStr(commandClasses, c) {
			return nil
		}
		want[c] = true
	}
	var out []string
	seen := map[string]bool{}
	_, custom := currentCommandOverrides() // the verbs assigned by the administrator also enter the prefilter (otherwise those rows would be filtered out)
	for _, r := range append(append([]cmdclass.Rule{}, custom...), cmdclass.Rules...) {
		if want[cmdclass.CommandClass(r.Class)] {
			for _, t := range r.PrefilterTokens() {
				if !seen[t] {
					seen[t] = true
					out = append(out, t)
				}
			}
		}
	}
	return out
}

// commandClassPrefilter: a cheap superset of the command class filter (substring search). The class expression is computed on every row with regular expressions:
// in the lab a one-year DDL count took 138 s; with the prefilter it runs on the candidate rows. Empty if the class is not recognised.
func commandClassPrefilter(verb string, classes []string) (string, []any) {
	return commandClassPrefilterFor(verb, classes, verb == guardiumEffectiveVerbExpr)
}

// commandClassPrefilterFor: effective is given explicitly. It must be false for the analysis summary's patterns (only the verb and sql_query columns):
// in tests, when the effective verb expression was reduced to plain "verb", the string comparison pulled the restore columns (meta_resolved, source,
// construct_id) into the pattern condition; the pattern query failed and operation-filtered questions such as "how many truncates" never used the fast path (2.0.99).
func commandClassPrefilterFor(verb string, classes []string, effective bool) (string, []any) {
	toks := commandClassTokens(classes)
	if len(toks) == 0 {
		return "", nil
	}
	var cond string
	var args []any
	if effective {
		cond, args = effectiveVerbMayContain(toks)
	} else {
		cond, args = "(multiSearchAnyCaseInsensitive(toString("+verb+"), ?) OR multiSearchAnyCaseInsensitiveUTF8("+sqlFirstWord+", ?))", []any{toks, toks}
	}
	// A bare-name statement ("q") contains no word but is EXEC (opVerbOf).
	if containsStr(classes, "EXEC") {
		cond = "(" + cond + " OR " + sqlBareCall + " != '')"
	}
	return cond, args
}

// effectiveVerbMayContain: a cheap superset of the rows whose effective verb (guardiumEffectiveVerbExpr) or the first word of the query may contain one of these words.
// The effective verb comes from the GDM_SENTENCE mapping (joinGet) in a restore row; when the prefilter computed it on every row it was itself
// expensive (2.0.55 lab: the candidate scan of a 2026 DELETE report took 48 s). The row passes if the verb column or the query text contains the word, or if the verb
// may come from the mapping (an unresolved restore row); the others never enter the expensive expression.
//
// In the class and head-verb filters the word is at the start of the verb or of the query's FIRST word (opVerbOf: the effective verb, otherwise sqlFirstWord):
// searching the whole query text was unnecessary and expensive (lab: on 24 M rows 21 words in the full text took 22 s and 455 thousand candidates, in the first word
// 7 s and 1,199 candidates; report filter 65 s -> 15 s).
func effectiveVerbMayContain(toks []string) (string, []any) {
	return "(multiSearchAnyCaseInsensitiveUTF8(verb, ?) OR multiSearchAnyCaseInsensitiveUTF8(" + sqlFirstWord + ", ?) OR " + restoreJoinRisk() + ")", []any{toks, toks}
}

// effectiveObjectsMayContain: a cheap superset of the rows whose effective object list (guardiumEffectiveObjectsExpr) may contain one of these names: if the object column contains the name
// or if the list may come from the restore mapping (joinGet). 2.0.57 lab: in the "UPDATEs on the salary table" report the prefilter ran the mapping on every row and
// raised the candidate scan to 44 s.
func effectiveObjectsMayContain(toks []string) (string, []any) {
	return "(multiSearchAnyCaseInsensitiveUTF8(objects, ?) OR " + restoreJoinRisk() + ")", []any{toks}
}

// restoreJoinRisk: rows whose effective verb/object may come from the restore mapping (an unresolved restore row).
func restoreJoinRisk() string {
	if guardiumEffectiveVerbExpr != legacyEffectiveVerbExpr {
		// A resolved row also falls to the mapping if its stored value is empty (enableResolvedMetadataExpressions).
		return "((meta_resolved != 1 OR objects = '' OR toString(verb) = '') AND startsWith(source, 'restore:') AND notEmpty(construct_id))"
	}
	return "(startsWith(source, 'restore:') AND notEmpty(construct_id))"
}

// effectiveMayContain: a cheap superset if the column expression is the expensive effective verb/object expression; otherwise ok=false.
func effectiveMayContain(colExpr string, toks []string) (string, []any, bool) {
	switch colExpr {
	case guardiumEffectiveVerbExpr:
		c, a := effectiveVerbMayContain(toks)
		return c, a, true
	case guardiumEffectiveObjectsExpr:
		c, a := effectiveObjectsMayContain(toks)
		return c, a, true
	}
	return "", nil, false
}

// commandClassFilterClasses: the classes in the report's command_class parameter ("=DDL" or "~^(DDL|SELECT)$"); nil in any other form.
func commandClassFilterClasses(op, operand string) []string {
	switch op {
	case "eq":
		return []string{strings.ToUpper(strings.TrimSpace(operand))}
	case "regex":
		if m := classAltRe.FindStringSubmatch(operand); m != nil {
			return strings.Split(m[1], "|")
		}
	}
	return nil
}

var classAltRe = regexp.MustCompile(`^\^\(([A-Z|]+)\)\$$`)

// commandClassOf: v must be a short expression (a lambda parameter or a column). The command class table is the operation class table's class names
// converted to the coarse class (INSERT/UPDATE/DELETE -> DML, TRUNCATE -> DDL); the patterns appear in the text once.
func commandClassOf(v string, classes []struct{ class, re string }) string {
	coarse := make([]struct{ class, re string }, len(classes))
	for i, c := range classes {
		coarse[i].class, coarse[i].re = cmdclass.CommandClass(c.class), c.re
	}
	return "multiIf(" + v + " = '', '', " + opClassExprWith(coarse, v) + ")"
}

// commandClassVersion: the version of the command class definition. dash_facts_hourly.cls (and dash_object_access.op) is computed in the summary round; when the definition
// changes the summaries of old days stay with the old class. If there is no version marker (dash_meta), the days of rows whose class CHANGED are written to the repair
// queue once. v3 (9 November): TCL entered the operation class table, the SESSION/PROC/ADMIN classes and bare name -> EXEC were added.
const commandClassVersion = "command_class_v3"

// commandClassVersionV2: the previous version's marker (it says which definition the v2 summaries were built with).
const commandClassVersionV2 = "command_class_v2"

// tclRE: v2's transaction-control pattern (frozen; in v3 TCL is inside the table).
const tclRE = `^(COMMIT|ROLLBACK|SAVEPOINT|BEGIN|START|END)([^A-Z0-9_]|$)`

// legacyOpClassesV2: the operation class table before v3 (frozen; only to find the days to be repaired).
var legacyOpClassesV2 = []struct{ class, re string }{
	{"SELECT", `^(SELECT|WITH|UNION|SHOW|DESCRIBE|DESC|EXPLAIN|FIND|AGGREGATE|COUNT|DISTINCT|GET|READ|QUERY|GETMORE|CURSOR|LISTCOLLECTIONS|LISTINDEXES|LISTDATABASES|LOOKUPIN)([^A-Z0-9_]|$)`},
	{"INSERT", `^(INSERT|REPLACE|UPSERT|INSERTONE|INSERTMANY|LOAD|COPY)([^A-Z0-9_]|$)`},
	{"UPDATE", `^(UPDATE|MERGE|UPDATEONE|UPDATEMANY|FINDANDMODIFY|FINDONEANDUPDATE|FINDONEANDREPLACE|SAVE|MUTATEIN)([^A-Z0-9_]|$)`},
	{"DELETE", `^(DELETE|REMOVE|DELETEONE|DELETEMANY|FINDONEANDDELETE)([^A-Z0-9_]|$)`},
	{"TRUNCATE", `^TRUNCATE([^A-Z0-9_]|$)`},
	{"DCL", `^(GRANT|REVOKE|DENY|CREATEUSER|DROPUSER|UPDATEUSER|GRANTROLESTOUSER|REVOKEROLESFROMUSER|CREATEROLE|DROPROLE|GRANTPRIVILEGESTOROLE)([^A-Z0-9_]|$)`},
	{"DDL", `^(CREATE|ALTER|DROP|RENAME|COMMENT|CREATEINDEX|CREATEINDEXES|DROPINDEX|DROPINDEXES|DROPDATABASE|DROPCOLLECTION|CREATECOLLECTION|COLLMOD|RENAMECOLLECTION)([^A-Z0-9_]|$)`},
	{"EXEC", `^(EXEC|EXECUTE|CALL|SP_|XP_)`},
}

// legacyOpVerbOfV2: the verb normalisation before v3 (frozen; no bare-name rule).
func legacyOpVerbOfV2(classes []struct{ class, re string }, base string) string {
	return `arrayElement(arrayMap((_qs_b, _qs_w) -> upper(trimBoth(multiIf(` + knownOpExprWith(classes, "upper(trimBoth(_qs_b))") + `, _qs_b, ` +
		knownOpExprWith(classes, "upper(_qs_w)") + `, _qs_w, _qs_b != '', _qs_b, _qs_w))), [toString(` + base + `)], [` + sqlFirstWord + `]), 1)`
}

// legacyCommandClassV2: the command class expression before v3 (frozen).
func legacyCommandClassV2() string {
	op := opClassExprWith(legacyOpClassesV2, "_qs_v")
	return "arrayElement(arrayMap(_qs_v -> multiIf(_qs_v = '', '', match(_qs_v, '" + tclRE + "'), 'TCL', " +
		"transform(" + op + ", ['INSERT','UPDATE','DELETE','TRUNCATE'], ['DML','DML','DML','DDL'], " + op + ")), [" +
		legacyOpVerbOfV2(legacyOpClassesV2, guardiumEffectiveVerbExpr) + "]), 1)"
}

// legacyOpClassesV1: the operation class table before v2 (frozen; only to find the days to be repaired).
var legacyOpClassesV1 = []struct{ class, re string }{
	{"SELECT", `^(SELECT|WITH|SHOW|DESCRIBE|DESC|EXPLAIN|FIND|AGGREGATE|COUNT|DISTINCT|GET|READ|QUERY|GETMORE|CURSOR)([^A-Z0-9_]|$)`},
	{"INSERT", `^(INSERT|REPLACE|UPSERT|INSERTONE|INSERTMANY|LOAD|COPY)([^A-Z0-9_]|$)`},
	{"UPDATE", `^(UPDATE|MERGE|UPDATEONE|UPDATEMANY|FINDANDMODIFY|FINDONEANDUPDATE|FINDONEANDREPLACE|SAVE)([^A-Z0-9_]|$)`},
	{"DELETE", `^(DELETE|REMOVE|DELETEONE|DELETEMANY|FINDONEANDDELETE)([^A-Z0-9_]|$)`},
	{"TRUNCATE", `^TRUNCATE([^A-Z0-9_]|$)`},
	{"DCL", `^(GRANT|REVOKE|DENY|CREATEUSER|DROPUSER|UPDATEUSER|GRANTROLESTOUSER|REVOKEROLESFROMUSER|CREATEROLE|DROPROLE|GRANTPRIVILEGESTOROLE)([^A-Z0-9_]|$)`},
	{"DDL", `^(CREATE|ALTER|DROP|RENAME|COMMENT|CREATEINDEX|CREATEINDEXES|DROPINDEX|DROPINDEXES|DROPDATABASE|DROPCOLLECTION|CREATECOLLECTION|COLLMOD|RENAMECOLLECTION)([^A-Z0-9_]|$)`},
	{"EXEC", `^(EXEC|EXECUTE|CALL|SP_|XP_)`},
}

// legacyCommandClassV1: the command class expression before v2 (frozen): only SQL verbs, without looking at the first word.
func legacyCommandClassV1() string {
	u := "upper(trimBoth(" + guardiumEffectiveVerbExpr + "))"
	return "multiIf(" + u + " = '', '', " +
		"match(" + u + ", '^(SELECT|WITH|UNION|SHOW|DESCRIBE|DESC|EXPLAIN)\\\\b'), 'SELECT', " +
		"match(" + u + ", '^(INSERT|UPDATE|DELETE|MERGE|REPLACE|UPSERT|LOAD)\\\\b'), 'DML', " +
		"match(" + u + ", '^(CREATE|ALTER|DROP|TRUNCATE|RENAME|COMMENT)\\\\b'), 'DDL', " +
		"match(" + u + ", '^(GRANT|REVOKE|DENY)\\\\b'), 'DCL', " +
		"match(" + u + ", '^(COMMIT|ROLLBACK|SAVEPOINT|BEGIN|START|END)\\\\b'), 'TCL', " +
		"match(" + u + ", '^(EXEC|EXECUTE|CALL|SP_)'), 'EXEC', 'OTHER')"
}

// commandClassChangedCond: the SQL rows whose class changes in the move from the previous definition (fromV2: v2, otherwise v1 summaries) to this definition (the command class
// or the Assurance Center's operation class; both are stored in the summaries).
func commandClassChangedCond(fromV2 bool) string {
	if fromV2 {
		return "request_type IN ('DB_SQL','DB_ACCESS') AND (" + legacyCommandClassV2() + " != " + commandClassExpr() + " OR " +
			opClassOf(legacyOpClassesV2, legacyOpVerbOfV2(legacyOpClassesV2, "verb")) + " != " + opClassOf(opClassesNow(), opVerbExprNow()) + ")"
	}
	return "request_type IN ('DB_SQL','DB_ACCESS') AND (" + legacyCommandClassV1() + " != " + commandClassExpr() + " OR " +
		opClassOf(legacyOpClassesV1, legacyOpVerbOfV2(legacyOpClassesV1, "verb")) + " != " + opClassOf(opClassesNow(), opVerbExprNow()) + ")"
}

// commandClassBackfill: when the command class definition changes (v2: MongoDB/Couchbase verbs; v3: TCL/SESSION/PROC/ADMIN, bare name -> EXEC)
// the days of the rows whose class changed, among the rows the cursor has processed, are written to the repair queue once; the summary round rebuilds those days from the raw table
// (dash_repair.go: persistent, resumable). If the summaries were built with v2 (the v2 marker exists) the v2 -> v3 difference is looked for, otherwise the v1 -> v3 difference.
// If the cursor has not started (a new install or a reset) everything is already summarised with the new definition.
func (gm *GuardiumManager) commandClassBackfill(ctx context.Context, wm int64) error {
	conn := gm.Repo.Conn
	var done, doneV2 string
	_ = conn.QueryRow(ctx, "SELECT v FROM dash_meta FINAL WHERE k = ?", commandClassVersion).Scan(&done)
	if done == "1" {
		return nil
	}
	if wm > 0 {
		_ = conn.QueryRow(ctx, "SELECT v FROM dash_meta FINAL WHERE k = ?", commandClassVersionV2).Scan(&doneV2)
		if err := gm.markDashRepair(ctx, commandClassVersion, "toUnixTimestamp64Milli(received_at) <= ? AND "+commandClassChangedCond(doneV2 == "1"), wm); err != nil {
			return fmt.Errorf("komut sınıfı onarımı işaretlenemedi: %w", err)
		}
	}
	return conn.Exec(ctx, "INSERT INTO dash_meta (k, v) VALUES (?, '1')", commandClassVersion)
}

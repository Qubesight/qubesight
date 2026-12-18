// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"fmt"
	"strings"
)

// Report group filters on object/table columns (fix124 A).
//
// A sensitive-data group is dynamic: its members live in qs_group_objects (database + object), not in qubesight_group_members. The
// generic group path therefore found zero members and emitted 1=0, a silent empty result. These helpers make the object and table
// columns resolve sensitive groups the same way, and let callers surface a visible warning instead of an empty-looking result.

// reportKeyIsTables reports whether a report filter key names the affected-tables column (an Array(String)).
func reportKeyIsTables(k, cleanK string) bool {
	switch cleanK {
	case "affectedtables", "tables", "tablenames", "affectedtable":
		return true
	}
	return resolveReportSortColumn(k) == "affected_tables"
}

// reportKeyIsObjects reports whether a filter key names the object list column (comma-joined string).
func reportKeyIsObjects(cleanK string) bool {
	return cleanK == "objects" || cleanK == "object" || cleanK == "objectname"
}

// sensitiveGroupObjectsCond matches rows whose comma-joined object list contains a member of the sensitive group (database + object keys).
func sensitiveGroupObjectsCond(objectsExpr, engineExpr string) string {
	return "arrayExists(o -> has(?, concat(toString(db_name), char(31), o)), arrayFilter(x -> x != '', arrayMap(x -> " +
		canonObjSQLWhen("("+engineExpr+") = 'POSTGRESQL'", "trimBoth(x)") + ", splitByChar(',', toString(" + objectsExpr + ")))))"
}

// sensitiveGroupTablesCond is the array-aware twin for the Array(String) affected-tables column: same key and canonicalisation as objects.
func sensitiveGroupTablesCond(tablesExpr, engineExpr string) string {
	return "arrayExists(o -> has(?, concat(toString(db_name), char(31), o)), arrayFilter(x -> x != '', arrayMap(x -> " +
		canonObjSQLWhen("("+engineExpr+") = 'POSTGRESQL'", "trimBoth(x)") + ", " + tablesExpr + ")))"
}

// appendArrayGroupPredicate is the generic group predicate for an Array(String) column: "in group" = some element matches a member,
// "not in group" = no element matches. Members use the same exact / wildcard semantics as the scalar path.
func appendArrayGroupPredicate(clauses *[]string, args *[]interface{}, arrExpr, op string, members []string) {
	if len(members) == 0 {
		if op == "ingroup" {
			*clauses = append(*clauses, "1=0")
		}
		return
	}
	var inner []string
	var innerArgs []interface{}
	appendColumnPredicate(&inner, &innerArgs, "e", "ingroup", "", members)
	if len(inner) == 0 {
		return
	}
	cond := fmt.Sprintf("arrayExists(e -> %s, %s)", strings.Join(inner, " AND "), arrExpr)
	if op == "notin" {
		cond = "NOT " + cond
	}
	*clauses = append(*clauses, cond)
	*args = append(*args, innerArgs...)
}

// groupWarn collects visible warnings for group filters (TR + EN), shown in the report viewer and carried in the response.
type groupWarn struct{ tr, en []string }

func (g *groupWarn) addEmpty(name string) {
	g.tr = append(g.tr, fmt.Sprintf("“%s” grubunda üye yok: bu süzgeç bu yüzden sonuç getirmiyor. Hassas veri grupları için önce hassas veri taraması çalıştırın.", name))
	g.en = append(g.en, fmt.Sprintf("Group “%s” has no members, so this filter matches nothing. For sensitive-data groups run a sensitive-data scan first.", name))
}

func (g *groupWarn) text() (string, string) {
	return strings.Join(g.tr, " "), strings.Join(g.en, " ")
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package sensitive

import (
	"regexp"
	"strings"
)

// PostgreSQL default schema (2.0.111, F6): pgaudit DDL lines carry schema-qualified object names ("public.customers") while
// DML/SELECT names parsed from the statement are usually unqualified ("customers"). Both are the same table, so the sensitive
// catalog, the access statistics, groups and log findings key a PostgreSQL table in ONE canonical form:
//
//   - default schema "public": the bare table name ("customers"), the same key the active scanner already produces for
//     tables it finds in "public" (see syntheticKey in internal/api);
//   - any other schema: "schema.table" (unchanged).
//
// Only PostgreSQL is normalised; other engines keep their names as logged ("dbo" etc. are not touched here).
//
// PGDefaultSchemaPattern is shared with ClickHouse (internal/api canonObjSQL): Go RE2 and ClickHouse re2 accept the same syntax,
// so both sides produce the same key.
const PGDefaultSchemaPattern = `(?i)^"?public"?\.([^.]+)$`

var pgDefaultSchemaRE = regexp.MustCompile(PGDefaultSchemaPattern)

// IsPostgresEngine reports whether an engine name (ClickHouse engineExpr "POSTGRESQL", scanner "postgres") is PostgreSQL.
func IsPostgresEngine(engine string) bool {
	switch strings.ToUpper(strings.TrimSpace(engine)) {
	case "POSTGRESQL", "POSTGRES", "PG", "PGSQL":
		return true
	}
	return false
}

// CanonicalObject returns the catalog key of an object name seen on an engine: for PostgreSQL "public.x" (any case, optionally
// quoted schema) becomes "x"; everything else is returned unchanged.
func CanonicalObject(engine, obj string) string {
	if !IsPostgresEngine(engine) {
		return obj
	}
	return StripPGDefaultSchema(obj)
}

// StripPGDefaultSchema drops a leading "public." from a two-part name ("public.customers" -> "customers"). Callers must know the
// name is a PostgreSQL one.
func StripPGDefaultSchema(obj string) string {
	if m := pgDefaultSchemaRE.FindStringSubmatch(obj); m != nil {
		return m[1]
	}
	return obj
}

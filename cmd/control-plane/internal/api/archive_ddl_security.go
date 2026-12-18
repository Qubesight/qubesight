// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/xwb1989/sqlparser"
)

var archiveCharsetRE = regexp.MustCompile(`^[A-Za-z0-9_]+$`)

var archiveTableNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)

// Only physical layout and sizing options are allowed (mysqldump writes e.g. AVG_ROW_LENGTH for Guardium's tables; rejecting them
// silently dropped the archive's own DDL and every import then failed with "Schema mismatch").
// In particular, CONNECTION, DATA/INDEX DIRECTORY, TABLESPACE, UNION and AS
// SELECT must never come from the archive, even with a single-statement DSN.
var archiveTableOptionRE = regexp.MustCompile(`(?i)^\s*(?:ENGINE\s*=\s*(?:InnoDB|MyISAM)\b|(?:DEFAULT\s+)?(?:CHARSET|CHARACTER\s+SET)\s*=?\s*[a-z0-9_]+\b|COLLATE\s*=?\s*[a-z0-9_]+\b|AUTO_INCREMENT\s*=\s*[0-9]+\b|ROW_FORMAT\s*=\s*(?:DEFAULT|DYNAMIC|COMPACT|REDUNDANT|COMPRESSED)\b|KEY_BLOCK_SIZE\s*=\s*[0-9]+\b|(?:AVG_ROW_LENGTH|MAX_ROWS|MIN_ROWS|STATS_SAMPLE_PAGES)\s*=?\s*[0-9]+\b|(?:PACK_KEYS|STATS_PERSISTENT|STATS_AUTO_RECALC)\s*=?\s*(?:[0-9]+|DEFAULT)\b|(?:CHECKSUM|DELAY_KEY_WRITE)\s*=?\s*[01]\b)`)

// A table comment is only text and is dropped. The parser hands options back with the comment's escapes already decoded, so its end
// cannot be found reliably: everything from COMMENT on is dropped (mysqldump writes it last; dropping is safe, nothing of it is executed).
var archiveTableCommentRE = regexp.MustCompile(`(?is)^\s*COMMENT\b.*$`)

// Parse the entire statement and rebuild it from its AST. Never execute the
// regex-extracted archive text: MySQL executable comments and table options can
// otherwise make an apparently ordinary CREATE TABLE perform external I/O.
func safeArchiveCreateTable(stmt, table string) (string, error) {
	if !archiveTableNameRE.MatchString(table) {
		return "", fmt.Errorf("invalid archive table name")
	}
	if strings.Contains(stmt, "/*!") || strings.Contains(stmt, "/*+") {
		return "", fmt.Errorf("executable archive DDL comments are forbidden")
	}
	parsed, err := sqlparser.ParseStrictDDL(stmt)
	if err != nil {
		return "", fmt.Errorf("unsupported archive DDL for %s", table)
	}
	ddl, ok := parsed.(*sqlparser.DDL)
	if !ok || ddl.Action != sqlparser.CreateStr || ddl.TableSpec == nil ||
		ddl.NewName.Name.String() != table || !ddl.NewName.Qualifier.IsEmpty() || ddl.PartitionSpec != nil {
		return "", fmt.Errorf("archive DDL must create only the requested table")
	}
	for _, column := range ddl.TableSpec.Columns {
		typ := &column.Type
		for _, name := range []string{typ.Charset, typ.Collate} {
			if name != "" && !archiveCharsetRE.MatchString(name) {
				return "", fmt.Errorf("invalid archive column charset or collation")
			}
		}
		// This older parser stores ENUM/SET values already surrounded by
		// quotes, but does not re-escape their decoded contents when formatting.
		for i, value := range typ.EnumValues {
			if len(value) < 2 {
				return "", fmt.Errorf("invalid archive enum value")
			}
			typ.EnumValues[i] = sqlparser.String(sqlparser.NewStrVal([]byte(value[1 : len(value)-1])))
		}
	}
	options := strings.TrimSpace(ddl.TableSpec.Options)
	var kept []string
	for options != "" {
		if c := archiveTableCommentRE.FindString(options); c != "" {
			options = strings.TrimSpace(strings.TrimPrefix(options, c))
			continue
		}
		match := archiveTableOptionRE.FindString(options)
		if match == "" {
			return "", fmt.Errorf("unsupported archive table option for %s", table)
		}
		kept = append(kept, strings.TrimSpace(match))
		options = strings.TrimSpace(strings.TrimPrefix(options, match))
	}
	ddl.TableSpec.Options = strings.Join(kept, " ")
	return "CREATE TABLE `" + table + "` " + sqlparser.String(ddl.TableSpec), nil
}

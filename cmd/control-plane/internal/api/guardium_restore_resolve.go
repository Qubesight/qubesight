// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

// Metadata resolved during restore, for search and sort speed.
//
// At query time the verb/object information was completed per row with joinGet
// (slow over millions of rows). Restore now resolves the latest value from the
// persistent mapping tables (guardium_object_join / guardium_sentence_global_join),
// writes it directly into the row and sets meta_resolved = 1. The query side uses
// this flag to run joinGet only for old (unflagged) rows; metadata that arrives
// later still completes the old rows at query time.
type restoredMetadata struct {
	verb        string
	objects     string
	objectTypes string
	tables      []string
}

// effectiveRestoreVerb is the Go counterpart of the restore branch of guardiumEffectiveVerbExpr:
// first the Guardium sentence verb, then the stored verb, finally the first word of the SQL.
func effectiveRestoreVerb(constructID, sentenceVerb, storedVerb, sqlText string) string {
	if constructID != "" && sentenceVerb != "" {
		return sentenceVerb
	}
	if storedVerb != "" {
		return storedVerb
	}
	if fields := strings.Fields(sqlText); len(fields) > 0 {
		return strings.ToUpper(fields[0])
	}
	return ""
}

// resolveRestoreMetadata resolves the object and verb information of the construct IDs
// of one restore appliance in bulk from the mapping tables.
func (gm *GuardiumManager) resolveRestoreMetadata(ctx context.Context, device string, constructIDs []string) (map[string]restoredMetadata, error) {
	out := make(map[string]restoredMetadata, len(constructIDs))
	if device == "" || len(constructIDs) == 0 {
		return out, nil
	}
	if err := gm.ensureGuardiumObjectLookup(ctx); err != nil {
		return nil, err
	}
	if err := gm.ensureGuardiumSentenceLookup(ctx); err != nil {
		return nil, err
	}
	const chunk = 5000
	for start := 0; start < len(constructIDs); start += chunk {
		end := start + chunk
		if end > len(constructIDs) {
			end = len(constructIDs)
		}
		rows, err := gm.Repo.Conn.Query(ctx, `
			SELECT cid,
				joinGet('guardium_object_join', 'object_names', ?, cid),
				joinGet('guardium_object_join', 'object_types', ?, cid),
				joinGet('guardium_object_join', 'table_names', ?, cid),
				joinGet('guardium_sentence_global_join', 'verb', cid)
			FROM (SELECT arrayJoin(?) AS cid)`, device, device, device, constructIDs[start:end])
		if err != nil {
			return nil, fmt.Errorf("restore üst verisi çözülemedi: %w", err)
		}
		for rows.Next() {
			var cid, verb string
			var names, types, tables []string
			if err := rows.Scan(&cid, &names, &types, &tables, &verb); err != nil {
				rows.Close()
				return nil, fmt.Errorf("restore üst verisi okunamadı: %w", err)
			}
			md := restoredMetadata{verb: verb}
			if len(names) > 0 {
				md.objects = strings.Join(names, ", ")
				md.objectTypes = strings.Join(types, ", ")
				md.tables = tables
			}
			out[cid] = md
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return out, nil
}

// applyRestoredMetadata applies the resolved values to the candidate. If there is no object mapping,
// the stored value from the archive is kept (same rule as the if(...) on the query side).
// The returned table list is written to the affected_tables column.
func applyRestoredMetadata(c *IngestRecordCandidate, md restoredMetadata, found bool) []string {
	var sentenceVerb string
	var tables []string
	if found {
		sentenceVerb = md.verb
		if md.objects != "" {
			c.Objects = md.objects
			c.ObjectType = md.objectTypes
			tables = md.tables
		}
	}
	c.Verb = effectiveRestoreVerb(c.ConstructID, sentenceVerb, c.Verb, c.SQLQuery)
	return tables
}

// resolvedMetadataColumns reports whether the meta_resolved column exists in the
// global_db_activity_logs table. Without the column, restore writes in the old format
// and queries keep working with joinGet.
var resolvedMetadataColumns atomic.Bool

// sourceFileColumn reports whether the source_file column (name of the restored archive file) exists.
var sourceFileColumn atomic.Bool

// fidelityColumnsReady reports whether the access_id/collector_id/original_timezone columns exist.
var fidelityColumnsReady atomic.Bool

// tzOffsetSeconds converts the Guardium ORIGINAL_TIMEZONE value ("+03:00") to an offset in seconds.
func tzOffsetSeconds(tz string) (int, bool) {
	tz = strings.TrimSpace(tz)
	if len(tz) != 6 || (tz[0] != '+' && tz[0] != '-') || tz[3] != ':' {
		return 0, false
	}
	h, e1 := strconv.Atoi(tz[1:3])
	m, e2 := strconv.Atoi(tz[4:6])
	if e1 != nil || e2 != nil || h > 14 || m > 59 {
		return 0, false
	}
	off := h*3600 + m*60
	if tz[0] == '-' {
		off = -off
	}
	return off, true
}

// sourceDisplayExpr is the source + archive file display for the "[QS] Source (Archive)" report.
func sourceDisplayExpr() string {
	if sourceFileColumn.Load() {
		return "if(source_file != '', concat(source, ' › ', source_file), source)"
	}
	return "source"
}

// EnsureResolvedMetadataColumn tries to add the column (additive, metadata-only)
// and, if it exists, switches the query expressions to read flagged rows directly.
// Safe to call on both the legacy and the setup-managed schema.
func EnsureResolvedMetadataColumn(ctx context.Context, conn driver.Conn) {
	if err := conn.Exec(ctx, "ALTER TABLE global_db_activity_logs ADD COLUMN IF NOT EXISTS meta_resolved UInt8 DEFAULT 0"); err != nil {
		log.Printf("[restore-resolve] could not add the meta_resolved column (permission/schema): %v", err)
	}
	var n uint64
	if err := conn.QueryRow(ctx, `SELECT count() FROM system.columns
		WHERE database = currentDatabase() AND table = 'global_db_activity_logs' AND name = 'meta_resolved'`).Scan(&n); err != nil || n == 0 {
		log.Printf("[restore-resolve] no meta_resolved column; query-time joinGet resolution will be used")
		return
	}
	if err := conn.Exec(ctx, "ALTER TABLE global_db_activity_logs ADD COLUMN IF NOT EXISTS source_file LowCardinality(String) DEFAULT ''"); err != nil {
		log.Printf("[restore-resolve] could not add the source_file column (permission/schema): %v", err)
	} else {
		sourceFileColumn.Store(true)
	}
	fidelityOK := true
	for _, def := range fidelityColumns {
		if err := conn.Exec(ctx, "ALTER TABLE global_db_activity_logs ADD COLUMN IF NOT EXISTS "+def); err != nil {
			log.Printf("[restore-resolve] could not add %s: %v", strings.Fields(def)[0], err)
			fidelityOK = false
		}
	}
	fidelityColumnsReady.Store(fidelityOK)
	enableResolvedMetadataExpressions()
	resolvedMetadataColumns.Store(true)
	log.Printf("[restore-resolve] meta_resolved is active: restore rows will be written with the resolved verb/object")
}

// If the stored value of a resolved row is EMPTY, the query still falls back to the cumulative mapping: for the month-start archive (static tables are complete on the 1st of the month) or
// when a later day brings the object, the row is shown correctly without being rewritten (guardium_static_meta.go). joinGet runs only on empty
// rows (short circuit); filled rows are read directly as before.
func enableResolvedMetadataExpressions() {
	guardiumEffectiveVerbExpr = "if(meta_resolved = 1 AND toString(verb) != '', verb, " + legacyEffectiveVerbExpr + ")"
	guardiumEffectiveObjectsExpr = "if(meta_resolved = 1 AND objects != '', objects, " + legacyEffectiveObjectsExpr + ")"
	guardiumEffectiveTablesExpr = "if(meta_resolved = 1 AND notEmpty(affected_tables), affected_tables, " + legacyEffectiveTablesExpr + ")"
	guardiumEffectiveObjectTypesExpr = "if(meta_resolved = 1 AND object_type != '', object_type, " + legacyEffectiveObjectTypesExpr + ")"
}

// metaInsertColumns returns the resolved metadata columns to be added to the restore INSERT
// column list (empty if the columns do not exist).
func metaInsertColumns() string {
	cols := ""
	if resolvedMetadataColumns.Load() {
		cols += ", affected_tables, meta_resolved"
	}
	if sourceFileColumn.Load() {
		cols += ", source_file"
	}
	if fidelityColumnsReady.Load() {
		cols += ", access_id, collector_id, original_timezone, guardium_gid, login_succeeded, field_origin"
	}
	return cols
}

// effectiveSessionEventTime selects the event time of a session row. If SESSION_START
// is empty or epoch (1970), the session's TIMESTAMP is used; otherwise the original
// values are returned unchanged. This way the session is written at its real time, not at the restore moment.
func effectiveSessionEventTime(startTime, startMills string, startParsed time.Time, createdAt string) (string, string, time.Time) {
	if !startParsed.IsZero() && startParsed.Year() >= 2000 {
		return startTime, startMills, startParsed
	}
	createdAt = strings.TrimSpace(createdAt)
	if createdAt == "" {
		return startTime, startMills, startParsed
	}
	created := parseGuardiumTimestamp(createdAt)
	if created.IsZero() || created.Year() < 2000 {
		return startTime, startMills, startParsed
	}
	return createdAt, fmt.Sprintf("%d", created.UnixMilli()), created
}

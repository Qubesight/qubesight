// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/mysqlfrm"
)

// The mirror layer that stores ALL tables of the Guardium archive as they are (column by column) in ClickHouse.
//
// Deduplication matches exactly the rule in the Guardium aggregator's AGG_IMPORT procedure:
//   - The record id is the primary key of the table; if the key already exists the new row is skipped
//     (INSERT IGNORE: the first to arrive wins).
//   - GDM_SESSION is the exception: if the key exists, the TIMESTAMP, SESSION_END and
//     INACTIVE_FLAG fields of the existing row are updated with those of the incoming row (ON DUPLICATE KEY UPDATE).
//
// Values are carried from MySQL as text (NULL is preserved); so schema differences between Guardium versions
// and zero dates (0000-00-00) are stored intact. Tables are named ga_<table>,
// the source archive file is in the _archive_file column.

var mirrorIdent = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Columns that can be put at the start of the sort key as the event time (in order of priority).
// Used only if it is part of the primary key: so that a rewritten row gets the same key.
var mirrorTimeCols = []string{"PERIOD_START", "SESSION_START", "TIMESTAMP", "VIOLATION_DATE_FROM", "CLOSED_ON"}

// guardiumArchiveKeys are the primary keys of the Guardium TURBINE tables (the keys agg_utils.sh
// deduplicates with INSERT IGNORE). Since the AGG_TMP tables in the archive come without indexes,
// the key is taken from here; tables not in the list (new version) are mirrored per file.
var guardiumArchiveKeys = map[string][]string{
	"AGGREGATOR_ACTIVITY_LOG":       {"AGGREGATOR_LOG_ID", "TIMESTAMP", "COLLECTOR_ID"},
	"CAS_ACCESS_NAME":               {"ACCESS_NAME_ID"},
	"CAS_AUDIT_CONFIG":              {"AUDIT_CONFIG_ID"},
	"CAS_AUDIT_CONFIG_SET":          {"AUDIT_CONFIG_SET_ID"},
	"CAS_AUDIT_HOST":                {"AUDIT_HOST_ID"},
	"CAS_AUDIT_HOST_EVENT":          {"AUDIT_HOST_EVENT_ID", "TIMESTAMP", "COLLECTOR_ID"},
	"CAS_AUDIT_STATE":               {"AUDIT_STATE_ID"},
	"CAS_AUDIT_STATE_DATUM":         {"AUDIT_STATE_DATUM_ID"},
	"CAS_AUDIT_STATE_LABEL":         {"AUDIT_STATE_LABEL_ID"},
	"CATALOG_ENTRY":                 {"ENTRY_ID"},
	"CATALOG_ENTRY_LOCATION":        {"LOCATION_ID"},
	"DI_7000_Classification":        {"DI_7000_Classification_ID"},
	"DI_7000_Directory":             {"DI_7000_Directory_ID"},
	"DI_7000_Directory_file":        {"DI_7000_Directory_file_ID"},
	"DI_7000_Event":                 {"DI_7000_Event_ID"},
	"DI_7000_File":                  {"DI_7000_File_ID"},
	"DI_7000_File_classification":   {"DI_7000_File_classification_ID"},
	"DI_7000_Scan":                  {"DI_7000_Scan_ID"},
	"DI_7001_DomainControlledGroup": {"DI_7001_DomainControlledGroup_ID"},
	"DI_7001_Event":                 {"DI_7001_Event_ID"},
	"DI_7001_GroupMember":           {"DI_7001_GroupMember_ID"},
	"DI_7002_Event":                 {"DI_7002_Event_ID"},
	"DI_7002_Status":                {"DI_7002_Status_ID"},
	"FAM_CLASSIFICATION":            {"FAM_CLASSIFICATION_ID"},
	"FAM_DIRECTORY":                 {"FAM_DIRECTORY_ID"},
	"FAM_FILE":                      {"FAM_FILE_ID"},
	"FAM_SCAN":                      {"FAM_SCAN_ID"},
	"GDM_ACCESS":                    {"ACCESS_ID"},
	"GDM_APP_DATA":                  {"APP_DATA_ID", "TIMESTAMP", "COLLECTOR_ID"},
	"GDM_APP_EVENT":                 {"APP_EVENT_ID", "TIMESTAMP", "COLLECTOR_ID"},
	"GDM_AUTODETECT_HOST":           {"GDM_AUTODETECT_HOST_ID", "TIMESTAMP"},
	"GDM_AUTODETECT_PORT":           {"GDM_AUTODETECT_PORT_ID", "TIMESTAMP"},
	"GDM_AUTODETECT_SCAN":           {"GDM_AUTODETECT_SCAN_ID", "TIMESTAMP"},
	"GDM_CONSTRUCT":                 {"CONSTRUCT_ID"},
	"GDM_CONSTRUCT_INSTANCE":        {"INSTANCE_ID", "PERIOD_START", "COLLECTOR_ID"},
	"GDM_CONSTRUCT_TEXT":            {"CONSTRUCT_TEXT_ID", "TIMESTAMP", "COLLECTOR_ID"},
	"GDM_CONSTRUCT_TEXT_COUNTER":    {"CONSTRUCT_TEXT_COUNT_ID", "VIOLATION_DATE_FROM"},
	"GDM_CONSTRUCT_VALUES":          {"CONSTRUCT_VALUE_ID", "TIMESTAMP", "COLLECTOR_ID"},
	"GDM_EXCEPTION":                 {"EXCEPTION_ID", "TIMESTAMP", "COLLECTOR_ID"},
	"GDM_FIELD":                     {"FIELD_ID"},
	"GDM_FLAT_LOG":                  {"FLAT_LOG_ID"},
	"GDM_IMS_APP_EVENT_LINK":        {"GDM_IMS_APP_EVENT_LINK_ID"},
	"GDM_JOIN":                      {"JOIN_ID"},
	"GDM_JOIN_OBJECT":               {"JOIN_OBJECT_ID"},
	"GDM_OBJECT":                    {"OBJECT_ID"},
	"GDM_POLICY_VIOLATIONS_COUNTER": {"POLICY_VIOLATION_COUNT_ID", "VIOLATION_DATE_FROM", "COLLECTOR_ID"},
	"GDM_POLICY_VIOLATIONS_LOG":     {"POLICY_VIOLATION_LOG_ID", "TIMESTAMP", "COLLECTOR_ID"},
	"GDM_QR_LOG":                    {"GDM_QR_LOG_ID", "TIMESTAMP"},
	"GDM_SENTENCE":                  {"SENTENCE_ID"},
	"GDM_SESSION":                   {"SESSION_ID", "SESSION_START", "COLLECTOR_ID"},
	"GUARD_USER_ACTIVITY_AUDIT":     {"ACTIVITY_ID"},
	"GUARD_USER_LOGIN":              {"LOGIN_ID", "TIMESTAMP"},
	"INCIDENT":                      {"INCIDENT_ID"},
	"MESSAGE":                       {"MESSAGE_ID", "TIMESTAMP", "COLLECTOR_ID"},
	"MESSAGE_TEXT":                  {"MESSAGE_TEXT_ID", "TIMESTAMP", "COLLECTOR_ID"},
	"MONITOR_VALUES":                {"MONITOR_VALUES_ID", "TIMESTAMP"},
	"MONITOR_VALUES_CHANGED_COLUMN": {"MVCC_ID", "TIMESTAMP"},
	"PE_STATUS":                     {"STATUS_ID"},
	"RSOC_OUTPUT_DATA":              {"ID"},
}

type mirrorTable struct {
	name     string // MySQL table name (AGG_TMP.<name>)
	cols     []string
	nullable map[string]bool
	order    []string // ClickHouse sort key (deduplication key)
	timeCol  string   // filled if the first column of the order is a time column
}

type mirrorStat struct {
	Table    string `json:"table"`
	Read     uint64 `json:"read"`
	Inserted uint64 `json:"inserted"`
	Ignored  uint64 `json:"ignored"`
	Updated  uint64 `json:"updated"`
	Error    string `json:"error,omitempty"`
	// Integrity evidence (guardium_restore_proof.go): a digest of the rows in the archive and a digest of the same records' counterpart in ClickHouse.
	ArchiveDigest string `json:"archive_digest,omitempty"`
	StoredRows    uint64 `json:"stored_rows"`
	StoredDigest  string `json:"stored_digest,omitempty"`
	Different     uint64 `json:"different"` // same key, different content (the earlier row was kept by the Guardium rule)
	ProofError    string `json:"proof_error,omitempty"`
	// Re-verification against the archive (guardium_restore_verify.go): sessions not in the table and updated later by the Guardium rule, and
	// the number of rows read during verification.
	Missing        uint64 `json:"missing"`
	SessionUpdates uint64 `json:"session_updates"`
	Repaired       uint64 `json:"repaired"` // rows written from the archive in repair
	VerifiedRows   uint64 `json:"verified_rows,omitempty"`
	VerifiedAt     string `json:"verified_at,omitempty"`
}

func mirrorCHName(table string) string { return "ga_" + strings.ToLower(table) }

func quoteCH(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `'`, `\'`)
	return "'" + s + "'"
}

// introspectMirrorTable reads the columns and primary key of the table in AGG_TMP.
func introspectMirrorTable(ctx context.Context, db *sql.DB, name string) (*mirrorTable, error) {
	if !mirrorIdent.MatchString(name) {
		return nil, fmt.Errorf("geçersiz tablo adı %q", name)
	}
	mt := &mirrorTable{name: name, nullable: map[string]bool{}}
	rows, err := db.QueryContext(ctx, "SELECT COLUMN_NAME, IS_NULLABLE FROM information_schema.COLUMNS WHERE TABLE_SCHEMA='AGG_TMP' AND TABLE_NAME=? ORDER BY ORDINAL_POSITION", name)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var c, n string
		if err := rows.Scan(&c, &n); err != nil {
			rows.Close()
			return nil, err
		}
		if !mirrorIdent.MatchString(c) {
			rows.Close()
			return nil, fmt.Errorf("%s: geçersiz sütun adı %q", name, c)
		}
		mt.cols = append(mt.cols, c)
		mt.nullable[c] = strings.EqualFold(n, "YES")
	}
	rows.Close()
	if len(mt.cols) == 0 {
		return nil, fmt.Errorf("%s: sütun bulunamadı", name)
	}
	pkRows, err := db.QueryContext(ctx, "SELECT COLUMN_NAME FROM information_schema.STATISTICS WHERE TABLE_SCHEMA='AGG_TMP' AND TABLE_NAME=? AND INDEX_NAME='PRIMARY' ORDER BY SEQ_IN_INDEX", name)
	if err != nil {
		return nil, err
	}
	var pk []string
	for pkRows.Next() {
		var c string
		if err := pkRows.Scan(&c); err == nil {
			pk = append(pk, c)
		}
	}
	pkRows.Close()
	// Archive tables come without indexes: if there is a known Guardium key and its columns exist use it.
	if known, ok := guardiumArchiveKeys[name]; ok {
		all := true
		for _, k := range known {
			if _, has := mt.nullable[k]; !has {
				all = false
			}
		}
		if all {
			pk = known
		}
	}
	// If the time column is in the primary key put it at the start of the sort (fast lookup with a time window).
	for _, tc := range mirrorTimeCols {
		for _, c := range pk {
			if c == tc {
				mt.timeCol = tc
				break
			}
		}
		if mt.timeCol != "" {
			break
		}
	}
	if mt.timeCol != "" {
		mt.order = append(mt.order, mt.timeCol)
	}
	for _, c := range pk {
		if c != mt.timeCol {
			mt.order = append(mt.order, c)
		}
	}
	return mt, nil
}

func (gm *GuardiumManager) ensureMirrorTable(ctx context.Context, mt *mirrorTable) error {
	ch := mirrorCHName(mt.name)
	var defs []string
	for _, c := range mt.cols {
		typ := "String"
		if mt.nullable[c] {
			typ = "Nullable(String)"
		}
		defs = append(defs, fmt.Sprintf("`%s` %s CODEC(ZSTD(1))", c, typ))
	}
	// Keyless table: each row carries its own key (_row_key = file#sequence). Previously it was built with ORDER BY tuple() and
	// ReplacingMergeTree background merging collapsed all rows to a single row (the integrity evidence caught it: AGG_EXPORT_INFO).
	orderExpr := "`_row_key`"
	if len(mt.order) > 0 {
		q := make([]string, len(mt.order))
		for i, c := range mt.order {
			q[i] = "`" + c + "`"
		}
		orderExpr = "(" + strings.Join(q, ", ") + ")"
	}
	rowKeyCol := ""
	if len(mt.order) == 0 {
		rowKeyCol = ", `_row_key` String"
	}
	ddl := fmt.Sprintf("CREATE TABLE IF NOT EXISTS %s (%s, `_archive_file` LowCardinality(String), `_loaded_at` DateTime64(3), `_version` UInt64%s) ENGINE = ReplacingMergeTree(_version) ORDER BY %s",
		ch, strings.Join(defs, ", "), rowKeyCol, orderExpr)
	// Rebuild a table that was created earlier with a wrong (empty) sort key and has no rows yet. In cluster mode the drop
	// applies cluster-wide (chcluster): if the replica's replication queue has work (a part to come from another node) the table is not counted as empty.
	if cur := gm.sortingKey(ctx, ch); len(mt.order) > 0 && len(cur) == 0 && gm.mirrorTableRows(ctx, ch) == 0 && gm.mirrorReplicaQueue(ctx, ch) == 0 {
		var exists uint64
		_ = gm.Repo.Conn.QueryRow(ctx, "SELECT count() FROM system.tables WHERE database = currentDatabase() AND name = ?", ch).Scan(&exists)
		if exists > 0 {
			if err := gm.Repo.Conn.Exec(ctx, "DROP TABLE "+ch+" SYNC"); err != nil {
				return err
			}
		}
	}
	if err := gm.Repo.Conn.Exec(ctx, ddl); err != nil {
		return err
	}
	// The keyless (ORDER BY tuple()) table of the old installation is moved to the row key; the new column becomes the sort key in the same ALTER.
	if len(mt.order) == 0 && len(gm.sortingKey(ctx, ch)) == 0 {
		if err := gm.Repo.Conn.Exec(ctx, "ALTER TABLE "+ch+" ADD COLUMN IF NOT EXISTS `_row_key` String, MODIFY ORDER BY `_row_key`"); err != nil {
			return fmt.Errorf("%s satır anahtarına geçirilemedi: %w", ch, err)
		}
		log.Printf("[restore-mirror] %s: a table without a key was switched to the row key (_row_key)", ch)
	}
	// Additive schema update for columns added in other Guardium versions.
	known := map[string]bool{}
	rows, err := gm.Repo.Conn.Query(ctx, "SELECT name FROM system.columns WHERE database = currentDatabase() AND table = ?", ch)
	if err != nil {
		return err
	}
	for rows.Next() {
		var n string
		if rows.Scan(&n) == nil {
			known[n] = true
		}
	}
	rows.Close()
	for _, c := range mt.cols {
		if !known[c] {
			if err := gm.Repo.Conn.Exec(ctx, "ALTER TABLE "+ch+" ADD COLUMN IF NOT EXISTS `"+c+"` Nullable(String)"); err != nil {
				return fmt.Errorf("%s sütunu eklenemedi: %w", c, err)
			}
		}
	}
	return nil
}

// sortingKey reads the actual sort (deduplication) key of the existing ClickHouse table.
func (gm *GuardiumManager) sortingKey(ctx context.Context, ch string) []string {
	var sk string
	if err := gm.Repo.Conn.QueryRow(ctx, "SELECT sorting_key FROM system.tables WHERE database = currentDatabase() AND name = ?", ch).Scan(&sk); err != nil || strings.TrimSpace(sk) == "" {
		return nil
	}
	var out []string
	for _, c := range strings.Split(sk, ",") {
		c = strings.Trim(strings.TrimSpace(c), "`")
		if c != "" {
			out = append(out, c)
		}
	}
	return out
}

func (gm *GuardiumManager) mirrorTableRows(ctx context.Context, ch string) uint64 {
	var n uint64
	_ = gm.Repo.Conn.QueryRow(ctx, "SELECT coalesce(sum(rows), 0) FROM system.parts WHERE database = currentDatabase() AND table = ? AND active", ch).Scan(&n)
	return n
}

// mirrorReplicaQueue: the replication jobs waiting on this replica for the replicated mirror table (0 for a non-replicated table).
func (gm *GuardiumManager) mirrorReplicaQueue(ctx context.Context, ch string) uint64 {
	var n uint64
	_ = gm.Repo.Conn.QueryRow(ctx, "SELECT toUInt64(coalesce(sum(queue_size), 0)) FROM system.replicas WHERE database = currentDatabase() AND table = ?", ch).Scan(&n)
	return n
}

type mirrorRow struct {
	vals []sql.NullString
	key  string
	h    [32]byte // canonical row hash (integrity evidence)
}

func rowKey(vals []sql.NullString, idx []int) string {
	var b strings.Builder
	for i, ix := range idx {
		if i > 0 {
			b.WriteByte(0x1f)
		}
		b.WriteString(vals[ix].String)
	}
	return b.String()
}

// mirrorOneTable writes an AGG_TMP table to the ClickHouse mirror with the Guardium rules.
func (gm *GuardiumManager) mirrorOneTable(ctx context.Context, db *sql.DB, fileName string, mt *mirrorTable, loadedAt time.Time) (mirrorStat, error) {
	st := mirrorStat{Table: mt.name}
	ch := mirrorCHName(mt.name)
	if err := gm.ensureMirrorTable(ctx, mt); err != nil {
		return st, err
	}
	version := uint64(loadedAt.UnixMilli())

	keyCols := gm.sortingKey(ctx, ch)
	colIdx := make(map[string]int, len(mt.cols))
	for i, c := range mt.cols {
		colIdx[c] = i
	}
	var keyIdx []int
	dedupe := len(keyCols) > 0
	for _, kc := range keyCols {
		ix, ok := colIdx[kc]
		if !ok {
			dedupe = false // one of the key columns is missing in this archive: the identity cannot be built
			break
		}
		keyIdx = append(keyIdx, ix)
	}
	timeIdx := -1
	if dedupe && mt.timeCol != "" && len(keyCols) > 0 && keyCols[0] == mt.timeCol {
		timeIdx = colIdx[mt.timeCol]
	}
	// Keyless table: if the same archive file was written before, do not write again.
	if !dedupe {
		var n uint64
		_ = gm.Repo.Conn.QueryRow(ctx, "SELECT count() FROM "+ch+" WHERE _archive_file = ?", fileName).Scan(&n)
		if n > 0 {
			// Evidence: the rows in the archive are read and digested; our side is the rows of this file written earlier.
			archive, err := archiveTableDigest(ctx, db, mt)
			if err != nil {
				return st, err
			}
			st.Read, st.Ignored = archive.N, archive.N
			st.ArchiveDigest = archive.Hex()
			if stored, err := gm.chRowDigest(ctx, ch, mt.cols, "_archive_file = ?", fileName); err != nil {
				st.ProofError = err.Error()
			} else {
				st.StoredRows, st.StoredDigest = stored.N, stored.Hex()
			}
			return st, nil
		}
	}
	checkExisting := dedupe && gm.mirrorTableRows(ctx, ch) > 0
	rowKeyed := len(keyCols) == 1 && keyCols[0] == "_row_key"
	var seq uint64

	rows, err := db.QueryContext(ctx, "SELECT * FROM AGG_TMP.`"+mt.name+"`")
	if err != nil {
		return st, err
	}
	defer rows.Close()

	const maxRows = 20000
	const maxBytes = 24 << 20
	var pending []mirrorRow
	pendingBytes := 0
	// Integrity evidence: archive = all rows in the archive; existingD = the table's counterpart of rows not written because their key already exists.
	// The digest of the written rows is read back from ClickHouse at the end.
	var archive, existingD, mergedDiff rowDigest
	var minT, maxT string
	var versionsErr error

	flush := func() error {
		if len(pending) == 0 {
			return nil
		}
		toInsert := pending
		var merged, versions []mirrorRow
		if checkExisting {
			// The whole existing row is read: the table's counterpart of the skipped record enters the evidence (the same or different).
			existing, err := gm.existingMirrorRows(ctx, ch, mt, keyCols, keyIdx, timeIdx, pending, true)
			if err != nil {
				return err
			}
			toInsert = toInsert[:0:0]
			for _, r := range pending {
				ex, found := existing[r.key]
				if !found {
					toInsert = append(toInsert, r)
					continue
				}
				if mt.name == "GDM_SESSION" && ex != nil {
					// Guardium: ON DUPLICATE KEY UPDATE TIMESTAMP, SESSION_END, INACTIVE_FLAG
					m := make([]sql.NullString, len(ex))
					copy(m, ex)
					for _, c := range []string{"TIMESTAMP", "SESSION_END", "INACTIVE_FLAG"} {
						if ix, ok := colIdx[c]; ok {
							m[ix] = r.vals[ix]
						}
					}
					if mh := canonicalRowHash(m); mh != r.h {
						// The written merged row differs from the archive row: the archive's row is kept in the version store.
						st.Different++
						mergedDiff.addHash(mh)
						versions = append(versions, r)
					}
					merged = append(merged, mirrorRow{vals: m, key: r.key})
					continue
				}
				st.Ignored++
				if ex != nil {
					if eh := canonicalRowHash(ex); eh == r.h {
						existingD.addHash(eh)
					} else {
						st.Different++
						versions = append(versions, r)
					}
				}
			}
		}
		if err := gm.insertMirrorRows(ctx, ch, mt, append(toInsert, merged...), fileName, loadedAt, version, rowKeyed, &seq); err != nil {
			return err
		}
		if err := gm.saveRowVersions(ctx, mt.name, fileName, mt.cols, versions, "restore"); err != nil && versionsErr == nil {
			versionsErr = err
		}
		versions = versions[:0]
		st.Inserted += uint64(len(toInsert))
		st.Updated += uint64(len(merged))
		pending = pending[:0]
		pendingBytes = 0
		return nil
	}

	raw := make([]sql.RawBytes, len(mt.cols))
	dest := make([]interface{}, len(mt.cols))
	for i := range raw {
		dest[i] = &raw[i]
	}
	for rows.Next() {
		if ctx.Err() != nil {
			return st, ctx.Err()
		}
		if err := rows.Scan(dest...); err != nil {
			return st, err
		}
		vals := make([]sql.NullString, len(raw))
		for i, b := range raw {
			if b != nil {
				vals[i] = sql.NullString{String: string(b), Valid: true}
				pendingBytes += len(b)
			}
		}
		r := mirrorRow{vals: vals, h: canonicalRowHash(vals)}
		archive.addHash(r.h)
		if timeIdx >= 0 {
			if v := vals[timeIdx].String; st.Read == 0 || v < minT {
				minT = v
			}
			if v := vals[timeIdx].String; st.Read == 0 || v > maxT {
				maxT = v
			}
		}
		if dedupe {
			r.key = rowKey(vals, keyIdx)
		}
		pending = append(pending, r)
		st.Read++
		if len(pending) >= maxRows || pendingBytes >= maxBytes {
			if err := flush(); err != nil {
				return st, err
			}
		}
	}
	if err := rows.Err(); err != nil {
		return st, err
	}
	if err := flush(); err != nil {
		return st, err
	}
	// The written rows are read back from ClickHouse and digested (with this load's version); the table's counterpart of the skipped ones is added.
	st.ArchiveDigest = archive.Hex()
	where := "_archive_file = ? AND _version = ?"
	args := []any{fileName, version}
	if timeIdx >= 0 && st.Read > 0 {
		where += " AND `" + mt.timeCol + "` >= ? AND `" + mt.timeCol + "` <= ?"
		args = append(args, minT, maxT)
	}
	written, err := gm.chRowDigest(ctx, ch, mt.cols, where, args...)
	if err != nil {
		st.ProofError = err.Error()
		log.Printf("[restore-proof] %s %s: could not compute the ClickHouse digest: %v", fileName, mt.name, err)
		return st, nil
	}
	written.merge(existingD)
	// Session rows that were written merged and remain different from the archive are extracted; their counterpart on our side is the archive copy in the version store.
	written.N -= mergedDiff.N
	for i := range written.L {
		written.L[i] -= mergedDiff.L[i]
	}
	if st.Different > 0 {
		vd, err := gm.versionsDigest(ctx, mt.name, fileName)
		if err != nil || versionsErr != nil {
			if err == nil {
				err = versionsErr
			}
			st.ProofError = "sürüm deposu: " + err.Error()
			log.Printf("[restore-proof] %s %s: could not read/write the version store: %v", fileName, mt.name, err)
			return st, nil
		}
		written.merge(vd)
	}
	st.StoredRows, st.StoredDigest = written.N, written.Hex()
	if st.StoredDigest != st.ArchiveDigest {
		log.Printf("[restore-proof] %s %s: archive %d rows %s, ClickHouse %d rows %s (different content %d)", fileName, mt.name, st.Read, st.ArchiveDigest, st.StoredRows, st.StoredDigest, st.Different)
	}
	return st, nil
}

// insertMirrorRows writes the rows to the mirror table. In a keyless table each row gets the file#sequence key (seq increases within the file).
func (gm *GuardiumManager) insertMirrorRows(ctx context.Context, ch string, mt *mirrorTable, rows []mirrorRow, fileName string, loadedAt time.Time, version uint64, rowKeyed bool, seq *uint64) error {
	if len(rows) == 0 {
		return nil
	}
	qcols := make([]string, 0, len(mt.cols)+4)
	for _, c := range mt.cols {
		qcols = append(qcols, "`"+c+"`")
	}
	qcols = append(qcols, "`_archive_file`", "`_loaded_at`", "`_version`")
	if rowKeyed {
		qcols = append(qcols, "`_row_key`")
	}
	batch, err := gm.Repo.Conn.PrepareBatch(ctx, "INSERT INTO "+ch+" ("+strings.Join(qcols, ", ")+")")
	if err != nil {
		return err
	}
	for _, r := range rows {
		args := make([]interface{}, 0, len(r.vals)+4)
		for _, v := range r.vals {
			if v.Valid {
				args = append(args, v.String)
			} else {
				args = append(args, nil)
			}
		}
		args = append(args, fileName, loadedAt, version)
		if rowKeyed {
			*seq++
			args = append(args, fmt.Sprintf("%s#%d", fileName, *seq))
		}
		if err := batch.Append(args...); err != nil {
			batch.Abort()
			return err
		}
	}
	return batch.Send()
}

// archiveTableDigest is the digest of all rows of an AGG_TMP table.
func archiveTableDigest(ctx context.Context, db *sql.DB, mt *mirrorTable) (rowDigest, error) {
	var d rowDigest
	rows, err := db.QueryContext(ctx, "SELECT * FROM AGG_TMP.`"+mt.name+"`")
	if err != nil {
		return d, err
	}
	defer rows.Close()
	raw := make([]sql.RawBytes, len(mt.cols))
	dest := make([]interface{}, len(mt.cols))
	for i := range raw {
		dest[i] = &raw[i]
	}
	vals := make([]sql.NullString, len(mt.cols))
	for rows.Next() {
		if err := rows.Scan(dest...); err != nil {
			return d, err
		}
		for i, b := range raw {
			vals[i] = sql.NullString{String: string(b), Valid: b != nil}
		}
		d.addHash(canonicalRowHash(vals))
	}
	return d, rows.Err()
}

// existingMirrorRows returns whether the keys in the batch already exist in the mirror table.
// If withRows is true it also returns all columns of the existing row (for the session update).
func (gm *GuardiumManager) existingMirrorRows(ctx context.Context, ch string, mt *mirrorTable, keyCols []string, keyIdx []int, timeIdx int, batch []mirrorRow, withRows bool) (map[string][]sql.NullString, error) {
	out := make(map[string][]sql.NullString)
	var minT, maxT string
	if timeIdx >= 0 {
		for i, r := range batch {
			v := r.vals[timeIdx].String
			if i == 0 || v < minT {
				minT = v
			}
			if i == 0 || v > maxT {
				maxT = v
			}
		}
	}
	selCols := make([]string, 0, len(keyCols))
	for _, c := range keyCols {
		selCols = append(selCols, "toString(`"+c+"`)")
	}
	if withRows {
		selCols = selCols[:0]
		for _, c := range mt.cols {
			selCols = append(selCols, "`"+c+"`")
		}
	}
	qk := make([]string, len(keyCols))
	for i, c := range keyCols {
		qk[i] = "`" + c + "`"
	}
	lookupCtx := chSettingsCtx(ctx)
	const chunk = 5000
	for start := 0; start < len(batch); start += chunk {
		end := start + chunk
		if end > len(batch) {
			end = len(batch)
		}
		var tuples []string
		for _, r := range batch[start:end] {
			parts := make([]string, len(keyIdx))
			for i, ix := range keyIdx {
				parts[i] = quoteCH(r.vals[ix].String)
			}
			tuples = append(tuples, "("+strings.Join(parts, ",")+")")
		}
		where := "(" + strings.Join(qk, ",") + ") IN (" + strings.Join(tuples, ",") + ")"
		if timeIdx >= 0 {
			where = "`" + keyCols[0] + "` >= " + quoteCH(minT) + " AND `" + keyCols[0] + "` <= " + quoteCH(maxT) + " AND " + where
		}
		query := "SELECT " + strings.Join(selCols, ", ") + " FROM " + ch + " WHERE " + where
		if withRows {
			query += " ORDER BY _version DESC LIMIT 1 BY " + strings.Join(qk, ",")
		} else {
			query += " LIMIT 1 BY " + strings.Join(qk, ",")
		}
		rows, err := gm.Repo.Conn.Query(lookupCtx, query)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			if withRows {
				vals := make([]sql.NullString, len(mt.cols))
				ptrs := make([]interface{}, len(mt.cols))
				strs := make([]*string, len(mt.cols))
				for i := range ptrs {
					ptrs[i] = &strs[i]
				}
				if err := rows.Scan(ptrs...); err != nil {
					rows.Close()
					return nil, err
				}
				for i, s := range strs {
					if s != nil {
						vals[i] = sql.NullString{String: *s, Valid: true}
					}
				}
				out[rowKey(vals, colIndexes(mt.cols, keyCols))] = vals
			} else {
				ks := make([]string, len(keyCols))
				ptrs := make([]interface{}, len(keyCols))
				for i := range ptrs {
					ptrs[i] = &ks[i]
				}
				if err := rows.Scan(ptrs...); err != nil {
					rows.Close()
					return nil, err
				}
				out[strings.Join(ks, "\x1f")] = nil
			}
		}
		rows.Close()
	}
	return out, nil
}

func colIndexes(cols, want []string) []int {
	idx := make([]int, 0, len(want))
	for _, w := range want {
		for i, c := range cols {
			if c == w {
				idx = append(idx, i)
			}
		}
	}
	return idx
}

// mirrorArchiveTables mirrors all imported archive tables and writes a per-table summary.
func (gm *GuardiumManager) mirrorArchiveTables(ctx context.Context, db *sql.DB, envID, fileName string, tables []string) ([]mirrorStat, error) {
	if err := gm.ensureMirrorStatsTable(ctx); err != nil {
		return nil, err
	}
	// The mirror carries MySQL's raw text values (including 0000-00-00) as they are: a separate connection that turns off
	// the driver's time.Time conversion (parseTime) is used.
	rawDB, err := sql.Open("mysql", strings.Replace(guardiumRestoreMySQLDSN(), "parseTime=true", "parseTime=false", 1))
	if err != nil {
		return nil, err
	}
	defer rawDB.Close()
	rawDB.SetMaxOpenConns(2)
	db = rawDB
	loadedAt := time.Now()
	sort.Strings(tables)
	var stats []mirrorStat
	core := guardiumRestoreTableSet
	for _, t := range tables {
		if ctx.Err() != nil {
			return stats, ctx.Err()
		}
		mt, err := introspectMirrorTable(ctx, db, t)
		var st mirrorStat
		if err == nil {
			st, err = gm.mirrorOneTable(ctx, db, fileName, mt, loadedAt)
		} else {
			st = mirrorStat{Table: t}
		}
		if err != nil {
			st.Error = err.Error()
			log.Printf("[restore-mirror] %s %s: %v", fileName, t, err)
			if core[t] {
				return stats, fmt.Errorf("%s ayna aktarımı: %w", t, err)
			}
		}
		stats = append(stats, st)
		_ = gm.Repo.Conn.Exec(ctx, `INSERT INTO guardium_restore_mirror_stats (env_id, file_name, table_name, rows_read, inserted, ignored, updated, error,
				archive_digest, stored_rows, stored_digest, different, proof_error, updated_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,now64(3))`,
			envID, fileName, st.Table, st.Read, st.Inserted, st.Ignored, st.Updated, st.Error,
			st.ArchiveDigest, st.StoredRows, st.StoredDigest, st.Different, st.ProofError)
	}
	var parts []string
	for _, s := range stats {
		if s.Read > 0 || s.Error != "" {
			parts = append(parts, fmt.Sprintf("%s=%d(+%d ign=%d upd=%d)", s.Table, s.Read, s.Inserted, s.Ignored, s.Updated))
		}
	}
	log.Printf("[restore-mirror] %s: %s", fileName, strings.Join(parts, " "))
	return stats, nil
}

// ensureMirrorStatsTable prepares the per-table mirror summary and integrity evidence table (evidence columns are added to old installations).
func (gm *GuardiumManager) ensureMirrorStatsTable(ctx context.Context) error {
	if err := gm.Repo.Conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS guardium_restore_mirror_stats (
		env_id String, file_name String, table_name String,
		rows_read UInt64, inserted UInt64, ignored UInt64, updated UInt64, error String,
		updated_at DateTime64(3)
	) ENGINE = ReplacingMergeTree(updated_at) ORDER BY (env_id, file_name, table_name)`); err != nil {
		return err
	}
	for _, col := range []string{"archive_digest String DEFAULT ''", "stored_rows UInt64 DEFAULT 0", "stored_digest String DEFAULT ''",
		"different UInt64 DEFAULT 0", "proof_error String DEFAULT ''", "missing UInt64 DEFAULT 0", "session_updates UInt64 DEFAULT 0",
		"verified_rows UInt64 DEFAULT 0", "verified_at DateTime64(3) DEFAULT toDateTime64(0, 3)", "repaired UInt64 DEFAULT 0"} {
		if err := gm.Repo.Conn.Exec(ctx, "ALTER TABLE guardium_restore_mirror_stats ADD COLUMN IF NOT EXISTS "+col); err != nil {
			return err
		}
	}
	return nil
}

// persistentRestoreHelperTables: permanent helper tables that are not tied to archives and are created by restore itself (upper case).
var persistentRestoreHelperTables = map[string]bool{"GDM_ACCESS_DIM": true, "GDM_SESSION_MAP": true}

// extraPartitionMember returns whether an archive file name (without extension) is a partition member of a non-core table, and
// its main table. There are two forms:
//   - GDM_<TABLE>__<n> and the GDM_<TABLE>_<n> form of old v11 archives (the same as the core partition pattern: guardiumPartitionMemberName);
//   - for non-GDM tables only the double underscore: MESSAGE__0 (a single-underscore number can be a real table name outside GDM).
//
// 2026-11-17 lab (independent verifier, finding E1): format 110 Central Manager archives carry the GDM_EXCEPTION and GDM_POLICY_VIOLATIONS_LOG
// tables ONLY as partition files (GDM_EXCEPTION__0.ibd). The old code skipped partition names from the extra-table list, and the core
// partition import accepted only the 6 core tables: in 45 archives 4,789 errors and 548 policy violations never
// entered the mirror or the report. MESSAGE__0/__1 were mirrored separately as ga_message__0 / ga_message__1.
func extraPartitionMember(name string) (base string, ok bool) {
	if !mirrorIdent.MatchString(name) {
		return "", false
	}
	if guardiumPartitionMemberName.MatchString(name) {
		if idx := strings.Index(name, "__"); idx > 0 {
			base = name[:idx]
		} else if idx := strings.LastIndex(name, "_"); idx > 0 {
			base = name[:idx]
		}
	} else if idx := strings.LastIndex(name, "__"); idx > 0 {
		suffix := name[idx+2:]
		if suffix == "" || strings.Trim(suffix, "0123456789") != "" {
			return "", false
		}
		base = name[:idx]
	}
	if base == "" || guardiumRestoreTableSet[base] || persistentRestoreHelperTables[strings.ToUpper(base)] || !mirrorIdent.MatchString(base) {
		return "", false
	}
	return base, true
}

// extraPartitionPlan groups the non-core partition members in the working directory by main table (members and tables are sorted: deterministic).
func extraPartitionPlan(workDir string) (bases []string, members map[string][]string) {
	members = map[string][]string{}
	matches, _ := filepath.Glob(filepath.Join(workDir, "*.ibd"))
	for _, m := range matches {
		name := strings.TrimSuffix(filepath.Base(m), ".ibd")
		if base, ok := extraPartitionMember(name); ok {
			members[base] = append(members[base], name)
		}
	}
	for b := range members {
		sort.Strings(members[b])
		bases = append(bases, b)
	}
	sort.Strings(bases)
	return bases, members
}

// extraArchiveTables returns the InnoDB tables extracted in the archive but outside the core 6 tables (partition members excluded:
// they are merged into their main tables in importExtraTables).
func extraArchiveTables(workDir string) []string {
	var out []string
	matches, _ := filepath.Glob(filepath.Join(workDir, "*.ibd"))
	for _, m := range matches {
		name := strings.TrimSuffix(filepath.Base(m), ".ibd")
		if _, part := extraPartitionMember(name); part {
			continue
		}
		// GDM_ACCESS_DIM and GDM_SESSION_MAP are helper tables that are PERMANENT across archives (restore's own setup): a file of the same name in the archive cannot drop and recreate them.
		if guardiumRestoreTableSet[name] || guardiumPartitionMemberName.MatchString(name) || !mirrorIdent.MatchString(name) || persistentRestoreHelperTables[strings.ToUpper(name)] {
			continue
		}
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// importExtraPartitions imports the partition members of non-core tables (GDM_EXCEPTION__0 ...) with the archive's own DDL and .cfg and adds them to the main
// table (AGG_TMP.GDM_EXCEPTION); if the main table is not in the archive it is built with the structure of the first member (CREATE TABLE ... LIKE). Since the mirror uses the main table
// name, the rows are written to the SAME ga_* table as non-partitioned archives, with the same key (the identity is deterministic).
// If any member of a main table cannot be taken, that main table is skipped entirely (a half table is not mirrored; the restore does not stop, the error is recorded).
func importExtraPartitions(ctx context.Context, db *sql.DB, workDir string, imported []string, failed map[string]string) []string {
	bases, members := extraPartitionPlan(workDir)
	if len(bases) == 0 {
		return imported
	}
	dataDir := filepath.Join(guardiumRestoreMySQLDataDir(), "AGG_TMP")
	have := make(map[string]bool, len(imported))
	for _, t := range imported {
		have[t] = true
	}
	for _, base := range bases {
		if ctx.Err() != nil {
			return imported
		}
		created := false
		var baseErr string
		for _, name := range members[base] {
			if err := importExtraPartitionMember(ctx, db, workDir, dataDir, name); err != nil {
				baseErr = name + ": " + err.Error()
				break
			}
			if !have[base] && !created {
				_, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS AGG_TMP.`"+base+"`")
				if _, err := db.ExecContext(ctx, "CREATE TABLE AGG_TMP.`"+base+"` LIKE AGG_TMP.`"+name+"`"); err != nil {
					baseErr = name + ": ana tablo kurulamadı: " + err.Error()
					_, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS AGG_TMP.`"+name+"`")
					break
				}
				created = true
			}
			cols, err := alignRestoreTableColumns(ctx, db, base, name)
			if err == nil {
				list := mysqlQuoteColumns(cols)
				_, err = db.ExecContext(ctx, "INSERT INTO AGG_TMP.`"+base+"` ("+list+") SELECT "+list+" FROM AGG_TMP.`"+name+"`")
			}
			_, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS AGG_TMP.`"+name+"`")
			_ = os.Remove(filepath.Join(dataDir, name+".ibd"))
			_ = os.Remove(filepath.Join(dataDir, name+".cfg"))
			if err != nil {
				baseErr = name + ": satırlar " + base + " tablosuna aktarılamadı: " + err.Error()
				break
			}
		}
		if baseErr != "" {
			failed[base] = "bölüm: " + baseErr
			if have[base] || created {
				// A half (partly added) main table is not written to the mirror.
				_, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS AGG_TMP.`"+base+"`")
				if have[base] {
					imported = removeString(imported, base)
					delete(have, base)
				}
			}
			continue
		}
		if !have[base] {
			imported = append(imported, base)
			have[base] = true
		}
		log.Printf("[restore-mirror] %s: %d partition members merged into the main table", base, len(members[base]))
	}
	sort.Strings(imported)
	return imported
}

// importExtraPartitionMember imports a single partition member as AGG_TMP.<member> (archive DDL + .cfg required; a partitioned
// import without .cfg crashes mysqld - the same rule as the core importPartitionTablespace).
func importExtraPartitionMember(ctx context.Context, db *sql.DB, workDir, dataDir, name string) error {
	if _, ok := extraPartitionMember(name); !ok {
		return fmt.Errorf("geçersiz bölüm üyesi adı %q", name)
	}
	stmt, err := archiveCreateTableStmt(filepath.Join(workDir, "tmp_db_schema.sql"), name)
	if err != nil {
		return err
	}
	cfg, err := os.ReadFile(filepath.Join(workDir, name+".cfg"))
	if err != nil {
		return fmt.Errorf(".cfg eksik (arşiv bozuk?): %w", err)
	}
	_, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS AGG_TMP.`"+name+"`")
	_ = os.Remove(filepath.Join(dataDir, name+".ibd"))
	_ = os.Remove(filepath.Join(dataDir, name+".cfg"))
	if _, err := db.ExecContext(ctx, strings.Replace(stmt, "CREATE TABLE `"+name+"`", "CREATE TABLE AGG_TMP.`"+name+"`", 1)); err != nil {
		return fmt.Errorf("DDL: %w", err)
	}
	fail := func(stage string, e error) error {
		_, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS AGG_TMP.`"+name+"`")
		return fmt.Errorf("%s: %w", stage, e)
	}
	if _, err := db.ExecContext(ctx, "ALTER TABLE AGG_TMP.`"+name+"` DISCARD TABLESPACE"); err != nil {
		return fail("DISCARD", err)
	}
	ibd := filepath.Join(dataDir, name+".ibd")
	if err := copyFileWithContext(ctx, filepath.Join(workDir, name+".ibd"), ibd); err != nil {
		return fail("kopyalama", err)
	}
	dstCfg := filepath.Join(dataDir, name+".cfg")
	if err := os.WriteFile(dstCfg, cfg, 0640); err != nil {
		return fail("cfg", err)
	}
	for _, f := range []string{ibd, dstCfg} {
		_ = os.Chown(f, 999, 999)
		_ = os.Chmod(f, 0640)
	}
	if _, err := db.ExecContext(ctx, "ALTER TABLE AGG_TMP.`"+name+"` IMPORT TABLESPACE"); err != nil {
		_ = os.Remove(ibd)
		_ = os.Remove(dstCfg)
		return fail("IMPORT", err)
	}
	return nil
}

func removeString(list []string, s string) []string {
	out := list[:0]
	for _, v := range list {
		if v != s {
			out = append(out, v)
		}
	}
	return out
}

// myisamPartMemberName is the MyISAM partition member name of old archives (GDM_SESSION_1 ...): those of core tables are merged into the main table
// in importTablespaces; non-core ones are not counted as tables here.
var myisamPartMemberName = regexp.MustCompile(`^GDM_[A-Z_]+_[0-9]+$`)

// extraArchiveMyISAMTables returns the non-core tables extracted in the archive that have no .ibd (old MyISAM archive). Until 2026-11-17
// only the .MYD of the core 6 tables was extracted from MyISAM archives, and the error/login/activity/message/object tables never entered the mirror.
func extraArchiveMyISAMTables(workDir string) []string {
	var out []string
	matches, _ := filepath.Glob(filepath.Join(workDir, "*.MYD"))
	for _, m := range matches {
		name := strings.TrimSuffix(filepath.Base(m), ".MYD")
		if _, err := os.Stat(filepath.Join(workDir, name+".ibd")); err == nil {
			continue
		}
		if guardiumRestoreTableSet[name] || !mirrorIdent.MatchString(name) || persistentRestoreHelperTables[strings.ToUpper(name)] {
			continue
		}
		if _, part := extraPartitionMember(name); part || guardiumPartitionMemberName.MatchString(name) || myisamPartMemberName.MatchString(name) {
			continue
		}
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// myisamDDL turns the archive's CREATE TABLE statement into one that will be built as a MyISAM table in AGG_TMP (a .MYD file is read only with MyISAM).
var ddlEngineClause = regexp.MustCompile(`(?i)\bENGINE\s*=\s*[A-Za-z0-9_]+`)

func myisamDDL(stmt, table string) string {
	stmt = strings.Replace(stmt, "CREATE TABLE `"+table+"`", "CREATE TABLE AGG_TMP.`"+table+"`", 1)
	if ddlEngineClause.MatchString(stmt) {
		return ddlEngineClause.ReplaceAllString(stmt, "ENGINE=MyISAM")
	}
	return strings.TrimRight(strings.TrimSpace(stmt), ";") + " ENGINE=MyISAM"
}

// importExtraMyISAMTable takes a non-core MyISAM table (.MYD) into AGG_TMP with the archive's DDL: the same steps as the core MyISAM flow
// (create table, delete .MYI, copy .MYD, FLUSH, REPAIR ... USE_FRM). If the file is filled but the table reads empty it returns an error (no half mirror).
func importExtraMyISAMTable(ctx context.Context, db *sql.DB, workDir, dataDir, schema, t string) error {
	stmt, err := archiveCreateTableStmt(schema, t)
	if err != nil {
		return fmt.Errorf("arşivde DDL yok: %w", err)
	}
	return importMyISAMWithDDL(ctx, db, workDir, dataDir, t, myisamDDL(stmt, t))
}

// frmMyISAMDDL produces, in old MyISAM archives (no tmp_db_schema.sql), from the table's MySQL 5.x .frm file, the
// CREATE TABLE AGG_TMP.... ENGINE=MyISAM statement that gives the same record layout (internal/mysqlfrm). An unsupported/corrupt .frm returns an error; the table is skipped.
// No index is added: it is not needed for reading, and if the archive had a duplicate key REPAIR could delete rows.
func frmMyISAMDDL(workDir, t string) (string, error) {
	p := filepath.Join(workDir, t+".frm")
	fi, err := os.Stat(p)
	if err != nil {
		return "", fmt.Errorf(".frm yok: %w", err)
	}
	if fi.Size() > mysqlfrm.MaxFileSize {
		return "", fmt.Errorf(".frm %d bayt, sınır %d", fi.Size(), mysqlfrm.MaxFileSize)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	tb, err := mysqlfrm.Parse(b)
	if err != nil {
		return "", err
	}
	return tb.CreateTable(t, mysqlfrm.DDLOptions{Schema: "AGG_TMP"})
}

// importMyISAMWithDDL builds the table with the given CREATE TABLE and has the archive's .MYD read.
func importMyISAMWithDDL(ctx context.Context, db *sql.DB, workDir, dataDir, t, createSQL string) error {
	_, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS AGG_TMP.`"+t+"`")
	if _, err := db.ExecContext(ctx, createSQL); err != nil {
		return fmt.Errorf("MyISAM DDL: %w", err)
	}
	fail := func(stage string, e error) error {
		_, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS AGG_TMP.`"+t+"`")
		return fmt.Errorf("%s: %w", stage, e)
	}
	src := filepath.Join(workDir, t+".MYD")
	dstMyd := filepath.Join(dataDir, t+".MYD")
	_ = os.Remove(filepath.Join(dataDir, t+".MYI"))
	if err := copyFileWithContext(ctx, src, dstMyd); err != nil {
		return fail("MYD kopyalama", err)
	}
	_ = os.Chown(dstMyd, 999, 999)
	_ = os.Chmod(dstMyd, 0660)
	if _, err := db.ExecContext(ctx, "FLUSH TABLES AGG_TMP.`"+t+"`"); err != nil {
		return fail("FLUSH", err)
	}
	var tblName, op, msgType, msgText string
	_ = db.QueryRowContext(ctx, "REPAIR TABLE AGG_TMP.`"+t+"` USE_FRM").Scan(&tblName, &op, &msgType, &msgText)
	if fi, err := os.Stat(src); err == nil && fi.Size() > 0 {
		var n int64
		if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM AGG_TMP.`"+t+"`").Scan(&n); err != nil {
			return fail("okuma", err)
		}
		if n == 0 {
			return fail("okuma", fmt.Errorf(".MYD %d bayt ama tablo boş okundu (REPAIR: %s %s)", fi.Size(), msgType, msgText))
		}
	}
	return nil
}

// importExtraTables imports the non-core archive tables into AGG_TMP with the archive's own DDL.
// An error causes that table to be skipped; it does not stop the restore.
func importExtraTables(ctx context.Context, db *sql.DB, workDir string) (imported []string, failed map[string]string) {
	failed = map[string]string{}
	schema := filepath.Join(workDir, "tmp_db_schema.sql")
	dataDir := filepath.Join(guardiumRestoreMySQLDataDir(), "AGG_TMP")
	for _, t := range extraArchiveTables(workDir) {
		if ctx.Err() != nil {
			return imported, failed
		}
		ddl, err := archiveCreateTableStmt(schema, t)
		if err != nil {
			failed[t] = "arşivde DDL yok: " + err.Error()
			continue
		}
		_, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS AGG_TMP.`"+t+"`")
		_ = os.Remove(filepath.Join(dataDir, t+".ibd"))
		_ = os.Remove(filepath.Join(dataDir, t+".cfg"))
		if _, err := db.ExecContext(ctx, strings.Replace(ddl, "CREATE TABLE `"+t+"`", "CREATE TABLE AGG_TMP.`"+t+"`", 1)); err != nil {
			failed[t] = "DDL: " + err.Error()
			continue
		}
		if _, err := db.ExecContext(ctx, "ALTER TABLE AGG_TMP.`"+t+"` DISCARD TABLESPACE"); err != nil {
			failed[t] = "DISCARD: " + err.Error()
			_, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS AGG_TMP.`"+t+"`")
			continue
		}
		dst := filepath.Join(dataDir, t+".ibd")
		if err := copyFileWithContext(ctx, filepath.Join(workDir, t+".ibd"), dst); err != nil {
			failed[t] = "kopyalama: " + err.Error()
			_, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS AGG_TMP.`"+t+"`")
			continue
		}
		_ = os.Chown(dst, 999, 999)
		_ = os.Chmod(dst, 0640)
		if cfg, err := os.ReadFile(filepath.Join(workDir, t+".cfg")); err == nil {
			dstCfg := filepath.Join(dataDir, t+".cfg")
			if os.WriteFile(dstCfg, cfg, 0640) == nil {
				_ = os.Chown(dstCfg, 999, 999)
			}
		}
		if _, err := db.ExecContext(ctx, "ALTER TABLE AGG_TMP.`"+t+"` IMPORT TABLESPACE"); err != nil {
			failed[t] = "IMPORT: " + err.Error()
			_, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS AGG_TMP.`"+t+"`")
			_ = os.Remove(dst)
			continue
		}
		imported = append(imported, t)
	}
	myisam := extraArchiveMyISAMTables(workDir)
	_, schemaErr := os.Stat(schema)
	for _, t := range myisam {
		if ctx.Err() != nil {
			return imported, failed
		}
		var err error
		if schemaErr == nil {
			err = importExtraMyISAMTable(ctx, db, workDir, dataDir, schema, t)
		} else {
			// Old MyISAM archives (e.g. collector2, 2024) carry no tmp_db_schema.sql; the table definition is only in the MySQL 5.x .frm, and MySQL 8
			// does not read it. The .frm is parsed and the same record layout is built (if the column positions do not match the computed ones exactly the table is skipped).
			var ddl string
			if ddl, err = frmMyISAMDDL(workDir, t); err == nil {
				err = importMyISAMWithDDL(ctx, db, workDir, dataDir, t, ddl)
			} else {
				err = fmt.Errorf("şema yok, .frm: %w", err)
			}
		}
		if err != nil {
			failed[t] = "MyISAM: " + err.Error()
			continue
		}
		imported = append(imported, t)
	}
	imported = importExtraPartitions(ctx, db, workDir, imported, failed)
	return imported, failed
}

// RestoreMirrorStatsHandler returns the per-table mirror summary and integrity evidence of an archive file
// (GET /api/v1/guardium/restore/mirror-stats?env_id=&file_name=): the counts of rows read, written, skipped (INSERT IGNORE) and updated
// (GDM_SESSION); archive and ClickHouse digests per table; the file's SHA-256.
func (gm *GuardiumManager) RestoreMirrorStatsHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.Method != http.MethodGet {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("Yalnızca GET kabul edilir", "Only GET is accepted"))
		return
	}
	envID := r.URL.Query().Get("env_id")
	fileName := r.URL.Query().Get("file_name")
	if envID == "" || fileName == "" {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("env_id ve file_name gerekli", "env_id and file_name are required"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	out := []mirrorStat{}
	if gm.Repo == nil || gm.Repo.Conn == nil || gm.ensureMirrorStatsTable(ctx) != nil {
		json.NewEncoder(w).Encode(map[string]interface{}{"tables": out, "proof": buildFileProof(nil, "", 0, 0, "")})
		return
	}
	if st, err := gm.loadMirrorStats(ctx, envID, fileName); err == nil {
		out = st
	}
	sum, n, listed, at := gm.loadFileProofRow(ctx, envID, fileName)
	json.NewEncoder(w).Encode(map[string]interface{}{"tables": out, "proof": buildFileProof(out, sum, n, listed, at), "checks": gm.loadRestoreFileChecks(ctx, envID, fileName)})
}

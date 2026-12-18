// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// Diagnostics for "Ignored" records: shows column by column whether a record arriving with a log_id that already exists in the table is really
// the same record or a DIFFERENT record carrying the same identity.

// IgnoredColumnDiff carries the new (skipped) and the existing (in the table) value of a column side by side.
type IgnoredColumnDiff struct {
	Name     string `json:"name"`
	New      string `json:"new"`
	Existing string `json:"existing"`
	Same     bool   `json:"same"`
	Source   string `json:"source,omitempty"` // source in the Guardium archive: TABLE.COLUMN
	// SourceEN: the English display of the source (the description suffix is translated: "(oturumdan)" -> "(from the session)"); empty if there is no suffix.
	SourceEN string `json:"source_en,omitempty"`
	// Info: not Guardium data but QubeSight's record info (e.g. the archive file the existing row first came from); it does not enter the comparison.
	Info bool `json:"info,omitempty"`
}

// IgnoredStats is the summary of the skipped records in a file.
type IgnoredStats struct {
	Ignored      uint64            `json:"ignored"`   // total skipped records
	Compared     uint64            `json:"compared"`  // compared column by column (there is an upper limit)
	Identical    uint64            `json:"identical"` // all compared columns are the same
	Different    uint64            `json:"different"` // same identity, different content
	Updated      uint64            `json:"updated"`   // sessions updated by the Guardium rule (SESSION_END changed)
	DiffColumns  map[string]uint64 `json:"diff_columns,omitempty"`
	ExistingFrom map[string]uint64 `json:"existing_from,omitempty"` // "source > file" -> count
}

// IgnoredKV is the column name/value pair of a row (to show all columns in order).
type IgnoredKV struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// ignoredPayload, guardium_restore_files.ignored_samples kolonunda saklanan JSON'dur.
type ignoredPayload struct {
	Stats   IgnoredStats          `json:"stats"`
	Samples []IgnoredRecordSample `json:"samples"`
}

const (
	ignoredCompareBudget   = 4000 // maximum records to compare per file
	ignoredSampleIdentical = 15
	ignoredSampleDifferent = 15
)

type ignoredCol struct {
	name string
	expr string // ClickHouse expression (returns string)
	get  func(c *IngestRecordCandidate) string
}

// Verb/object/table are not compared since they are resolved at write time in restore (meta_resolved).
var ignoredCompareCols = []ignoredCol{
	{"sql_timestamp", "formatDateTime(sql_timestamp, '%F %T')", func(c *IngestRecordCandidate) string { return c.SQLTimestamp.UTC().Format("2006-01-02 15:04:05") }},
	{"request_type", "request_type", func(c *IngestRecordCandidate) string { return c.RequestType }},
	{"session_id", "session_id", func(c *IngestRecordCandidate) string { return c.SessionID }},
	{"sql_query", "sql_query", func(c *IngestRecordCandidate) string { return c.SQLQuery }},
	{"succeeded", "succeeded", func(c *IngestRecordCandidate) string { return c.Succeeded }},
	{"rule_description", "rule_description", func(c *IngestRecordCandidate) string { return c.RuleDesc }},
	{"db_user", "db_user", func(c *IngestRecordCandidate) string { return c.DBUser }},
	{"db_name", "db_name", func(c *IngestRecordCandidate) string { return c.DBName }},
	{"client_ip", "client_ip", func(c *IngestRecordCandidate) string { return c.ClientIP }},
	{"server_ip", "server_ip", func(c *IngestRecordCandidate) string { return c.ServerIP }},
	{"sender_ip", "sender_ip", func(c *IngestRecordCandidate) string { return c.SenderIP }},
	{"client_port", "client_port", func(c *IngestRecordCandidate) string { return c.ClientPort }},
	{"server_port", "server_port", func(c *IngestRecordCandidate) string { return c.ServerPort }},
	{"server_type", "server_type", func(c *IngestRecordCandidate) string { return c.ServerType }},
	{"service_name", "service_name", func(c *IngestRecordCandidate) string { return c.ServiceName }},
	{"source_program", "source_program", func(c *IngestRecordCandidate) string { return c.SourceProg }},
	{"os_user", "os_user", func(c *IngestRecordCandidate) string { return c.OSUser }},
	{"client_hostname", "client_hostname", func(c *IngestRecordCandidate) string { return c.ClientHostname }},
	{"session_start", "session_start", func(c *IngestRecordCandidate) string { return c.SessionStart }},
	{"session_end", "session_end", func(c *IngestRecordCandidate) string { return c.SessionEnd }},
	{"session_ignored", "session_ignored", func(c *IngestRecordCandidate) string { return c.SessionIgnored }},
	{"uid_chain", "uid_chain", func(c *IngestRecordCandidate) string { return c.UIDChain }},
	{"process_id", "process_id", func(c *IngestRecordCandidate) string { return c.ProcessID }},
	{"db_protocol", "db_protocol", func(c *IngestRecordCandidate) string { return c.DBProtocol }},
	{"db_protocol_version", "db_protocol_version", func(c *IngestRecordCandidate) string { return c.DBProtocolVersion }},
	{"network_protocol", "network_protocol", func(c *IngestRecordCandidate) string { return c.NetworkProtocol }},
	{"server_hostname", "server_hostname", func(c *IngestRecordCandidate) string { return c.ServerHostname }},
	{"client_mac", "client_mac", func(c *IngestRecordCandidate) string { return c.ClientMAC }},
	{"analyzed_client_ip", "analyzed_client_ip", func(c *IngestRecordCandidate) string { return c.AnalyzedClientIP }},
	{"response_time", "response_time", func(c *IngestRecordCandidate) string { return c.ResponseTime }},
	{"records_affected", "records_affected", func(c *IngestRecordCandidate) string { return c.RecordsAffected }},
	{"response_length", "response_length", func(c *IngestRecordCandidate) string { return c.ResponseLength }},
	{"returned_data_count", "returned_data_count", func(c *IngestRecordCandidate) string { return c.ReturnedDataCount }},
	{"bind_var_val", "bind_var_val", func(c *IngestRecordCandidate) string { return c.BindVarVal }},
	{"construct_id", "construct_id", func(c *IngestRecordCandidate) string { return c.ConstructID }},
	{"app_user_name", "app_user_name", func(c *IngestRecordCandidate) string { return c.AppUserName }},
}

// archiveKeyText gives the archive key that derives the record's identity in a readable form.
func archiveKeyText(c *IngestRecordCandidate) string {
	switch c.KeyKind {
	case restoreKindSQL:
		return fmt.Sprintf("GDM_CONSTRUCT_TEXT (CONSTRUCT_TEXT_ID=%d, TIMESTAMP=%s, COLLECTOR_ID=%d)", c.KeyID, time.Unix(c.KeyTS, 0).UTC().Format("2006-01-02 15:04:05"), c.KeyCollector)
	case restoreKindSession:
		return fmt.Sprintf("GDM_SESSION (SESSION_ID=%d, SESSION_START=%s, COLLECTOR_ID=%d)", c.KeyID, time.Unix(c.KeyTS, 0).UTC().Format("2006-01-02 15:04:05"), c.KeyCollector)
	}
	return archiveKeySignatureTR
}

// Text (TR/EN) explaining that if there is no archive key the identity is derived from the content signature.
const (
	archiveKeySignatureTR = "içerik imzası (arşiv anahtarı yok ya da çakıştı)"
	archiveKeySignatureEN = "content signature (no archive key, or it collided)"
)

// archiveKeyTextEN is the English display of archiveKeyText (table/column names are already English).
func archiveKeyTextEN(key string) string {
	if key == archiveKeySignatureTR {
		return archiveKeySignatureEN
	}
	return key
}

// analyzeIgnored compares the skipped records in the batch with the existing records in the table,
// updates the file summary and collects sample records. An error stops the diagnostics, not the restore.
func (gm *GuardiumManager) analyzeIgnored(ctx context.Context, st *restoreLookupState, candidates []IngestRecordCandidate,
	existing, liveEnrich map[string]bool, samples *[]IgnoredRecordSample) {
	if st == nil {
		return
	}
	var hits []*IngestRecordCandidate
	for i := range candidates {
		c := &candidates[i]
		if existing[c.LogID] && !liveEnrich[c.LogID] {
			hits = append(hits, c)
		}
	}
	st.stats.Ignored += uint64(len(hits))
	if len(hits) == 0 || st.compared >= ignoredCompareBudget {
		return
	}
	if room := int(ignoredCompareBudget - st.compared); len(hits) > room {
		hits = hits[:room]
	}

	exprs := make([]string, 0, len(ignoredCompareCols))
	for _, col := range ignoredCompareCols {
		exprs = append(exprs, "toString("+col.expr+")")
	}
	srcFile := "''"
	if sourceFileColumn.Load() {
		srcFile = "toString(source_file)"
	}
	byID := make(map[string]*IngestRecordCandidate, len(hits))
	ids := make([]string, 0, len(hits))
	minTs, maxTs := hits[0].SQLTimestamp, hits[0].SQLTimestamp
	for _, c := range hits {
		byID[c.LogID] = c
		ids = append(ids, c.LogID)
		if c.SQLTimestamp.Before(minTs) {
			minTs = c.SQLTimestamp
		}
		if c.SQLTimestamp.After(maxTs) {
			maxTs = c.SQLTimestamp
		}
	}
	query := "SELECT toString(log_id), toString(source), " + srcFile + ", toString(received_at), " + strings.Join(exprs, ", ") +
		" FROM global_db_activity_logs WHERE sql_timestamp BETWEEN ? AND ? AND log_id IN (?)" +
		" ORDER BY received_at DESC LIMIT 1 BY log_id"
	for start := 0; start < len(ids); start += 500 {
		end := start + 500
		if end > len(ids) {
			end = len(ids)
		}
		rows, err := gm.Repo.Conn.Query(ctx, query, minTs.Add(-time.Second), maxTs.Add(time.Second), ids[start:end])
		if err != nil {
			return
		}
		for rows.Next() {
			var id, source, file, recAt string
			vals := make([]string, len(ignoredCompareCols))
			dest := make([]interface{}, 0, 4+len(vals))
			dest = append(dest, &id, &source, &file, &recAt)
			for i := range vals {
				dest = append(dest, &vals[i])
			}
			if rows.Scan(dest...) != nil {
				continue
			}
			c := byID[id]
			if c == nil {
				continue
			}
			st.compared++
			st.stats.Compared++
			var diffs []IgnoredColumnDiff
			different := 0
			for i, col := range ignoredCompareCols {
				nv := col.get(c)
				same := nv == vals[i]
				if !same {
					different++
					if st.stats.DiffColumns == nil {
						st.stats.DiffColumns = map[string]uint64{}
					}
					st.stats.DiffColumns[col.name]++
				}
				diffs = append(diffs, IgnoredColumnDiff{Name: col.name, New: nv, Existing: vals[i], Same: same})
			}
			from := source
			if file != "" {
				from = source + " › " + file
			}
			if st.stats.ExistingFrom == nil {
				st.stats.ExistingFrom = map[string]uint64{}
			}
			if _, ok := st.stats.ExistingFrom[from]; ok || len(st.stats.ExistingFrom) < 20 {
				st.stats.ExistingFrom[from]++
			}
			verdict := "identical"
			if different > 0 {
				verdict = "different"
				st.stats.Different++
			} else {
				st.stats.Identical++
			}
			if samples == nil {
				continue
			}
			if (verdict == "identical" && st.sampledIdentical >= ignoredSampleIdentical) ||
				(verdict == "different" && st.sampledDifferent >= ignoredSampleDifferent) {
				continue
			}
			if verdict == "identical" {
				st.sampledIdentical++
			} else {
				st.sampledDifferent++
			}
			key := archiveKeyText(c)
			keyEN := archiveKeyTextEN(key)
			var reason, reasonEN string
			if different == 0 {
				reason = fmt.Sprintf("Aynı kayıt zaten tabloda: %d sütunun hepsi birebir aynı. Kimlik (log_id) arşiv anahtarından üretildi: %s. Mevcut kayıt %s kaynağından, %s tarihinde yazılmış.", len(ignoredCompareCols), key, from, recAt)
				reasonEN = fmt.Sprintf("The same record is already in the table: all %d columns are identical. The ID (log_id) was derived from the archive key: %s. The existing record came from %s and was written at %s.", len(ignoredCompareCols), keyEN, from, recAt)
			} else {
				reason = fmt.Sprintf("DİKKAT: Aynı kimlik (log_id) ama %d sütun farklı. Anahtar: %s. Mevcut kayıt %s kaynağından, %s tarihinde yazılmış. Bu bir anahtar çakışması olabilir.", different, key, from, recAt)
				reasonEN = fmt.Sprintf("WARNING: Same ID (log_id) but %d columns differ. Key: %s. The existing record came from %s and was written at %s. This may be a key collision.", different, keyEN, from, recAt)
			}
			sample := IgnoredRecordSample{
				LogID: c.LogID, SessionID: c.SessionID, Time: c.SQLTimestamp.UTC().Format("2006-01-02 15:04:05"),
				SQLQuery: c.SQLQuery, DBUser: c.DBUser, DBName: c.DBName, ClientIP: c.ClientIP, ServerIP: c.ServerIP,
				RequestType: c.RequestType, Reason: reason, ReasonEN: reasonEN, Key: key, Verdict: verdict,
				ExistingLogID: id, ExistingSource: source, ExistingSourceFile: file, ExistingReceivedAt: recAt,
				Columns: sortDiffs(diffs),
			}
			sample.NewFile = st.fileName
			sample.NewFileDate = archiveDateOf(st.fileName)
			sample.ExistingFileDate = archiveDateOf(file)
			sample.ExistingRow = gm.existingFullRow(ctx, id, c.SQLTimestamp)
			sample.ArchiveRow = st.archiveRawRow(ctx, c)
			sample.RawCompare, sample.AccessRow = gm.rawCompare(ctx, c, sample.ArchiveRow, st.fileName)
			for i := range sample.Columns {
				sample.Columns[i].Source = reportColumnSource(c.KeyKind, sample.Columns[i].Name)
				sample.Columns[i].SourceEN = reportColumnSourceEN(sample.Columns[i].Source)
			}
			if sample.ExistingFileDate != "" && sample.NewFileDate != "" {
				sample.Reason += fmt.Sprintf(" Yeni kayıt %s veri tarihli arşivde, mevcut kayıt %s veri tarihli arşivde bulundu.", sample.NewFileDate, sample.ExistingFileDate)
				sample.ReasonEN += fmt.Sprintf(" The new record was found in the archive dated %s, the existing record in the archive dated %s.", sample.NewFileDate, sample.ExistingFileDate)
			}
			*samples = append(*samples, sample)
		}
		rows.Close()
	}
}

// sortDiffs moves the differing columns to the front (readability); equal ones stay in the original order.
func sortDiffs(d []IgnoredColumnDiff) []IgnoredColumnDiff {
	sort.SliceStable(d, func(i, j int) bool { return !d[i].Same && d[j].Same })
	return d
}

// archiveDateOf returns the data date in the archive file name (d2025-11-19).
func archiveDateOf(fileName string) string {
	if fileName == "" {
		return ""
	}
	if p, ok := parseGuardiumArchiveName(fileName); ok {
		return p.DataDate.Format("2006-01-02")
	}
	return ""
}

var (
	existingColsMu sync.Mutex
	existingCols   []string
)

// existingFullRow returns ALL columns of the existing record in the table (in column order).
func (gm *GuardiumManager) existingFullRow(ctx context.Context, logID string, ts time.Time) []IgnoredKV {
	existingColsMu.Lock()
	if existingCols == nil {
		if rows, err := gm.Repo.Conn.Query(ctx, "SELECT name FROM system.columns WHERE database = currentDatabase() AND table = 'global_db_activity_logs' AND default_kind NOT IN ('MATERIALIZED', 'ALIAS', 'EPHEMERAL') ORDER BY position"); err == nil {
			for rows.Next() {
				var n string
				if rows.Scan(&n) == nil {
					existingCols = append(existingCols, n)
				}
			}
			rows.Close()
		}
	}
	cols := existingCols
	existingColsMu.Unlock()
	if len(cols) == 0 {
		return nil
	}
	exprs := make([]string, len(cols))
	for i, n := range cols {
		exprs[i] = "toString(`" + n + "`)"
	}
	rows, err := gm.Repo.Conn.Query(ctx,
		"SELECT "+strings.Join(exprs, ", ")+" FROM global_db_activity_logs WHERE sql_timestamp BETWEEN ? AND ? AND log_id = ? ORDER BY received_at DESC LIMIT 1",
		ts.Add(-time.Hour), ts.Add(time.Hour), logID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	if !rows.Next() {
		return nil
	}
	vals := make([]string, len(cols))
	dest := make([]interface{}, len(cols))
	for i := range vals {
		dest[i] = &vals[i]
	}
	if rows.Scan(dest...) != nil {
		return nil
	}
	out := make([]IgnoredKV, len(cols))
	for i, n := range cols {
		out[i] = IgnoredKV{Name: n, Value: vals[i]}
	}
	return out
}

// archiveRawRow returns the raw row of the skipped record in the archive (MySQL AGG_TMP) with all its columns.
// The values are in MySQL's own text form (CAST AS CHAR; dates 2024-04-09 21:04:56, NULL separate).
func (st *restoreLookupState) archiveRawRow(ctx context.Context, c *IngestRecordCandidate) []IgnoredKV {
	if st == nil || st.db == nil {
		return nil
	}
	var table, where string
	var args []interface{}
	switch c.KeyKind {
	case restoreKindSQL:
		table, where = "GDM_CONSTRUCT_TEXT", "CONSTRUCT_TEXT_ID = ? AND COLLECTOR_ID = ?"
		args = []interface{}{c.KeyID, c.KeyCollector}
	case restoreKindSession:
		table, where = "GDM_SESSION", "SESSION_ID = ? AND COLLECTOR_ID = ?"
		args = []interface{}{c.KeyID, c.KeyCollector}
	default:
		return nil
	}
	colRows, err := st.db.QueryContext(ctx, "SELECT COLUMN_NAME FROM information_schema.COLUMNS WHERE TABLE_SCHEMA='AGG_TMP' AND TABLE_NAME=? ORDER BY ORDINAL_POSITION", table)
	if err != nil {
		return nil
	}
	var cols []string
	for colRows.Next() {
		var n string
		if colRows.Scan(&n) == nil && mirrorIdent.MatchString(n) {
			cols = append(cols, n)
		}
	}
	colRows.Close()
	if len(cols) == 0 {
		return nil
	}
	exprs := make([]string, len(cols))
	for i, n := range cols {
		exprs[i] = "CAST(`" + n + "` AS CHAR)"
	}
	rows, err := st.db.QueryContext(ctx, "SELECT "+strings.Join(exprs, ", ")+" FROM AGG_TMP.`"+table+"` WHERE "+where+" LIMIT 1", args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	if !rows.Next() {
		return nil
	}
	vals := make([]sql.NullString, len(cols))
	dest := make([]interface{}, len(cols))
	for i := range vals {
		dest[i] = &vals[i]
	}
	if rows.Scan(dest...) != nil {
		return nil
	}
	out := make([]IgnoredKV, len(cols))
	for i, n := range cols {
		v := "NULL"
		if vals[i].Valid {
			v = vals[i].String
		}
		out[i] = IgnoredKV{Name: n, Value: v}
	}
	return out
}

func kvValue(rows []IgnoredKV, name string) string {
	for _, r := range rows {
		if r.Name == name {
			return r.Value
		}
	}
	return ""
}

// mirrorRawRow returns ALL columns of the record in the ga_<table> mirror (by key). If there are
// several versions for the same key (an updated session) the newest version written from OUTSIDE THIS file is preferred:
// so that the existing state before the merge is visible.
func (gm *GuardiumManager) mirrorRawRow(ctx context.Context, table string, keyCols []string, keyVals []string, currentFile string) map[string]string {
	ch := mirrorCHName(table)
	cols := gm.mirrorColumns(ctx, ch)
	if len(cols) == 0 {
		return nil
	}
	exprs := make([]string, len(cols))
	for i, n := range cols {
		// Everything including the meta columns (_loaded_at DateTime64, _version UInt64) is read as text.
		// To distinguish NULL from empty text, Nullable columns are selected as they are (NULL) instead of toString.
		if strings.HasPrefix(n, "_") {
			exprs[i] = "toString(`" + n + "`)"
		} else {
			exprs[i] = "`" + n + "`"
		}
	}
	var conds []string
	for i, k := range keyCols {
		conds = append(conds, "`"+k+"` = "+quoteCH(keyVals[i]))
	}
	rows, err := gm.Repo.Conn.Query(ctx, "SELECT "+strings.Join(exprs, ", ")+" FROM "+ch+" WHERE "+strings.Join(conds, " AND ")+" ORDER BY _version DESC LIMIT 5")
	if err != nil {
		return nil
	}
	defer rows.Close()
	var best, latest map[string]string
	for rows.Next() {
		strs := make([]*string, len(cols))
		ptrs := make([]interface{}, len(cols))
		for i := range ptrs {
			ptrs[i] = &strs[i]
		}
		if rows.Scan(ptrs...) != nil {
			continue
		}
		m := make(map[string]string, len(cols))
		for i, n := range cols {
			if strs[i] == nil {
				m[n] = "NULL"
			} else {
				m[n] = *strs[i]
			}
		}
		if latest == nil {
			latest = m
		}
		if best == nil && m["_archive_file"] != currentFile {
			best = m
		}
	}
	if best != nil {
		return best
	}
	return latest
}

var (
	mirrorColsMu sync.Mutex
	mirrorColsBy = map[string][]string{}
)

func (gm *GuardiumManager) mirrorColumns(ctx context.Context, ch string) []string {
	mirrorColsMu.Lock()
	defer mirrorColsMu.Unlock()
	if cols, ok := mirrorColsBy[ch]; ok {
		return cols
	}
	var cols []string
	rows, err := gm.Repo.Conn.Query(ctx, "SELECT name FROM system.columns WHERE database = currentDatabase() AND table = ? AND default_kind NOT IN ('MATERIALIZED', 'ALIAS', 'EPHEMERAL') ORDER BY position", ch)
	if err != nil {
		return nil
	}
	for rows.Next() {
		var n string
		if rows.Scan(&n) == nil {
			cols = append(cols, n)
		}
	}
	rows.Close()
	if len(cols) > 0 {
		mirrorColsBy[ch] = cols
	}
	return cols
}

// rawCompare compares the archive raw row with the existing raw row in the mirror in the SAME COLUMN ORDER and
// returns the dimension row (GDM_ACCESS) that ACCESS_ID points to.
func (gm *GuardiumManager) rawCompare(ctx context.Context, c *IngestRecordCandidate, archive []IgnoredKV, currentFile string) ([]IgnoredColumnDiff, []IgnoredKV) {
	if len(archive) == 0 {
		return nil, nil
	}
	var table string
	var keyCols []string
	switch c.KeyKind {
	case restoreKindSQL:
		table, keyCols = "GDM_CONSTRUCT_TEXT", []string{"CONSTRUCT_TEXT_ID", "TIMESTAMP", "COLLECTOR_ID"}
	case restoreKindSession:
		table, keyCols = "GDM_SESSION", []string{"SESSION_ID", "SESSION_START", "COLLECTOR_ID"}
	default:
		return nil, nil
	}
	keyVals := make([]string, len(keyCols))
	for i, k := range keyCols {
		keyVals[i] = kvValue(archive, k)
	}
	existing := gm.mirrorRawRow(ctx, table, keyCols, keyVals, currentFile)
	var diffs []IgnoredColumnDiff
	for _, kv := range archive {
		ex := ""
		same := false
		if existing != nil {
			ex = existing[kv.Name]
			same = ex == kv.Value
		}
		diffs = append(diffs, IgnoredColumnDiff{Name: kv.Name, New: kv.Value, Existing: ex, Same: same, Source: table + "." + kv.Name})
	}
	if existing != nil {
		// Info row: which archive file the existing record first came to the mirror from. In the second archive of the same day it naturally differs; it is not a data difference.
		diffs = append(diffs, IgnoredColumnDiff{Name: "(ayna) _archive_file", New: currentFile, Existing: existing["_archive_file"], Same: true, Info: true,
			Source: "QubeSight: kaydın aynaya ilk geldiği arşiv dosyası (karşılaştırmaya girmez)", SourceEN: "QubeSight: archive file the record first came from (not compared)"})
	}
	var access []IgnoredKV
	if aid := kvValue(archive, "ACCESS_ID"); aid != "" && aid != "NULL" {
		if row := gm.mirrorRawRow(ctx, "GDM_ACCESS", []string{"ACCESS_ID"}, []string{aid}, ""); row != nil {
			for _, n := range gm.mirrorColumns(ctx, mirrorCHName("GDM_ACCESS")) {
				access = append(access, IgnoredKV{Name: n, Value: row[n]})
			}
		}
	}
	// Columns stay in the order in the archive (Guardium); the mirror info row is at the end.
	return diffs, access
}

// reportColumnSource returns the source (TABLE.COLUMN) of the report column in the Guardium archive.
func reportColumnSource(kind byte, col string) string {
	session := map[string]string{
		"sql_timestamp": "GDM_SESSION.SESSION_START (+ORIGINAL_TIMEZONE → UTC)", "session_id": "GDM_SESSION.SESSION_ID",
		"succeeded": "GDM_SESSION.LOGIN_SUCCEEDED", "sender_ip": "GDM_SESSION.SENDER_IP", "client_port": "GDM_SESSION.CLIENT_PORT",
		"server_port": "GDM_SESSION.SERVER_PORT", "session_start": "GDM_SESSION.SESSION_START", "session_end": "GDM_SESSION.SESSION_END",
		"session_ignored": "GDM_SESSION.IGNORED_FLAG", "uid_chain": "GDM_SESSION.UID_CHAIN", "process_id": "GDM_SESSION.PROCESS_ID",
		"db_name": "GDM_SESSION.DB_NAME",
	}
	access := map[string]string{
		"client_ip": "GDM_ACCESS.CLIENT_IP", "server_ip": "GDM_ACCESS.SERVER_IP", "db_user": "GDM_ACCESS.DB_USER", "os_user": "GDM_ACCESS.OS_USER",
		"server_type": "GDM_ACCESS.SERVER_TYPE", "service_name": "GDM_ACCESS.SERVICE_NAME", "source_program": "GDM_ACCESS.SOURCE_PROGRAM",
		"client_hostname": "GDM_ACCESS.CLIENT_HOSTNAME", "server_hostname": "GDM_ACCESS.SERVER_HOSTNAME", "db_protocol": "GDM_ACCESS.DB_PROTOCOL",
		"db_protocol_version": "GDM_ACCESS.DB_PROTOCOL_VERSION", "network_protocol": "GDM_ACCESS.NET_PROTOCOL", "client_mac": "GDM_ACCESS.CLIENT_MAC",
		"analyzed_client_ip": "GDM_ACCESS.ANALYZED_CLIENT_IP",
	}
	text := map[string]string{
		"sql_timestamp": "GDM_CONSTRUCT_TEXT.TIMESTAMP", "sql_query": "GDM_CONSTRUCT_TEXT.FULL_SQL", "succeeded": "GDM_CONSTRUCT_TEXT.SUCCESS",
		"rule_description": "GDM_CONSTRUCT_TEXT.ACCESS_RULE_DESC", "response_time": "GDM_CONSTRUCT_TEXT.RESPONSE_TIME",
		"records_affected": "GDM_CONSTRUCT_TEXT.RECORDS_AFFECTED", "response_length": "GDM_CONSTRUCT_TEXT.RESPONSE_LENGTH",
		"returned_data_count": "GDM_CONSTRUCT_TEXT.RETURNED_DATA_COUNT", "bind_var_val": "GDM_CONSTRUCT_TEXT.BIND_VARIABLES_VALUES",
		"session_id": "GDM_CONSTRUCT_TEXT.SESSION_ID", "construct_id": "GDM_CONSTRUCT_INSTANCE.CONSTRUCT_ID (INSTANCE_ID ile)",
		"app_user_name": "GDM_CONSTRUCT_INSTANCE.APP_USER_NAME",
	}
	if kind == restoreKindSQL {
		if v, ok := text[col]; ok {
			return v
		}
	}
	if v, ok := session[col]; ok {
		return v + " (oturumdan)"
	}
	if v, ok := access[col]; ok {
		return v + " (ACCESS_ID ile)"
	}
	if col == "request_type" {
		return "— (QubeSight olay türü)"
	}
	return ""
}

// reportColumnSourceEN gives the English of the Turkish description suffix in the reportColumnSource text; "" if there is no suffix.
func reportColumnSourceEN(src string) string {
	for tr, en := range map[string]string{
		" (oturumdan)":       " (from the session)",
		" (ACCESS_ID ile)":   " (via ACCESS_ID)",
		" (INSTANCE_ID ile)": " (via INSTANCE_ID)",
	} {
		if base, ok := strings.CutSuffix(src, tr); ok {
			return base + en
		}
	}
	if src == "— (QubeSight olay türü)" {
		return "— (QubeSight event type)"
	}
	return ""
}

// sessionUpdates applies Guardium's GDM_SESSION rule: if the key already exists the incoming row updates
// the TIMESTAMP, SESSION_END and INACTIVE_FLAG fields (not INSERT IGNORE). Of these, what is stored in the report
// row is SESSION_END; if it differs from the existing row the row counts as an update, not "ignored",
// and is rewritten (ReplacingMergeTree keeps the new version).
func (gm *GuardiumManager) sessionUpdates(ctx context.Context, candidates []IngestRecordCandidate, existing map[string]bool) map[string]bool {
	byID := map[string]*IngestRecordCandidate{}
	var ids []string
	minTs, maxTs := time.Time{}, time.Time{}
	for i := range candidates {
		c := &candidates[i]
		if c.RequestType != "SESSION_CONNECT" || !existing[c.LogID] {
			continue
		}
		byID[c.LogID] = c
		ids = append(ids, c.LogID)
		if minTs.IsZero() || c.SQLTimestamp.Before(minTs) {
			minTs = c.SQLTimestamp
		}
		if maxTs.IsZero() || c.SQLTimestamp.After(maxTs) {
			maxTs = c.SQLTimestamp
		}
	}
	out := map[string]bool{}
	if len(ids) == 0 {
		return out
	}
	lookupCtx := chSettingsCtx(ctx)
	for start := 0; start < len(ids); start += 5000 {
		end := start + 5000
		if end > len(ids) {
			end = len(ids)
		}
		rows, err := gm.Repo.Conn.Query(lookupCtx,
			"SELECT toString(log_id), session_end FROM global_db_activity_logs WHERE sql_timestamp BETWEEN ? AND ? AND log_id IN (?) ORDER BY received_at DESC LIMIT 1 BY log_id",
			minTs.Add(-time.Minute), maxTs.Add(time.Minute), ids[start:end])
		if err != nil {
			return out
		}
		for rows.Next() {
			var id, sessionEnd string
			if rows.Scan(&id, &sessionEnd) != nil {
				continue
			}
			if c := byID[id]; c != nil && c.SessionEnd != sessionEnd {
				out[id] = true
			}
		}
		rows.Close()
	}
	return out
}

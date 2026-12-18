// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"io"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Integrity evidence of the Guardium archive restore.
//
// The auditor's question: "Prove that you took all the data of the archive Guardium produced, without loss and without modification."
// The evidence has two links, and both are computed and stored during the restore:
//
//  1. File: the SHA-256 from start to end of the .tar.gz(.enc) file read, and its byte count (the same value as `sha256sum` on the archive server).
//  2. Data: a digest of all rows of every table in the archive (the archive side, from the table opened in MySQL) and a digest of the counterpart
//     of the same records in ClickHouse (our side). Our side is computed by ClickHouse itself: written rows are read back from the
//     table after they are written; for rows not written because their key already exists, the existing row in the table is counted. If the two digests are equal the table
//     was taken exactly; if not, the difference is shown with the row count and the table.
//
// Row digest (version 1, document docs/GUARDIUM_RESTORE_PROOF.md):
//   - The canonical form of the row, for each column in the table's column order: NULL -> 0x00; value -> 0x01 + byte length (decimal) + ':' + value.
//     Values are in MySQL's text form; the mirror stores them as they are (String).
//   - Row hash = SHA-256(canonical form).
//   - The table digest is the unordered sum of the row hashes: the 32-byte hash is split into four 64-bit parts (little-endian), each part
//     is summed separately modulo 2^64 (AdHash). Order is irrelevant, if the same row exists twice it is counted twice, and the sums can be
//     combined part by part (written + already existing).
//   - Displayed value = SHA-256("qs-rows-v1|" + row count + "|" + the 16-digit hex of the four sums, joined with '|').
//   - The file's data digest = SHA-256(lines "TABLE\tROWS\tDIGEST\n" sorted by table name).

const proofDigestVersion = "qs-rows-v1"

// rowDigest is the unordered (AdHash) sum of the row hashes.
type rowDigest struct {
	N uint64
	L [4]uint64
}

func (d *rowDigest) addHash(h [32]byte) {
	d.N++
	for i := 0; i < 4; i++ {
		d.L[i] += binary.LittleEndian.Uint64(h[i*8:])
	}
}

func (d *rowDigest) merge(o rowDigest) {
	d.N += o.N
	for i := 0; i < 4; i++ {
		d.L[i] += o.L[i]
	}
}

func (d rowDigest) Hex() string {
	s := fmt.Sprintf("%s|%d|%016x|%016x|%016x|%016x", proofDigestVersion, d.N, d.L[0], d.L[1], d.L[2], d.L[3])
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// canonicalRowHash is the SHA-256 of the row's canonical form (ClickHouse side: chCanonicalRowExpr).
func canonicalRowHash(vals []sql.NullString) [32]byte {
	h := sha256.New()
	var lenBuf [24]byte
	for _, v := range vals {
		if !v.Valid {
			h.Write([]byte{0})
			continue
		}
		h.Write([]byte{1})
		h.Write(strconv.AppendInt(lenBuf[:0], int64(len(v.String)), 10))
		h.Write([]byte{':'})
		io.WriteString(h, v.String)
	}
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out
}

// chCanonicalRowExpr is the expression that produces the input of canonicalRowHash in ClickHouse (the columns are String/Nullable(String) in the mirror table).
func chCanonicalRowExpr(cols []string) string {
	parts := make([]string, 0, len(cols)+1)
	for _, c := range cols {
		q := "`" + c + "`"
		parts = append(parts, "if(isNull("+q+"), char(0), concat(char(1), toString(length(ifNull("+q+", ''))), ':', ifNull("+q+", '')))")
	}
	if len(parts) == 1 {
		parts = append(parts, "''")
	}
	return "concat(" + strings.Join(parts, ", ") + ")"
}

// chRowDigest has ClickHouse compute the digest of the rows in the mirror table.
func (gm *GuardiumManager) chRowDigest(ctx context.Context, ch string, cols []string, where string, args ...any) (rowDigest, error) {
	var d rowDigest
	q := "SELECT count(), sumWithOverflow(reinterpretAsUInt64(substring(h, 1, 8))), sumWithOverflow(reinterpretAsUInt64(substring(h, 9, 8))), " +
		"sumWithOverflow(reinterpretAsUInt64(substring(h, 17, 8))), sumWithOverflow(reinterpretAsUInt64(substring(h, 25, 8))) " +
		"FROM (SELECT SHA256(" + chCanonicalRowExpr(cols) + ") AS h FROM " + ch + " WHERE " + where + ")"
	if err := gm.Repo.Conn.QueryRow(chSettingsCtx(ctx), q, args...).Scan(&d.N, &d.L[0], &d.L[1], &d.L[2], &d.L[3]); err != nil {
		return d, err
	}
	return d, nil
}

// hashingReader adds every byte read to the SHA-256 and to the counter.
type hashingReader struct {
	r io.Reader
	h hash.Hash
	n uint64
}

func newHashingReader(r io.Reader) *hashingReader { return &hashingReader{r: r, h: sha256.New()} }

func (h *hashingReader) Read(p []byte) (int, error) {
	n, err := h.r.Read(p)
	if n > 0 {
		h.h.Write(p[:n])
		h.n += uint64(n)
	}
	return n, err
}

// finish also adds the unread remainder of the stream to the hash (gpg/gzip may finish without reading the end of the file) and returns the result.
func (h *hashingReader) finish() (string, uint64, error) {
	if _, err := io.Copy(io.Discard, h); err != nil {
		return "", h.n, err
	}
	return hex.EncodeToString(h.h.Sum(nil)), h.n, nil
}

func (gm *GuardiumManager) ensureRestoreProofTable(ctx context.Context) error {
	return gm.Repo.Conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS guardium_restore_proofs (
		env_id String, file_name String,
		file_sha256 String, file_bytes UInt64, listed_bytes UInt64,
		computed_at DateTime64(3)
	) ENGINE = ReplacingMergeTree(computed_at) ORDER BY (env_id, file_name)`)
}

// saveRestoreFileProof records the hash of the archive file read. An error does not stop the restore.
func (gm *GuardiumManager) saveRestoreFileProof(ctx context.Context, envID, fileName, sum string, n, listed uint64) {
	if gm.Repo == nil || gm.Repo.Conn == nil {
		return
	}
	if err := gm.ensureRestoreProofTable(ctx); err != nil {
		log.Printf("[restore-proof] %s: could not prepare the table: %v", fileName, err)
		return
	}
	if err := gm.Repo.Conn.Exec(ctx, `INSERT INTO guardium_restore_proofs (env_id, file_name, file_sha256, file_bytes, listed_bytes, computed_at) VALUES (?,?,?,?,?,now64(3))`,
		envID, fileName, sum, n, listed); err != nil {
		log.Printf("[restore-proof] %s: could not save the file hash: %v", fileName, err)
		return
	}
	log.Printf("[restore-proof] %s: file SHA-256 %s (%d bytes)", fileName, sum, n)
}

// RestoreFileProof is the evidence summary of an archive file (screen and export).
type RestoreFileProof struct {
	FileSHA256    string `json:"file_sha256,omitempty"`
	FileBytes     uint64 `json:"file_bytes,omitempty"`
	ListedBytes   uint64 `json:"listed_bytes,omitempty"`
	ComputedAt    string `json:"computed_at,omitempty"`
	ArchiveRows   uint64 `json:"archive_rows"`
	ArchiveDigest string `json:"archive_digest,omitempty"`
	StoredRows    uint64 `json:"stored_rows"`
	StoredDigest  string `json:"stored_digest,omitempty"`
	Different     uint64 `json:"different"`
	Missing       uint64 `json:"missing"`
	// SessionUpdates: sessions whose end time is updated by the Guardium rule (a later archive); they differ only in these columns.
	SessionUpdates uint64 `json:"session_updates"`
	Repaired       uint64 `json:"repaired"`
	VerifiedAt     string `json:"verified_at,omitempty"`
	Tables         int    `json:"tables"`
	TablesProven   int    `json:"tables_proven"`
	TablesMatch    int    `json:"tables_match"`
	TablesUpdated  int    `json:"tables_updated"`
	// Status: match (the file hash exists, both digests of all tables are equal); updated (no missing or different row, the digest difference is only from the
	// session end fields that Guardium updated with a later archive); mismatch (a missing/different row in at least one table); partial
	// (a table without evidence or no file hash: restored before this version); none (no evidence at all).
	Status  string `json:"status"`
	Version string `json:"version"`
}

// buildFileProof derives the file's evidence from the table digests.
func buildFileProof(stats []mirrorStat, fileSum string, fileBytes, listed uint64, computedAt string) RestoreFileProof {
	p := RestoreFileProof{FileSHA256: fileSum, FileBytes: fileBytes, ListedBytes: listed, ComputedAt: computedAt, Version: proofDigestVersion}
	sorted := append([]mirrorStat{}, stats...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Table < sorted[j].Table })
	var aLines, sLines strings.Builder
	for _, st := range sorted {
		p.Tables++
		if st.ArchiveDigest == "" || st.StoredDigest == "" {
			continue
		}
		p.TablesProven++
		n := st.Read
		if st.VerifiedRows > 0 {
			n = st.VerifiedRows
		}
		p.ArchiveRows += n
		p.StoredRows += st.StoredRows
		p.Different += st.Different
		p.Missing += st.Missing
		p.SessionUpdates += st.SessionUpdates
		p.Repaired += st.Repaired
		if st.VerifiedAt > p.VerifiedAt {
			p.VerifiedAt = st.VerifiedAt
		}
		switch {
		case st.ArchiveDigest == st.StoredDigest && n == st.StoredRows:
			p.TablesMatch++
		case st.Missing == 0 && st.Different == 0 && st.SessionUpdates > 0 && n == st.StoredRows:
			p.TablesUpdated++
		}
		fmt.Fprintf(&aLines, "%s\t%d\t%s\n", st.Table, n, st.ArchiveDigest)
		fmt.Fprintf(&sLines, "%s\t%d\t%s\n", st.Table, st.StoredRows, st.StoredDigest)
	}
	if p.TablesProven > 0 {
		a := sha256.Sum256([]byte(aLines.String()))
		s := sha256.Sum256([]byte(sLines.String()))
		p.ArchiveDigest = hex.EncodeToString(a[:])
		p.StoredDigest = hex.EncodeToString(s[:])
	}
	switch {
	case p.TablesProven == 0 && fileSum == "":
		p.Status = "none"
	case p.TablesProven > p.TablesMatch+p.TablesUpdated:
		p.Status = "mismatch"
	case p.TablesProven < p.Tables || fileSum == "" || p.TablesProven == 0:
		p.Status = "partial"
	case p.TablesUpdated > 0:
		p.Status = "updated"
	default:
		p.Status = "match"
	}
	return p
}

// loadMirrorStats reads the table digests of a file.
func (gm *GuardiumManager) loadMirrorStats(ctx context.Context, envID, fileName string) ([]mirrorStat, error) {
	rows, err := gm.Repo.Conn.Query(ctx, `SELECT table_name, rows_read, inserted, ignored, updated, error,
			archive_digest, stored_rows, stored_digest, different, proof_error, missing, session_updates, repaired, verified_rows,
			if(verified_at > toDateTime64(0, 3), formatDateTime(verified_at, '%Y-%m-%dT%H:%i:%SZ', 'UTC'), '')
		FROM guardium_restore_mirror_stats FINAL WHERE env_id = ? AND file_name = ? ORDER BY rows_read DESC, table_name`, envID, fileName)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []mirrorStat{}
	for rows.Next() {
		var st mirrorStat
		if err := rows.Scan(&st.Table, &st.Read, &st.Inserted, &st.Ignored, &st.Updated, &st.Error,
			&st.ArchiveDigest, &st.StoredRows, &st.StoredDigest, &st.Different, &st.ProofError, &st.Missing, &st.SessionUpdates, &st.Repaired, &st.VerifiedRows, &st.VerifiedAt); err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// loadFileProofRow reads the file hash record (empty if absent).
func (gm *GuardiumManager) loadFileProofRow(ctx context.Context, envID, fileName string) (string, uint64, uint64, string) {
	if err := gm.ensureRestoreProofTable(ctx); err != nil {
		return "", 0, 0, ""
	}
	var sum, at string
	var n, listed uint64
	_ = gm.Repo.Conn.QueryRow(ctx, `SELECT file_sha256, file_bytes, listed_bytes, formatDateTime(computed_at, '%Y-%m-%dT%H:%i:%SZ', 'UTC')
		FROM guardium_restore_proofs FINAL WHERE env_id = ? AND file_name = ?`, envID, fileName).Scan(&sum, &n, &listed, &at)
	return sum, n, listed, at
}

// RestoreProofsHandler returns the evidence status of the archive files in an environment (the "Integrity" column in the file list):
// GET /api/v1/guardium/restore/proofs?env_id=
func (gm *GuardiumManager) RestoreProofsHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.Method != http.MethodGet {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("Yalnızca GET kabul edilir", "Only GET is accepted"))
		return
	}
	envID := r.URL.Query().Get("env_id")
	if envID == "" {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("env_id gerekli", "env_id is required"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	type item struct {
		FileSHA256 string `json:"file_sha256,omitempty"`
		Status     string `json:"status"`
	}
	out := map[string]item{}
	empty := func() { json.NewEncoder(w).Encode(map[string]interface{}{"files": out}) }
	if gm.Repo == nil || gm.Repo.Conn == nil || gm.ensureMirrorStatsTable(ctx) != nil || gm.ensureRestoreProofTable(ctx) != nil {
		empty()
		return
	}
	// Table digests are collected per file; the file hash comes from a separate table.
	rows, err := gm.Repo.Conn.Query(ctx, `SELECT file_name, count(), countIf(archive_digest != '' AND stored_digest != ''),
			countIf(archive_digest != '' AND archive_digest = stored_digest AND if(verified_rows > 0, verified_rows, rows_read) = stored_rows),
			countIf(archive_digest != '' AND archive_digest != stored_digest AND missing = 0 AND different = 0 AND session_updates > 0
				AND if(verified_rows > 0, verified_rows, rows_read) = stored_rows)
		FROM guardium_restore_mirror_stats FINAL WHERE env_id = ? GROUP BY file_name`, envID)
	if err != nil {
		empty()
		return
	}
	type agg struct{ tables, proven, match, updated uint64 }
	aggs := map[string]agg{}
	for rows.Next() {
		var f string
		var a agg
		if rows.Scan(&f, &a.tables, &a.proven, &a.match, &a.updated) == nil {
			aggs[f] = a
		}
	}
	rows.Close()
	sums := map[string]string{}
	if prow, err := gm.Repo.Conn.Query(ctx, `SELECT file_name, file_sha256 FROM guardium_restore_proofs FINAL WHERE env_id = ?`, envID); err == nil {
		for prow.Next() {
			var f, s string
			if prow.Scan(&f, &s) == nil {
				sums[f] = s
			}
		}
		prow.Close()
	}
	for f, a := range aggs {
		st := "partial"
		switch {
		case a.proven == 0 && sums[f] == "":
			st = "none"
		case a.proven > a.match+a.updated:
			st = "mismatch"
		case a.proven == a.tables && a.proven > 0 && sums[f] != "" && a.updated > 0:
			st = "updated"
		case a.proven == a.tables && a.proven > 0 && sums[f] != "":
			st = "match"
		}
		out[f] = item{FileSHA256: sums[f], Status: st}
	}
	for f, s := range sums {
		if _, ok := out[f]; !ok {
			out[f] = item{FileSHA256: s, Status: "partial"}
		}
	}
	empty()
}

func (d *rowDigest) sub(h [32]byte) {
	d.N--
	for i := 0; i < 4; i++ {
		d.L[i] -= binary.LittleEndian.Uint64(h[i*8:])
	}
}

// Version store (guardium_restore_row_versions): archive rows whose key is already in the mirror but whose content differs are stored here exactly.
// The mirror keeps Guardium's "the first to arrive wins" rule (reports and derivation read it); the archive's different version is not lost. In the evidence the
// counterpart of these rows on our side is the copy in the version store (read back through ClickHouse).
func (gm *GuardiumManager) ensureRowVersionsTable(ctx context.Context) error {
	return gm.Repo.Conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS guardium_restore_row_versions (
		table_name LowCardinality(String), archive_file String, row_key String,
		cols Array(String), vals Array(Nullable(String)),
		reason LowCardinality(String), loaded_at DateTime64(3)
	) ENGINE = ReplacingMergeTree(loaded_at) ORDER BY (table_name, archive_file, row_key)`)
}

// saveRowVersions writes the archive rows to the version store.
func (gm *GuardiumManager) saveRowVersions(ctx context.Context, table, fileName string, cols []string, rows []mirrorRow, reason string) error {
	if len(rows) == 0 {
		return nil
	}
	if err := gm.ensureRowVersionsTable(ctx); err != nil {
		return err
	}
	batch, err := gm.Repo.Conn.PrepareBatch(ctx, "INSERT INTO guardium_restore_row_versions (table_name, archive_file, row_key, cols, vals, reason, loaded_at)")
	if err != nil {
		return err
	}
	now := time.Now()
	for _, r := range rows {
		vals := make([]*string, len(r.vals))
		for i, v := range r.vals {
			if v.Valid {
				s := v.String
				vals[i] = &s
			}
		}
		if err := batch.Append(table, fileName, r.key, cols, vals, reason, now); err != nil {
			batch.Abort()
			return err
		}
	}
	return batch.Send()
}

// versionsDigest is the digest of the rows of a table written to the version store from an archive file (ClickHouse computes it).
func (gm *GuardiumManager) versionsDigest(ctx context.Context, table, fileName string) (rowDigest, error) {
	var d rowDigest
	if err := gm.ensureRowVersionsTable(ctx); err != nil {
		return d, err
	}
	q := "SELECT count(), sumWithOverflow(reinterpretAsUInt64(substring(h, 1, 8))), sumWithOverflow(reinterpretAsUInt64(substring(h, 9, 8))), " +
		"sumWithOverflow(reinterpretAsUInt64(substring(h, 17, 8))), sumWithOverflow(reinterpretAsUInt64(substring(h, 25, 8))) " +
		"FROM (SELECT SHA256(arrayStringConcat(arrayMap(x -> if(isNull(x), char(0), concat(char(1), toString(length(assumeNotNull(x))), ':', assumeNotNull(x))), vals))) AS h " +
		"FROM guardium_restore_row_versions FINAL WHERE table_name = ? AND archive_file = ?)"
	err := gm.Repo.Conn.QueryRow(chSettingsCtx(ctx), q, table, fileName).Scan(&d.N, &d.L[0], &d.L[1], &d.L[2], &d.L[3])
	return d, err
}

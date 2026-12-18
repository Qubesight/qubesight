// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/lib/pq"
	"github.com/qubesight/control-plane/internal/chmem"
	"github.com/qubesight/control-plane/internal/coldtier"
)

// coldCol is a column of the activity table (with its ClickHouse type).
type coldCol struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

// coldExporter transfers blocks to the locked store.
type coldExporter struct {
	s    *ColdTierService
	cfg  coldtier.Config
	st   *coldtier.Store
	cols []coldCol
	node string
	// lock: the cluster lock of the process running this round (fencing: it is verified that it is still held before the late-row slices). nil: no verification (tests, single instance).
	lock *fencedLock
}

func newColdExporter(ctx context.Context, s *ColdTierService, cfg coldtier.Config, st *coldtier.Store) (*coldExporter, error) {
	cols, err := loadColdColumns(ctx, s)
	if err != nil {
		return nil, err
	}
	host, _ := os.Hostname()
	if s.node != "" {
		host = s.node
	}
	return &coldExporter{s: s, cfg: cfg, st: st, cols: cols, node: host}, nil
}

type coldColsResult struct {
	cols []coldCol
	err  error
}

func loadColdColumns(ctx context.Context, s *ColdTierService) ([]coldCol, error) {
	r := memoDo(ctx, "coldCols", func() coldColsResult {
		c, err := loadColdColumnsUncached(ctx, s)
		return coldColsResult{c, err}
	})
	return r.cols, r.err
}

func loadColdColumnsUncached(ctx context.Context, s *ColdTierService) ([]coldCol, error) {
	rows, err := s.a.GM.Repo.Conn.Query(ctx, `SELECT name, type FROM system.columns WHERE database = currentDatabase() AND table = ? AND default_kind NOT IN ('MATERIALIZED', 'ALIAS', 'EPHEMERAL') ORDER BY position`, coldActivityTbl)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []coldCol
	for rows.Next() {
		var c coldCol
		if err := rows.Scan(&c.Name, &c.Type); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	if len(out) == 0 {
		return nil, errors.New("aktivite tablosunun sütunları okunamadı")
	}
	return out, rows.Err()
}

func coldQuote(name string) string { return "`" + strings.ReplaceAll(name, "`", "``") + "`" }

// fileType is the column's type in the Parquet file (given when reading): UUID is written as text (24.3 cannot write UUID to Parquet),
// the LowCardinality wrapper is dropped.
func coldFileType(t string) string {
	if t == "UUID" {
		return "String"
	}
	if strings.HasPrefix(t, "LowCardinality(") && strings.HasSuffix(t, ")") {
		return t[len("LowCardinality(") : len(t)-1]
	}
	return t
}

// exportSelect is the column list written to the file.
func coldExportSelect(cols []coldCol) string {
	parts := make([]string, len(cols))
	for i, c := range cols {
		if c.Type == "UUID" {
			parts[i] = "toString(" + coldQuote(c.Name) + ") AS " + coldQuote(c.Name)
		} else {
			parts[i] = coldQuote(c.Name)
		}
	}
	return strings.Join(parts, ", ")
}

// coldStructure is the explicit schema given when reading Parquet (not left to inference: so that both sides are computed with the same types).
func coldStructure(cols []coldCol) string {
	parts := make([]string, len(cols))
	for i, c := range cols {
		parts[i] = coldQuote(c.Name) + " " + coldFileType(c.Type)
	}
	return strings.Join(parts, ", ")
}

// coldCanon is the column's text form used in the comparison (it gives the same result on both sides).
func coldCanon(c coldCol) string {
	q := coldQuote(c.Name)
	switch {
	case strings.HasPrefix(c.Type, "DateTime64"):
		return "toString(toUnixTimestamp64Milli(" + q + "))"
	case strings.HasPrefix(c.Type, "DateTime"):
		return "toString(toUnixTimestamp(" + q + "))"
	default:
		return "toString(" + q + ")"
	}
}

// coldHashCols are the columns that enter the row fingerprint. received_at does not: if the same event that Kafka redelivered is rewritten in a later block
// the table (ReplacingMergeTree) deletes the old one itself; verification finds the row by log_id and does not count it as a violation if the content is the same.
func coldHashCols(cols []coldCol) []coldCol {
	var out []coldCol
	for _, c := range cols {
		if c.Name != "received_at" {
			out = append(out, c)
		}
	}
	return out
}

func coldRowHash(cols []coldCol) string {
	hc := coldHashCols(cols)
	parts := make([]string, len(hc))
	for i, c := range hc {
		parts[i] = "ifNull(" + coldCanon(c) + ", '')"
	}
	return "sipHash64(" + strings.Join(parts, ", ") + ")"
}

// s3Func is the call of ClickHouse's s3() table function (the secret key appears as [HIDDEN] in the query log).
func (e *coldExporter) s3Func(key, structure string) string {
	return s3FuncFor(e.st, key, structure)
}

func s3FuncFor(st *coldtier.Store, key, structure string) string {
	c := st.Config()
	// The address ends on its own line (see coldUnionSource): so that a ":" in the key or the structure does not merge with the address's "{a,b}" pattern and get taken as a named parameter.
	f := fmt.Sprintf("s3('%s',\n'%s', '%s', 'Parquet'", st.URL(key), c.AccessKey, c.SecretKey)
	if c.UsesIAM() {
		// Cloud identity: no key is given; ClickHouse uses the server's role (use_environment_credentials, pipeline/clickhouse/s3-auth.instance-role.xml).
		f = fmt.Sprintf("s3('%s',\n'Parquet'", st.URL(key))
	}
	if structure != "" {
		f += ", '" + strings.ReplaceAll(structure, "'", "\\'") + "'"
	}
	return f + ")"
}

// blockCond is the block's row condition.
func coldBlockCond(kind string, block time.Time) (string, []any) {
	base := "received_at >= ? AND received_at < ?"
	args := []any{block, block.Add(coldtier.BlockDur)}
	if kind == coldtier.KindFinal {
		return base + " AND " + coldLiveCond, args
	}
	return base + " AND NOT (" + coldLiveCond + ")", args
}

// filesGlob selects all the day files of a block.
func coldFilesGlob(kind string, block time.Time, days []string) string {
	name := fmt.Sprintf("%s-%d.parquet", kind, block.UTC().UnixMilli())
	if len(days) == 1 {
		return coldtier.DataPrefix + "d=" + days[0] + "/" + name
	}
	ds := make([]string, len(days))
	for i, d := range days {
		ds[i] = "d=" + d
	}
	return coldtier.DataPrefix + "{" + strings.Join(ds, ",") + "}/" + name
}

// nextBlock returns the next block to transfer and the upper bound.
func (e *coldExporter) bounds(ctx context.Context, kind string) (next, limit time.Time, err error) {
	db := e.s.db()
	var last sql.NullTime
	if err := db.QueryRowContext(ctx, `SELECT max(block_start) FROM cold_blocks WHERE kind = $1`, kind).Scan(&last); err != nil {
		return next, limit, err
	}
	now := e.s.now()
	if kind == coldtier.KindFinal {
		limit = e.s.finalizeCutoff(e.cfg)
	} else {
		limit = coldtier.BlockStart(now.Add(-coldtier.ExportLag))
	}
	if last.Valid {
		return last.Time.UTC().Add(coldtier.BlockDur), limit, nil
	}
	// First transfer: it starts from the oldest row in the table (old data is locked too).
	var mn time.Time
	var n uint64
	cond := "NOT (" + coldLiveCond + ")"
	if kind == coldtier.KindFinal {
		cond = coldLiveCond
	}
	if err := e.s.a.GM.Repo.Conn.QueryRow(ctx, `SELECT min(received_at), count() FROM `+coldActivityTbl+` WHERE `+cond).Scan(&mn, &n); err != nil {
		return next, limit, err
	}
	if n == 0 {
		return limit, limit, nil
	}
	return coldtier.BlockStart(mn), limit, nil
}

// exportPending transfers at most max next blocks; returns the number of (non-empty) blocks transferred.
func (e *coldExporter) exportPending(ctx context.Context, kind string, max int) (int, error) {
	next, limit, err := e.bounds(ctx, kind)
	if err != nil {
		return 0, err
	}
	// An ongoing write (a restore's single INSERT, parts coming from another node that are not yet visible here) stamps its rows with the received_at of the moment it started and the parts
	// may become visible after the block closed: a block that reaches that moment is not transferred, it is transferred in full when the write ends (2.0.138).
	held := false
	if floor, ok, hold := e.s.coldPendingFloor(ctx); ok {
		if fb := coldtier.BlockStart(floor); fb.Before(limit) {
			e.s.noteFloorHold(ctx, kind, fb, hold)
			limit, held = fb, true
		}
	}
	if !held && kind == coldtier.KindBlock {
		e.s.clearFloorHold(ctx)
	}
	done := 0
	// Time budget: in backfill the blocks can be heavy (hundreds of thousands of rows); the round is kept short so that verification also gets its turn every minute.
	deadline := time.Now().Add(coldExportBudget)
	for i := 0; i < max && next.Before(limit) && time.Now().Before(deadline); i++ {
		if err := ctx.Err(); err != nil {
			return done, err
		}
		if err := e.alive(ctx); err != nil {
			return done, err
		}
		// Skip empty ranges in a single query: empty blocks up to the next row's block are only recorded.
		cond := "NOT (" + coldLiveCond + ")"
		if kind == coldtier.KindFinal {
			cond = coldLiveCond
		}
		var firstNext time.Time
		var n uint64
		if err := e.s.a.GM.Repo.Conn.QueryRow(ctx, `SELECT min(received_at), count() FROM `+coldActivityTbl+` WHERE received_at >= ? AND received_at < ? AND `+cond, next, limit).Scan(&firstNext, &n); err != nil {
			return done, err
		}
		if n == 0 {
			if err := e.recordEmpty(ctx, kind, next, limit); err != nil {
				return done, err
			}
			return done, nil
		}
		if fb := coldtier.BlockStart(firstNext); fb.After(next) {
			if err := e.recordEmpty(ctx, kind, next, fb); err != nil {
				return done, err
			}
			next = fb
		}
		rows, err := e.exportBlock(ctx, kind, next)
		if err != nil {
			return done, fmt.Errorf("%s bloğu %s aktarılamadı: %w", kind, next.Format(time.RFC3339), err)
		}
		if rows > 0 {
			done++
		}
		next = next.Add(coldtier.BlockDur)
	}
	return done, nil
}

// recordEmpty records the empty blocks in the range [from, to) (no file is written; verification checks that no row was added to that block later).
func (e *coldExporter) recordEmpty(ctx context.Context, kind string, from, to time.Time) error {
	if !from.Before(to) {
		return nil
	}
	_, err := e.s.db().ExecContext(ctx, `INSERT INTO cold_blocks (block_start, kind, rows, exported_at, exported_by, status)
		SELECT g, $3, 0, NOW(), $4, 'pending' FROM generate_series($1::timestamptz, $2::timestamptz - interval '10 minutes', interval '10 minutes') g
		ON CONFLICT (block_start, kind) DO NOTHING`, from, to, kind, e.node)
	return err
}

// exportBlock writes a block: the rows as Parquet files split by event day, then the files are read back and the digest is taken and
// the locked manifest is written; last of all the record is made in PostgreSQL (if cut short the block is rewritten: overwriting in a locked bucket creates a new
// version, the old version is not lost). Rows visible while writing may enter the file: it is an error if the file's row count is LESS than the count, acceptable if more
// (the record says what is in the file); a row not in the file is seen later in verification and completed as a late row (coldtier_late.go).
func (e *coldExporter) exportBlock(ctx context.Context, kind string, block time.Time) (uint64, error) {
	cond, args := coldBlockCond(kind, block)
	conn := e.s.a.GM.Repo.Conn
	var n uint64
	var days []string
	cq := `SELECT count(), arraySort(groupUniqArray(toString(toYYYYMMDD(sql_timestamp, 'UTC')))) FROM ` + coldActivityTbl + ` WHERE ` + cond
	if err := conn.QueryRow(ctx, cq, args...).Scan(&n, &days); err != nil {
		return 0, err
	}
	colsJSON, _ := json.Marshal(e.cols)
	if n == 0 {
		_, err := e.s.db().ExecContext(ctx, `INSERT INTO cold_blocks (block_start, kind, rows, columns, exported_at, exported_by, status) VALUES ($1, $2, 0, $3::jsonb, NOW(), $4, 'pending')
			ON CONFLICT (block_start, kind) DO NOTHING`, block, kind, string(colsJSON), e.node)
		return 0, err
	}
	ins := fmt.Sprintf("INSERT INTO FUNCTION %s PARTITION BY toString(toYYYYMMDD(sql_timestamp, 'UTC')) SELECT %s FROM %s WHERE %s SETTINGS s3_truncate_on_insert = 1, output_format_parquet_compression_method = 'zstd', output_format_parquet_row_group_size = 100000",
		e.s3Func(coldtier.DataKeyPattern(block, kind), ""), coldExportSelect(e.cols), coldActivityTbl, cond)
	// Objects are overwritten (s3_truncate_on_insert): retrying with less memory at the memory limit is safe.
	if err := conn.Exec(chmem.Idempotent(ctx), ins, args...); err != nil {
		return 0, err
	}
	digest, fileRows, err := e.fileDigest(ctx, kind, block, days)
	if err != nil {
		return 0, fmt.Errorf("yazılan dosya okunamadı: %w", err)
	}
	if fileRows < n {
		return 0, fmt.Errorf("the written file has %d rows, expected at least %d", fileRows, n)
	}
	n = fileRows
	colNames := make([]string, len(e.cols))
	for i, c := range e.cols {
		colNames[i] = c.Name + ":" + c.Type
	}
	m := coldtier.Manifest{Version: 1, Kind: kind, BlockStart: block.UTC(), BlockEnd: block.Add(coldtier.BlockDur).UTC(), Rows: n, Days: days, Columns: colNames,
		Digest: digest, ExportedAt: e.s.now().UTC(), Node: e.node, Product: runningVersion()}
	mk := coldtier.ManifestKey(block, kind)
	if err := e.st.PutJSON(ctx, mk, m); err != nil {
		return 0, fmt.Errorf("manifest yazılamadı: %w", err)
	}
	_, err = e.s.db().ExecContext(ctx, `INSERT INTO cold_blocks (block_start, kind, rows, days, digest, columns, manifest_key, exported_at, exported_by, status)
		VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7, NOW(), $8, 'pending')
		ON CONFLICT (block_start, kind) DO UPDATE SET rows = EXCLUDED.rows, days = EXCLUDED.days, digest = EXCLUDED.digest, columns = EXCLUDED.columns,
			manifest_key = EXCLUDED.manifest_key, exported_at = EXCLUDED.exported_at, exported_by = EXCLUDED.exported_by, status = 'pending', verified_at = NULL, violation = NULL`,
		block, kind, int64(n), pq.Array(days), digest, string(colsJSON), mk, e.node)
	return n, err
}

// fileDigest reads the row count and digest from the block's written files.
func (e *coldExporter) fileDigest(ctx context.Context, kind string, block time.Time, days []string) (string, uint64, error) {
	q := fmt.Sprintf("SELECT count(), sum(h), groupBitXor(h) FROM (SELECT %s AS h FROM %s)", coldRowHash(e.cols), e.s3Func(coldFilesGlob(kind, block, days), coldStructure(e.cols)))
	var n, sum, x uint64
	if err := e.s.a.GM.Repo.Conn.QueryRow(ctx, q).Scan(&n, &sum, &x); err != nil {
		return "", 0, err
	}
	return fmt.Sprintf("%d:%016x:%016x", n, sum, x), n, nil
}

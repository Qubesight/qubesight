// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"
	"github.com/qubesight/control-plane/internal/coldtier"
)

// Catalog completion on return from disaster: the PostgreSQL backup is taken at night, while blocks are written to the locked store every 10 minutes. The records of blocks and daily files
// written after the backup are not in the restored database; the files are in the store but reports and the restore into ClickHouse read only files that have a record in PostgreSQL. Since a locked manifest is written to the store for every block and daily file, the record
// is rebuilt from the manifests. New records are in 'pending' state: verification compares them with ClickHouse again.

// CatalogReport is the result of the catalog completion.
type CatalogReport struct {
	Manifests   int     `json:"manifests"`
	Blocks      int     `json:"blocks_added"`
	BlockRows   uint64  `json:"block_rows_added"`
	Purged      int     `json:"blocks_already_purged"`
	Days        int     `json:"daily_files_added"`
	DayRows     uint64  `json:"daily_rows_added"`
	Unreadable  int     `json:"unreadable_manifests"`
	LateRecords int     `json:"late_records_added"` // late row persistent records (from the objects in the locked store)
	LastBlock   string  `json:"last_block,omitempty"`
	Seconds     float64 `json:"seconds"`
}

const coldManifestPrefix = "manifests/v1/"

// CatalogCatchUp adds to the catalog the blocks and daily files in the locked store that have no record in PostgreSQL, from the manifests.
func (s *ColdTierService) CatalogCatchUp(ctx context.Context) (CatalogReport, error) {
	started := time.Now()
	var rep CatalogReport
	cfg, _, err := s.Config(ctx)
	if err != nil {
		return rep, err
	}
	if !cfg.Enabled() {
		return rep, fmt.Errorf("kilitli depo (soğuk katman) ayarı yok")
	}
	db := s.db()
	if db == nil {
		return rep, errNoDB
	}
	st, err := coldtier.Open(cfg)
	if err != nil {
		return rep, err
	}
	keys, err := st.List(ctx, coldManifestPrefix, 0)
	if err != nil {
		return rep, fmt.Errorf("kilitli depo listelenemedi: %w", err)
	}
	haveBlocks, haveDays, err := coldCatalogKeys(ctx, db)
	if err != nil {
		return rep, err
	}
	var dailyKeys []string
	for _, key := range keys {
		if !strings.HasSuffix(key, ".json") {
			continue
		}
		rep.Manifests++
		if strings.HasPrefix(key, coldManifestPrefix+"daily/") {
			dailyKeys = append(dailyKeys, key)
			continue
		}
		kind, block, ok := parseBlockManifestKey(key)
		if !ok || haveBlocks[blockID(block, kind)] {
			continue
		}
		var m coldtier.Manifest
		if found, err := st.GetJSON(ctx, key, &m); err != nil || !found || m.Kind != kind || !m.BlockStart.Equal(block) {
			rep.Unreadable++
			log.Printf("[coldtier] catalog: could not read the manifest or it is inconsistent (%s): %v", key, err)
			continue
		}
		// The block's files may have been merged into the daily file and deleted: the record is still added (the day it was merged into is marked below).
		var purgedAt any
		if m.Rows > 0 && len(m.Days) > 0 {
			if ok, err := st.Exists(ctx, coldtier.DataKey(m.Days[0], block, kind)); err == nil && !ok {
				purgedAt, rep.Purged = s.now().UTC(), rep.Purged+1
			}
		}
		cols, _ := json.Marshal(manifestColumns(m.Columns))
		if _, err := db.ExecContext(ctx, `INSERT INTO cold_blocks (block_start, kind, rows, days, digest, columns, manifest_key, exported_at, exported_by, status, purged_at)
			VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7, $8, $9, 'pending', $10) ON CONFLICT (block_start, kind) DO NOTHING`,
			block, kind, int64(m.Rows), pq.Array(m.Days), m.Digest, string(cols), key, m.ExportedAt, m.Node, purgedAt); err != nil {
			return rep, err
		}
		haveBlocks[blockID(block, kind)] = true
		rep.Blocks++
		rep.BlockRows += m.Rows
		if b := block.UTC().Format(time.RFC3339); b > rep.LastBlock {
			rep.LastBlock = b
		}
	}
	for _, key := range dailyKeys {
		day, batch, ok := parseDailyManifestKey(key)
		if !ok || haveDays[day+"/"+strconv.Itoa(batch)] {
			continue
		}
		var m coldtier.DailyManifest
		if found, err := st.GetJSON(ctx, key, &m); err != nil || !found || m.Day != day || m.Batch != batch {
			rep.Unreadable++
			log.Printf("[coldtier] catalog: could not read the daily manifest or it is inconsistent (%s): %v", key, err)
			continue
		}
		if err := s.addDailyRecord(ctx, db, m); err != nil {
			return rep, err
		}
		haveDays[day+"/"+strconv.Itoa(batch)] = true
		rep.Days++
		rep.DayRows += m.Rows
	}
	// The persistent records of late rows are separate objects in the locked store: those with no record in PostgreSQL are written back (the record is not lost on return from disaster).
	n, err := s.catchUpLateRecords(ctx, db, st)
	if err != nil {
		return rep, err
	}
	rep.LateRecords = n
	rep.Seconds = time.Since(started).Seconds()
	return rep, nil
}

// catchUpLateRecords adds the late row record objects in the locked store that are not in PostgreSQL (and the exception records); returns the number added. Records are added with the OBJECT's own
// id and the sequence is pulled to the largest id: after a return from disaster a new completion cannot reuse the key of an existing record object.
func (s *ColdTierService) catchUpLateRecords(ctx context.Context, db *sql.DB, st *coldtier.Store) (int, error) {
	keys, err := st.List(ctx, lateRecordPrefix, 0)
	if err != nil {
		return 0, fmt.Errorf("kilitli depo listelenemedi: %w", err)
	}
	have := map[string]bool{}
	rows, err := db.QueryContext(ctx, `SELECT object_key FROM cold_late_completions WHERE object_key <> ''`)
	if err != nil {
		return 0, err
	}
	for rows.Next() {
		var k string
		if rows.Scan(&k) == nil {
			have[k] = true
		}
	}
	rows.Close()
	added := 0
	for _, key := range keys {
		if !strings.HasSuffix(key, ".json") || have[key] {
			continue
		}
		var o lateRecordObject
		if found, err := st.GetJSON(ctx, key, &o); err != nil || !found {
			log.Printf("[coldtier] catalog: could not read the late row record (%s): %v", key, err)
			continue
		}
		// With the object's own id; if that id is held by another record, with a new id (the object key does not change).
		res, err := db.ExecContext(ctx, `INSERT INTO cold_late_completions (id, block_start, kind, days, mode, rows, locked_at, locked_by, late_blocks, note, object_key)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9::jsonb, $10, $11) ON CONFLICT (id) DO NOTHING`, o.ID, o.BlockStart, o.Kind, pq.Array(o.Days), o.Mode, int64(o.Rows), o.LockedAt, o.LockedBy, string(o.LateBlocks), o.Note, key)
		if err != nil {
			return added, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			if _, err := db.ExecContext(ctx, `INSERT INTO cold_late_completions (block_start, kind, days, mode, rows, locked_at, locked_by, late_blocks, note, object_key)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb, $9, $10)`, o.BlockStart, o.Kind, pq.Array(o.Days), o.Mode, int64(o.Rows), o.LockedAt, o.LockedBy, string(o.LateBlocks), o.Note, key); err != nil {
				return added, err
			}
		}
		added++
	}
	if added > 0 {
		_, _ = db.ExecContext(ctx, `SELECT setval(pg_get_serial_sequence('cold_late_completions', 'id'), (SELECT max(id) FROM cold_late_completions))`)
	}
	xkeys, err := st.List(ctx, quarantinePrefix, 0)
	if err != nil {
		return added, fmt.Errorf("kilitli depo listelenemedi: %w", err)
	}
	nx, err := s.catchUpQuarantines(ctx, db, st, xkeys)
	return added + nx, err
}

// addDailyRecord writes the daily file's record, the merge mark of the source blocks and the day check (pending) in a single transaction.
func (s *ColdTierService) addDailyRecord(ctx context.Context, db *sql.DB, m coldtier.DailyManifest) error {
	cols, _ := json.Marshal(manifestColumns(m.Columns))
	srcs, _ := json.Marshal(m.Sources)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	if _, err := tx.ExecContext(ctx, `INSERT INTO cold_days (day, batch, data_key, rows, digest, columns, sources, manifest_key, created_at, created_by)
		VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7::jsonb, $8, $9, $10) ON CONFLICT DO NOTHING`,
		m.Day, m.Batch, coldtier.DailyKey(m.Day, m.Batch), int64(m.Rows), m.Digest, string(cols), string(srcs), coldtier.DailyManifestKey(m.Day, m.Batch), m.CreatedAt, m.Node); err != nil {
		return err
	}
	for _, src := range m.Sources {
		if _, err := tx.ExecContext(ctx, `UPDATE cold_blocks SET merged_days = array_append(merged_days, $3::text)
			WHERE block_start = $1 AND kind = $2 AND NOT ($3::text = ANY(merged_days))`, src.Block, src.Kind, m.Day); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO cold_day_checks (day, status) VALUES ($1, 'pending') ON CONFLICT (day) DO NOTHING`, m.Day); err != nil {
		return err
	}
	return tx.Commit()
}

func blockID(block time.Time, kind string) string {
	return kind + "/" + strconv.FormatInt(block.UTC().UnixMilli(), 10)
}

// coldCatalogKeys returns the blocks and daily files that have a record in PostgreSQL.
func coldCatalogKeys(ctx context.Context, db *sql.DB) (map[string]bool, map[string]bool, error) {
	blocks, days := map[string]bool{}, map[string]bool{}
	rows, err := db.QueryContext(ctx, `SELECT block_start, kind FROM cold_blocks`)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var b time.Time
		var k string
		if err := rows.Scan(&b, &k); err != nil {
			rows.Close()
			return nil, nil, err
		}
		blocks[blockID(b, k)] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	drows, err := db.QueryContext(ctx, `SELECT day, batch FROM cold_days`)
	if err != nil {
		return nil, nil, err
	}
	defer drows.Close()
	for drows.Next() {
		var d string
		var b int
		if err := drows.Scan(&d, &b); err != nil {
			return nil, nil, err
		}
		days[strings.TrimSpace(d)+"/"+strconv.Itoa(b)] = true
	}
	return blocks, days, drows.Err()
}

// parseBlockManifestKey: manifests/v1/YYYY/MM/DD/<kind>-<ms>.json
func parseBlockManifestKey(key string) (kind string, block time.Time, ok bool) {
	name := key[strings.LastIndex(key, "/")+1:]
	name = strings.TrimSuffix(name, ".json")
	k, ms, found := strings.Cut(name, "-")
	if !found || !coldtier.IsBlockKind(k) {
		return "", time.Time{}, false
	}
	n, err := strconv.ParseInt(ms, 10, 64)
	if err != nil || n <= 0 {
		return "", time.Time{}, false
	}
	return k, time.UnixMilli(n).UTC(), true
}

// parseDailyManifestKey: manifests/v1/daily/YYYY/MM/DD/day-<batch>.json
func parseDailyManifestKey(key string) (day string, batch int, ok bool) {
	rest := strings.TrimPrefix(key, coldManifestPrefix+"daily/")
	parts := strings.Split(rest, "/")
	if len(parts) != 4 || len(parts[0]) != 4 || len(parts[1]) != 2 || len(parts[2]) != 2 {
		return "", 0, false
	}
	b, found := strings.CutPrefix(strings.TrimSuffix(parts[3], ".json"), "day-")
	if !found {
		return "", 0, false
	}
	n, err := strconv.Atoi(b)
	if err != nil || n < 1 {
		return "", 0, false
	}
	day = parts[0] + parts[1] + parts[2]
	if _, err := time.Parse("20060102", day); err != nil {
		return "", 0, false
	}
	return day, n, true
}

// manifestColumns converts the "name:type" list in the manifest to the column format in the catalog.
func manifestColumns(in []string) []coldCol {
	out := make([]coldCol, 0, len(in))
	for _, c := range in {
		name, typ, _ := strings.Cut(c, ":")
		out = append(out, coldCol{Name: name, Type: typ})
	}
	return out
}

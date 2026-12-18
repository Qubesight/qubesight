// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Object metadata changes independently of activity rows. A Guardium daily
// archive may contain the SQL instance without repeating its GDM_OBJECT row.
// The lookup stores one set of names per device/construct, so archived activity
// never has to be reinserted solely to display a newly discovered object.
const guardiumObjectLookupDDL = `CREATE TABLE IF NOT EXISTS guardium_object_lookup (
	device String,
	construct_id String,
	object_names Array(String),
	object_types Array(String),
	table_names Array(String),
	updated_at DateTime64(3) DEFAULT now64(3)
) ENGINE = ReplacingMergeTree(updated_at) ORDER BY (device, construct_id)`

const guardiumObjectJoinDDL = `CREATE TABLE IF NOT EXISTS guardium_object_join (
	device String,
	construct_id String,
	object_names Array(String),
	object_types Array(String),
	table_names Array(String)
) ENGINE = Join(ANY, LEFT, device, construct_id) SETTINGS join_any_take_last_row = 1`

// The in-memory Join lookup can lack a key for statements Guardium did not parse.
// Preserve the archived value in that case, including objects from live logs.
const legacyEffectiveObjectsExpr = `if(startsWith(source, 'restore:') AND notEmpty(construct_id) AND
	notEmpty(joinGet('guardium_object_join', 'object_names', substring(source, 9), construct_id)),
	arrayStringConcat(joinGet('guardium_object_join', 'object_names', substring(source, 9), construct_id), ', '), objects)`

var guardiumEffectiveObjectsExpr = legacyEffectiveObjectsExpr

const legacyEffectiveTablesExpr = `if(startsWith(source, 'restore:') AND notEmpty(construct_id) AND
	notEmpty(joinGet('guardium_object_join', 'object_names', substring(source, 9), construct_id)),
	joinGet('guardium_object_join', 'table_names', substring(source, 9), construct_id), affected_tables)`

var guardiumEffectiveTablesExpr = legacyEffectiveTablesExpr

const legacyEffectiveObjectTypesExpr = `if(startsWith(source, 'restore:') AND notEmpty(construct_id) AND
	notEmpty(joinGet('guardium_object_join', 'object_names', substring(source, 9), construct_id)),
	arrayStringConcat(joinGet('guardium_object_join', 'object_types', substring(source, 9), construct_id), ', '), object_type)`

var guardiumEffectiveObjectTypesExpr = legacyEffectiveObjectTypesExpr

func (gm *GuardiumManager) ensureGuardiumObjectLookup(ctx context.Context) error {
	gm.objectLookupMu.Lock()
	if gm.objectLookupReady {
		// When ready, the refresh is done WITHOUT holding the lock: concurrent report requests do not queue while the incremental refresh runs (guardium_join_refresh.go).
		gm.objectLookupMu.Unlock()
		gm.maybeRefreshObjectJoin(ctx)
		return nil
	}
	defer gm.objectLookupMu.Unlock()
	if err := gm.Repo.Conn.Exec(ctx, guardiumObjectLookupDDL); err != nil {
		return fmt.Errorf("Guardium nesne eşleme tablosu: %w", err)
	}
	var rows uint64
	if err := gm.Repo.Conn.QueryRow(ctx, "SELECT count() FROM guardium_object_lookup").Scan(&rows); err != nil {
		return err
	}
	if rows == 0 {
		var rawExists uint64
		if err := gm.Repo.Conn.QueryRow(ctx, `SELECT count() FROM system.tables
			WHERE database = currentDatabase() AND name = 'guardium_archive_gdm_object'`).Scan(&rawExists); err != nil {
			return err
		}
		if rawExists > 0 {
			if err := gm.Repo.Conn.Exec(ctx, `INSERT INTO guardium_object_lookup
				(device, construct_id, object_names, object_types, table_names, updated_at)
				SELECT f.device, ifNull(o.CONSTRUCT_ID, ''),
					arraySort(groupUniqArray(ifNull(o.OBJECT_NAME, ''))),
					arraySort(groupUniqArray(ifNull(o.OBJECT_TYPE, ''))),
					arraySort(groupUniqArrayIf(ifNull(o.OBJECT_NAME, ''), upper(ifNull(o.OBJECT_TYPE, '')) IN ('TABLE', 'VIEW'))),
					now64(3)
				FROM guardium_archive_gdm_object AS o
				INNER JOIN (SELECT env_id, file_name, device FROM guardium_restore_files FINAL) AS f
					ON f.env_id = o._archive_env_id AND f.file_name = o._archive_file_name
				WHERE notEmpty(ifNull(o.CONSTRUCT_ID, '')) AND notEmpty(ifNull(o.OBJECT_NAME, ''))
				GROUP BY f.device, ifNull(o.CONSTRUCT_ID, '')`); err != nil {
				return fmt.Errorf("Guardium geçmiş nesne eşlemesi: %w", err)
			}
		}
	}
	if err := gm.Repo.Conn.Exec(ctx, guardiumObjectJoinDDL); err != nil {
		return fmt.Errorf("Guardium nesne eşleme önbelleği: %w", err)
	}
	var cachedRows uint64
	if err := gm.Repo.Conn.QueryRow(ctx, "SELECT count() FROM guardium_object_join").Scan(&cachedRows); err != nil {
		return err
	}
	if cachedRows == 0 {
		if err := gm.Repo.Conn.Exec(ctx, `INSERT INTO guardium_object_join
			SELECT device, construct_id, object_names, object_types, table_names
			FROM guardium_object_lookup FINAL`); err != nil {
			return fmt.Errorf("Guardium nesne eşleme önbelleği yüklenemedi: %w", err)
		}
	}
	gm.objectLookupReady = true
	objectLookupTableReady.Store(true) // report search can filter object names through the mapping table (report_search.go)
	gm.objectJoinRefreshedAt = time.Now()
	return nil
}

type guardiumObjectSet struct {
	names  map[string]struct{}
	types  map[string]struct{}
	tables map[string]struct{}
}

type guardiumObjectValues struct {
	names, types, tables []string
}

func newGuardiumObjectSet() *guardiumObjectSet {
	return &guardiumObjectSet{names: map[string]struct{}{}, types: map[string]struct{}{}, tables: map[string]struct{}{}}
}

func sortedObjectSet(values map[string]struct{}) []string {
	out := make([]string, 0, len(values))
	for value := range values {
		if value != "" {
			out = append(out, value)
		}
	}
	sort.Strings(out)
	return out
}

// Called once per imported file. Daily snapshots with no new object rows do
// no work; repeated imports with the same metadata do not add lookup rows.
func (gm *GuardiumManager) foldGuardiumObjects(ctx context.Context, mysql *sql.DB, device string) error {
	if err := gm.ensureGuardiumObjectLookup(ctx); err != nil {
		return err
	}
	rows, err := mysql.QueryContext(ctx, `SELECT CONSTRUCT_ID, OBJECT_NAME, OBJECT_TYPE
		FROM AGG_TMP.GDM_OBJECT WHERE CONSTRUCT_ID <> '' AND OBJECT_NAME <> ''`)
	if err != nil {
		return err
	}
	changes := make(map[string]*guardiumObjectSet)
	for rows.Next() {
		var cid, name string
		var kind sql.NullString
		if err := rows.Scan(&cid, &name, &kind); err != nil {
			rows.Close()
			return err
		}
		entry := changes[cid]
		if entry == nil {
			entry = newGuardiumObjectSet()
			changes[cid] = entry
		}
		entry.names[name] = struct{}{}
		if kind.Valid && kind.String != "" {
			entry.types[kind.String] = struct{}{}
			if strings.EqualFold(kind.String, "TABLE") || strings.EqualFold(kind.String, "VIEW") {
				entry.tables[name] = struct{}{}
			}
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	if len(changes) == 0 {
		return nil
	}
	ids := make([]string, 0, len(changes))
	for cid := range changes {
		ids = append(ids, cid)
	}
	previous := make(map[string]guardiumObjectValues, len(changes))
	for start := 0; start < len(ids); start += 500 {
		end := start + 500
		if end > len(ids) {
			end = len(ids)
		}
		oldRows, err := gm.Repo.Conn.Query(ctx, `SELECT construct_id, object_names, object_types, table_names
			FROM guardium_object_lookup FINAL WHERE device = ? AND construct_id IN (?)`, device, ids[start:end])
		if err != nil {
			return err
		}
		for oldRows.Next() {
			var cid string
			var names, types, tables []string
			if err := oldRows.Scan(&cid, &names, &types, &tables); err != nil {
				oldRows.Close()
				return err
			}
			entry := changes[cid]
			if entry == nil {
				continue
			}
			previous[cid] = guardiumObjectValues{names: names, types: types, tables: tables}
			for _, v := range names {
				entry.names[v] = struct{}{}
			}
			for _, v := range types {
				entry.types[v] = struct{}{}
			}
			for _, v := range tables {
				entry.tables[v] = struct{}{}
			}
		}
		if err := oldRows.Err(); err != nil {
			oldRows.Close()
			return err
		}
		oldRows.Close()
	}
	var changedIDs []string
	for cid, entry := range changes {
		old, existed := previous[cid]
		if existed && equalSortedStrings(old.names, sortedObjectSet(entry.names)) &&
			equalSortedStrings(old.types, sortedObjectSet(entry.types)) &&
			equalSortedStrings(old.tables, sortedObjectSet(entry.tables)) {
			continue
		}
		changedIDs = append(changedIDs, cid)
	}
	if len(changedIDs) == 0 {
		return nil
	}
	batch, err := gm.Repo.Conn.PrepareBatch(ctx, `INSERT INTO guardium_object_lookup
		(device, construct_id, object_names, object_types, table_names, updated_at)`)
	if err != nil {
		return err
	}
	for _, cid := range changedIDs {
		entry := changes[cid]
		if err := batch.Append(device, cid, sortedObjectSet(entry.names), sortedObjectSet(entry.types), sortedObjectSet(entry.tables), time.Now()); err != nil {
			batch.Abort()
			return err
		}
	}
	if err := batch.Send(); err != nil {
		return err
	}
	return gm.Repo.Conn.Exec(ctx, `INSERT INTO guardium_object_join
		SELECT device, construct_id, object_names, object_types, table_names
		FROM guardium_object_lookup FINAL WHERE device = ? AND construct_id IN (?)`, device, changedIDs)
}

func equalSortedStrings(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

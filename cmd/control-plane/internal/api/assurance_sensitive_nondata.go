// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"log"
	"strconv"
	"sync"
	"time"
)

// nonDataObjectTypes: object kinds that appear as objects in the log but hold no data. A directory name (pgaudit DDL row: "...,CREATE INDEX,INDEX,public.customers_pkey,...")
// and a server parameter name ("parameter "pgaudit.role" changed", verb SET) do not enter the sensitive data catalogue; only those that hold data, such as tables/views, enter
// (N3/N4, 2.0.111 RDS/Aurora test). An index name is in the same namespace as tables in PostgreSQL: the same name cannot be both an index and a table.
var nonDataObjectTypes = []string{"INDEX", "PARAMETER"}

// nonDataWindowDays: the window nonDataObjectsSQL looks at in the raw table. The inventory itself (dash_object_access) is a summary table that has no window;
// since the raw table can hold billions of rows the full history is not scanned: the last 30 days (the same as the "last 30 days" in the Overview) is read
// with sql_timestamp (partition + primary key). Old index/parameter names outside the window are not eliminated in this round; they are eliminated when their activity is seen again.
const nonDataWindowDays = 30

// nonDataObjectsSQL: the (database, canonical name) pairs seen in the logs ONLY as objects that hold no data (index/parameter kind or SET verb).
// The key is the same as the inventory key in sensAccessFrom (the canonical name). Full scan: the last nonDataWindowDays days.
func nonDataObjectsSQL() string {
	return nonDataObjectsSQLFrom("now() - INTERVAL " + strconv.Itoa(nonDataWindowDays) + " DAY")
}

// nonDataObjectsSinceSQL: the same query, only the rows after since (incremental round: cheap since sql_timestamp is the partition/key).
func nonDataObjectsSinceSQL(since time.Time) string {
	return nonDataObjectsSQLFrom("toDateTime(" + strconv.FormatInt(since.Unix(), 10) + ")")
}

func nonDataObjectsSQLFrom(from string) string {
	return `SELECT db_name, ` + canonObjSQL("engine", "obj") + ` AS o FROM (
			SELECT db_name, ` + engineExpr + ` AS engine, arrayJoin(` + objectsListExpr + `) AS obj,
			       (upper(object_type) IN (` + chStrList(nonDataObjectTypes) + `) OR upper(verb) = 'SET') AS nd
			FROM global_db_activity_logs
			WHERE sql_timestamp >= ` + from + `
			  AND request_type IN ('DB_SQL','DB_ACCESS') AND objects != '')
		GROUP BY db_name, o HAVING min(nd) = 1`
}

// Cache: the 30-day raw scan (full scan) is done rarely; in every Reclassify round a cheap incremental query that looks only at the rows arrived since the last round
// runs and adds its result to the set. So a new index/parameter name is eliminated within one round (2.0.112 F1: a 6-hour cache eliminated new names late).
const (
	// nonDataCacheTTL: the refresh period of the full scan (incremental rounds only add; names that age/are added wrongly are fixed in the full scan).
	nonDataCacheTTL = 6 * time.Hour
	// nonDataEmptyTTL: if the full scan returned empty (new installation, no data yet) it is fully scanned again shortly; an empty set is not pinned for 6 hours.
	nonDataEmptyTTL = 30 * time.Minute
	// nonDataOverlap: the incremental window extends this far back from the last scan (for rows that arrive/are written late).
	nonDataOverlap = time.Hour
)

// nonDataCache: a timed, mutex-protected set cache. A failed read is not written to the cache (if there is an old set it returns, it is retried in the next round).
type nonDataCache struct {
	mu        sync.Mutex
	set       map[string]bool
	fullAt    time.Time // last successful full scan
	scannedAt time.Time // start of the last successful scan (full or incremental)
	now       func() time.Time
	load      func(ctx context.Context) (map[string]bool, error)
	// loadSince: the objects that hold no data in rows after since. If nil no incremental round is done.
	loadSince func(ctx context.Context, since time.Time) (map[string]bool, error)
}

func (c *nonDataCache) get(ctx context.Context) map[string]bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now
	if c.now != nil {
		now = c.now
	}
	t := now()
	ttl := nonDataCacheTTL
	if len(c.set) == 0 {
		ttl = nonDataEmptyTTL
	}
	if c.set != nil && t.Sub(c.fullAt) < ttl {
		if c.loadSince == nil {
			return c.set
		}
		inc, err := c.loadSince(ctx, c.scannedAt.Add(-nonDataOverlap))
		if err != nil {
			log.Printf("[sensitive] could not read the objects that hold no data (incremental): %v", err)
			return c.set
		}
		if len(inc) > 0 {
			// New slice: let us not modify the map of the caller that holds the previous round's result.
			merged := make(map[string]bool, len(c.set)+len(inc))
			for k := range c.set {
				merged[k] = true
			}
			for k := range inc {
				merged[k] = true
			}
			c.set = merged
		}
		c.scannedAt = t
		return c.set
	}
	set, err := c.load(ctx)
	if err != nil {
		log.Printf("[sensitive] could not read the objects that hold no data: %v", err)
		if c.set != nil {
			return c.set
		}
		return map[string]bool{}
	}
	c.set, c.fullAt, c.scannedAt = set, t, t
	return set
}

// nonDataObjects returns the object keys that should not be taken into the catalogue (db + "\x00" + obj). If it cannot be read an empty (or old) set returns (classification does not stop).
func (s *SensitiveService) nonDataObjects(ctx context.Context) map[string]bool {
	s.ndMu.Lock()
	if s.nd == nil {
		s.nd = &nonDataCache{load: s.loadNonDataObjects, loadSince: s.loadNonDataObjectsSince}
	}
	c := s.nd
	s.ndMu.Unlock()
	return c.get(ctx)
}

func (s *SensitiveService) loadNonDataObjects(ctx context.Context) (map[string]bool, error) {
	return s.queryNonData(ctx, nonDataObjectsSQL())
}

func (s *SensitiveService) loadNonDataObjectsSince(ctx context.Context, since time.Time) (map[string]bool, error) {
	return s.queryNonData(ctx, nonDataObjectsSinceSQL(since))
}

func (s *SensitiveService) queryNonData(ctx context.Context, q string) (map[string]bool, error) {
	out := map[string]bool{}
	rows, err := s.gm.Repo.Conn.Query(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var d, o string
		if err := rows.Scan(&d, &o); err != nil {
			return nil, err
		}
		out[d+"\x00"+o] = true
	}
	return out, rows.Err()
}

// dropNonData removes the objects that hold no data from the inventory (returns a new slice).
func dropNonData(inv []inventoryItem, deny map[string]bool) []inventoryItem {
	if len(deny) == 0 {
		return inv
	}
	out := inv[:0:0]
	for _, it := range inv {
		if deny[it.db+"\x00"+it.obj] {
			continue
		}
		out = append(out, it)
	}
	return out
}

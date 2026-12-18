// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/auditheartbeat"
)

// "Audit record stopped" signal (2.0.115): every record of audit sources on its own server (written events AND server records that are not written:
// Percona 8.0 "Ping", startup/shutdown, implicit rows) updates that server's "last audit record" time and its own rhythm (the largest gap).
// The decision is in the control-plane (api/audit_heartbeat.go, the source-silence rule). Record format internal/auditheartbeat; storage PostgreSQL system_settings
// ("audit_heartbeat/<server>"), no migration. One observation per batch: many records in the same batch are a single point in time.

// hbMarker is the parser's mark "this dropped record is the server's heartbeat" (in RuleDescription; the event is never written).
const hbMarker = "qs_heartbeat"

// mysqlHeartbeatDrop is the built-in drop ID of Percona/MySQL "Ping" records.
const mysqlHeartbeatDrop = "mysql_heartbeat"

// hbDropID: the counter ID of the dropped record (the heartbeat is counted with a special ID).
func hbDropID(raw RawLog, def string) string {
	if raw.RuleDescription == hbMarker {
		return mysqlHeartbeatDrop
	}
	return def
}

// hbAssetOf, asset ID: the same as ClickHouse assetExpr (the valid server IP; if none the server name; if none the source).
func hbAssetOf(r RawLog) string {
	switch strings.TrimSpace(r.ServerIp) {
	case "", "0.0.0.0", "N/A", "127.0.0.1", "::1", "localhost":
	default:
		return strings.TrimSpace(r.ServerIp)
	}
	switch strings.TrimSpace(r.ServerHostname) {
	case "", "N/A":
	default:
		return strings.TrimSpace(r.ServerHostname)
	}
	return strings.TrimSpace(r.Source)
}

type hbMem struct {
	rec   auditheartbeat.Record
	prev  time.Time // last observation in this process (empty on restart: the first gap is not counted)
	dirty bool
}

var (
	hbMu     sync.Mutex
	hbState  = map[string]*hbMem{}
	hbNow    = func() time.Time { return time.Now().UTC() }
	hbMaxKey = 5000
)

// hbObserveBatch: observes once the self-managed audit sources in the batch (an event or a dropped record marked hbAsset).
func hbObserveBatch(batch []RawLog) {
	var assets map[string]string
	for i := range batch {
		r := &batch[i]
		if r.loginHB {
			continue // a login heartbeat is applied to Login only (AM7)
		}
		var a string
		switch {
		case r.hbAsset != "":
			a = r.hbAsset
		case isSelfManagedEvent(*r):
			a = hbAssetOf(*r)
		}
		if a == "" {
			continue
		}
		if assets == nil {
			assets = map[string]string{}
		}
		if assets[a] == "" {
			assets[a] = r.Vendor
		}
	}
	if len(assets) == 0 {
		return
	}
	now := hbNow()
	hbMu.Lock()
	defer hbMu.Unlock()
	for a, eng := range assets {
		m := hbState[a]
		if m == nil {
			if len(hbState) >= hbMaxKey {
				continue
			}
			m = &hbMem{rec: auditheartbeat.Record{Asset: a, First: now, Gaps: map[int64]int64{}}}
			hbState[a] = m
		}
		if eng != "" {
			m.rec.Engine = eng
		}
		if !m.prev.IsZero() {
			if g := int64(now.Sub(m.prev).Seconds()); g > 0 {
				h := now.Truncate(time.Hour).Unix()
				if g > m.rec.Gaps[h] {
					m.rec.Gaps[h] = g
				}
			}
		}
		m.prev, m.rec.Last, m.dirty = now, now, true
	}
}

// flushAuditHeartbeats: merges the dirty records with the records in PostgreSQL and writes them (in a cluster several workers can see the same server) and
// advances the "worker is running" mark. If there is no table/connection it skips silently; event writing is not affected at all.
func flushAuditHeartbeats(ctx context.Context, dbx *sql.DB) {
	if dbx == nil {
		return
	}
	now := hbNow()
	hbAdvancePipeline(ctx, dbx, now)
	hbMu.Lock()
	var work []auditheartbeat.Record
	for _, m := range hbState {
		if m.dirty {
			work = append(work, m.rec)
		}
	}
	hbMu.Unlock()
	for _, r := range work {
		key := auditheartbeat.Key(r.Asset)
		var old auditheartbeat.Record
		var raw []byte
		if err := dbx.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, key).Scan(&raw); err == nil {
			_ = json.Unmarshal(raw, &old)
		} else if err != sql.ErrNoRows {
			return // transient error: retried in the next round
		}
		merged := auditheartbeat.Merge(old, r, now)
		b, err := json.Marshal(merged)
		if err != nil {
			continue
		}
		if _, err := dbx.ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, key, string(b)); err != nil {
			return
		}
		hbMu.Lock()
		if m := hbState[r.Asset]; m != nil {
			m.dirty = m.rec.Last.After(r.Last)
			m.rec.Gaps = map[int64]int64{} // written; the hour buckets are kept merged in PostgreSQL
			m.rec.First = merged.First
		}
		hbMu.Unlock()
	}
}

func hbAdvancePipeline(ctx context.Context, dbx *sql.DB, now time.Time) {
	var pl auditheartbeat.Pipeline
	var raw []byte
	if err := dbx.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, auditheartbeat.PipelineKey).Scan(&raw); err == nil {
		_ = json.Unmarshal(raw, &pl)
	} else if err != sql.ErrNoRows {
		return
	}
	pl = pl.Advance(now)
	if b, err := json.Marshal(pl); err == nil {
		_, _ = dbx.ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, auditheartbeat.PipelineKey, string(b))
	}
}

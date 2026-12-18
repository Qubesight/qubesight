// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/qubesight/control-plane/internal/coldtier"
)

// Transfer boundary: writes that may bring rows not yet visible (2.0.138). A block that reaches the boundary is not transferred; it is transferred in full when the write ends. The wait reason is
// shown in the status and in the transfer-delay alarm (settingColdHold).

const (
	settingColdHold    = "cold_export_hold"
	coldDownloadWindow = 2 * time.Minute // if a part was downloaded from another node within this period a write may be ongoing on the peer node
)

var (
	coldFloorWarned   atomic.Bool
	coldPartLogWarned atomic.Bool
	coldHoldMu        sync.Mutex
	coldHoldLogged    = map[string]time.Time{}
)

// coldFloorTestHook: an extra boundary source for tests (nil in production).
var coldFloorTestHook func() (time.Time, ColdHold, bool)

// ColdHold is why the transfer is waiting.
type ColdHold struct {
	Reason   string    `json:"reason"`
	ReasonEN string    `json:"reason_en"`
	Scope    string    `json:"scope"`    // which nodes' writes were seen (Turkish)
	ScopeEN  string    `json:"scope_en"` // the same in English ("2 replicas", "this node only")
	Block    time.Time `json:"block"`    // the first block the transfer cannot reach
	Since    time.Time `json:"since"`
}

// coldPendingFloor: the earliest received_at (ClickHouse clock) of writes that may bring rows not yet visible. ok=false: there is no such write or it could not be read.
//   - Ongoing INSERTs (the same boundary as the summary round; in a cluster ALL replicas, dash_insert_floor.go): rows are stamped with the moment it started.
//   - Part downloads that have waited in the replication queue longer than coldReplLagAfter (rows written on another node and not yet visible here):
//     the part's rows may have been stamped coldReplInsertSlack earlier than the moment it was created. Healthy replication finishes within seconds and does not enter this boundary.
//
// Records older than coldPendingMaxAge count as stuck: verification + completion (healLateRows) still catch them.
func (s *ColdTierService) coldPendingFloor(ctx context.Context) (time.Time, bool, ColdHold) {
	gm := s.a.GM
	var floor time.Time
	have := false
	h := ColdHold{}
	if coldFloorTestHook != nil { // tests: imitation of the replication queue/peer node write
		if f, hh, ok := coldFloorTestHook(); ok {
			floor, have, h = f, true, hh
		}
	}
	if ms, ok, scope := gm.insertFloor(ctx); ok && ms > 0 {
		floor, have = time.UnixMilli(ms).UTC(), true
		h.Scope, h.ScopeEN = coldScopeTR(scope), scope
		h.Reason = "ClickHouse'ta süren bir yazım var (" + h.Scope + ")"
		h.ReasonEN = "an insert into the activity table is still running (" + scope + ")"
	}
	// A long INSERT running on another node makes its parts visible here ONE BY ONE and quickly (without waiting 90 s in the queue): the earliest received_at of the rows of parts downloaded within
	// the last coldDownloadWindow is the boundary (while the write continues, parts with the same stamp keep arriving). Since the ClickHouse TCP port between nodes is not published, the peer node's system.processes (clusterAllReplicas)
	// is not tied to the installation; this is its observable result.
	var dn uint64
	var dMin int64
	pErr := gm.Repo.Conn.QueryRow(ctx, `SELECT count(), ifNull(min(toUnixTimestamp64Milli(received_at)), 0) FROM `+coldActivityTbl+`
		WHERE _part IN (SELECT part_name FROM system.part_log WHERE event_type = 'DownloadPart' AND database = currentDatabase() AND table = ? AND event_time > now() - toIntervalSecond(?))`,
		coldActivityTbl, int(coldDownloadWindow/time.Second)).Scan(&dn, &dMin)
	if pErr != nil && coldPartLogWarned.CompareAndSwap(false, true) {
		log.Printf("[coldtier] could not read system.part_log (the boundary for parts replicated from another node is not applied; verification + completion catch it): %v", pErr)
	}
	if pErr == nil && dn > 0 && dMin > 0 {
		if f := time.UnixMilli(dMin).UTC(); !have || f.Before(floor) {
			floor, have = f, true
			h.Scope, h.ScopeEN = "çoğaltılan parçalar", "replicated parts"
			h.Reason = fmt.Sprintf("başka düğümden son %d dakikada %s satır çoğaltıldı (uzun bir yazım sürüyor olabilir)", int(coldDownloadWindow/time.Minute), nTR(int64(dn)))
			h.ReasonEN = fmt.Sprintf("%s rows were replicated from another node in the last %d minutes (a long insert may still be running there)", nEN(int64(dn)), int(coldDownloadWindow/time.Minute))
		}
	}
	var n uint64
	var oldestUnix uint32
	err := gm.Repo.Conn.QueryRow(ctx, `SELECT count(), ifNull(min(toUnixTimestamp(create_time)), 0) FROM system.replication_queue
		WHERE database = currentDatabase() AND table = ? AND type = 'GET_PART' AND create_time < now() - toIntervalSecond(?) AND create_time > now() - toIntervalSecond(?)`,
		coldActivityTbl, int(coldReplLagAfter/time.Second), int(coldPendingMaxAge/time.Second)).Scan(&n, &oldestUnix)
	if err != nil {
		if coldFloorWarned.CompareAndSwap(false, true) {
			log.Printf("[coldtier] could not read the replication queue (the boundary for lagging parts is not applied; verification + completion catch it): %v", err)
		}
		return floor, have, h
	}
	if n > 0 && oldestUnix > 0 {
		if f := time.Unix(int64(oldestUnix), 0).UTC().Add(-coldReplInsertSlack); !have || f.Before(floor) {
			floor, have = f, true
			h.Reason = fmt.Sprintf("replikasyon kuyruğunda %d parça gecikiyor", n)
			h.ReasonEN = enCount(n, "part is", "parts are") + " lagging in the replication queue"
		}
	}
	return floor, have, h
}

// noteFloorHold writes to the log (at most once every 10 minutes) and to the persistent state (status screen/alarm) that the transfer is being held because of an ongoing write.
func (s *ColdTierService) noteFloorHold(ctx context.Context, kind string, block time.Time, h ColdHold) {
	coldHoldMu.Lock()
	logIt := time.Since(coldHoldLogged[kind]) >= 10*time.Minute
	if logIt {
		coldHoldLogged[kind] = time.Now()
	}
	coldHoldMu.Unlock()
	if logIt {
		log.Printf("[coldtier] the transfer of %s is waiting at block %s: %s (the block is transferred in full when it finishes)", kind, block.Format(time.RFC3339), h.Reason)
	}
	db := s.db()
	if db == nil {
		return
	}
	h.Block, h.Since = block, s.now().UTC()
	var raw []byte
	if db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, settingColdHold).Scan(&raw) == nil {
		var prev ColdHold
		// As long as the wait continues uninterrupted (deleted when the record ends) the start is preserved: even if the reason text (like a row count) changes the duration is not reset; the alarm opens only for a long wait.
		if json.Unmarshal(raw, &prev) == nil && !prev.Since.IsZero() {
			h.Since = prev.Since
		}
	}
	b, _ := json.Marshal(h)
	_, _ = db.ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, settingColdHold, string(b))
}

// clearFloorHold clears the state when the wait ends.
func (s *ColdTierService) clearFloorHold(ctx context.Context) {
	if db := s.db(); db != nil {
		_, _ = db.ExecContext(ctx, `DELETE FROM system_settings WHERE key = $1`, settingColdHold)
	}
}

// loadFloorHold reads the current wait (nil if none).
func (s *ColdTierService) loadFloorHold(ctx context.Context) *ColdHold {
	db := s.db()
	if db == nil {
		return nil
	}
	var raw []byte
	if db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, settingColdHold).Scan(&raw) != nil {
		return nil
	}
	var h ColdHold
	if json.Unmarshal(raw, &h) != nil || h.Reason == "" {
		return nil
	}
	return &h
}

// blockFamilySource is the combined s3() source of an original block's locked rows (original file + late-row files; the undeleted ones); "" if there are no files at all.
func (s *ColdTierService) blockFamilySource(ctx context.Context, st *coldtier.Store, b coldBlockRow) (string, error) {
	cols := b.Cols
	if len(cols) == 0 {
		var err error
		if cols, err = loadColdColumns(ctx, s); err != nil {
			return "", err
		}
	}
	return s.lockedSourceFor(ctx, st, lateScope{Kind: b.Kind, Block: b.Block}, nil, cols)
}

// coldHoldAlarmAfter: no alarm is opened unless the transfer wait lasts longer than this (in ordinary replication part downloads produce a one-round wait).
const coldHoldAlarmAfter = 10 * time.Minute

// coldScopeTR is the Turkish of insertFloor's English scope text.
func coldScopeTR(en string) string {
	switch {
	case strings.HasPrefix(en, "this node only (the cluster query failed)"):
		return "yalnız bu düğüm (küme sorgusu başarısız oldu)"
	case en == "this node only":
		return "yalnız bu düğüm"
	}
	var n int
	var noun, name string
	if _, err := fmt.Sscanf(en, "%d %s of cluster %s", &n, &noun, &name); err == nil && (noun == "replica" || noun == "replicas") {
		return fmt.Sprintf("%s kümesinin %d kopyası", name, n)
	}
	return en
}

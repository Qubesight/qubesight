// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"log"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"github.com/qubesight/control-plane/internal/lifecycle"
)

// Backfill of the stored flag columns (2.0.139; report_flag_columns.go). Correctness does NOT depend on it (in old parts the column is computed at read time);
// the job only speeds up reading: MATERIALIZE COLUMN rewrites the four columns per part and does not touch the other columns (hard link).
//
// Safety rules:
//   - Only HOT partitions: all active parts of the partition must be on the HOT volume of the table's storage policy (the first volume, smallest volume_priority) and on
//     a local disk. "Hot" is determined by the volume, not by the disk type: on the local cold tier (cold_local) the disk is also "local" but the volume is cold. Data on the cold volume
//     (moved by TTL), in the object store and in the locked archive (WORM) is never changed; it is computed at read time. If even one of a partition's
//     parts is on the cold volume the partition is skipped.
//   - Disk protection: if the effective fullness of the local disks (deleted parts subtracted) exceeds flagBackfillMaxDiskPct, or exceeds this threshold with the partition's estimated additional write,
//     the partition is skipped and retried in the next round (the same measurement as the lifecycle protection).
//   - Throttled: one partition per round, a wait between partitions, if another mutation is running it waits (cluster nodes do not start the same job twice;
//     the mutation is given to the cluster from a single place on a replicated table).
//   - Resumable: a completed partition is written to report_flag_backfill_state with its signature; when the process restarts it continues where it left off.
//     If the signature changes (command table) the partitions are rewritten.
//   - Pause: if system_settings "report_flag_backfill_paused" = true the job waits (it does not start a new partition; a running mutation is finished in ClickHouse).
//     A pause does not skip the round, it holds it: the flag is looked at again every flagBackfillPausePoll and when it is removed the round continues immediately.
//   - Observation: the log lines "[report-flags]" and the report_flag_backfill_state table (partition_id, signature, done_at, bytes).

// flagBackfillMaxDiskPct is a variable only so that tests do not depend on how full the disk of the machine running them is.
var flagBackfillMaxDiskPct = 70.0

const (
	flagBackfillSettingPause = "report_flag_backfill_paused"
	flagBackfillStateDDL     = `CREATE TABLE IF NOT EXISTS report_flag_backfill_state (partition_id String, signature String, done_at DateTime64(3), bytes UInt64)
		ENGINE = ReplacingMergeTree(done_at) ORDER BY (partition_id, signature)`
)

var (
	flagBackfillPause      = 30 * time.Second // between partitions
	flagBackfillEvery      = 6 * time.Hour    // round interval
	flagBackfillStartDelay = 5 * time.Minute
	// flagBackfillPausePoll: the interval at which the flag is re-read in a paused (owed) round.
	flagBackfillPausePoll = 30 * time.Second
)

// StartFlagBackfill: runs a backfill round 5 minutes after startup and then every 6 hours.
func (gm *GuardiumManager) StartFlagBackfill(ctx context.Context) {
	go func() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(flagBackfillStartDelay):
		}
		for {
			// A pause does not erase the round debt: the flag is looked at again at short intervals until it is lifted, and when it is lifted the round runs immediately.
			for {
				if _, paused := gm.flagBackfillPass(ctx); !paused {
					break
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(flagBackfillPausePoll):
				}
				for gm.flagBackfillPaused(ctx) {
					select {
					case <-ctx.Done():
						return
					case <-time.After(flagBackfillPausePoll):
					}
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(flagBackfillEvery):
			}
		}
	}()
}

func (gm *GuardiumManager) flagBackfillPaused(ctx context.Context) bool {
	db := gm.getDB()
	if db == nil {
		return false
	}
	var v string
	if err := db.QueryRowContext(ctx, `SELECT value #>> '{}' FROM system_settings WHERE key = $1`, flagBackfillSettingPause).Scan(&v); err != nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(v), "true")
}

// FlagBackfillPass: tries the pending hot partitions once; returns the number of partitions done.
func (gm *GuardiumManager) FlagBackfillPass(ctx context.Context) int {
	n, _ := gm.flagBackfillPass(ctx)
	return n
}

// flagBackfillHotDisks: the disks of the hot volume (smallest volume_priority) of the table's storage policy. If the policy cannot be read it returns an error (the caller touches
// nothing in this round): parts are not changed without knowing the hot/cold distinction.
func flagBackfillHotDisks(ctx context.Context, conn driver.Conn) (map[string]bool, error) {
	rows, err := conn.Query(ctx, `SELECT volume_name, volume_priority, disks FROM system.storage_policies
		WHERE policy_name = (SELECT storage_policy FROM system.tables WHERE database = currentDatabase() AND name = 'global_db_activity_logs')
		ORDER BY volume_priority`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	hot := map[string]bool{}
	first, seen := uint64(0), false
	for rows.Next() {
		var vol string
		var prio uint64
		var disks []string
		if err := rows.Scan(&vol, &prio, &disks); err != nil {
			return nil, err
		}
		if !seen {
			first, seen = prio, true
		}
		if prio == first {
			for _, d := range disks {
				hot[d] = true
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if !seen {
		return nil, errLf("depolama politikası bulunamadı", "the storage policy was not found")
	}
	return hot, nil
}

// flagBackfillPass: FlagBackfillPass; the second value, whether the round was cut short because of a pause.
func (gm *GuardiumManager) flagBackfillPass(ctx context.Context) (int, bool) {
	conn := gm.Repo.Conn
	if !gm.flagColumns(ctx) {
		return 0, false
	}
	if err := conn.Exec(ctx, flagBackfillStateDDL); err != nil {
		log.Printf("[report-flags] state table: %v", err)
		return 0, false
	}
	sig := flagSignature()
	done := map[string]bool{}
	if rows, err := conn.Query(ctx, `SELECT DISTINCT partition_id FROM report_flag_backfill_state WHERE signature = ?`, sig); err == nil {
		for rows.Next() {
			var id string
			if rows.Scan(&id) == nil {
				done[id] = true
			}
		}
		rows.Close()
	}
	disks, err := lifecycle.LoadDisks(ctx, conn)
	if err != nil || len(disks) == 0 {
		return 0, false
	}
	hotDisks, err := flagBackfillHotDisks(ctx, conn)
	if err != nil {
		log.Printf("[report-flags] could not read the storage policy, this round was skipped: %v", err)
		return 0, false
	}
	local := map[string]bool{} // on the hot volume AND a local disk
	for _, d := range disks {
		local[d.Name] = hotDisks[d.Name]
	}
	// Partition -> (bytes, whether all are on the hot volume and local)
	type part struct {
		id    string
		bytes uint64
		local bool
	}
	var parts []part
	rows, err := conn.Query(ctx, `SELECT partition_id, sum(bytes_on_disk), groupUniqArray(disk_name) FROM system.parts
		WHERE active AND database = currentDatabase() AND table = 'global_db_activity_logs' GROUP BY partition_id ORDER BY partition_id DESC`)
	if err != nil {
		return 0, false
	}
	for rows.Next() {
		p := part{local: true}
		var names []string
		if rows.Scan(&p.id, &p.bytes, &names) != nil {
			continue
		}
		for _, n := range names {
			if !local[n] {
				p.local = false
			}
		}
		parts = append(parts, p)
	}
	rows.Close()
	n := 0
	for _, p := range parts {
		if ctx.Err() != nil {
			return n, false
		}
		if gm.flagBackfillPaused(ctx) {
			return n, true
		}
		if done[p.id] || !p.local {
			continue // a partition on the cold volume (or mixed) is not touched
		}
		if !flagBackfillDiskOK(disks, p.bytes) {
			log.Printf("[report-flags] partition %s skipped: disk usage is above the threshold (will be tried in the next round)", p.id)
			return n, false
		}
		var running uint64
		if err := conn.QueryRow(ctx, `SELECT count() FROM system.mutations WHERE database = currentDatabase() AND table = 'global_db_activity_logs' AND NOT is_done`).Scan(&running); err != nil || running > 0 {
			return n, false // another mutation is running; no overlapping
		}
		start := time.Now()
		ok := true
		for _, c := range []string{"has_sql", "has_object", "is_failed", "command_class"} {
			bumpTableGen() // parts are being rewritten: table mode closes immediately (coldtier_tableread.go)
			q := "ALTER TABLE global_db_activity_logs MATERIALIZE COLUMN " + c + " IN PARTITION ID '" + p.id + "' SETTINGS mutations_sync = 2"
			if err := conn.Exec(ctx, q); err != nil {
				log.Printf("[report-flags] partition %s %s: %v", p.id, c, err)
				ok = false
				break
			}
		}
		if !ok {
			return n, false
		}
		bumpTableGen() // mutations finished: the new part set
		_ = conn.Exec(ctx, `INSERT INTO report_flag_backfill_state (partition_id, signature, done_at, bytes) VALUES (?, ?, now64(3), ?)`, p.id, sig, p.bytes)
		log.Printf("[report-flags] partition %s filled (%d bytes, %s)", p.id, p.bytes, time.Since(start).Round(time.Second))
		n++
		select {
		case <-ctx.Done():
			return n, false
		case <-time.After(flagBackfillPause):
		}
		if disks, err = lifecycle.LoadDisks(ctx, conn); err != nil {
			return n, false
		}
	}
	return n, false
}

// flagBackfillDiskOK: is the effective fullness of the local disks and the partition's estimated additional write (the new copy of four columns: 10% of the partition bytes) below the threshold.
func flagBackfillDiskOK(disks []lifecycle.Disk, partBytes uint64) bool {
	ps, err := lifecycle.Pressures(disks)
	if err != nil {
		return false
	}
	for _, p := range ps {
		if p.EffectivePercent+100*float64(partBytes/10)/float64(p.Total) >= flagBackfillMaxDiskPct {
			return false
		}
	}
	return true
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/chmut"
)

// Field merge in the live <-> archive merge (2026-11-17).
//
// The merge deletes the matching live row on the assumption that "the archive is a superset of live". This is not true for every collector: in the daily archives of collector1 in the lab
// GDM_SESSION / GDM_ACCESS / GDM_CONSTRUCT_INSTANCE arrive empty (Guardium's own AGG_EXPORT_INFO counter is 0); in the archive row the server type,
// service name, session start/end, OS user, source program, client/server host name and database name stay empty. When the live row was deleted these
// fields would be lost (not the event itself; the trace of the live essence is kept for 180 days but reports do not read it).
//
// Rule: BEFORE the live row is deleted, the EMPTY merge fields of the matching archive row are filled with the filled values from the live row. A filled
// field of the archive is not touched (the archive wins). Filling is a ClickHouse UPDATE mutation: the row's identity (log_id), its sql_timestamp and the version column
// (received_at) do not change; since no new version is written the summaries do not count the event a second time and SIEM forwarding does not resend. If the mutation cannot be written the live
// row is not deleted (losslessness). An archive row finalized in the cold tier (written to the locked store) is not touched.

// liveMergeColumns: fields that can be carried from the live row to the archive row (all String / LowCardinality(String)). The fields that define the event (time,
// SQL text, user, IP) are the matching itself; the violation fields are protected separately (hasViolation: a live row with a violation is never deleted).
var liveMergeColumns = []string{
	"server_type", "service_name", "session_start", "session_start_mills", "session_end",
	"os_user", "source_program", "program", "client_hostname", "server_hostname", "db_name",
	"client_port", "server_port", "app_user_name", "db_protocol", "db_protocol_version", "network_protocol",
	"client_mac", "analyzed_client_ip", "process_id", "uid_chain", "end_user", "current_db_user",
}

// liveMergePlan: archive row (log_id) -> column -> live value.
type liveMergePlan map[string]map[string]string

// planLiveMerge: the fields to fill for the matched pairs. arch and live are log_id -> column -> value (in liveMergeColumns order); skipArch: archive rows
// not to be touched (finalized).
func planLiveMerge(pairs [][2]string, arch, live map[string]map[string]string, skipArch map[string]bool) liveMergePlan {
	plan := liveMergePlan{}
	for _, p := range pairs {
		liveID, archID := p[0], p[1]
		a, okA := arch[archID]
		l, okL := live[liveID]
		if !okA || !okL || skipArch[archID] {
			continue
		}
		for _, col := range liveMergeColumns {
			lv := strings.TrimSpace(l[col])
			if lv == "" || strings.TrimSpace(a[col]) != "" {
				continue
			}
			if plan[archID] == nil {
				plan[archID] = map[string]string{}
			}
			if _, done := plan[archID][col]; !done {
				plan[archID][col] = l[col]
			}
		}
	}
	return plan
}

// liveMergeUpdateSQL: turns the plan into a single UPDATE mutation. Each column changes only in the archive rows in the plan (transform: log_id -> value,
// others the column's own value). The returned arguments: two arrays per column, then the log_id list and the sql_timestamp bounds.
func liveMergeUpdateSQL(plan liveMergePlan, minTS, maxTS time.Time) (string, []interface{}) {
	var sets []string
	var args []interface{}
	ids := map[string]bool{}
	for _, col := range liveMergeColumns {
		var from, to []string
		for id, cols := range plan {
			if v, ok := cols[col]; ok {
				from = append(from, id)
				to = append(to, v)
				ids[id] = true
			}
		}
		if len(from) == 0 {
			continue
		}
		sets = append(sets, fmt.Sprintf("%[1]s = transform(toString(log_id), ?, ?, CAST(%[1]s AS String))", col))
		args = append(args, from, to)
	}
	if len(sets) == 0 {
		return "", nil
	}
	var idList []string
	for id := range ids {
		idList = append(idList, id)
	}
	bumpTableGen() // before the mutation: table mode closes immediately (coldtier_tableread.go)
	q := "ALTER TABLE global_db_activity_logs UPDATE " + strings.Join(sets, ", ") +
		" WHERE log_id IN (?) AND sql_timestamp >= ? AND sql_timestamp <= ? SETTINGS mutations_sync = 1"
	args = append(args, idList, minTS, chSecondCeil(maxTS))
	return q, args
}

// mergeLiveIntoArchive: for matched pairs, fills the empty fields of the archive row from the live row (called before the live row is deleted). Returns the number of archive
// rows filled; if it returns an error the live rows must not be deleted.
func (gm *GuardiumManager) mergeLiveIntoArchive(ctx context.Context, pairs []appliedPair) (int, error) {
	if len(pairs) == 0 {
		return 0, nil
	}
	liveIDs := make([]string, 0, len(pairs))
	archIDs := make([]string, 0, len(pairs))
	ids := make([][2]string, 0, len(pairs))
	lMin, lMax := pairs[0].live.StoredTS, pairs[0].live.StoredTS
	aMin, aMax := pairs[0].arch.StoredTS, pairs[0].arch.StoredTS
	for _, p := range pairs {
		liveIDs = append(liveIDs, p.live.ID)
		archIDs = append(archIDs, p.arch.ID)
		ids = append(ids, [2]string{p.live.ID, p.arch.ID})
		lMin, lMax = minTime(lMin, p.live.StoredTS), maxTime(lMax, p.live.StoredTS)
		aMin, aMax = minTime(aMin, p.arch.StoredTS), maxTime(aMax, p.arch.StoredTS)
	}
	live, _, err := gm.loadMergeFields(ctx, "source = ? AND product = ? AND log_id IN (?)", []interface{}{liveRowSource, liveRowProduct, liveIDs}, lMin, lMax)
	if err != nil {
		return 0, fmt.Errorf("canlı satır alanları: %w", err)
	}
	arch, archRecv, err := gm.loadMergeFields(ctx, "log_id IN (?)", []interface{}{archIDs}, aMin, aMax)
	if err != nil {
		return 0, fmt.Errorf("arşiv satır alanları: %w", err)
	}
	skip := map[string]bool{}
	if fin := gm.coldFinalizedBefore(ctx); !fin.IsZero() {
		for id, rcv := range archRecv {
			if rcv.Before(fin) {
				skip[id] = true // written to the locked store: the ClickHouse copy is not modified
			}
		}
	}
	plan := planLiveMerge(ids, arch, live, skip)
	q, args := liveMergeUpdateSQL(plan, aMin, aMax)
	if q == "" {
		return 0, nil
	}
	if err := gm.Repo.Conn.Exec(chmut.NoStack(ctx, "guardium live reconcile"), q, args...); err != nil {
		return 0, err
	}
	return len(plan), nil
}

// loadMergeFields: the merge fields and received_at of the rows matching the condition (latest version per log_id).
func (gm *GuardiumManager) loadMergeFields(ctx context.Context, where string, args []interface{}, minTS, maxTS time.Time) (map[string]map[string]string, map[string]time.Time, error) {
	cols := make([]string, len(liveMergeColumns))
	for i, c := range liveMergeColumns {
		cols[i] = "toString(" + c + ")"
	}
	q := "SELECT toString(log_id), received_at, " + strings.Join(cols, ", ") + " FROM global_db_activity_logs WHERE " + where +
		" AND sql_timestamp >= ? AND sql_timestamp <= ? ORDER BY received_at DESC LIMIT 1 BY log_id"
	rows, err := gm.Repo.Conn.Query(ctx, q, append(append([]interface{}{}, args...), minTS, chSecondCeil(maxTS))...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	out := map[string]map[string]string{}
	recv := map[string]time.Time{}
	for rows.Next() {
		var id string
		var rcv time.Time
		vals := make([]string, len(liveMergeColumns))
		dest := []interface{}{&id, &rcv}
		for i := range vals {
			dest = append(dest, &vals[i])
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, nil, err
		}
		m := make(map[string]string, len(vals))
		for i, c := range liveMergeColumns {
			m[c] = vals[i]
		}
		out[id] = m
		recv[id] = rcv.UTC()
	}
	return out, recv, rows.Err()
}

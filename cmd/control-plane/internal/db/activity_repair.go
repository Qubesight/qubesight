// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package db

import (
	"context"
	"fmt"
	"time"

	"github.com/qubesight/control-plane/internal/chmem"
)

// RebuildActivityDay rebuilds the activity states (activity_event_states_v2 / activity_dim_states_v2) of a day (the sql_timestamp day; in ClickHouse's time zone) from the raw table.
//
// The states are a union of log_id sets: a log_id that has been added once cannot be removed. When the live <-> archive merge deletes live rows from the raw table their states remain; the archive row
// would be counted once more with another log_id. When the states of the day are deleted and rebuilt from the current state of the raw table each event is counted once. It is safe for new rows that arrive during the build:
// the view and this operation add the same log_id and the set union cannot count a repeat. If the tables do not exist (not yet set up) it does nothing.
func (r *ClickHouseRepo) RebuildActivityDay(ctx context.Context, day string) error {
	if r == nil || r.Conn == nil {
		return nil
	}
	d, err := time.Parse("2006-01-02", day)
	if err != nil {
		return fmt.Errorf("geçersiz gün %q", day)
	}
	// The states are log_id sets: re-adding the same hour does not change the result, and at the memory limit it can be retried with less memory.
	ctx = chmem.Idempotent(ctx)
	var present uint64
	if err := r.Conn.QueryRow(ctx, "SELECT count() FROM system.tables WHERE database = currentDatabase() AND name IN ('activity_event_states_v2', 'activity_dim_states_v2')").Scan(&present); err != nil {
		return err
	}
	if present < 2 {
		return nil
	}
	lo, hi := day+" 00:00:00", d.AddDate(0, 0, 1).Format("2006-01-02")+" 00:00:00"
	for _, stmt := range []string{
		fmt.Sprintf("ALTER TABLE activity_event_states_v2 DELETE WHERE ts5_sql >= '%s' AND ts5_sql < '%s' SETTINGS mutations_sync = 2", lo, hi),
		fmt.Sprintf("ALTER TABLE activity_dim_states_v2 DELETE WHERE hour_sql >= '%s' AND hour_sql < '%s' SETTINGS mutations_sync = 2", lo, hi),
	} {
		if err := r.Conn.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("aktivite durumları silinemedi: %w", err)
		}
	}
	rows, err := r.Conn.Query(ctx, fmt.Sprintf("SELECT DISTINCT toUInt32(toStartOfHour(sql_timestamp)) AS h FROM global_db_activity_logs WHERE toDate(sql_timestamp) = toDate('%s') ORDER BY h", day))
	if err != nil {
		return err
	}
	var hours []uint32
	for rows.Next() {
		var h uint32
		if err := rows.Scan(&h); err != nil {
			rows.Close()
			return err
		}
		hours = append(hours, h)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, h := range hours {
		filter := fmt.Sprintf("toStartOfHour(sql_timestamp) = toDateTime(%d)", h)
		if err := r.Conn.Exec(ctx, "INSERT INTO activity_event_states_v2 "+fmt.Sprintf(activityMainSelect, "WHERE "+filter)); err != nil {
			return err
		}
		if err := r.Conn.Exec(ctx, "INSERT INTO activity_dim_states_v2 "+fmt.Sprintf(activityDimSelect, "AND "+filter)); err != nil {
			return err
		}
	}
	r.InvalidateDashCache()
	return nil
}

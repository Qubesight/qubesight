// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/lib/pq"
)

func restoreScheduleKey(envID string) string { return "restore:" + envID }

// Existing ClickHouse schedule columns are imported once. Thereafter the
// PostgreSQL row is authoritative for settings and the last completed check.
func (gm *GuardiumManager) mergeRestoreSchedules(ctx context.Context, envs []GuardiumRestoreEnvFull) error {
	db := gm.getDB()
	if db == nil {
		return nil
	}
	for i := range envs {
		e := &envs[i]
		var legacyDate interface{}
		if !e.LastAutoRestoreDate.IsZero() && e.LastAutoRestoreDate.Year() > 1970 {
			legacyDate = e.LastAutoRestoreDate
		}
		_, err := db.ExecContext(ctx, `
			INSERT INTO scheduled_jobs (task_key, job_type, target_id, enabled, local_hour, time_zone, last_checked_date)
			VALUES ($1, 'restore', $2, $3, $4, 'Europe/Istanbul', $5)
			ON CONFLICT (task_key) DO NOTHING`,
			restoreScheduleKey(e.EnvID), e.EnvID, e.AutoRestoreEnabled, e.AutoRestoreHour, legacyDate)
		if err != nil {
			return fmt.Errorf("restore zamanlaması aktarılamadı (%s): %w", e.EnvID, err)
		}
		var checked sql.NullTime
		var weekdays pq.Int64Array
		if err := db.QueryRowContext(ctx, `
			SELECT enabled, local_hour, local_minute, recurrence, weekdays, month_day, last_checked_date
			FROM scheduled_jobs WHERE task_key = $1`, restoreScheduleKey(e.EnvID)).
			Scan(&e.AutoRestoreEnabled, &e.AutoRestoreHour, &e.AutoRestoreMinute,
				&e.AutoRestoreFrequency, &weekdays, &e.AutoRestoreMonthDay, &checked); err != nil {
			return fmt.Errorf("restore zamanlaması okunamadı (%s): %w", e.EnvID, err)
		}
		e.AutoRestoreWeekdays = make([]int, len(weekdays))
		for j, weekday := range weekdays {
			e.AutoRestoreWeekdays[j] = int(weekday)
		}
		e.LastAutoRestoreDate = time.Time{}
		if checked.Valid {
			e.LastAutoRestoreDate = checked.Time
		}
	}
	return nil
}

func (gm *GuardiumManager) saveRestoreSchedule(ctx context.Context, envID string, enabled bool, hour, minute int, recurrence string, weekdays []int, monthDay int) error {
	db := gm.getDB()
	if db == nil {
		return nil
	}
	pgWeekdays := make(pq.Int64Array, len(weekdays))
	for i, weekday := range weekdays {
		pgWeekdays[i] = int64(weekday)
	}
	// A changed rule is a new planned check, even if the previous rule already
	// completed earlier today. Unrelated archive credential/path edits keep the
	// last check intact and do not trigger an extra restore.
	const changed = `ROW(scheduled_jobs.enabled, scheduled_jobs.local_hour,
		scheduled_jobs.local_minute, scheduled_jobs.recurrence,
		scheduled_jobs.weekdays, scheduled_jobs.month_day)
		IS DISTINCT FROM
		ROW(EXCLUDED.enabled, EXCLUDED.local_hour, EXCLUDED.local_minute,
			EXCLUDED.recurrence, EXCLUDED.weekdays, EXCLUDED.month_day)`
	query := fmt.Sprintf(`
		INSERT INTO scheduled_jobs (task_key, job_type, target_id, enabled, local_hour, local_minute,
			recurrence, weekdays, month_day, time_zone)
		VALUES ($1, 'restore', $2, $3, $4, $5, $6, $7, $8, 'Europe/Istanbul')
		ON CONFLICT (task_key) DO UPDATE SET
			enabled = EXCLUDED.enabled, local_hour = EXCLUDED.local_hour,
			local_minute = EXCLUDED.local_minute, recurrence = EXCLUDED.recurrence,
			weekdays = EXCLUDED.weekdays, month_day = EXCLUDED.month_day,
			last_checked_date = CASE WHEN %s THEN NULL ELSE scheduled_jobs.last_checked_date END,
			last_dispatched_at = CASE WHEN %s THEN NULL ELSE scheduled_jobs.last_dispatched_at END,
			last_status = CASE WHEN %s THEN 'rescheduled' ELSE scheduled_jobs.last_status END,
			last_error = CASE WHEN %s THEN '' ELSE scheduled_jobs.last_error END,
			updated_at = NOW()`, changed, changed, changed, changed)
	_, err := db.ExecContext(ctx, query,
		restoreScheduleKey(envID), envID, enabled, hour, minute, recurrence, pgWeekdays, monthDay)
	return err
}

func (gm *GuardiumManager) deleteRestoreSchedule(ctx context.Context, envID string) error {
	db := gm.getDB()
	if db == nil {
		return nil
	}
	_, err := db.ExecContext(ctx, `DELETE FROM scheduled_jobs WHERE task_key = $1`, restoreScheduleKey(envID))
	return err
}

func (gm *GuardiumManager) recordRestoreScheduleResult(ctx context.Context, env *GuardiumRestoreEnvFull, status, errorMessage string, completed bool) error {
	db := gm.getDB()
	if db == nil {
		return nil
	}
	var checked interface{}
	if completed {
		location, err := time.LoadLocation("Europe/Istanbul")
		if err != nil {
			return err
		}
		checked = time.Now().In(location).Format("2006-01-02")
	}
	pgWeekdays := make(pq.Int64Array, len(env.AutoRestoreWeekdays))
	for i, weekday := range env.AutoRestoreWeekdays {
		pgWeekdays[i] = int64(weekday)
	}
	_, err := db.ExecContext(ctx, `
		UPDATE scheduled_jobs SET
			last_checked_date = COALESCE($2::date, last_checked_date),
			last_status = $3, last_error = $4, updated_at = NOW()
		WHERE task_key = $1
			AND ROW(enabled, local_hour, local_minute, recurrence, weekdays, month_day)
				IS NOT DISTINCT FROM ROW($5, $6, $7, $8, $9, $10)`,
		restoreScheduleKey(env.EnvID), checked, status, errorMessage,
		env.AutoRestoreEnabled, env.AutoRestoreHour, env.AutoRestoreMinute,
		env.AutoRestoreFrequency, pgWeekdays, env.AutoRestoreMonthDay)
	return err
}

// claimRestoreSchedule atomically claims today's scheduled check: same condition as the separate scheduler service (scheduler/main.go).
// In a cluster, the built-in scheduler of multiple workers and the scheduler service run the same environment only once per day.
// Without PostgreSQL (single-copy development setup) no claim is needed.
func (gm *GuardiumManager) claimRestoreSchedule(ctx context.Context, envID, today string) bool {
	db := gm.getDB()
	if db == nil {
		return true
	}
	var claimed string
	err := db.QueryRowContext(ctx, `
		UPDATE scheduled_jobs SET last_dispatched_at = NOW(), last_status = 'dispatching', last_error = '', updated_at = NOW()
		WHERE task_key = $1 AND enabled = TRUE
		  AND (last_checked_date IS NULL OR last_checked_date < $2::date)
		  AND (last_dispatched_at IS NULL OR last_dispatched_at < NOW() - INTERVAL '5 minutes')
		RETURNING task_key`, restoreScheduleKey(envID), today).Scan(&claimed)
	return err == nil
}

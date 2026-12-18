// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"github.com/qubesight/control-plane/internal/pgdsn"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/lib/pq"
	"github.com/qubesight/control-plane/internal/schedule"
)

type dueRestore struct {
	key         string
	envID       string
	rule        schedule.Rule
	lastChecked sql.NullTime
	updatedAt   time.Time
}

func main() {
	dsn := os.Getenv("POSTGRES_METADATA_DSN")
	token := os.Getenv("INTERNAL_API_TOKEN")
	workerURL := strings.TrimRight(os.Getenv("WORKER_URL"), "/")
	if dsn == "" || token == "" || workerURL == "" {
		log.Fatal("POSTGRES_METADATA_DSN, INTERNAL_API_TOKEN and WORKER_URL are required")
	}
	db, err := sql.Open("postgres", pgdsn.Normalize(dsn))
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(3)
	client := &http.Client{Timeout: 15 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	log.Println("[scheduler] watching the PostgreSQL restore schedules")
	for {
		runCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		if err := runOnce(runCtx, db, client, workerURL, token); err != nil && ctx.Err() == nil {
			log.Printf("[scheduler] check failed: %v", err)
		}
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func runOnce(ctx context.Context, db *sql.DB, client *http.Client, workerURL, token string) error {
	now := time.Now()
	rows, err := db.QueryContext(ctx, `
		SELECT task_key, target_id, recurrence, local_hour, local_minute,
		       weekdays, month_day, time_zone, last_checked_date, updated_at
		FROM scheduled_jobs
		WHERE job_type = 'restore' AND enabled = TRUE
		  AND (last_dispatched_at IS NULL OR last_dispatched_at < NOW() - INTERVAL '5 minutes')
		ORDER BY task_key`)
	if err != nil {
		return err
	}
	due := make([]dueRestore, 0)
	for rows.Next() {
		var item dueRestore
		var weekdays pq.Int64Array
		if err := rows.Scan(&item.key, &item.envID, &item.rule.Recurrence,
			&item.rule.Hour, &item.rule.Minute, &weekdays, &item.rule.MonthDay,
			&item.rule.TimeZone, &item.lastChecked, &item.updatedAt); err != nil {
			rows.Close()
			return err
		}
		item.rule.Weekdays = make([]int, len(weekdays))
		for i, weekday := range weekdays {
			item.rule.Weekdays[i] = int(weekday)
		}
		due = append(due, item)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, item := range due {
		lastDate := ""
		if item.lastChecked.Valid {
			lastDate = item.lastChecked.Time.Format("2006-01-02")
		}
		ready, err := item.rule.Due(now, lastDate)
		if err != nil {
			log.Printf("[scheduler] %s has an invalid schedule: %v", item.envID, err)
			continue
		}
		if !ready {
			continue
		}
		zone := item.rule.TimeZone
		if zone == "" {
			zone = "Europe/Istanbul"
		}
		location, _ := time.LoadLocation(zone)
		today := now.In(location).Format("2006-01-02")
		var claimed string
		err = db.QueryRowContext(ctx, `
			UPDATE scheduled_jobs SET last_dispatched_at = NOW(), last_status = 'dispatching', last_error = '', updated_at = NOW()
			WHERE task_key = $1 AND enabled = TRUE AND updated_at = $3
			  AND (last_checked_date IS NULL OR last_checked_date < $2::date)
			  AND (last_dispatched_at IS NULL OR last_dispatched_at < NOW() - INTERVAL '5 minutes')
			RETURNING task_key`, item.key, today, item.updatedAt).Scan(&claimed)
		if err == sql.ErrNoRows {
			continue
		}
		if err != nil {
			return err
		}
		if err := dispatch(ctx, client, workerURL, token, item.envID); err != nil {
			_, _ = db.ExecContext(ctx, `
				UPDATE scheduled_jobs SET last_status = 'dispatch_failed', last_error = $2, updated_at = NOW()
				WHERE task_key = $1`, item.key, err.Error())
			log.Printf("[scheduler] could not send %s: %v", item.envID, err)
			continue
		}
		_, _ = db.ExecContext(ctx, `
			UPDATE scheduled_jobs SET last_status = 'dispatched', updated_at = NOW()
			WHERE task_key = $1 AND last_status = 'dispatching'`, item.key)
		log.Printf("[scheduler] restore check sent: %s", item.envID)
	}
	return nil
}

func dispatch(ctx context.Context, client *http.Client, workerURL, token, envID string) error {
	requestBody, _ := json.Marshal(map[string]string{"env_id": envID})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, workerURL+"/api/v1/guardium/restore/auto/trigger", bytes.NewReader(requestBody))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Internal-Token", token)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("worker HTTP %d", resp.StatusCode)
	}
	var result struct {
		Triggered int `json:"triggered"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&result); err != nil {
		return err
	}
	if result.Triggered != 1 {
		return fmt.Errorf("worker %d ortam tetikledi", result.Triggered)
	}
	return nil
}

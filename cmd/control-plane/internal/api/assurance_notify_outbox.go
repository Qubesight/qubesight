// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"
)

// The send queue (notification_outbox) screen is paged and time-ranged: a single request returns at most outboxMaxPageSize rows,
// the pages advance by id (keyset: before_id), the total is computed with the same filters. If no range is given the last
// outboxDefaultWindow is shown. Finished rows (sent/given up) are deleted after outboxRetention, hourly, in small
// batches; pending/being-sent rows are never touched.
const (
	outboxDefaultPageSize = 50
	outboxMaxPageSize     = 200
	outboxDefaultWindow   = 7 * 24 * time.Hour
	outboxRetention       = 90 * 24 * time.Hour
	outboxPruneBatch      = 5000
	// outboxPruneMaxBatches is the upper bound of the number of batches to delete in an hourly round (5000 x 200 = 1 million rows); the remainder
	// is left to the next round, the round never takes long.
	outboxPruneMaxBatches = 200
)

// outboxRetentionDays is the retention period in days (shown in the list response and the UI note).
func outboxRetentionDays() int { return int(outboxRetention / (24 * time.Hour)) }

// outboxStatuses are the valid states of a queue row (list filter validation). When the retention period expires only the finished
// ones ('sent', 'dead') are deleted; 'pending' and 'sending' are never deleted.
var outboxStatuses = map[string]bool{"pending": true, "sending": true, "sent": true, "dead": true}

// OutboxQuery are the filters of the queue list. From/To is the range [From, To) on created_at; a zero value is unbounded.
type OutboxQuery struct {
	ChannelID string
	Status    string
	From      time.Time
	To        time.Time
	BeforeID  int64 // if >0 only rows with id < BeforeID (the next page)
	Limit     int   // sayfa boyu; <=0 -> outboxDefaultPageSize, > outboxMaxPageSize -> outboxMaxPageSize
}

// OutboxPage is a page of the queue list.
type OutboxPage struct {
	Items         []OutboxItem `json:"items"`
	Total         int64        `json:"total"`
	NextBeforeID  int64        `json:"next_before_id"`
	HasMore       bool         `json:"has_more"`
	PageSize      int          `json:"page_size"`
	RetentionDays int          `json:"retention_days"`
	From          *time.Time   `json:"from"`
	To            *time.Time   `json:"to"`
}

func clampOutboxPageSize(n int) int {
	if n <= 0 {
		return outboxDefaultPageSize
	}
	if n > outboxMaxPageSize {
		return outboxMaxPageSize
	}
	return n
}

// ListOutboxPage returns the queue from newest to oldest, page by page. Total is the number of rows matching the filters other than before_id.
func (s *NotifyService) ListOutboxPage(ctx context.Context, q OutboxQuery) (OutboxPage, error) {
	page := OutboxPage{Items: []OutboxItem{}, PageSize: clampOutboxPageSize(q.Limit), RetentionDays: outboxRetentionDays()}
	db := s.db()
	if db == nil {
		return page, errNoDB
	}
	if !q.From.IsZero() {
		f := q.From.UTC()
		page.From = &f
	}
	if !q.To.IsZero() {
		t := q.To.UTC()
		page.To = &t
	}
	where := " WHERE 1=1"
	var args []any
	add := func(cond string, v any) {
		args = append(args, v)
		where += fmt.Sprintf(cond, len(args))
	}
	if q.ChannelID != "" {
		add(" AND o.channel_id = $%d", q.ChannelID)
	}
	if q.Status != "" {
		add(" AND o.status = $%d", q.Status)
	}
	if !q.From.IsZero() {
		add(" AND o.created_at >= $%d", q.From)
	}
	if !q.To.IsZero() {
		add(" AND o.created_at < $%d", q.To)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM notification_outbox o`+where, args...).Scan(&page.Total); err != nil {
		return page, err
	}
	if q.BeforeID > 0 {
		add(" AND o.id < $%d", q.BeforeID)
	}
	rows, err := db.QueryContext(ctx, `SELECT o.id, o.channel_id, coalesce(c.name,''), o.kind, o.ref, o.severity, o.status, o.attempts, o.next_attempt_at, o.last_error,
		coalesce(o.payload->>'title',''), coalesce(o.payload->>'title_en',''), o.created_at, o.sent_at, o.recipients FROM notification_outbox o LEFT JOIN notification_channels c ON c.id = o.channel_id`+
		where+fmt.Sprintf(" ORDER BY o.id DESC LIMIT %d", page.PageSize+1), args...)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		it, err := scanOutboxItem(rows)
		if err != nil {
			return page, err
		}
		page.Items = append(page.Items, it)
	}
	if err := rows.Err(); err != nil {
		return page, err
	}
	if len(page.Items) > page.PageSize {
		page.Items = page.Items[:page.PageSize]
		page.HasMore = true
		page.NextBeforeID = page.Items[len(page.Items)-1].ID
	}
	return page, nil
}

func scanOutboxItem(rows *sql.Rows) (OutboxItem, error) {
	var it OutboxItem
	var sent sql.NullTime
	var rcpts []byte
	if err := rows.Scan(&it.ID, &it.ChannelID, &it.Channel, &it.Kind, &it.Ref, &it.Severity, &it.Status, &it.Attempts, &it.NextAt, &it.LastError, &it.Title, &it.TitleEN, &it.CreatedAt, &sent, &rcpts); err != nil {
		return it, err
	}
	it.fillEN()
	_ = json.Unmarshal(rcpts, &it.Recipients)
	if sent.Valid {
		t := sent.Time.UTC()
		it.SentAt = &t
	}
	it.NextAt, it.CreatedAt = it.NextAt.UTC(), it.CreatedAt.UTC()
	return it, nil
}

// PruneOutbox deletes FINISHED ('sent', 'dead') queue rows whose created_at is older than cutoff in batches of outboxPruneBatch;
// returns the number of rows deleted. The state condition is also in the outer DELETE: a row put back for retry meanwhile (returned to pending)
// is eliminated in the READ COMMITTED recheck. The send attempts (notification_attempts) go with FK ON DELETE CASCADE.
func (s *NotifyService) PruneOutbox(ctx context.Context, cutoff time.Time) (int64, error) {
	db := s.db()
	if db == nil {
		return 0, nil
	}
	var total int64
	for i := 0; i < outboxPruneMaxBatches; i++ {
		if ctx.Err() != nil {
			return total, ctx.Err()
		}
		bctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		res, err := db.ExecContext(bctx, `DELETE FROM notification_outbox WHERE id IN (
			SELECT id FROM notification_outbox WHERE status IN ('sent','dead') AND created_at < $1 ORDER BY id LIMIT $2)
			AND status IN ('sent','dead') AND created_at < $1`, cutoff, outboxPruneBatch)
		cancel()
		if err != nil {
			return total, err
		}
		n, _ := res.RowsAffected()
		total += n
		if n < outboxPruneBatch {
			break
		}
	}
	return total, nil
}

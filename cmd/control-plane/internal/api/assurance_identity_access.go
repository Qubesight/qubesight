// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"time"

	"encoding/json"
	"strings"
)

// AccessUser is a user's sign-in summary.
type AccessUser struct {
	Actor       string     `json:"actor"`
	Success     int64      `json:"success"`
	Failed      int64      `json:"failed"`
	IPs         int64      `json:"ips"`
	LastSuccess *time.Time `json:"last_success"`
	LastFailed  *time.Time `json:"last_failed"`
}

// AccessSummary is the summary of sign-ins to QubeSight.
type AccessSummary struct {
	Days           int          `json:"days"`
	Users          []AccessUser `json:"users"`
	RecentFailures []SoDEvent   `json:"recent_failures"`
	Totals         struct {
		Success int64 `json:"success"`
		Failed  int64 `json:"failed"`
		Locked  int64 `json:"lockouts"`
		Idle    int64 `json:"idle_timeouts"`
	} `json:"totals"`
}

// Access summarises the sign-in events from the self-audit chain.
func (s *IdentityService) Access(ctx context.Context, days int) (AccessSummary, error) {
	if days < 1 || days > 365 {
		days = 30
	}
	sum := AccessSummary{Days: days, Users: []AccessUser{}, RecentFailures: []SoDEvent{}}
	db := s.a.pg()
	if db == nil {
		return sum, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT actor,
			count(*) FILTER (WHERE action = 'login_success'), count(*) FILTER (WHERE action = 'login_failed'), count(DISTINCT source_ip),
			max(occurred_at) FILTER (WHERE action = 'login_success'), max(occurred_at) FILTER (WHERE action = 'login_failed')
		FROM audit_events WHERE category = 'auth' AND action IN ('login_success','login_failed') AND occurred_at > NOW() - make_interval(days => $1)
		GROUP BY actor ORDER BY 2 DESC, 3 DESC LIMIT 200`, days)
	if err != nil {
		return sum, err
	}
	defer rows.Close()
	for rows.Next() {
		var u AccessUser
		var ls, lf *time.Time
		if err := rows.Scan(&u.Actor, &u.Success, &u.Failed, &u.IPs, &ls, &lf); err != nil {
			return sum, err
		}
		if ls != nil {
			t := ls.UTC()
			u.LastSuccess = &t
		}
		if lf != nil {
			t := lf.UTC()
			u.LastFailed = &t
		}
		sum.Totals.Success += u.Success
		sum.Totals.Failed += u.Failed
		sum.Users = append(sum.Users, u)
	}
	if err := rows.Err(); err != nil {
		return sum, err
	}
	_ = db.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE action = 'account_locked'), count(*) FILTER (WHERE action = 'session_idle_timeout')
		FROM audit_events WHERE category IN ('account','auth') AND occurred_at > NOW() - make_interval(days => $1)`, days).Scan(&sum.Totals.Locked, &sum.Totals.Idle)
	if fr, err := db.QueryContext(ctx, `SELECT seq, occurred_at, action, outcome, actor, actor_role, target_type, target_id, http_path, details FROM audit_events
		WHERE category = 'auth' AND action = 'login_failed' ORDER BY seq DESC LIMIT 15`); err == nil {
		sum.RecentFailures, _ = scanSoDEvents(fr)
	}
	return sum, nil
}

// SoDEvent is an evidence event from the self-audit chain.
type SoDEvent struct {
	Seq        int64          `json:"seq"`
	OccurredAt time.Time      `json:"occurred_at"`
	Action     string         `json:"action"`
	Outcome    string         `json:"outcome"`
	Actor      string         `json:"actor"`
	ActorRole  string         `json:"actor_role"`
	TargetType string         `json:"target_type"`
	TargetID   string         `json:"target_id"`
	HTTPPath   string         `json:"http_path"`
	Details    map[string]any `json:"details"`
}

func scanSoDEvents(rows interface {
	Next() bool
	Scan(...any) error
	Err() error
	Close() error
}) ([]SoDEvent, error) {
	defer rows.Close()
	out := []SoDEvent{}
	for rows.Next() {
		var e SoDEvent
		var det []byte
		if err := rows.Scan(&e.Seq, &e.OccurredAt, &e.Action, &e.Outcome, &e.Actor, &e.ActorRole, &e.TargetType, &e.TargetID, &e.HTTPPath, &det); err != nil {
			return nil, err
		}
		e.OccurredAt = e.OccurredAt.UTC()
		_ = json.Unmarshal(det, &e.Details)
		// Evidence events contain no password/secret field; the key is still filtered as a defence.
		for k := range e.Details {
			if strings.Contains(strings.ToLower(k), "password") && k != "password_policy" {
				delete(e.Details, k)
			}
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

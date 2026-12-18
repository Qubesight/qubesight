// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"time"

	"github.com/qubesight/control-plane/internal/notify"
)

// Failover event (2.0.139, docs/ALARMS_CLUSTER_SILENCE_AND_HOST.md A4, AM2, AM3). If the cluster's active member changes between two evaluations and the previous
// active member is not active in 2 consecutive evaluations (so that there is no oscillation on readable secondaries) source_cluster_state is updated, an audit record
// source_cluster_failover is written and an informational (low severity, stateless, self-closing after 24 hours) source_cluster_failover alarm is produced.
// The built-in rule is ON, its notification OFF (rule parameter notify=false; AM2): the event is information.

const failoverDebounce = 2

type clusterStateRow struct {
	ClusterID    int64
	Exists       bool
	Active       string
	Previous     string
	Since        time.Time
	Pending      string
	PendingCount int
}

// nextFailoverState (pure): gives the cluster's new state and whether there was a failover. memberStates: the member states in this evaluation.
func nextFailoverState(st clusterStateRow, ch ClusterHealth, memberStates map[string]string, now time.Time) (next clusterStateRow, failover, changed bool) {
	next = st
	next.ClusterID = ch.ID
	cur := ""
	if ch.State == "ok" {
		cur = ch.ActiveAsset
	}
	if cur == "" {
		return next, false, false // the cluster is silent / not active: the trace stays as it is
	}
	if !st.Exists || st.Active == "" {
		next.Exists, next.Active, next.Since, next.Pending, next.PendingCount = true, cur, now, "", 0
		return next, false, true
	}
	if cur == st.Active {
		if st.Pending != "" || st.PendingCount != 0 {
			next.Pending, next.PendingCount = "", 0
			return next, false, true
		}
		return next, false, false
	}
	// If the previous active member is still talking (readable secondary, active/active) it is not a failover: only "newest" changed.
	if memberStates[st.Active] == memberActive {
		if st.Pending != "" || st.PendingCount != 0 {
			next.Pending, next.PendingCount = "", 0
			return next, false, true
		}
		return next, false, false
	}
	if st.Pending == cur {
		next.PendingCount = st.PendingCount + 1
	} else {
		next.Pending, next.PendingCount = cur, 1
	}
	if next.PendingCount >= failoverDebounce {
		next.Previous, next.Active, next.Since, next.Pending, next.PendingCount = st.Active, cur, now, "", 0
		return next, true, true
	}
	return next, false, true
}

func loadClusterStates(ctx context.Context, db *sql.DB) (map[int64]clusterStateRow, error) {
	out := map[int64]clusterStateRow{}
	rows, err := db.QueryContext(ctx, `SELECT cluster_id, active_asset, previous_asset, since, pending_asset, pending_count FROM source_cluster_state`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var s clusterStateRow
		if err := rows.Scan(&s.ClusterID, &s.Active, &s.Previous, &s.Since, &s.Pending, &s.PendingCount); err != nil {
			return nil, err
		}
		s.Exists, s.Since = true, s.Since.UTC()
		out[s.ClusterID] = s
	}
	return out, rows.Err()
}

func saveClusterState(ctx context.Context, db *sql.DB, s clusterStateRow) error {
	_, err := db.ExecContext(ctx, `INSERT INTO source_cluster_state (cluster_id, active_asset, since, previous_asset, pending_asset, pending_count)
		VALUES ($1,$2,$3,$4,$5,$6) ON CONFLICT (cluster_id) DO UPDATE SET active_asset = EXCLUDED.active_asset, since = EXCLUDED.since,
		previous_asset = EXCLUDED.previous_asset, pending_asset = EXCLUDED.pending_asset, pending_count = EXCLUDED.pending_count`,
		s.ClusterID, s.Active, s.Since, s.Previous, s.Pending, s.PendingCount)
	return err
}

func failoverMatch(ch ClusterHealth, s clusterStateRow) Match {
	at := s.Since.UTC()
	return Match{
		Fingerprint: fmt.Sprintf("failover|%d|%d", ch.ID, at.Unix()),
		Title:       fmt.Sprintf("%s: etkin üye %s → %s", ch.Name, s.Previous, s.Active),
		Summary: fmt.Sprintf("%s kümesinin etkin üyesi %s iken %s oldu (%s; önceki üye art arda %d değerlendirmede etkin değildi). Bilgi amaçlıdır; kümenin kayıtları yeni üyeden gelmeye devam ediyor.",
			ch.Name, s.Previous, s.Active, fmtTimeTR(&at), failoverDebounce),
		TitleEN: fmt.Sprintf("%s: active member changed from %s to %s", ch.Name, s.Previous, s.Active),
		SummaryEN: fmt.Sprintf("The active member of cluster %s changed from %s to %s (%s; the previous member was not active in %d evaluations in a row). This is information; the cluster's records keep arriving from the new member.",
			ch.Name, s.Previous, s.Active, fmtTimeEN(&at), failoverDebounce),
		Severity: "low", Count: 1,
		Evidence: map[string]any{"cluster_id": ch.ID, "cluster": ch.Name, "from": s.Previous, "to": s.Active, "at": at.Format(time.RFC3339)},
		Fields: []notify.Field{{Name: "Küme", Value: ch.Name, ValueEN: ch.Name}, {Name: "Önceki etkin üye", Value: s.Previous, NameEN: "Previous active member"},
			{Name: "Yeni etkin üye", Value: s.Active, NameEN: "New active member"}},
	}
}

// evalSourceClusterFailover: produces the cluster failover events (stateless). In a dry run no state is written.
func evalSourceClusterFailover(ctx context.Context, e *AlertEngine, ec evalContext) (evalResult, error) {
	db := e.pg()
	if db == nil || e.gm == nil || e.gm.Repo == nil || e.gm.Repo.Conn == nil {
		return evalResult{}, nil
	}
	params := map[string]any{}
	if r, err := e.GetRule(ctx, "source-silence"); err == nil {
		params = r.Params
	}
	rep, err := e.ComputeAssetHealth(ctx, params)
	if err != nil {
		return evalResult{}, err
	}
	if len(rep.Clusters) == 0 || rep.Mode != "live" {
		return evalResult{}, nil // in archive mode the "active member" is the last moment of the history, not counted as a failover
	}
	states, err := loadClusterStates(ctx, db)
	if err != nil {
		return evalResult{}, err
	}
	now := time.Now().UTC()
	var ms []Match
	for _, ch := range rep.Clusters {
		ms2 := map[string]string{}
		for _, m := range ch.Members {
			ms2[m.Asset] = m.MemberState
		}
		next, failover, changed := nextFailoverState(states[ch.ID], ch, ms2, now)
		if !changed || ec.DryRun {
			if failover {
				ms = append(ms, failoverMatch(ch, next))
			}
			continue
		}
		if err := saveClusterState(ctx, db, next); err != nil {
			return evalResult{}, err
		}
		if failover {
			ms = append(ms, failoverMatch(ch, next))
			if e.audit != nil {
				e.audit.Enqueue(AuditEvent{Category: AuditCatConfig, Action: "source_cluster_failover", Outcome: "success", Severity: "info", Actor: "system", ActorRole: "system",
					AuthMethod: "system", TargetType: "source_cluster", TargetID: strconv.FormatInt(ch.ID, 10),
					Details: map[string]any{"cluster": ch.Name, "from": next.Previous, "to": next.Active, "at": next.Since.Format(time.RFC3339)}})
			}
		}
	}
	return evalResult{Matches: ms}, nil
}

// ruleNotifies (AM2): the source_cluster_failover rule sends a notification only if notify=true. In other rules an empty channel list means "all channels"
// as before.
func ruleNotifies(rule AlertRule) bool {
	if rule.Kind == "source_cluster_failover" {
		return pBool(rule.Params, "notify", false)
	}
	return true
}

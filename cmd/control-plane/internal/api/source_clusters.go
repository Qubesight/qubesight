// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"

	"fmt"
	"net"

	"sort"

	"strings"
	"time"

	"github.com/lib/pq"

	"github.com/qubesight/control-plane/internal/humantime"
	"github.com/qubesight/control-plane/internal/notify"
)

// Source clusters (2.0.139, docs/ALARMS_CLUSTER_SILENCE_AND_HOST.md Section A). The passive node of an active/passive database installation (SQL Server Always On secondary,
// Windows failover cluster node, standby server) no longer produces a "no logs from the source" alarm: the cluster is a single logical source,
// the alarm fires only when all members are silent (a single alarm, silence|cluster:<id>) or when a member's login heartbeat path is seen to be broken.
// The model is in migration 094 (source_clusters, source_cluster_members, source_cluster_state). The member name is the asset name of source health (assetExpr).

// SourceCluster is a source cluster.
type SourceCluster struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	Note      string    `json:"note"`
	Members   []string  `json:"members"`
	CreatedBy string    `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	// ActiveAsset / Since / PreviousAsset: the last known active member (failover trace; source_cluster_state).
	ActiveAsset   string     `json:"active_asset,omitempty"`
	Since         *time.Time `json:"since,omitempty"`
	PreviousAsset string     `json:"previous_asset,omitempty"`
}

// AssetCluster is the cluster summary in the source health row (A7).
type AssetCluster struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	ActiveAsset string `json:"active_asset"`
	State       string `json:"state"` // ok | silent | inactive
}

// ClusterHealth is the source health of a cluster (at report level; silence alarm and screen header).
type ClusterHealth struct {
	ID            int64                 `json:"id"`
	Name          string                `json:"name"`
	State         string                `json:"state"` // ok | silent | inactive
	ActiveAsset   string                `json:"active_asset"`
	LastEvent     *time.Time            `json:"last_event,omitempty"`
	SilentMinutes int64                 `json:"silent_minutes"`
	ExpectedMax   int64                 `json:"expected_max_silence_minutes"`
	Sparse        bool                  `json:"sparse"`
	QuietProven   bool                  `json:"quiet_proven,omitempty"`
	Members       []ClusterMemberHealth `json:"members"`
}

// ClusterMemberHealth is the summary of a cluster member.
type ClusterMemberHealth struct {
	Asset       string     `json:"asset"`
	MemberState string     `json:"member_state"`
	LastEvent   *time.Time `json:"last_event,omitempty"`
}

const (
	memberActive   = "active"
	memberPassive  = "passive"
	memberSilent   = "silent"
	clusterMaxSize = 16
)

// clusterMemberRefused: assets that cannot be members (the stream itself, restore from archive, history import).
func clusterMemberRefused(asset string) bool {
	for _, p := range []string{"kafka:", "eventhub:", "kinesis:", "restore:", "backfill:"} {
		if strings.HasPrefix(asset, p) {
			return true
		}
	}
	return false
}

// ---- depo ----

func loadSourceClusters(ctx context.Context, db *sql.DB) ([]SourceCluster, error) {
	out := []SourceCluster{}
	if db == nil {
		return out, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT c.id, c.name, c.note, c.created_by, c.created_at, c.updated_at,
		COALESCE(s.active_asset, ''), s.since, COALESCE(s.previous_asset, ''),
		COALESCE((SELECT array_agg(m.asset ORDER BY m.asset) FROM source_cluster_members m WHERE m.cluster_id = c.id), '{}')
		FROM source_clusters c LEFT JOIN source_cluster_state s ON s.cluster_id = c.id ORDER BY c.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var c SourceCluster
		var since sql.NullTime
		var members pq.StringArray
		if err := rows.Scan(&c.ID, &c.Name, &c.Note, &c.CreatedBy, &c.CreatedAt, &c.UpdatedAt, &c.ActiveAsset, &since, &c.PreviousAsset, &members); err != nil {
			return nil, err
		}
		if since.Valid && c.ActiveAsset != "" {
			t := since.Time.UTC()
			c.Since = &t
		}
		c.Members = []string(members)
		if c.Members == nil {
			c.Members = []string{}
		}
		c.CreatedAt, c.UpdatedAt = c.CreatedAt.UTC(), c.UpdatedAt.UTC()
		out = append(out, c)
	}
	return out, rows.Err()
}

var errClusterNotFound = errL("küme bulunamadı", "cluster not found")

// ---- member states (a single additional pass inside ComputeAssetHealth; no new query per asset) ----

// silenceParams are the parameters of the expected silence formula of the source-silence rule.
type silenceParams struct {
	MinSilence, SparseHours, Mult, MinActive int
}

// expectedSilence gives the longest expected silence (minutes) from the hourly series, the p95 gap and the sparsity information. hours is ordered and unique.
func expectedSilence(hours []uint32, sp silenceParams) (expected, p95 int64, sparse bool) {
	var gaps []int64
	for i := 1; i < len(hours); i++ {
		gaps = append(gaps, int64(hours[i]-hours[i-1])/60)
	}
	sort.Slice(gaps, func(i, j int) bool { return gaps[i] < gaps[j] })
	if len(gaps) > 0 {
		p95 = gaps[(len(gaps)*95)/100%len(gaps)]
	}
	sparse = len(hours) < sp.MinActive
	if sparse {
		return int64(sp.SparseHours) * 60, p95, true
	}
	expected = int64(sp.MinSilence)
	if v := int64(sp.Mult) * (p95 + 60); v > expected {
		expected = v
	}
	return expected, p95, false
}

// unionHours is the ordered union of the hour series.
func unionHours(series ...[]uint32) []uint32 {
	seen := map[uint32]bool{}
	var out []uint32
	for _, s := range series {
		for _, h := range s {
			if !seen[h] {
				seen[h] = true
				out = append(out, h)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func talking(status string) bool { return status == "ok" || status == "sparse_ok" }

// applySourceClusters determines the state of the cluster members (pure function). A2:
//   - The cluster's expected silence is found by applying the rule's formula to the UNION of the members' hourly series (the cluster is a single
//     logical source that moves between nodes; a failover does not look like a rhythm change).
//   - If the cluster is alive (not silent by the union series or at least one member is ok/sparse_ok on its own): the talking members are "active" (the newest is the cluster's active
//     member), the silent members "passive" (state passive; they produce no alarm with source_silence).
//   - If the cluster is silent: all counted members are "silent"; the single alarm belongs to the cluster (evalSourceSilence).
//   - historical / inactive members keep their meaning and do not keep the cluster "alive".
func applySourceClusters(assets []AssetHealth, clusters []SourceCluster, hours map[string][]uint32, ref time.Time, sp silenceParams) []ClusterHealth {
	if len(clusters) == 0 {
		return nil
	}
	idx := map[string]int{}
	for i := range assets {
		idx[assets[i].Asset] = i
	}
	var out []ClusterHealth
	for _, c := range clusters {
		ch := ClusterHealth{ID: c.ID, Name: c.Name, State: "inactive", Members: []ClusterMemberHealth{}}
		var present, counted []int
		for _, m := range c.Members {
			if i, ok := idx[m]; ok {
				present = append(present, i)
				if s := assets[i].Status; s != "historical" && s != "inactive" {
					counted = append(counted, i)
				}
			}
		}
		if len(counted) > 0 {
			var newest time.Time
			var series [][]uint32
			anyTalking := false
			for _, i := range counted {
				a := &assets[i]
				if a.LastEvent != nil && a.LastEvent.After(newest) {
					newest = *a.LastEvent
				}
				series = append(series, hours[a.Asset])
				anyTalking = anyTalking || talking(a.Status)
			}
			exp, _, sparse := expectedSilence(unionHours(series...), sp)
			silent := int64(0)
			if !newest.IsZero() {
				silent = int64(ref.Sub(newest).Minutes())
				if silent < 0 {
					silent = 0
				}
				nt := newest
				ch.LastEvent = &nt
			}
			ch.SilentMinutes, ch.ExpectedMax, ch.Sparse = silent, exp, sparse
			alive := anyTalking || (!newest.IsZero() && silent <= exp)
			if alive {
				ch.State = "ok"
				// Active member: the newest of those talking; if none talks on its own (alive by the cluster rhythm) the member with the newest events.
				active := -1
				for _, i := range counted {
					a := &assets[i]
					if anyTalking && !talking(a.Status) {
						continue
					}
					if active < 0 || (a.LastEvent != nil && (assets[active].LastEvent == nil || a.LastEvent.After(*assets[active].LastEvent))) {
						active = i
					}
				}
				for _, i := range counted {
					a := &assets[i]
					if talking(a.Status) || (!anyTalking && i == active) {
						if !talking(a.Status) {
							a.Status = "ok"
							if sparse {
								a.Status = "sparse_ok"
							}
						}
						a.MemberState = memberActive
						a.AuditOffSuspect = false
						continue
					}
					a.Status, a.MemberState, a.AuditOffSuspect = "passive", memberPassive, false
				}
				if active >= 0 {
					ch.ActiveAsset = assets[active].Asset
				}
			} else {
				ch.State = "silent"
				for _, i := range counted {
					a := &assets[i]
					a.Status, a.MemberState = "silent", memberSilent
					a.AuditOffSuspect = !sparse
				}
			}
		}
		for _, i := range present {
			a := &assets[i]
			if a.MemberState == "" {
				a.MemberState = a.Status // historical / inactive
			}
			a.Cluster = &AssetCluster{ID: c.ID, Name: c.Name, State: ch.State}
			ch.Members = append(ch.Members, ClusterMemberHealth{Asset: a.Asset, MemberState: a.MemberState, LastEvent: a.LastEvent})
		}
		for _, i := range present {
			assets[i].Cluster.ActiveAsset = ch.ActiveAsset
		}
		out = append(out, ch)
	}
	return out
}

// ---- suggestions (A6) ----

const settingClusterDismissed = "source_cluster_dismissed"

// ---- HTTP (A7: write administrator, read all reader roles; audit record; bilingual error) ----

// clusterSilenceMatch: the single alarm of a cluster all of whose members are silent (A2).
func clusterSilenceMatch(c ClusterHealth, mode string) Match {
	silent, expected := humanSpan(c.SilentMinutes), humanSpan(c.ExpectedMax)
	lastTR, lastEN, last := "-", "-", ""
	if c.LastEvent != nil {
		last = c.LastEvent.UTC().Format(time.RFC3339)
		lastTR, lastEN = humantime.DateTime(c.LastEvent.UTC(), "tr")+" UTC", humantime.DateTime(c.LastEvent.UTC(), "en")+" UTC"
	}
	var members []map[string]any
	var listTR, listEN []string
	for _, m := range c.Members {
		ts, tTR, tEN := "", "-", "-"
		if m.LastEvent != nil {
			ts = m.LastEvent.UTC().Format(time.RFC3339)
			tTR, tEN = humantime.DateTime(m.LastEvent.UTC(), "tr"), humantime.DateTime(m.LastEvent.UTC(), "en")
		}
		members = append(members, map[string]any{"asset": m.Asset, "member_state": m.MemberState, "last_event": ts})
		listTR = append(listTR, m.Asset+" (son kayıt "+tTR+")")
		listEN = append(listEN, m.Asset+" (last record "+tEN+")")
	}
	return Match{
		Fingerprint: fmt.Sprintf("silence|cluster:%d", c.ID),
		Title:       "Küme sessiz: " + c.Name + " (hiçbir üyeden kayıt gelmiyor)",
		Summary: fmt.Sprintf("%s kümesinin hiçbir üyesinden %s kayıt gelmiyor. Son kayıt: %s (kümenin beklenen en uzun sessizliği %s). Üyeler: %s.",
			c.Name, silent.trSince(), lastTR, expected.TR, strings.Join(listTR, ", ")),
		TitleEN: "Cluster silent: " + c.Name + " (no member is sending records)",
		SummaryEN: fmt.Sprintf("No member of cluster %s has sent records for %s. Last record: %s (the cluster's longest expected silence %s). Members: %s.",
			c.Name, silent.EN, lastEN, expected.EN, strings.Join(listEN, ", ")),
		Count: 1,
		Evidence: map[string]any{"cluster_id": c.ID, "cluster": c.Name, "members": members, "last_event": last, "silent_minutes": c.SilentMinutes,
			"expected_max_minutes": c.ExpectedMax, "sparse": c.Sparse, "mode": mode},
		Fields: []notify.Field{{Name: "Küme", Value: c.Name, ValueEN: c.Name},
			{Name: "Sessizlik", Value: fmt.Sprintf("%s (beklenen ≤ %s)", silent.TR, expected.TR), ValueEN: fmt.Sprintf("%s (expected ≤ %s)", silent.EN, expected.EN)},
			{Name: "Üyeler", Value: strings.Join(listTR, ", "), ValueEN: strings.Join(listEN, ", ")}},
	}
}

// agentDownQuietHosts: quiet servers for the Guardium agent_down "not sending data" suppression (lowercase full name and short name): the passive members of a cluster that has an active
// member (A5) and sources with a healthy login heartbeat (B4). The address of the heartbeat target counts as an alias of the asset.
func (e *AlertEngine) agentDownQuietHosts(ctx context.Context) map[string]bool {
	db := e.pg()
	out := loginHeartbeatHealthyAssets(ctx, db)
	if db == nil {
		return out
	}
	var n int
	if db.QueryRowContext(ctx, `SELECT count(*) FROM source_cluster_members`).Scan(&n) != nil || n == 0 {
		return out
	}
	params := map[string]any{}
	if r, err := e.GetRule(ctx, "source-silence"); err == nil {
		params = r.Params
	}
	rep, err := e.ComputeAssetHealth(ctx, params)
	if err != nil {
		return out
	}
	alias := map[string][]string{}
	if ts, err := loadHeartbeatTargets(ctx, db, time.Now().UTC()); err == nil {
		for _, t := range ts {
			alias[t.Asset] = append(alias[t.Asset], t.Host)
		}
	}
	for _, a := range rep.Assets {
		if a.Status != "passive" || a.Cluster == nil || a.Cluster.ActiveAsset == "" {
			continue
		}
		for _, n := range append([]string{a.Asset}, alias[a.Asset]...) {
			n = strings.ToLower(strings.TrimSpace(n))
			out[n] = true
			if net.ParseIP(n) == nil {
				out[shortHost(n)] = true
			}
		}
	}
	return out
}

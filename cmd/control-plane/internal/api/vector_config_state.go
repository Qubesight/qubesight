// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"log"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/notify"
)

// Per-node "Vector did not load the configuration" state (2.0.103).
//
// Problem (lab, 2026-11-18): every round the alarm engine runs on whichever control-plane in the cluster takes the lock and can probe only that node's Vector
// (the metrics endpoint is open only on the container network). While node-2's Vector was on the old configuration the round opened an alarm on node-2, the next round
// on node-1 said "no problem" and closed it: it opened/closed every 30 s with a notification at every opening (16 alarms, 16 notifications in the 2.0.103 lab test).
//
// Solution: every control-plane probes its own node's Vector every 30 s and writes the result to system_settings with the key "vector_cfg:<node>"
// (the same method as the worker heartbeat); it does not write a problem without seeing two "not loaded" in a row. The alarm engine, whichever node it runs on,
// reads the last 3 minutes of state of all nodes and produces a separate fingerprint per node (component|vector-config@<node>).

const (
	settingVectorCfgPrefix = "vector_cfg:"
	vectorCfgEvery         = 30 * time.Second
	vectorCfgFresh         = 3 * time.Minute
	vectorCfgKeep          = 24 * time.Hour
)

var vectorCfgKeyPattern = strings.ReplaceAll(settingVectorCfgPrefix, "_", `\_`) + "%"

type vectorCfgState struct {
	Node  string    `json:"node"`
	At    time.Time `json:"at"`
	Stale bool      `json:"stale"` // not loaded in two consecutive probes
	TR    string    `json:"tr,omitempty"`
	EN    string    `json:"en,omitempty"`
}

// vectorCfgNode is the node name of this control-plane (may be empty on a single server: the host name).
func vectorCfgNode() string {
	if n := strings.TrimSpace(os.Getenv("QUBESIGHT_NODE_NAME")); n != "" {
		return n
	}
	h, _ := os.Hostname()
	return h
}

// startVectorConfigBeat writes this node's Vector state (on every control-plane).
func (a *Assurance) startVectorConfigBeat(ctx context.Context) {
	db := a.pg()
	if db == nil {
		return
	}
	node := vectorCfgNode()
	fails := 0
	beat := func() {
		st := vectorCfgState{Node: node, At: time.Now().UTC()}
		if p, bad := vectorConfigNotLoaded(ctx, vectorConfigPath()); bad {
			fails++
			if fails >= 2 {
				st.Stale, st.TR, st.EN = true, p.TR, p.EN
			}
		} else {
			fails = 0
		}
		writeVectorCfgState(ctx, db, st)
	}
	go func() {
		beat()
		t := time.NewTicker(vectorCfgEvery)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				beat()
			}
		}
	}()
}

func writeVectorCfgState(ctx context.Context, db *sql.DB, st vectorCfgState) {
	raw, _ := json.Marshal(st)
	wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := db.ExecContext(wctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, settingVectorCfgPrefix+st.Node, string(raw)); err != nil && ctx.Err() == nil {
		log.Printf("[vector] could not write the configuration state: %v", err)
		return
	}
	_, _ = db.ExecContext(wctx, `DELETE FROM system_settings WHERE key LIKE $1 AND updated_at < NOW() - make_interval(secs => $2)`,
		vectorCfgKeyPattern, vectorCfgKeep.Seconds())
}

func readVectorCfgStates(ctx context.Context, db *sql.DB) ([]vectorCfgState, error) {
	if db == nil {
		return nil, errNoDB
	}
	rows, err := db.QueryContext(ctx, `SELECT value FROM system_settings WHERE key LIKE $1`, vectorCfgKeyPattern)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []vectorCfgState
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var s vectorCfgState
		if json.Unmarshal(raw, &s) == nil && !s.At.IsZero() {
			out = append(out, s)
		}
	}
	return out, rows.Err()
}

// vectorConfigMatches produces a separate alarm match for every node that wrote "not loaded" in the last 3 minutes. Old records (the node is down or its
// control-plane stopped) are not counted: if nobody is probing Vector this alarm does not decide (node loss is the job of other alarms).
func vectorConfigMatches(states []vectorCfgState, now time.Time) []Match {
	sort.Slice(states, func(i, j int) bool { return states[i].Node < states[j].Node })
	var ms []Match
	for _, s := range states {
		if !s.Stale || now.Sub(s.At) > vectorCfgFresh {
			continue
		}
		fp, title, titleEN := "component|vector-config", "Bileşen riskli: Vector yeni yapılandırmayı yüklemedi", "Component at risk: Vector did not load its new configuration"
		if s.Node != "" {
			fp += "@" + s.Node
			title += " (" + s.Node + ")"
			titleEN += " (" + s.Node + ")"
		}
		ms = append(ms, Match{
			Fingerprint: fp, Title: title, Summary: s.TR, TitleEN: titleEN, SummaryEN: s.EN, Count: 1,
			Evidence: map[string]any{"component": "vector", "check": "config_loaded", "node": s.Node, "observed_at": s.At},
			Fields: []notify.Field{{Name: "Bileşen", Value: "Vector", ValueEN: "Vector"}, {Name: "Düğüm", Value: s.Node, ValueEN: s.Node},
				{Name: "Sorun", Value: s.TR, ValueEN: s.EN}},
		})
	}
	return ms
}

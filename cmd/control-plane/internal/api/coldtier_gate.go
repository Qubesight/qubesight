// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"
)

// Version gate (2.0.138, third review: rolling upgrade). The cold tier's late-row / quarantine work changes the schema (088-090) and the round's behaviour: if an old binary runs its own
// (old) round against this schema it does not know the new decisions (approval, quarantine) and can seal a day. The gate does two things:
//
//  1. SCHEMA GATE: system_settings 'cold_tier_gate' = the lowest version. Every node running this code compares its own version with the gate's version BEFORE the round (while holding the cluster lock);
//     if it is older than the gate's version it SKIPS the round and the reason is visible in the status. Only the node that will run the round raises the gate (it never lowers it).
//  2. MIXED VERSIONS: a new node about to start the round does not run it if it sees another node that wrote a heartbeat within the last coldGateOldNodeWindow and whose version is OLDER than required, and it
//     says so in the status ("waiting until node X is upgraded"): the old node's heartbeat is fresh in this window, i.e. the old round may run; two versions do not run rounds on the same schema.
//
// LIMIT (honest): a binary that does not know this gate (versions BEFORE the gate) cannot be stopped by itself; the only defence against it is (2) and that the upgrade finishes the nodes in sequence but quickly. If the old node's heartbeat window (coldGateOldNodeWindow) has passed the new node runs the round; if the old node comes back later it may run its old round - this is exactly the behaviour
// before this version (the schema only adds), but it does not see the new quarantine decisions. docs/IMMUTABLE_ARCHIVE.md "Version gate and rolling upgrade".

const (
	// coldTierMinVersion: the lowest product version belonging to this schema/behaviour generation of the cold-tier round.
	coldTierMinVersion    = "2.0.138"
	settingColdGate       = "cold_tier_gate"       // {"min_version": "..."}
	settingColdGateState  = "cold_tier_gate_state" // last skip reason (status screen)
	coldGateOldNodeWindow = 15 * time.Minute
)

// ColdVersionGate is the state showing that the round was skipped because of the version gate.
type ColdVersionGate struct {
	Required  string    `json:"required"`
	Running   string    `json:"running"`
	Reason    string    `json:"reason"`
	ReasonEN  string    `json:"reason_en"`
	WaitingOn []string  `json:"waiting_on,omitempty"` // mixed versions: the nodes expected to be upgraded (name@version)
	At        time.Time `json:"at"`
}

// parseVersion converts the version "2.0.138" (and suffixes like "-rc1", "+meta") into numbers; ok=false if it cannot be parsed.
func parseVersion(v string) ([]int, bool) {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if i := strings.IndexAny(v, "-+ "); i >= 0 {
		v = v[:i]
	}
	if v == "" {
		return nil, false
	}
	var out []int
	for _, p := range strings.Split(v, ".") {
		n, err := strconv.Atoi(p)
		if err != nil {
			return nil, false
		}
		out = append(out, n)
	}
	return out, true
}

// versionBelow: is a STRICTLY older than b? An unparsable version (dev build, empty) counts as unknown: if unknownOld=true it is old, otherwise it is NOT old.
func versionBelow(a, b string, unknownOld bool) bool {
	pa, oka := parseVersion(a)
	pb, okb := parseVersion(b)
	if !oka || !okb {
		return unknownOld && !oka && okb
	}
	for i := 0; i < len(pa) || i < len(pb); i++ {
		var x, y int
		if i < len(pa) {
			x = pa[i]
		}
		if i < len(pb) {
			y = pb[i]
		}
		if x != y {
			return x < y
		}
	}
	return false
}

// versionGate is called before the round (while holding the cluster lock); true: this round MUST BE SKIPPED (the reason is in the status). Only the node that will run the round raises the gate.
func (s *ColdTierService) versionGate(ctx context.Context) (skip bool) {
	db := s.db()
	if db == nil {
		return false
	}
	id := s.identity()
	running := id.Version
	required := coldTierMinVersion
	var raw []byte
	stored := ""
	if db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, settingColdGate).Scan(&raw) == nil {
		var g struct {
			MinVersion string `json:"min_version"`
		}
		if json.Unmarshal(raw, &g) == nil {
			stored = g.MinVersion
			if versionBelow(required, g.MinVersion, false) {
				required = g.MinVersion
			}
		}
	}
	// 1) schema gate: if this binary is older than the schema requires it does not run the round. A build with an unknown version (dev) passes.
	if versionBelow(running, required, false) {
		s.noteGate(ctx, ColdVersionGate{Required: required, Running: running,
			Reason:   fmt.Sprintf("bu düğümün sürümü (%s) soğuk katman şemasının gerektirdiği en düşük sürümden (%s) eski: bu düğümde soğuk katman turu çalıştırılmıyor, düğümü yükseltin", running, required),
			ReasonEN: fmt.Sprintf("this node's version (%s) is older than the minimum version the cold-tier schema requires (%s): the cold-tier cycle does not run on this node, upgrade it", running, required)})
		return true
	}
	// 2) mixed versions: is there another node (excluding my own record) that wrote a heartbeat recently and whose version is older than required?
	rows, _ := s.runnerRows(ctx)
	var waiting []string
	for _, r := range rows {
		if r.ID == id.ID || s.now().Sub(r.At) > coldGateOldNodeWindow {
			continue
		}
		if r.Version == "" || versionBelow(r.Version, required, false) {
			name := r.Node
			if name == "" {
				name = r.Host
			}
			waiting = append(waiting, fmt.Sprintf("%s@%s", name, orStr(r.Version, "?")))
		}
	}
	if len(waiting) > 0 {
		s.noteGate(ctx, ColdVersionGate{Required: required, Running: running, WaitingOn: waiting,
			Reason:   fmt.Sprintf("sürümü eski %s hâlâ çalışıyor (%s): iki sürüm aynı şemada soğuk katman turu çalıştırmaz; %s yükseltilene dek tur bekliyor", pluralWord(len(waiting), "düğüm", "düğümler"), strings.Join(waiting, ", "), pluralWord(len(waiting), "o düğüm", "o düğümler")),
			ReasonEN: fmt.Sprintf("%s still running (%s): two versions do not run the cold-tier cycle on the same schema; the cycle waits until %s upgraded", pluralWord(len(waiting), "an older-version node is", "older-version nodes are"), strings.Join(waiting, ", "), pluralWord(len(waiting), "that node is", "those nodes are"))})
		return true
	}
	// The round will run: raise the gate to this version (never lower it) and clear the old skip state.
	if stored == "" || versionBelow(stored, coldTierMinVersion, false) {
		_, _ = db.ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, jsonb_build_object('min_version', $2::text), NOW())
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, settingColdGate, coldTierMinVersion)
	}
	s.clearGate(ctx)
	return false
}

func (s *ColdTierService) noteGate(ctx context.Context, g ColdVersionGate) {
	g.At = s.now().UTC()
	s.mu.Lock()
	first := s.gateLogged != g.Reason
	s.gateLogged = g.Reason
	s.mu.Unlock()
	if first {
		log.Printf("[coldtier] round skipped (version gate): %s", g.Reason)
	}
	raw, _ := json.Marshal(g)
	_, _ = s.db().ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, settingColdGateState, string(raw))
}

func (s *ColdTierService) clearGate(ctx context.Context) {
	s.mu.Lock()
	s.gateLogged = ""
	s.mu.Unlock()
	_, _ = s.db().ExecContext(ctx, `DELETE FROM system_settings WHERE key = $1`, settingColdGateState)
}

// loadGate is the last skip reason (nil if none); one older than 30 minutes is not shown.
func (s *ColdTierService) loadGate(ctx context.Context) *ColdVersionGate {
	var raw []byte
	if s.db() == nil || s.db().QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, settingColdGateState).Scan(&raw) != nil {
		return nil
	}
	var g ColdVersionGate
	if json.Unmarshal(raw, &g) != nil || g.Reason == "" || s.now().Sub(g.At) > 30*time.Minute {
		return nil
	}
	return &g
}

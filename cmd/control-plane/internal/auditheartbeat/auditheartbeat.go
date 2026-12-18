// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package auditheartbeat is the shared record format of the "audit log stopped" signal (2.0.115).
//
// The worker notes, per monitored self-managed audit source (server), when ANY record of that source's audit log was last seen: stored events
// AND records that are deliberately not stored (the server's own housekeeping such as Percona 8.0 "Ping", start/stop records, implicit rows).
// The control plane reads the same rows to decide whether the source's audit log has stopped. Storage is PostgreSQL system_settings (key
// "audit_heartbeat/<asset>", one small JSON row per source) and one pipeline row ("audit_heartbeat_pipeline"); no migration.
package auditheartbeat

import (
	"crypto/sha256"
	"encoding/hex"
	"time"
)

const (
	// KeyPrefix is the system_settings key prefix of one source's record.
	KeyPrefix = "audit_heartbeat/"
	// PipelineKey is the system_settings key of the "worker is consuming" marker.
	PipelineKey = "audit_heartbeat_pipeline"
	// HistoryHours is how far back the per-hour largest gap is kept (the "typical gap" window).
	HistoryHours = 24
	// PipelineStale: a worker marker older than this means the pipeline itself was not running; silence timers restart from the new start.
	PipelineStale = 2 * time.Minute
)

// Record is the heartbeat state of one source.
type Record struct {
	Asset  string `json:"asset"`
	Engine string `json:"engine,omitempty"`
	// First: when the source was first seen (never moves later); Last: the newest record seen (worker clock, UTC).
	First time.Time `json:"first"`
	Last  time.Time `json:"last"`
	// Gaps: per UTC hour (unix seconds of the hour start) the largest gap in seconds between two consecutive observations of this source.
	Gaps map[int64]int64 `json:"gaps,omitempty"`
	// Login (2.0.139): the newest login-heartbeat record seen for this source (QubeSight's own failed login, user qubesightheartbeat,
	// docs/ALARMS_CLUSTER_SILENCE_AND_HOST.md B3). It is kept apart on purpose (AM7): it never moves Last, never adds to Gaps and never sets
	// First, so the "audit log stopped" rule, which reads Last only, can neither be armed nor fired by switching a heartbeat on or off.
	Login time.Time `json:"login,omitempty"`
}

// Key is the system_settings key for an asset (varchar(128): long names are shortened with a hash).
func Key(asset string) string {
	if len(KeyPrefix)+len(asset) <= 128 {
		return KeyPrefix + asset
	}
	h := sha256.Sum256([]byte(asset))
	return KeyPrefix + asset[:128-len(KeyPrefix)-17] + "~" + hex.EncodeToString(h[:8])
}

// Merge combines two states of the same source (two workers, or memory and stored): earliest First, newest Last, per-hour maximum gap;
// hours older than the history window are dropped.
func Merge(a, b Record, now time.Time) Record {
	out := Record{Asset: a.Asset, Engine: a.Engine, First: a.First, Last: a.Last, Gaps: map[int64]int64{}}
	if out.Asset == "" {
		out.Asset = b.Asset
	}
	if out.Engine == "" {
		out.Engine = b.Engine
	}
	if out.First.IsZero() || (!b.First.IsZero() && b.First.Before(out.First)) {
		out.First = b.First
	}
	if b.Last.After(out.Last) {
		out.Last = b.Last
	}
	out.Login = a.Login
	if b.Login.After(out.Login) {
		out.Login = b.Login
	}
	cut := now.UTC().Truncate(time.Hour).Add(-HistoryHours * time.Hour).Unix()
	for _, m := range []map[int64]int64{a.Gaps, b.Gaps} {
		for h, g := range m {
			if h >= cut && g > out.Gaps[h] {
				out.Gaps[h] = g
			}
		}
	}
	return out
}

// TypicalGap is the largest gap between two consecutive observations in the last HistoryHours (0: none observed).
func (r Record) TypicalGap(now time.Time) time.Duration {
	cut := now.UTC().Truncate(time.Hour).Add(-HistoryHours * time.Hour).Unix()
	var max int64
	for h, g := range r.Gaps {
		if h >= cut && g > max {
			max = g
		}
	}
	return time.Duration(max) * time.Second
}

// Params are the thresholds; zero values take the defaults (15 min floor, 6 x the typical gap, 24 h of history before the rule is armed).
type Params struct {
	MinMinutes int
	Multiplier int
	ArmHours   int
}

func (p Params) norm() Params {
	if p.MinMinutes <= 0 {
		p.MinMinutes = 15
	}
	if p.Multiplier <= 0 {
		p.Multiplier = 6
	}
	if p.ArmHours <= 0 {
		p.ArmHours = HistoryHours
	}
	return p
}

// Armed: the source has been observed for at least ArmHours. Before that the cadence is not known (a business-hours-only server would look like
// "regular" for its first day), so the existing hourly source-silence rule alone applies.
func (r Record) Armed(now time.Time, p Params) bool {
	p = p.norm()
	return !r.First.IsZero() && !r.Last.IsZero() && now.Sub(r.First) >= time.Duration(p.ArmHours)*time.Hour
}

// Expected is the longest silence tolerated: max(MinMinutes, Multiplier x typical gap).
func (r Record) Expected(now time.Time, p Params) time.Duration {
	p = p.norm()
	e := time.Duration(p.MinMinutes) * time.Minute
	if v := time.Duration(p.Multiplier) * r.TypicalGap(now); v > e {
		e = v
	}
	return e
}

// Pipeline is the "a worker is consuming" marker. Since is the start of the current uninterrupted running period of the pipeline (any node).
type Pipeline struct {
	AliveAt time.Time `json:"alive_at"`
	Since   time.Time `json:"since"`
}

// Advance is called by every worker flush: a running pipeline keeps its Since (a node hand-over within PipelineStale does not restart the
// timers); after a longer stop Since moves to now.
func (p Pipeline) Advance(now time.Time) Pipeline {
	if p.AliveAt.IsZero() || now.Sub(p.AliveAt) > PipelineStale || p.Since.IsZero() {
		p.Since = now
	}
	if now.After(p.AliveAt) {
		p.AliveAt = now
	}
	return p
}

// Silence is how long the source has been silent as the alert sees it: from the newest of its last record and the pipeline's start, so a worker
// restart, hand-over or outage never counts as the source's silence. If the pipeline marker itself is stale (nothing consuming now) ok is false and
// no source may be judged.
func Silence(r Record, pl Pipeline, now time.Time) (d time.Duration, ok bool) {
	if pl.AliveAt.IsZero() || now.Sub(pl.AliveAt) > PipelineStale+3*time.Minute {
		return 0, false
	}
	from := r.Last
	if pl.Since.After(from) {
		from = pl.Since
	}
	return now.Sub(from), true
}

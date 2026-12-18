// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sync"
	"sync/atomic"
	"time"
)

type reportCountSnapshot struct {
	ScopeKey string
	ExactKey string
	Count    uint64
	FromUTC  string
	ToUTC    string
	Counted  time.Time
}

var reportCountSnapshotSchema struct {
	sync.Mutex
	ready bool
}

func (gm *GuardiumManager) ensureReportCountSnapshotTable(ctx context.Context) error {
	reportCountSnapshotSchema.Lock()
	defer reportCountSnapshotSchema.Unlock()
	if reportCountSnapshotSchema.ready {
		return nil
	}
	err := gm.Repo.Conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS report_count_snapshots (
		scope_key FixedString(64), exact_key FixedString(64),
		from_utc String, to_utc String, total_count UInt64,
		counted_at DateTime64(3) DEFAULT now64(3)
	) ENGINE = ReplacingMergeTree(counted_at)
	ORDER BY (scope_key, exact_key)
	TTL toDateTime(counted_at) + INTERVAL 1 DAY DELETE`)
	if err == nil {
		reportCountSnapshotSchema.ready = true
	}
	return err
}

// reportCachesClearedAt is the moment of the last InvalidateReportExecCache (UnixNano). The persistent count snapshot is in ClickHouse and is not cleared:
// one counted before this moment is not used (it has not seen the bulk change in between).
var reportCachesClearedAt atomic.Int64

func reportCountSnapshotUsable(counted time.Time) bool {
	return counted.UnixNano() > reportCachesClearedAt.Load()
}

func reportCountHash(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func reportCountScopeKey(whereSQL string, queryArgs []interface{}) string {
	// The first two arguments are the UTC range. Remaining arguments contain
	// the source, Full SQL condition and resolved user/group filters.
	filterArgs := queryArgs
	if len(filterArgs) >= 2 {
		filterArgs = filterArgs[2:]
	}
	argsJSON, _ := json.Marshal(filterArgs)
	return reportCountHash(whereSQL + string(argsJSON))
}

func (gm *GuardiumManager) loadReportCountSnapshot(ctx context.Context, scopeKey, fromUTC, toUTC string) (*reportCountSnapshot, error) {
	if err := gm.ensureReportCountSnapshotTable(ctx); err != nil {
		return nil, err
	}
	var snap reportCountSnapshot
	err := gm.Repo.Conn.QueryRow(ctx, `SELECT scope_key, exact_key, total_count, from_utc, to_utc, counted_at
		FROM report_count_snapshots FINAL WHERE scope_key = ?
		ORDER BY counted_at DESC LIMIT 1`, scopeKey).Scan(
		&snap.ScopeKey, &snap.ExactKey, &snap.Count, &snap.FromUTC, &snap.ToUTC, &snap.Counted)
	if err != nil {
		return nil, err
	}
	if !reportCountWindowsClose(snap.FromUTC, snap.ToUTC, fromUTC, toUTC) {
		return nil, nil
	}
	return &snap, nil
}

func reportCountWindowsClose(oldFrom, oldTo, from, to string) bool {
	parse := func(s string) (time.Time, error) { return time.ParseInLocation("2006-01-02 15:04:05", s, time.UTC) }
	a, errA := parse(oldFrom)
	b, errB := parse(oldTo)
	c, errC := parse(from)
	d, errD := parse(to)
	if errA != nil || errB != nil || errC != nil || errD != nil {
		return false
	}
	within := func(delta time.Duration) bool { return delta >= -10*time.Minute && delta <= 10*time.Minute }
	return within(c.Sub(a)) && within(d.Sub(b)) && within(d.Sub(c)-b.Sub(a))
}

func (gm *GuardiumManager) saveReportCountSnapshot(ctx context.Context, snap reportCountSnapshot) error {
	if err := gm.ensureReportCountSnapshotTable(ctx); err != nil {
		return err
	}
	return gm.Repo.Conn.Exec(ctx, `INSERT INTO report_count_snapshots
		(scope_key, exact_key, from_utc, to_utc, total_count, counted_at)
		VALUES (?, ?, ?, ?, ?, now64(3))`, snap.ScopeKey, snap.ExactKey,
		snap.FromUTC, snap.ToUTC, snap.Count)
}

type reportCountJobState struct {
	sync.Mutex
	generation uint64
	running    map[string]bool
	failures   map[string]struct {
		err error
		at  time.Time
	}
}

var reportCountJobs = reportCountJobState{running: make(map[string]bool), failures: make(map[string]struct {
	err error
	at  time.Time
})}

func (s *reportCountJobState) status(key string) (bool, error) {
	s.Lock()
	defer s.Unlock()
	if s.running[key] {
		return true, nil
	}
	if failed, ok := s.failures[key]; ok && time.Since(failed.at) < 15*time.Second {
		return false, failed.err
	}
	delete(s.failures, key)
	return false, nil
}

func (s *reportCountJobState) start(key string, run func() error) error {
	s.Lock()
	generation := s.generation
	if s.running[key] {
		s.Unlock()
		return nil
	}
	if len(s.running) >= 16 {
		s.Unlock()
		return errL("rapor sayımı kuyruğu dolu", "the report count queue is full")
	}
	if len(s.failures) > 128 {
		for failedKey, failure := range s.failures {
			if time.Since(failure.at) >= 15*time.Second {
				delete(s.failures, failedKey)
			}
		}
	}
	s.running[key] = true
	delete(s.failures, key)
	s.Unlock()
	go func() {
		err := run()
		s.Lock()
		if s.generation == generation {
			delete(s.running, key)
		}
		if err != nil && s.generation == generation {
			s.failures[key] = struct {
				err error
				at  time.Time
			}{err: err, at: time.Now()}
		}
		s.Unlock()
	}()
	return nil
}

func (s *reportCountJobState) currentGeneration() uint64 {
	s.Lock()
	defer s.Unlock()
	return s.generation
}

func (s *reportCountJobState) clear() {
	s.Lock()
	s.generation++
	s.running = make(map[string]bool)
	s.failures = make(map[string]struct {
		err error
		at  time.Time
	})
	s.Unlock()
}

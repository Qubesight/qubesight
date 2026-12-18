// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"crypto/sha256"
	"fmt"
	"sync"
	"time"
)

// Counts share the same filters as the page query, but never hold up its rows.
// Coalesce concurrent requests and bound scans so paging does not launch a
// fresh full-range count for every page or overwhelm ClickHouse.
type reportCountEntry struct {
	done      chan struct{}
	count     uint64
	err       error
	completed time.Time
}

type reportCountStore struct {
	mu      sync.Mutex
	entries map[[32]byte]*reportCountEntry
	slots   chan struct{}
}

func newReportCountStore() *reportCountStore {
	return &reportCountStore{entries: make(map[[32]byte]*reportCountEntry), slots: make(chan struct{}, 2)}
}

var exactReportCounts = newReportCountStore()

func (s *reportCountStore) clear() {
	s.mu.Lock()
	s.entries = make(map[[32]byte]*reportCountEntry)
	s.mu.Unlock()
}

func (s *reportCountStore) peek(key string) (uint64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry := s.entries[sha256.Sum256([]byte(key))]
	if entry == nil || entry.completed.IsZero() || entry.err != nil || time.Since(entry.completed) >= 30*time.Second {
		return 0, false
	}
	return entry.count, true
}

func (s *reportCountStore) get(ctx context.Context, key string, query func() (uint64, error)) (uint64, error) {
	hash := sha256.Sum256([]byte(key))
	s.mu.Lock()
	if entry, ok := s.entries[hash]; ok && (entry.completed.IsZero() || time.Since(entry.completed) < 30*time.Second) {
		s.mu.Unlock()
		select {
		case <-entry.done:
			return entry.count, entry.err
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
	for k, entry := range s.entries {
		if !entry.completed.IsZero() && time.Since(entry.completed) >= 30*time.Second {
			delete(s.entries, k)
		}
	}
	if len(s.entries) >= 128 {
		s.mu.Unlock()
		return 0, fmt.Errorf("eşzamanlı rapor sayımı kapasitesi dolu")
	}
	entry := &reportCountEntry{done: make(chan struct{})}
	s.entries[hash] = entry
	s.mu.Unlock()

	select {
	case s.slots <- struct{}{}:
		entry.count, entry.err = query()
		<-s.slots
	case <-ctx.Done():
		entry.err = ctx.Err()
	}
	s.mu.Lock()
	entry.completed = time.Now()
	if entry.err != nil && s.entries[hash] == entry {
		delete(s.entries, hash)
	}
	close(entry.done)
	s.mu.Unlock()
	return entry.count, entry.err
}

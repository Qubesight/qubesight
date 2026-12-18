// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"sync"
	"time"
)

// ttlMemo caches an expensive read model for a short time. Calls arriving at the same time share a single computation and the computation
// completes even if the client connection drops; an error is not cached. If maxAge <= 0 the cache is not used (tests and immediate requirements).
type ttlMemo[T any] struct {
	mu     sync.Mutex
	at     time.Time
	val    T
	have   bool
	flight chan struct{}
}

func (m *ttlMemo[T]) Get(ctx context.Context, maxAge time.Duration, fn func(context.Context) (T, error)) (T, error) {
	if maxAge <= 0 {
		return fn(ctx)
	}
	m.mu.Lock()
	for {
		if m.have && time.Since(m.at) < maxAge {
			v := m.val
			m.mu.Unlock()
			return v, nil
		}
		if m.flight == nil {
			break
		}
		wait := m.flight
		m.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			var zero T
			return zero, ctx.Err()
		}
		m.mu.Lock()
	}
	flight := make(chan struct{})
	m.flight = flight
	m.mu.Unlock()

	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	v, err := fn(cctx)
	cancel()

	m.mu.Lock()
	if err == nil {
		m.val, m.at, m.have = v, time.Now(), true
	}
	m.flight = nil
	close(flight)
	m.mu.Unlock()
	return v, err
}

// Invalidate ensures that the next read after a change is computed fresh.
func (m *ttlMemo[T]) Invalidate() {
	m.mu.Lock()
	m.have = false
	m.mu.Unlock()
}

// assuranceCaches are the caches of the Assurance Center read models. If the TTL fields are zero (in tests) the cache is disabled.
type assuranceCaches struct {
	coldTTL     time.Duration
	drTTL       time.Duration
	guardiumTTL time.Duration

	cold      ttlMemo[ColdTierStatus]
	dr        ttlMemo[DRReadiness]
	gBackup   ttlMemo[GuardiumBackupEvidence]
	gIdentity ttlMemo[GuardiumIdentityEvidence]
}

func defaultAssuranceCaches() assuranceCaches {
	// Guardium evidence is derived from restored (static) data: it can be cached for a long time.
	return assuranceCaches{coldTTL: 20 * time.Second, drTTL: 20 * time.Second, guardiumTTL: 5 * time.Minute}
}

// Cached read shortcuts: the pages and the summary card share the same cache.

func (a *Assurance) coldStatus(ctx context.Context) (ColdTierStatus, error) {
	return a.cache.cold.Get(ctx, a.cache.coldTTL, a.ColdTier.Status)
}

func (a *Assurance) drReadiness(ctx context.Context) (DRReadiness, error) {
	return a.cache.dr.Get(ctx, a.cache.drTTL, a.DR.Readiness)
}

func (a *Assurance) guardiumBackup(ctx context.Context) (GuardiumBackupEvidence, error) {
	return a.cache.gBackup.Get(ctx, a.cache.guardiumTTL, a.GuardiumBackup)
}

func (a *Assurance) guardiumIdentity(ctx context.Context) (GuardiumIdentityEvidence, error) {
	return a.cache.gIdentity.Get(ctx, a.cache.guardiumTTL, a.GuardiumIdentity)
}

// invalidateCold / invalidateDR are called after the operations that change them.
func (a *Assurance) invalidateCold() { a.cache.cold.Invalidate() }
func (a *Assurance) invalidateDR()   { a.cache.dr.Invalidate() }

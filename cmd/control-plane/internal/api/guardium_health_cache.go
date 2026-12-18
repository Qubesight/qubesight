// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"log"
	"time"
)

const guardiumHealthSnapshotInterval = 10 * time.Minute
const guardiumSNMPSampleInterval = time.Minute

// SNMP telemetry has its own one-minute schedule. Health snapshots remain on
// their ten-minute schedule, so a slow appliance health call cannot postpone
// telemetry samples.
func (gm *GuardiumManager) StartGuardiumSNMPScheduler() {
	if gm == nil || gm.Repo == nil || gm.Repo.Conn == nil {
		return
	}
	ctx := gm.BaseContext()
	go func() {
		ticker := time.NewTicker(guardiumSNMPSampleInterval)
		defer ticker.Stop()
		collect := func() {
			if err := gm.collectGuardiumSNMP(ctx); err != nil && ctx.Err() == nil {
				log.Printf("[guardium-snmp] per-minute sampling error: %v", err)
			}
		}
		collect()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				collect()
			}
		}
	}()
}

// StartGuardiumHealthSnapshotWorker refreshes the server-side health snapshot
// independently of browser visits. HTTP page loads read this snapshot instead
// of issuing REST requests to every appliance.
func (gm *GuardiumManager) StartGuardiumHealthSnapshotWorker() {
	if gm == nil {
		return
	}
	ctx := gm.BaseContext()
	go func() {
		gm.refreshGuardiumHealthSnapshot(ctx)
		ticker := time.NewTicker(guardiumHealthSnapshotInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				gm.refreshGuardiumHealthSnapshot(ctx)
			}
		}
	}()
}

func (gm *GuardiumManager) refreshGuardiumHealthSnapshot(parent context.Context) error {
	gm.healthSnapshotRunMu.Lock()
	defer gm.healthSnapshotRunMu.Unlock()
	if _, refreshedAt := gm.cachedGuardiumHealthSnapshot(); !refreshedAt.IsZero() && time.Since(refreshedAt) < guardiumHealthSnapshotInterval {
		return nil
	}
	return gm.runGuardiumHealthSnapshot(parent)
}

func (gm *GuardiumManager) forceRefreshGuardiumHealthSnapshot(parent context.Context) error {
	gm.healthSnapshotRunMu.Lock()
	defer gm.healthSnapshotRunMu.Unlock()
	return gm.runGuardiumHealthSnapshot(parent)
}

func (gm *GuardiumManager) runGuardiumHealthSnapshot(parent context.Context) error {
	if parent == nil {
		parent = context.Background()
	}
	if restoreHold(parent, gm.getDB(), "Guardium health snapshot") {
		return nil
	}
	ctx, cancel := context.WithTimeout(parent, 8*time.Minute)
	defer cancel()
	snapshot, err := gm.guardiumHealthSnapshot(ctx, bufferUsageHistoryMaximum)
	if err != nil {
		return err
	}
	snapshot.CollectedAt = time.Now().UTC()
	gm.healthSnapshotMu.Lock()
	gm.healthSnapshot = &snapshot
	gm.healthSnapshotAt = time.Now().UTC()
	gm.healthSnapshotMu.Unlock()
	return nil
}

func (gm *GuardiumManager) cachedGuardiumHealthSnapshot() (*GuardiumHealthResponse, time.Time) {
	gm.healthSnapshotMu.RLock()
	defer gm.healthSnapshotMu.RUnlock()
	if gm.healthSnapshot == nil {
		return nil, time.Time{}
	}
	data, err := json.Marshal(gm.healthSnapshot)
	if err != nil {
		return nil, time.Time{}
	}
	var copy GuardiumHealthResponse
	if json.Unmarshal(data, &copy) != nil {
		return nil, time.Time{}
	}
	return &copy, gm.healthSnapshotAt
}

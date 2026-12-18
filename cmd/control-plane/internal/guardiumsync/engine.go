// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package guardiumsync

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sync"
	"time"
)

// SyncEngine coordinates leases, snapshots and auditing (PostgreSQL; without a database everything stays in memory).
type SyncEngine struct {
	db        *sql.DB
	provider  DBProvider
	mu        sync.RWMutex
	LeaseMgr  *LeaseManager
	Snapshots *SnapshotStore
	Audit     *AuditLogger
}

func NewSyncEngine() *SyncEngine {
	return NewSyncEngineWithDB(nil)
}

func NewSyncEngineWithDB(db *sql.DB) *SyncEngine {
	return &SyncEngine{
		db:        db,
		LeaseMgr:  NewLeaseManagerWithDB(db),
		Snapshots: NewSnapshotStoreWithDB(db),
		Audit:     NewAuditLoggerWithDB(db),
	}
}

func NewSyncEngineWithProvider(provider DBProvider) *SyncEngine {
	var db *sql.DB
	if provider != nil {
		db = provider.DB()
	}
	return &SyncEngine{
		db:        db,
		provider:  provider,
		LeaseMgr:  NewLeaseManagerWithProvider(provider),
		Snapshots: NewSnapshotStoreWithProvider(provider),
		Audit:     NewAuditLoggerWithProvider(provider),
	}
}

func (e *SyncEngine) UpdateDB(newDB *sql.DB) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.db = newDB
	if e.provider == nil {
		e.provider = staticDBProvider{db: newDB}
	}
	if e.LeaseMgr != nil {
		e.LeaseMgr.UpdateDB(newDB)
	}
	if e.Snapshots != nil {
		e.Snapshots.UpdateDB(newDB)
	}
	if e.Audit != nil {
		e.Audit.UpdateDB(newDB)
	}
}

// RollbackResult contains the outcome of rolling back an object to an earlier revision.
type RollbackResult struct {
	TargetType     TargetType `json:"target_type"`
	TargetID       string     `json:"target_id"`
	TargetRevision int64      `json:"target_revision"`
	NewRevision    int64      `json:"new_revision"`
	RestoredState  string     `json:"restored_state"`
	Message        string     `json:"message"`
	RemoteApplied  bool       `json:"remote_applied"`
	SyncStatus     string     `json:"sync_status"` // "synced", "pending_remote_apply", "failed_remote"
}

// Rollback restores an object to the specified revision, creating a new revision snapshot and audit record.
// If applyRemoteFunc is provided, it executes the remote mutation; if it fails, the error is returned and logged.
func (e *SyncEngine) Rollback(ctx context.Context, targetType TargetType, targetID string, targetRev int64, actor, actorRole, clientIP string, applyRemoteFunc func(ctx context.Context, restoredState string) error) (*RollbackResult, error) {
	// 1. Acquire lease
	lease, err := e.LeaseMgr.Acquire(targetType, targetID, actor, 30*time.Second)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = e.LeaseMgr.Release(lease.ID)
	}()

	// 2. Fetch target revision snapshot
	targetSnap, err := e.Snapshots.GetSnapshotByRevision(ctx, targetType, targetID, targetRev)
	if err != nil {
		return nil, fmt.Errorf("target snapshot revision %d not found: %w", targetRev, err)
	}

	// 3. Fetch latest snapshot (before state)
	currentSnap, _ := e.Snapshots.GetLatestSnapshot(ctx, targetType, targetID)
	beforeJSON := "{}"
	if currentSnap != nil {
		beforeJSON = currentSnap.ContentJSON
	}

	// 4. If remote apply requested, execute it
	remoteApplied := false
	syncStatus := "pending_remote_apply"
	if applyRemoteFunc != nil {
		if err := applyRemoteFunc(ctx, targetSnap.ContentJSON); err != nil {
			_, _ = e.Audit.Log(ctx, actor, actorRole, fmt.Sprintf("%s_rollback", targetType),
				targetType, targetID, beforeJSON, targetSnap.ContentJSON, "failure", clientIP)
			return &RollbackResult{
				TargetType:     targetType,
				TargetID:       targetID,
				TargetRevision: targetRev,
				RestoredState:  targetSnap.ContentJSON,
				RemoteApplied:  false,
				SyncStatus:     "failed_remote",
				Message:        fmt.Sprintf("remote apply failed: %v", err),
			}, fmt.Errorf("remote apply failed: %w", err)
		}
		remoteApplied = true
		syncStatus = "synced"
	}

	// 5. Create new snapshot representing the restored state
	desc := fmt.Sprintf("Rollback to revision %d (remote_applied=%t)", targetRev, remoteApplied)
	var contentObj interface{}
	_ = json.Unmarshal([]byte(targetSnap.ContentJSON), &contentObj)

	newSnap, err := e.Snapshots.CreateSnapshot(ctx, targetType, targetID, contentObj, actor, desc)
	if err != nil {
		return nil, fmt.Errorf("failed to create rollback snapshot: %w", err)
	}

	// 6. Record audit log
	auditStatus := "success"
	if !remoteApplied {
		auditStatus = "local_only"
	}
	_, _ = e.Audit.Log(ctx, actor, actorRole, fmt.Sprintf("%s_rollback", targetType),
		targetType, targetID, beforeJSON, targetSnap.ContentJSON, auditStatus, clientIP)

	msg := fmt.Sprintf("%s '%s' successfully rolled back locally to revision %d (new revision #%d, sync_status: %s)", targetType, targetID, targetRev, newSnap.Revision, syncStatus)
	if remoteApplied {
		msg = fmt.Sprintf("%s '%s' successfully rolled back and applied to remote Guardium to revision %d (new revision #%d)", targetType, targetID, targetRev, newSnap.Revision)
	}

	return &RollbackResult{
		TargetType:     targetType,
		TargetID:       targetID,
		TargetRevision: targetRev,
		NewRevision:    newSnap.Revision,
		RestoredState:  targetSnap.ContentJSON,
		RemoteApplied:  remoteApplied,
		SyncStatus:     syncStatus,
		Message:        msg,
	}, nil
}

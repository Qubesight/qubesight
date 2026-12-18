// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package guardiumsync

import (
	"context"
	"errors"
	"testing"
	"time"
)

// 1. LeaseManager: Concurrency locking and TTL
func TestLeaseManager_ConcurrencyAndTTL(t *testing.T) {
	mgr := NewLeaseManager()

	// 1.1 First actor acquires lease
	lease1, err := mgr.Acquire(TargetTypeGroup, "group-100", "analyst_alice", 100*time.Millisecond)
	if err != nil {
		t.Fatalf("unexpected error acquiring lease: %v", err)
	}
	if lease1 == nil || lease1.ID == "" {
		t.Fatal("expected valid lease object")
	}

	// 1.2 Second actor tries to acquire same object -> ErrLeaseConflict
	_, err = mgr.Acquire(TargetTypeGroup, "group-100", "dba_bob", 1*time.Minute)
	if !errors.Is(err, ErrLeaseConflict) {
		t.Fatalf("expected ErrLeaseConflict, got %v", err)
	}

	// 1.3 The same actor cannot create a second concurrent operation. The
	// holder must renew the exact lease ID instead.
	_, err = mgr.Acquire(TargetTypeGroup, "group-100", "analyst_alice", 2*time.Minute)
	if !errors.Is(err, ErrLeaseConflict) {
		t.Fatalf("expected same-owner concurrent acquire to conflict, got: %v", err)
	}
	lease1Ext, err := mgr.Renew(lease1.ID, 2*time.Minute)
	if err != nil {
		t.Fatalf("expected holder to renew lease by ID, got: %v", err)
	}
	if lease1Ext.ID != lease1.ID {
		t.Fatalf("renew changed lease identity: got %s, want %s", lease1Ext.ID, lease1.ID)
	}

	// 1.4 Release lease
	err = mgr.Release(lease1Ext.ID)
	if err != nil {
		t.Fatalf("release returned error: %v", err)
	}

	// 1.5 Second actor can now acquire
	lease2, err := mgr.Acquire(TargetTypeGroup, "group-100", "dba_bob", 10*time.Millisecond)
	if err != nil {
		t.Fatalf("dba_bob should be able to acquire released lease: %v", err)
	}
	if lease2.Owner != "dba_bob" {
		t.Fatalf("expected lease2 owner dba_bob, got %s", lease2.Owner)
	}

	// Wait for TTL expiry
	time.Sleep(20 * time.Millisecond)

	// 1.6 Third actor acquires after TTL expiry
	lease3, err := mgr.Acquire(TargetTypeGroup, "group-100", "admin_charlie", 1*time.Minute)
	if err != nil {
		t.Fatalf("expected lease acquisition after TTL expiration, got: %v", err)
	}
	if lease3.Owner != "admin_charlie" {
		t.Fatalf("expected owner admin_charlie, got %s", lease3.Owner)
	}
}

// 2. SnapshotStore and Diff Engine
func TestSnapshotAndDiff(t *testing.T) {
	ctx := context.Background()
	store := NewSnapshotStore()

	// 2.1 Initial snapshot (Revision 1)
	initialMembers := []string{"192.168.1.10", "192.168.1.20"}
	snap1, err := store.CreateSnapshot(ctx, TargetTypeGroup, "grp-corp-ips", initialMembers, "admin", "Initial group creation")
	if err != nil {
		t.Fatalf("failed to create snapshot 1: %v", err)
	}
	if snap1.Revision != 1 {
		t.Fatalf("expected revision 1, got %d", snap1.Revision)
	}

	// 2.2 Next snapshot (Revision 2)
	updatedMembers := []string{"192.168.1.20", "192.168.1.30", "192.168.1.40"}
	snap2, err := store.CreateSnapshot(ctx, TargetTypeGroup, "grp-corp-ips", updatedMembers, "analyst", "Added and removed IPs")
	if err != nil {
		t.Fatalf("failed to create snapshot 2: %v", err)
	}
	if snap2.Revision != 2 {
		t.Fatalf("expected revision 2, got %d", snap2.Revision)
	}

	// 2.3 Calculate diff between rev 1 and rev 2
	diff, err := DiffSnapshots(snap1, snap2)
	if err != nil {
		t.Fatalf("diff calculation failed: %v", err)
	}
	if !diff.HasChanges {
		t.Fatal("expected diff to show changes")
	}
	if diff.AddedCount != 2 { // 1.30, 1.40
		t.Fatalf("expected 2 added, got %d", diff.AddedCount)
	}
	if diff.RemovedCount != 1 { // 1.10
		t.Fatalf("expected 1 removed, got %d", diff.RemovedCount)
	}
}

// 6. Audit Logger: Actor, Before JSON, After JSON, Timestamp
func TestAuditLogger(t *testing.T) {
	ctx := context.Background()
	logger := NewAuditLogger()

	beforeState := `{"members":["user1","user2"]}`
	afterState := `{"members":["user1","user2","user3"]}`

	record, err := logger.Log(ctx, "secops_admin", "admin", "group_member_add", TargetTypeGroup, "grp-priv", beforeState, afterState, "success", "10.0.1.50")
	if err != nil {
		t.Fatalf("audit log returned error: %v", err)
	}

	// Acceptance criteria: "audit contains actor/before/after"
	if record.Actor != "secops_admin" || record.ActorRole != "admin" {
		t.Fatalf("expected actor secops_admin, got %s", record.Actor)
	}
	if record.BeforeJSON != beforeState || record.AfterJSON != afterState {
		t.Fatalf("expected before/after state to match exact JSON payloads")
	}
	if record.TargetID != "grp-priv" || record.TargetType != TargetTypeGroup {
		t.Fatalf("expected target grp-priv, got %s", record.TargetID)
	}

	logs, err := logger.Query(ctx, TargetTypeGroup, "grp-priv", 10)
	if err != nil {
		t.Fatalf("query audit logs failed: %v", err)
	}
	if len(logs) != 1 {
		t.Fatalf("expected 1 audit log, got %d", len(logs))
	}
}

// 7. SyncEngine: Rollback to previous revision
func TestSyncEngine_Rollback(t *testing.T) {
	ctx := context.Background()
	engine := NewSyncEngine()

	// Create revisions 1 and 2
	rev1State := []string{"10.0.0.1", "10.0.0.2"}
	_, err := engine.Snapshots.CreateSnapshot(ctx, TargetTypeGroup, "grp-prod", rev1State, "admin", "Rev 1")
	if err != nil {
		t.Fatalf("failed creating rev 1: %v", err)
	}

	rev2State := []string{"10.0.0.1", "10.0.0.2", "10.0.0.99"}
	_, err = engine.Snapshots.CreateSnapshot(ctx, TargetTypeGroup, "grp-prod", rev2State, "analyst", "Rev 2")
	if err != nil {
		t.Fatalf("failed creating rev 2: %v", err)
	}

	// Rollback to Revision 1
	rollbackRes, err := engine.Rollback(ctx, TargetTypeGroup, "grp-prod", 1, "admin", "admin", "127.0.0.1", nil)
	if err != nil {
		t.Fatalf("rollback failed: %v", err)
	}

	if rollbackRes.NewRevision != 3 {
		t.Fatalf("expected new revision 3 following rollback, got %d", rollbackRes.NewRevision)
	}
	if rollbackRes.TargetRevision != 1 {
		t.Fatalf("expected target revision 1, got %d", rollbackRes.TargetRevision)
	}

	// Audit entry check
	auditLogs, _ := engine.Audit.Query(ctx, TargetTypeGroup, "grp-prod", 5)
	if len(auditLogs) == 0 {
		t.Fatal("expected audit log to be created for rollback")
	}
	if auditLogs[0].Action != "group_rollback" {
		t.Fatalf("expected audit action 'group_rollback', got %s", auditLogs[0].Action)
	}
}

func TestLeaseManager_TTLValidation(t *testing.T) {
	mgr := NewLeaseManager()

	// 1. Zero TTL Acquire must fail with ErrInvalidLeaseTTL
	if _, err := mgr.Acquire(TargetTypeGroup, "grp-ttl", "alice", 0); !errors.Is(err, ErrInvalidLeaseTTL) {
		t.Fatalf("expected ErrInvalidLeaseTTL on Acquire(0), got: %v", err)
	}

	// 2. Negative TTL Acquire must fail with ErrInvalidLeaseTTL
	if _, err := mgr.Acquire(TargetTypeGroup, "grp-ttl", "alice", -5*time.Second); !errors.Is(err, ErrInvalidLeaseTTL) {
		t.Fatalf("expected ErrInvalidLeaseTTL on Acquire(-5s), got: %v", err)
	}

	// Valid Acquire
	lease, err := mgr.Acquire(TargetTypeGroup, "grp-ttl", "alice", 1*time.Minute)
	if err != nil {
		t.Fatalf("valid Acquire failed: %v", err)
	}

	// 3. Zero TTL Renew must fail with ErrInvalidLeaseTTL
	if _, err := mgr.Renew(lease.ID, 0); !errors.Is(err, ErrInvalidLeaseTTL) {
		t.Fatalf("expected ErrInvalidLeaseTTL on Renew(0), got: %v", err)
	}

	// 4. Negative TTL Renew must fail with ErrInvalidLeaseTTL
	if _, err := mgr.Renew(lease.ID, -10*time.Second); !errors.Is(err, ErrInvalidLeaseTTL) {
		t.Fatalf("expected ErrInvalidLeaseTTL on Renew(-10s), got: %v", err)
	}
}

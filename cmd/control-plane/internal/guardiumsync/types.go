// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package guardiumsync

import (
	"errors"
	"time"
)

type TargetType string

const (
	TargetTypeGroup  TargetType = "group"
	TargetTypePolicy TargetType = "policy"
)

var (
	ErrLeaseConflict    = errors.New("conflict: object is leased by another actor or job")
	ErrLeaseNotFound    = errors.New("lease not found or expired")
	ErrSnapshotNotFound = errors.New("snapshot revision not found")
	ErrEmptyPayload     = errors.New("empty payload or members")
	ErrInvalidLeaseTTL  = errors.New("lease ttl must be positive")
)

// ObjectLease represents an exclusive write lock on a group or policy.
type ObjectLease struct {
	ID         string     `json:"id"`
	TargetType TargetType `json:"target_type"`
	TargetID   string     `json:"target_id"`
	Owner      string     `json:"owner"`
	AcquiredAt time.Time  `json:"acquired_at"`
	ExpiresAt  time.Time  `json:"expires_at"`
}

func (l *ObjectLease) IsExpired() bool {
	return time.Now().After(l.ExpiresAt)
}

// Snapshot records the state and checksum of a group or policy at a specific revision.
type Snapshot struct {
	ID          string     `json:"id"`
	TargetType  TargetType `json:"target_type"`
	TargetID    string     `json:"target_id"`
	Revision    int64      `json:"revision"`
	Checksum    string     `json:"checksum"`
	ContentJSON string     `json:"content_json"`
	CreatedBy   string     `json:"created_by"`
	CreatedAt   time.Time  `json:"created_at"`
	Description string     `json:"description"`
}

// DiffItem represents an addition, deletion or modification of an item in a group or policy.
type DiffItem struct {
	Type     string      `json:"type"` // "added" | "removed" | "modified" | "unchanged"
	Key      string      `json:"key"`  // Member name or rule description
	OldValue interface{} `json:"old_value,omitempty"`
	NewValue interface{} `json:"new_value,omitempty"`
	Details  string      `json:"details,omitempty"`
}

// DiffResult describes structural differences between two revisions or between local and live remote.
type DiffResult struct {
	TargetType     TargetType `json:"target_type"`
	TargetID       string     `json:"target_id"`
	BaseRevision   int64      `json:"base_revision,omitempty"`
	TargetRevision int64      `json:"target_revision,omitempty"`
	HasChanges     bool       `json:"has_changes"`
	AddedCount     int        `json:"added_count"`
	RemovedCount   int        `json:"removed_count"`
	ModifiedCount  int        `json:"modified_count"`
	Items          []DiffItem `json:"items"`
	Summary        string     `json:"summary"`
}

// AuditRecord stores immutable before/after auditing for Guardium management actions.
type AuditRecord struct {
	ID         string     `json:"id"`
	Actor      string     `json:"actor"`
	ActorRole  string     `json:"actor_role"`
	Action     string     `json:"action"`
	TargetType TargetType `json:"target_type"`
	TargetID   string     `json:"target_id"`
	BeforeJSON string     `json:"before_json"`
	AfterJSON  string     `json:"after_json"`
	Status     string     `json:"status"` // "success" | "failure" | "local_only" (rollback without remote apply)
	ClientIP   string     `json:"client_ip,omitempty"`
	Timestamp  time.Time  `json:"timestamp"`
}

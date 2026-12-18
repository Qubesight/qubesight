// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package jobs

import (
	"errors"
	"time"
)

type JobStatus string

const (
	StatusPending   JobStatus = "pending"
	StatusRunning   JobStatus = "running"
	StatusPaused    JobStatus = "paused"
	StatusCompleted JobStatus = "completed"
	StatusFailed    JobStatus = "failed"
	StatusCancelled JobStatus = "cancelled"
)

const (
	TypeRestore = "restore"
)

var (
	ErrJobNotFound     = errors.New("job not found")
	ErrLeaseHeld       = errors.New("job lease is held by another active worker")
	ErrJobFinished     = errors.New("job is already completed or cancelled")
	ErrDiskQuotaExceed = errors.New("insufficient scratch disk space; quota exceeded")
	ErrInvalidTTL      = errors.New("lease ttl must be positive")
)

// Job represents a durable background task with distributed lease and checkpoint state.
type Job struct {
	ID               string            `json:"id"`
	Type             string            `json:"type"`
	Status           JobStatus         `json:"status"`
	OwnerID          string            `json:"owner_id"`
	LeaseExpiresAt   time.Time         `json:"lease_expires_at"`
	CurrentStage     string            `json:"current_stage"`
	CurrentItem      string            `json:"current_item"`
	ItemsDone        int               `json:"items_done"`
	ItemsTotal       int               `json:"items_total"`
	EventsProcessed  uint64            `json:"events_processed"`
	CheckpointOffset string            `json:"checkpoint_offset"`
	LastError        string            `json:"last_error,omitempty"`
	Metadata         map[string]string `json:"metadata,omitempty"`
	CreatedAt        time.Time         `json:"created_at"`
	UpdatedAt        time.Time         `json:"updated_at"`
}

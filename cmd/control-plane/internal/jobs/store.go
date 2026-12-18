// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package jobs

import (
	"context"
	"errors"
	"sync"
	"time"
)

type Store interface {
	CreateJob(ctx context.Context, job *Job) error
	GetJob(ctx context.Context, id string) (*Job, error)
	AcquireLease(ctx context.Context, jobID, workerID string, ttl time.Duration) (*Job, error)
	RenewLease(ctx context.Context, jobID, workerID string, ttl time.Duration) error
	UpdateProgress(ctx context.Context, jobID, workerID, stage, item string, done, total int, events uint64, checkpoint string) error
	CompleteJob(ctx context.Context, jobID, workerID string) error
	FailJob(ctx context.Context, jobID, workerID, errStr string) error
	CancelJob(ctx context.Context, jobID string) error
	FindResumableJobs(ctx context.Context, jobType string) ([]*Job, error)
}

type MemoryJobStore struct {
	mu   sync.RWMutex
	jobs map[string]*Job
}

func NewMemoryJobStore() *MemoryJobStore {
	return &MemoryJobStore{
		jobs: make(map[string]*Job),
	}
}

func (s *MemoryJobStore) CreateJob(ctx context.Context, job *Job) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now()
	if job.CreatedAt.IsZero() {
		job.CreatedAt = now
	}
	job.UpdatedAt = now
	if job.Status == "" {
		job.Status = StatusPending
	}

	clone := *job
	s.jobs[job.ID] = &clone
	return nil
}

func (s *MemoryJobStore) GetJob(ctx context.Context, id string) (*Job, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	j, ok := s.jobs[id]
	if !ok {
		return nil, ErrJobNotFound
	}
	clone := *j
	return &clone, nil
}

func (s *MemoryJobStore) AcquireLease(ctx context.Context, jobID, workerID string, ttl time.Duration) (*Job, error) {
	if ttl <= 0 || !time.Now().Add(ttl).After(time.Now()) {
		return nil, ErrInvalidTTL
	}
	if jobID == "" || workerID == "" {
		return nil, errors.New("job_id and worker_id required")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	j, ok := s.jobs[jobID]
	if !ok {
		return nil, ErrJobNotFound
	}

	if j.Status == StatusCompleted || j.Status == StatusCancelled {
		return nil, ErrJobFinished
	}

	now := time.Now()
	// If lease is held by another active worker and not expired
	if j.Status == StatusRunning && j.OwnerID != workerID && now.Before(j.LeaseExpiresAt) {
		return nil, ErrLeaseHeld
	}

	// For restore jobs, enforce single active restore job across the entire system
	if j.Type == TypeRestore {
		for otherID, otherJob := range s.jobs {
			if otherID != jobID && otherJob.Type == TypeRestore && otherJob.Status == StatusRunning && now.Before(otherJob.LeaseExpiresAt) {
				return nil, ErrLeaseHeld
			}
		}
	}

	// Claim lease
	j.OwnerID = workerID
	j.Status = StatusRunning
	j.LeaseExpiresAt = now.Add(ttl)
	j.UpdatedAt = now

	clone := *j
	return &clone, nil
}

func (s *MemoryJobStore) RenewLease(ctx context.Context, jobID, workerID string, ttl time.Duration) error {
	if ttl <= 0 || !time.Now().Add(ttl).After(time.Now()) {
		return ErrInvalidTTL
	}
	if jobID == "" || workerID == "" {
		return errors.New("job_id and worker_id required")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	j, ok := s.jobs[jobID]
	if !ok {
		return ErrJobNotFound
	}
	if j.Status == StatusCompleted || j.Status == StatusCancelled {
		return ErrJobFinished
	}
	now := time.Now()
	if j.OwnerID != workerID || !now.Before(j.LeaseExpiresAt) {
		return ErrLeaseHeld
	}

	j.LeaseExpiresAt = now.Add(ttl)
	j.UpdatedAt = now
	return nil
}

func (s *MemoryJobStore) UpdateProgress(ctx context.Context, jobID, workerID, stage, item string, done, total int, events uint64, checkpoint string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	j, ok := s.jobs[jobID]
	if !ok {
		return ErrJobNotFound
	}
	if j.Status == StatusCompleted || j.Status == StatusCancelled {
		return ErrJobFinished
	}
	now := time.Now()
	if j.OwnerID != workerID || !now.Before(j.LeaseExpiresAt) {
		return ErrLeaseHeld
	}

	j.CurrentStage = stage
	j.CurrentItem = item
	j.ItemsDone = done
	j.ItemsTotal = total
	j.EventsProcessed = events
	j.CheckpointOffset = checkpoint
	j.UpdatedAt = now
	return nil
}

func (s *MemoryJobStore) CompleteJob(ctx context.Context, jobID, workerID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	j, ok := s.jobs[jobID]
	if !ok {
		return ErrJobNotFound
	}
	if j.Status == StatusCompleted || j.Status == StatusCancelled {
		return ErrJobFinished
	}
	now := time.Now()
	if j.OwnerID != workerID || !now.Before(j.LeaseExpiresAt) {
		return ErrLeaseHeld
	}
	j.Status = StatusCompleted
	j.OwnerID = ""
	j.CurrentStage = "completed"
	j.UpdatedAt = now
	return nil
}

func (s *MemoryJobStore) FailJob(ctx context.Context, jobID, workerID, errStr string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	j, ok := s.jobs[jobID]
	if !ok {
		return ErrJobNotFound
	}
	if j.Status == StatusCompleted || j.Status == StatusCancelled {
		return ErrJobFinished
	}
	now := time.Now()
	if j.OwnerID != workerID || !now.Before(j.LeaseExpiresAt) {
		return ErrLeaseHeld
	}
	j.Status = StatusFailed
	j.OwnerID = ""
	j.LastError = errStr
	j.UpdatedAt = now
	return nil
}

func (s *MemoryJobStore) CancelJob(ctx context.Context, jobID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	j, ok := s.jobs[jobID]
	if !ok {
		return ErrJobNotFound
	}
	if j.Status == StatusCompleted || j.Status == StatusFailed || j.Status == StatusCancelled {
		return ErrJobFinished
	}
	now := time.Now()
	j.Status = StatusCancelled
	j.CurrentStage = "cancelled"
	j.OwnerID = ""
	j.UpdatedAt = now
	return nil
}

func (s *MemoryJobStore) FindResumableJobs(ctx context.Context, jobType string) ([]*Job, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	now := time.Now()
	var resumable []*Job
	for _, j := range s.jobs {
		if jobType != "" && j.Type != jobType {
			continue
		}
		// Resumable if:
		// 1. StatusPending
		// 2. StatusPaused
		// 3. StatusRunning but lease expired (worker was killed/crashed!)
		if j.Status == StatusPending || j.Status == StatusPaused ||
			(j.Status == StatusRunning && now.After(j.LeaseExpiresAt)) {
			clone := *j
			resumable = append(resumable, &clone)
		}
	}
	return resumable, nil
}

// ActiveJob returns the job of the given type that is running with an unexpired lease (nil if none).
func (s *MemoryJobStore) ActiveJob(ctx context.Context, jobType string) (*Job, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	now := time.Now()
	var best *Job
	for _, j := range s.jobs {
		if j.Type == jobType && j.Status == StatusRunning && now.Before(j.LeaseExpiresAt) && (best == nil || j.UpdatedAt.After(best.UpdatedAt)) {
			best = j
		}
	}
	if best == nil {
		return nil, nil
	}
	clone := *best
	return &clone, nil
}

func (s *MemoryJobStore) AllJobs() []*Job {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var list []*Job
	for _, j := range s.jobs {
		clone := *j
		list = append(list, &clone)
	}
	return list
}

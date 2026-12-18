// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"
)

// DBProvider provides a database connection pool that dynamically updates on credential reload.
type DBProvider interface {
	DB() *sql.DB
}

type staticDBProvider struct {
	db *sql.DB
}

func (s staticDBProvider) DB() *sql.DB {
	return s.db
}

// PostgresJobStore implements jobs.Store with transactional database persistence.
type PostgresJobStore struct {
	mu       sync.RWMutex
	db       *sql.DB
	provider DBProvider
}

func NewPostgresJobStore(db *sql.DB) *PostgresJobStore {
	return &PostgresJobStore{
		db:       db,
		provider: staticDBProvider{db: db},
	}
}

func NewPostgresJobStoreWithProvider(provider DBProvider) *PostgresJobStore {
	var db *sql.DB
	if provider != nil {
		db = provider.DB()
	}
	return &PostgresJobStore{
		db:       db,
		provider: provider,
	}
}

func (s *PostgresJobStore) getDB() (*sql.DB, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.provider != nil {
		db := s.provider.DB()
		if db == nil {
			return nil, errors.New("database connection is nil")
		}
		return db, nil
	}
	if s.db == nil {
		return nil, errors.New("database connection is nil")
	}
	return s.db, nil
}

func (s *PostgresJobStore) SetDBProvider(provider DBProvider) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.provider = provider
	if provider != nil {
		s.db = provider.DB()
	}
}

func (s *PostgresJobStore) UpdateDB(newDB *sql.DB) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.db = newDB
	if s.provider == nil {
		s.provider = staticDBProvider{db: newDB}
	}
}

func (s *PostgresJobStore) CreateJob(ctx context.Context, job *Job) error {
	db, err := s.getDB()
	if err != nil {
		return err
	}
	if job == nil || job.ID == "" {
		return errors.New("invalid job")
	}

	now := time.Now().UTC()
	if job.CreatedAt.IsZero() {
		job.CreatedAt = now
	}
	job.UpdatedAt = now
	if job.Status == "" {
		job.Status = StatusPending
	}
	if job.LeaseExpiresAt.IsZero() {
		job.LeaseExpiresAt = now
	}

	metaJSON, err := json.Marshal(job.Metadata)
	if err != nil {
		metaJSON = []byte("{}")
	}

	query := `
		INSERT INTO background_jobs (
			id, type, owner_id, status, stage, current_item, items_done, items_total,
			events_processed, checkpoint, lease_expires_at, error_message, metadata,
			created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
		ON CONFLICT (id) DO UPDATE SET
			status = EXCLUDED.status,
			updated_at = EXCLUDED.updated_at
	`

	_, err = db.ExecContext(ctx, query,
		job.ID, job.Type, job.OwnerID, string(job.Status), job.CurrentStage, job.CurrentItem,
		job.ItemsDone, job.ItemsTotal, int64(job.EventsProcessed), job.CheckpointOffset,
		job.LeaseExpiresAt, job.LastError, string(metaJSON), job.CreatedAt, job.UpdatedAt,
	)
	if err != nil {
		return fmt.Errorf("failed to insert job %s: %w", job.ID, err)
	}
	return nil
}

func (s *PostgresJobStore) GetJob(ctx context.Context, id string) (*Job, error) {
	db, err := s.getDB()
	if err != nil {
		return nil, err
	}

	query := `
		SELECT id, type, owner_id, status, stage, current_item, items_done, items_total,
		       events_processed, checkpoint, lease_expires_at, error_message, metadata,
		       created_at, updated_at
		FROM background_jobs
		WHERE id = $1
	`

	row := db.QueryRowContext(ctx, query, id)
	return scanJob(row)
}

func (s *PostgresJobStore) AcquireLease(ctx context.Context, jobID, workerID string, ttl time.Duration) (*Job, error) {
	if ttl <= 0 || !time.Now().UTC().Add(ttl).After(time.Now().UTC()) {
		return nil, ErrInvalidTTL
	}
	if jobID == "" || workerID == "" {
		return nil, errors.New("job_id and worker_id required")
	}

	db, err := s.getDB()
	if err != nil {
		return nil, err
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to begin transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	query := `
		SELECT id, type, owner_id, status, stage, current_item, items_done, items_total,
		       events_processed, checkpoint, lease_expires_at, error_message, metadata,
		       created_at, updated_at
		FROM background_jobs
		WHERE id = $1
		FOR UPDATE
	`

	row := tx.QueryRowContext(ctx, query, jobID)
	j, err := scanJob(row)
	if err != nil {
		return nil, err
	}

	if j.Status == StatusCompleted || j.Status == StatusCancelled {
		return nil, ErrJobFinished
	}

	now := time.Now().UTC()
	if j.Status == StatusRunning && j.OwnerID != workerID && now.Before(j.LeaseExpiresAt) {
		return nil, ErrLeaseHeld
	}

	// For restore jobs, enforce single active restore job across the entire system atomically
	if j.Type == TypeRestore {
		if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(74022601)"); err != nil {
			return nil, fmt.Errorf("failed to acquire restore advisory lock: %w", err)
		}

		var count int
		err := tx.QueryRowContext(ctx, `
			SELECT count(*) FROM background_jobs
			WHERE type = $1 AND status = 'running' AND lease_expires_at > $2 AND id != $3
		`, TypeRestore, now, jobID).Scan(&count)
		if err != nil {
			return nil, fmt.Errorf("failed to count active restore jobs: %w", err)
		}
		if count > 0 {
			return nil, ErrLeaseHeld
		}
	}

	newExpires := now.Add(ttl)
	updateQuery := `
		UPDATE background_jobs
		SET owner_id = $1, status = $2, lease_expires_at = $3, updated_at = $4
		WHERE id = $5
	`
	_, err = tx.ExecContext(ctx, updateQuery, workerID, string(StatusRunning), newExpires, now, jobID)
	if err != nil {
		return nil, fmt.Errorf("failed to acquire lease on job %s: %w", jobID, err)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("failed to commit lease acquire: %w", err)
	}

	j.OwnerID = workerID
	j.Status = StatusRunning
	j.LeaseExpiresAt = newExpires
	j.UpdatedAt = now
	return j, nil
}

func (s *PostgresJobStore) RenewLease(ctx context.Context, jobID, workerID string, ttl time.Duration) error {
	if ttl <= 0 || !time.Now().UTC().Add(ttl).After(time.Now().UTC()) {
		return ErrInvalidTTL
	}
	if jobID == "" || workerID == "" {
		return errors.New("job_id and worker_id required")
	}

	db, err := s.getDB()
	if err != nil {
		return err
	}

	now := time.Now().UTC()
	newExpires := now.Add(ttl)

	query := `
		UPDATE background_jobs
		SET lease_expires_at = $1, updated_at = $2
		WHERE id = $3 AND owner_id = $4 AND status = 'running' AND lease_expires_at > $2
	`
	res, err := db.ExecContext(ctx, query, newExpires, now, jobID, workerID)
	if err != nil {
		return fmt.Errorf("failed to renew lease: %w", err)
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		j, err := s.GetJob(ctx, jobID)
		if err != nil {
			return err
		}
		if j.OwnerID != workerID || !now.Before(j.LeaseExpiresAt) {
			return ErrLeaseHeld
		}
		if j.Status != StatusRunning {
			return ErrJobFinished
		}
		return ErrLeaseHeld
	}
	return nil
}

func (s *PostgresJobStore) UpdateProgress(ctx context.Context, jobID, workerID, stage, item string, done, total int, events uint64, checkpoint string) error {
	db, err := s.getDB()
	if err != nil {
		return err
	}

	now := time.Now().UTC()
	query := `
		UPDATE background_jobs
		SET stage = $1, current_item = $2, items_done = $3, items_total = $4,
		    events_processed = $5, checkpoint = $6, updated_at = $7
		WHERE id = $8 AND owner_id = $9 AND status = 'running' AND lease_expires_at >= $7
	`
	res, err := db.ExecContext(ctx, query, stage, item, done, total, int64(events), checkpoint, now, jobID, workerID)
	if err != nil {
		return fmt.Errorf("failed to update progress: %w", err)
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		j, err := s.GetJob(ctx, jobID)
		if err != nil {
			return err
		}
		if j.OwnerID != workerID || !now.Before(j.LeaseExpiresAt) {
			return ErrLeaseHeld
		}
		if j.Status != StatusRunning {
			return ErrJobFinished
		}
		return ErrJobNotFound
	}
	return nil
}

func (s *PostgresJobStore) CompleteJob(ctx context.Context, jobID, workerID string) error {
	db, err := s.getDB()
	if err != nil {
		return err
	}

	now := time.Now().UTC()
	query := `
		UPDATE background_jobs
		SET status = 'completed', owner_id = '', updated_at = $1
		WHERE id = $2 AND owner_id = $3 AND status = 'running' AND lease_expires_at >= $1
	`
	res, err := db.ExecContext(ctx, query, now, jobID, workerID)
	if err != nil {
		return fmt.Errorf("failed to complete job: %w", err)
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		j, err := s.GetJob(ctx, jobID)
		if err != nil {
			return err
		}
		if j.OwnerID != workerID || !now.Before(j.LeaseExpiresAt) {
			return ErrLeaseHeld
		}
		if j.Status != StatusRunning {
			return ErrJobFinished
		}
		return ErrJobNotFound
	}
	return nil
}

func (s *PostgresJobStore) FailJob(ctx context.Context, jobID, workerID, errStr string) error {
	db, err := s.getDB()
	if err != nil {
		return err
	}

	now := time.Now().UTC()
	query := `
		UPDATE background_jobs
		SET status = 'failed', error_message = $1, owner_id = '', updated_at = $2
		WHERE id = $3 AND owner_id = $4 AND status = 'running' AND lease_expires_at >= $2
	`
	res, err := db.ExecContext(ctx, query, errStr, now, jobID, workerID)
	if err != nil {
		return fmt.Errorf("failed to fail job: %w", err)
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		j, err := s.GetJob(ctx, jobID)
		if err != nil {
			return err
		}
		if j.OwnerID != workerID || !now.Before(j.LeaseExpiresAt) {
			return ErrLeaseHeld
		}
		if j.Status != StatusRunning {
			return ErrJobFinished
		}
		return ErrJobNotFound
	}
	return nil
}

func (s *PostgresJobStore) CancelJob(ctx context.Context, jobID string) error {
	db, err := s.getDB()
	if err != nil {
		return err
	}

	now := time.Now().UTC()
	query := `
		UPDATE background_jobs
		SET status = 'cancelled', owner_id = '', updated_at = $1
		WHERE id = $2 AND status NOT IN ('completed', 'failed', 'cancelled')
	`
	res, err := db.ExecContext(ctx, query, now, jobID)
	if err != nil {
		return fmt.Errorf("failed to cancel job: %w", err)
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		j, err := s.GetJob(ctx, jobID)
		if err != nil {
			return err
		}
		if j.Status == StatusCompleted || j.Status == StatusFailed || j.Status == StatusCancelled {
			return ErrJobFinished
		}
		return ErrJobNotFound
	}
	return nil
}

// ActiveJob returns the job of the given type that is running with an unexpired lease (nil if none). In cluster mode the job may run in
// another node's worker: the UI does progress, stopping and conflict checking from here.
func (s *PostgresJobStore) ActiveJob(ctx context.Context, jobType string) (*Job, error) {
	db, err := s.getDB()
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `
		SELECT id, type, owner_id, status, stage, current_item, items_done, items_total,
		       events_processed, checkpoint, lease_expires_at, error_message, metadata,
		       created_at, updated_at
		FROM background_jobs
		WHERE type = $1 AND status = 'running' AND lease_expires_at > $2
		ORDER BY updated_at DESC LIMIT 1
	`, jobType, time.Now().UTC())
	if err != nil {
		return nil, fmt.Errorf("failed to query active job: %w", err)
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	return scanJobRow(rows)
}

func (s *PostgresJobStore) FindResumableJobs(ctx context.Context, jobType string) ([]*Job, error) {
	db, err := s.getDB()
	if err != nil {
		return nil, err
	}

	now := time.Now().UTC()
	query := `
		SELECT id, type, owner_id, status, stage, current_item, items_done, items_total,
		       events_processed, checkpoint, lease_expires_at, error_message, metadata,
		       created_at, updated_at
		FROM background_jobs
		WHERE type = $1 AND (status = 'pending' OR (status = 'running' AND lease_expires_at < $2))
		ORDER BY created_at ASC
	`
	rows, err := db.QueryContext(ctx, query, jobType, now)
	if err != nil {
		return nil, fmt.Errorf("failed to query resumable jobs: %w", err)
	}
	defer rows.Close()

	var result []*Job
	for rows.Next() {
		j, err := scanJobRow(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, j)
	}
	return result, nil
}

type rowScanner interface {
	Scan(dest ...interface{}) error
}

func scanJob(scanner rowScanner) (*Job, error) {
	var j Job
	var statusStr string
	var metaRaw string
	var events int64

	err := scanner.Scan(
		&j.ID, &j.Type, &j.OwnerID, &statusStr, &j.CurrentStage, &j.CurrentItem,
		&j.ItemsDone, &j.ItemsTotal, &events, &j.CheckpointOffset,
		&j.LeaseExpiresAt, &j.LastError, &metaRaw, &j.CreatedAt, &j.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrJobNotFound
		}
		return nil, fmt.Errorf("failed to scan job: %w", err)
	}

	j.Status = JobStatus(statusStr)
	j.EventsProcessed = uint64(events)
	if metaRaw != "" && metaRaw != "{}" {
		_ = json.Unmarshal([]byte(metaRaw), &j.Metadata)
	}
	return &j, nil
}

func scanJobRow(rows *sql.Rows) (*Job, error) {
	return scanJob(rows)
}

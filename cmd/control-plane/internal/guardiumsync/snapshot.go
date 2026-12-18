// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package guardiumsync

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"sync"
	"time"
)

// SnapshotStore manages versioned snapshots of Guardium groups and policies.
type SnapshotStore struct {
	db       *sql.DB
	provider DBProvider
	dbMu     sync.RWMutex
	mu       sync.RWMutex
	memory   map[string][]*Snapshot // key: "type:id" -> ordered slice of revisions
}

func NewSnapshotStore() *SnapshotStore {
	return NewSnapshotStoreWithDB(nil)
}

func NewSnapshotStoreWithDB(db *sql.DB) *SnapshotStore {
	return &SnapshotStore{db: db, memory: make(map[string][]*Snapshot)}
}

func NewSnapshotStoreWithProvider(provider DBProvider) *SnapshotStore {
	var db *sql.DB
	if provider != nil {
		db = provider.DB()
	}
	return &SnapshotStore{db: db, provider: provider, memory: make(map[string][]*Snapshot)}
}

func (s *SnapshotStore) getDB() *sql.DB {
	s.dbMu.RLock()
	defer s.dbMu.RUnlock()
	if s.provider != nil {
		return s.provider.DB()
	}
	return s.db
}

func (s *SnapshotStore) UpdateDB(newDB *sql.DB) {
	s.dbMu.Lock()
	defer s.dbMu.Unlock()
	s.db = newDB
	if s.provider == nil {
		s.provider = staticDBProvider{db: newDB}
	}
}

func targetKey(targetType TargetType, targetID string) string {
	return fmt.Sprintf("%s:%s", targetType, targetID)
}

func CalculateChecksum(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// CreateSnapshot captures a new immutable revision of the target object.
func (s *SnapshotStore) CreateSnapshot(ctx context.Context, targetType TargetType, targetID string, content interface{}, actor, description string) (*Snapshot, error) {
	contentBytes, err := json.Marshal(content)
	if err != nil {
		return nil, fmt.Errorf("failed to serialize snapshot content: %w", err)
	}
	contentStr := string(contentBytes)
	checksum := CalculateChecksum(contentStr)

	s.mu.Lock()
	defer s.mu.Unlock()

	key := targetKey(targetType, targetID)
	history := s.memory[key]

	var nextRev int64 = 1
	if len(history) > 0 {
		nextRev = history[len(history)-1].Revision + 1
	} else if db := s.getDB(); db != nil {
		var maxRev sql.NullInt64
		row := db.QueryRowContext(ctx, "SELECT MAX(revision) FROM guardium_snapshots WHERE target_type = $1 AND target_id = $2", string(targetType), targetID)
		if err := row.Scan(&maxRev); err == nil && maxRev.Valid && maxRev.Int64 > 0 {
			nextRev = maxRev.Int64 + 1
		}
	}

	randomBytes := make([]byte, 8)
	_, _ = rand.Read(randomBytes)
	id := fmt.Sprintf("snap-%s-%d-%s", targetType, nextRev, hex.EncodeToString(randomBytes))

	now := time.Now().UTC()
	snap := &Snapshot{
		ID:          id,
		TargetType:  targetType,
		TargetID:    targetID,
		Revision:    nextRev,
		Checksum:    checksum,
		ContentJSON: contentStr,
		CreatedBy:   actor,
		CreatedAt:   now,
		Description: description,
	}

	s.memory[key] = append(s.memory[key], snap)

	if db := s.getDB(); db != nil {
		_, err := db.ExecContext(ctx, `
			INSERT INTO guardium_snapshots (id, target_type, target_id, revision, checksum, content_json, created_by, created_at, description)
			VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7, $8, $9)
		`, snap.ID, string(snap.TargetType), snap.TargetID, snap.Revision, snap.Checksum, snap.ContentJSON, snap.CreatedBy, snap.CreatedAt, snap.Description)
		if err != nil {
			s.memory[key] = history
			return nil, fmt.Errorf("failed to persist snapshot to postgres: %w", err)
		}
	}

	return snap, nil
}

// GetLatestSnapshot returns the newest snapshot revision for the target.
func (s *SnapshotStore) GetLatestSnapshot(ctx context.Context, targetType TargetType, targetID string) (*Snapshot, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	key := targetKey(targetType, targetID)
	history := s.memory[key]
	if len(history) == 0 {
		if db := s.getDB(); db != nil {
			var snap Snapshot
			var tType string
			row := db.QueryRowContext(ctx, `
				SELECT id, target_type, target_id, revision, checksum, content_json, created_by, created_at, description
				FROM guardium_snapshots
				WHERE target_type = $1 AND target_id = $2
				ORDER BY revision DESC LIMIT 1
			`, string(targetType), targetID)
			if err := row.Scan(&snap.ID, &tType, &snap.TargetID, &snap.Revision, &snap.Checksum, &snap.ContentJSON, &snap.CreatedBy, &snap.CreatedAt, &snap.Description); err == nil {
				snap.TargetType = TargetType(tType)
				return &snap, nil
			}
		}
		return nil, ErrSnapshotNotFound
	}

	return history[len(history)-1], nil
}

// GetSnapshotByRevision returns a snapshot by exact revision number.
func (s *SnapshotStore) GetSnapshotByRevision(ctx context.Context, targetType TargetType, targetID string, rev int64) (*Snapshot, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	key := targetKey(targetType, targetID)
	for _, snap := range s.memory[key] {
		if snap.Revision == rev {
			return snap, nil
		}
	}

	if db := s.getDB(); db != nil {
		var snap Snapshot
		var tType string
		row := db.QueryRowContext(ctx, `
			SELECT id, target_type, target_id, revision, checksum, content_json, created_by, created_at, description
			FROM guardium_snapshots
			WHERE target_type = $1 AND target_id = $2 AND revision = $3
			LIMIT 1
		`, string(targetType), targetID, rev)
		if err := row.Scan(&snap.ID, &tType, &snap.TargetID, &snap.Revision, &snap.Checksum, &snap.ContentJSON, &snap.CreatedBy, &snap.CreatedAt, &snap.Description); err == nil {
			snap.TargetType = TargetType(tType)
			return &snap, nil
		}
	}

	return nil, ErrSnapshotNotFound
}

// ListSnapshots returns the revision history for a target, ordered newest to oldest.
func (s *SnapshotStore) ListSnapshots(ctx context.Context, targetType TargetType, targetID string, limit int) ([]*Snapshot, error) {
	if limit <= 0 {
		limit = 50
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	key := targetKey(targetType, targetID)
	history := s.memory[key]

	result := make([]*Snapshot, 0, len(history))
	for i := len(history) - 1; i >= 0 && len(result) < limit; i-- {
		result = append(result, history[i])
	}

	if len(result) == 0 {
		if db := s.getDB(); db != nil {
			rows, err := db.QueryContext(ctx, `
				SELECT id, target_type, target_id, revision, checksum, content_json, created_by, created_at, description
				FROM guardium_snapshots
				WHERE target_type = $1 AND target_id = $2
				ORDER BY revision DESC LIMIT $3
			`, string(targetType), targetID, limit)
			if err == nil {
				defer rows.Close()
				for rows.Next() {
					var snap Snapshot
					var tType string
					if err := rows.Scan(&snap.ID, &tType, &snap.TargetID, &snap.Revision, &snap.Checksum, &snap.ContentJSON, &snap.CreatedBy, &snap.CreatedAt, &snap.Description); err == nil {
						snap.TargetType = TargetType(tType)
						result = append(result, &snap)
					}
				}
			}
		}
	}

	sort.Slice(result, func(i, j int) bool {
		return result[i].Revision > result[j].Revision
	})

	return result, nil
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package guardiumsync

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"sync"
	"time"
)

// LeaseManager coordinates mutual exclusion leases for groups and policies.
type LeaseManager struct {
	db       *sql.DB
	provider DBProvider
	dbMu     sync.RWMutex
	mu       sync.RWMutex
	leases   map[string]*ObjectLease // key: "type:id"
	byID     map[string]*ObjectLease // key: lease_id
}

func NewLeaseManager() *LeaseManager {
	return NewLeaseManagerWithDB(nil)
}

func NewLeaseManagerWithDB(db *sql.DB) *LeaseManager {
	return &LeaseManager{
		db:     db,
		leases: make(map[string]*ObjectLease),
		byID:   make(map[string]*ObjectLease),
	}
}

func NewLeaseManagerWithProvider(provider DBProvider) *LeaseManager {
	var db *sql.DB
	if provider != nil {
		db = provider.DB()
	}
	return &LeaseManager{
		db:       db,
		provider: provider,
		leases:   make(map[string]*ObjectLease),
		byID:     make(map[string]*ObjectLease),
	}
}

func (m *LeaseManager) getDB() *sql.DB {
	m.dbMu.RLock()
	defer m.dbMu.RUnlock()
	if m.provider != nil {
		return m.provider.DB()
	}
	return m.db
}

func (m *LeaseManager) UpdateDB(newDB *sql.DB) {
	m.dbMu.Lock()
	defer m.dbMu.Unlock()
	m.db = newDB
	if m.provider == nil {
		m.provider = staticDBProvider{db: newDB}
	}
}

func leaseKey(targetType TargetType, targetID string) string {
	return fmt.Sprintf("%s:%s", targetType, targetID)
}

func generateLeaseID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Acquire requests an exclusive lease on the target object for duration ttl.
// If an active, non-expired lease exists held by another owner (or same owner without renew), ErrLeaseConflict is returned.
func (m *LeaseManager) Acquire(targetType TargetType, targetID string, owner string, ttl time.Duration) (*ObjectLease, error) {
	if ttl <= 0 {
		return nil, ErrInvalidLeaseTTL
	}

	if db := m.getDB(); db != nil {
		// Clean up expired leases
		_, _ = db.Exec("DELETE FROM metadata_leases WHERE expires_at <= NOW()")

		// Check for existing unexpired lease
		var existingID, existingOwner string
		var existingExpiresAt time.Time
		row := db.QueryRow(`
			SELECT id, owner, expires_at FROM metadata_leases
			WHERE target_type = $1 AND target_id = $2 AND expires_at > NOW()
		`, string(targetType), targetID)
		err := row.Scan(&existingID, &existingOwner, &existingExpiresAt)
		if err == nil {
			if existingOwner == owner {
				return nil, fmt.Errorf("%w: target %s/%s is already locked by same owner '%s' until %s (use Renew to extend lease)",
					ErrLeaseConflict, targetType, targetID, owner, existingExpiresAt.Format(time.RFC3339))
			}
			return nil, fmt.Errorf("%w: target %s/%s is currently locked by '%s' until %s",
				ErrLeaseConflict, targetType, targetID, existingOwner, existingExpiresAt.Format(time.RFC3339))
		}

		leaseID := generateLeaseID()
		now := time.Now().UTC()
		expiresAt := now.Add(ttl)
		// Times are written with the DATABASE clock (expiry is also compared with NOW()): even if the application server's clock drifts the lease neither drops early nor late.
		res, insErr := db.Exec(`
			INSERT INTO metadata_leases (id, target_type, target_id, owner, acquired_at, expires_at)
			VALUES ($1, $2, $3, $4, NOW(), NOW() + ($5::float8 * interval '1 second'))
			ON CONFLICT (target_type, target_id) DO UPDATE
			  SET id = EXCLUDED.id, owner = EXCLUDED.owner, acquired_at = EXCLUDED.acquired_at, expires_at = EXCLUDED.expires_at
			  WHERE metadata_leases.expires_at <= NOW()
		`, leaseID, string(targetType), targetID, owner, ttl.Seconds())
		if insErr != nil {
			return nil, fmt.Errorf("%w: %v", ErrLeaseConflict, insErr)
		}
		// On a conflict, and if the existing lease has not yet expired, DO UPDATE ... WHERE changes no row and gives no error: if another
		// transaction took the lease between the SELECT and the INSERT, 0 rows are affected here. It must not count as the lease having been taken (so that two transactions do not change the same policy together).
		if n, _ := res.RowsAffected(); n != 1 {
			return nil, fmt.Errorf("%w: target %s/%s was locked concurrently by another process", ErrLeaseConflict, targetType, targetID)
		}

		lease := &ObjectLease{
			ID:         leaseID,
			TargetType: targetType,
			TargetID:   targetID,
			Owner:      owner,
			AcquiredAt: now,
			ExpiresAt:  expiresAt,
		}
		m.mu.Lock()
		m.leases[leaseKey(targetType, targetID)] = lease
		m.byID[leaseID] = lease
		m.mu.Unlock()
		return lease, nil
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	key := leaseKey(targetType, targetID)
	now := time.Now()

	if existing, found := m.leases[key]; found {
		if !existing.IsExpired() {
			if existing.Owner == owner {
				return nil, fmt.Errorf("%w: target %s/%s is already locked by same owner '%s' until %s (use Renew to extend lease)",
					ErrLeaseConflict, targetType, targetID, owner, existing.ExpiresAt.Format(time.RFC3339))
			}
			return nil, fmt.Errorf("%w: target %s/%s is currently locked by '%s' until %s",
				ErrLeaseConflict, targetType, targetID, existing.Owner, existing.ExpiresAt.Format(time.RFC3339))
		}
		// Clean up expired lease
		delete(m.byID, existing.ID)
		delete(m.leases, key)
	}

	lease := &ObjectLease{
		ID:         generateLeaseID(),
		TargetType: targetType,
		TargetID:   targetID,
		Owner:      owner,
		AcquiredAt: now,
		ExpiresAt:  now.Add(ttl),
	}

	m.leases[key] = lease
	m.byID[lease.ID] = lease
	return lease, nil
}

// Renew extends an existing active lease by ttl.
func (m *LeaseManager) Renew(leaseID string, ttl time.Duration) (*ObjectLease, error) {
	if ttl <= 0 {
		return nil, ErrInvalidLeaseTTL
	}

	if db := m.getDB(); db != nil {
		var expiresAt time.Time
		var tType, tID, owner string
		var acqAt time.Time
		row := db.QueryRow(`
			UPDATE metadata_leases
			SET expires_at = NOW() + ($1::float8 * interval '1 second')
			WHERE id = $2 AND expires_at > NOW()
			RETURNING target_type, target_id, owner, acquired_at, expires_at
		`, ttl.Seconds(), leaseID)
		if err := row.Scan(&tType, &tID, &owner, &acqAt, &expiresAt); err != nil {
			return nil, ErrLeaseNotFound
		}

		lease := &ObjectLease{
			ID:         leaseID,
			TargetType: TargetType(tType),
			TargetID:   tID,
			Owner:      owner,
			AcquiredAt: acqAt,
			ExpiresAt:  expiresAt,
		}
		m.mu.Lock()
		m.leases[leaseKey(lease.TargetType, lease.TargetID)] = lease
		m.byID[leaseID] = lease
		m.mu.Unlock()
		return lease, nil
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	lease, found := m.byID[leaseID]
	if !found || lease.IsExpired() {
		return nil, ErrLeaseNotFound
	}

	lease.ExpiresAt = time.Now().Add(ttl)
	return lease, nil
}

// Release relinquishes the lease by ID.
func (m *LeaseManager) Release(leaseID string) error {
	if db := m.getDB(); db != nil {
		_, _ = db.Exec("DELETE FROM metadata_leases WHERE id = $1", leaseID)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	lease, found := m.byID[leaseID]
	if !found {
		return nil
	}

	key := leaseKey(lease.TargetType, lease.TargetID)
	delete(m.leases, key)
	delete(m.byID, leaseID)
	return nil
}

// ForceRelease releases any existing lease regardless of owner (for admin override/cleanup).
func (m *LeaseManager) ForceRelease(targetType TargetType, targetID string) {
	if db := m.getDB(); db != nil {
		_, _ = db.Exec("DELETE FROM metadata_leases WHERE target_type = $1 AND target_id = $2", string(targetType), targetID)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	key := leaseKey(targetType, targetID)
	if existing, found := m.leases[key]; found {
		delete(m.byID, existing.ID)
		delete(m.leases, key)
	}
}

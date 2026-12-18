// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package metadata

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// MemoryRepository is an in-memory, thread-safe Repository implementation.
type MemoryRepository struct {
	mu            sync.RWMutex
	assets        map[string]Asset
	checkpoints   map[string]Checkpoint
	quarantine    map[string]QuarantinedEvent
	licenses      []StoredLicense
	licenseAudit  []LicenseAuditEntry
	metering      map[string]MarketplaceMeteringRecord
	lastSeenClock time.Time
}

// NewMemoryRepository initializes a new MemoryRepository instance.
func NewMemoryRepository() *MemoryRepository {
	return &MemoryRepository{
		assets:       make(map[string]Asset),
		checkpoints:  make(map[string]Checkpoint),
		quarantine:   make(map[string]QuarantinedEvent),
		licenses:     make([]StoredLicense, 0),
		licenseAudit: make([]LicenseAuditEntry, 0),
		metering:     make(map[string]MarketplaceMeteringRecord),
	}
}

func (m *MemoryRepository) Init(ctx context.Context) error {
	return nil
}

func (m *MemoryRepository) Close() error {
	return nil
}

func (m *MemoryRepository) Ping(ctx context.Context) error {
	return nil
}

func (m *MemoryRepository) RegisterAsset(ctx context.Context, a *Asset) error {
	if a == nil {
		return ErrInvalidPayload
	}
	if !IsValidSourceType(a.SourceType) {
		return ErrInvalidSource
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if a.ID == "" {
		a.ID = "ast-" + uuid.NewString()[:8]
	} else if _, exists := m.assets[a.ID]; exists {
		return ErrDuplicateKey
	}

	now := time.Now().UTC()
	if a.CreatedAt.IsZero() {
		a.CreatedAt = now
	}
	a.UpdatedAt = now
	if a.Status == "" {
		a.Status = "active"
	}

	m.assets[a.ID] = *a
	return nil
}

func (m *MemoryRepository) GetAsset(ctx context.Context, id string) (*Asset, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	a, ok := m.assets[id]
	if !ok {
		return nil, ErrNotFound
	}
	cp := a
	return &cp, nil
}

func (m *MemoryRepository) ListAssets(ctx context.Context, filter AssetFilter) ([]Asset, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	var results []Asset
	search := strings.ToLower(strings.TrimSpace(filter.Search))

	for _, a := range m.assets {
		if filter.SourceType != "" && !strings.EqualFold(a.SourceType, filter.SourceType) {
			continue
		}
		if filter.SourceID != "" && a.SourceID != filter.SourceID {
			continue
		}
		if filter.Engine != "" && !strings.EqualFold(a.Engine, filter.Engine) {
			continue
		}
		if filter.Environment != "" && !strings.EqualFold(a.Environment, filter.Environment) {
			continue
		}
		if filter.Status != "" && !strings.EqualFold(a.Status, filter.Status) {
			continue
		}
		if search != "" {
			match := strings.Contains(strings.ToLower(a.Name), search) ||
				strings.Contains(strings.ToLower(a.Host), search) ||
				strings.Contains(strings.ToLower(a.DBName), search)
			if !match {
				continue
			}
		}
		results = append(results, a)
	}

	// Pagination
	if filter.Offset > 0 {
		if filter.Offset >= len(results) {
			return []Asset{}, nil
		}
		results = results[filter.Offset:]
	}
	if filter.Limit > 0 && len(results) > filter.Limit {
		results = results[:filter.Limit]
	}

	return results, nil
}

func (m *MemoryRepository) UpdateAsset(ctx context.Context, a *Asset) error {
	if a == nil || a.ID == "" {
		return ErrInvalidPayload
	}
	if !IsValidSourceType(a.SourceType) {
		return ErrInvalidSource
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	existing, ok := m.assets[a.ID]
	if !ok {
		return ErrNotFound
	}

	a.CreatedAt = existing.CreatedAt
	a.UpdatedAt = time.Now().UTC()
	m.assets[a.ID] = *a
	return nil
}

func (m *MemoryRepository) DeleteAsset(ctx context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if _, ok := m.assets[id]; !ok {
		return ErrNotFound
	}
	delete(m.assets, id)
	return nil
}

func checkpointKey(sourceID, streamOrTopic, partitionOrShard string) string {
	return fmt.Sprintf("%s|%s|%s", sourceID, streamOrTopic, partitionOrShard)
}

func (m *MemoryRepository) SaveCheckpoint(ctx context.Context, cp *Checkpoint) error {
	if cp == nil || cp.SourceID == "" {
		return ErrInvalidPayload
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	cp.UpdatedAt = time.Now().UTC()
	key := checkpointKey(cp.SourceID, cp.StreamOrTopic, cp.PartitionOrShard)
	m.checkpoints[key] = *cp
	return nil
}

func (m *MemoryRepository) GetCheckpoint(ctx context.Context, sourceID, streamOrTopic, partitionOrShard string) (*Checkpoint, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	key := checkpointKey(sourceID, streamOrTopic, partitionOrShard)
	cp, ok := m.checkpoints[key]
	if !ok {
		return nil, ErrNotFound
	}
	res := cp
	return &res, nil
}

func (m *MemoryRepository) SaveQuarantine(ctx context.Context, q *QuarantinedEvent) error {
	if q == nil || q.RawPayload == "" {
		return ErrInvalidPayload
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if q.ID == "" {
		q.ID = uuid.NewString()
	}
	if q.CreatedAt.IsZero() {
		q.CreatedAt = time.Now().UTC()
	}

	m.quarantine[q.ID] = *q
	return nil
}

func (m *MemoryRepository) GetQuarantine(ctx context.Context, id string) (*QuarantinedEvent, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	q, ok := m.quarantine[id]
	if !ok {
		return nil, ErrNotFound
	}
	res := q
	return &res, nil
}

func (m *MemoryRepository) ListQuarantine(ctx context.Context, limit, offset int) ([]QuarantinedEvent, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	var results []QuarantinedEvent
	for _, q := range m.quarantine {
		results = append(results, q)
	}

	if offset > 0 {
		if offset >= len(results) {
			return []QuarantinedEvent{}, nil
		}
		results = results[offset:]
	}
	if limit > 0 && len(results) > limit {
		results = results[:limit]
	}

	return results, nil
}

func (m *MemoryRepository) SaveLicense(ctx context.Context, lic *StoredLicense) error {
	if lic == nil || lic.LicenseID == "" {
		return ErrInvalidPayload
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	// Deactivate all existing licenses
	for i := range m.licenses {
		m.licenses[i].IsActive = false
	}

	licCopy := *lic
	licCopy.IsActive = true
	if licCopy.CreatedAt.IsZero() {
		licCopy.CreatedAt = time.Now().UTC()
	}
	m.licenses = append(m.licenses, licCopy)
	return nil
}

func (m *MemoryRepository) GetActiveLicense(ctx context.Context) (*StoredLicense, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	for i := len(m.licenses) - 1; i >= 0; i-- {
		if m.licenses[i].IsActive {
			res := m.licenses[i]
			return &res, nil
		}
	}
	return nil, ErrNotFound
}

func (m *MemoryRepository) SaveLicenseAudit(ctx context.Context, audit *LicenseAuditEntry) error {
	if audit == nil {
		return ErrInvalidPayload
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	auditCopy := *audit
	if auditCopy.ID == "" {
		auditCopy.ID = "aud-" + uuid.NewString()[:8]
	}
	if auditCopy.CreatedAt.IsZero() {
		auditCopy.CreatedAt = time.Now().UTC()
	}
	m.licenseAudit = append(m.licenseAudit, auditCopy)
	return nil
}

func (m *MemoryRepository) ListLicenseAudit(ctx context.Context, limit int) ([]LicenseAuditEntry, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	total := len(m.licenseAudit)
	if limit <= 0 || limit > total {
		limit = total
	}

	res := make([]LicenseAuditEntry, 0, limit)
	for i := total - 1; i >= 0 && len(res) < limit; i-- {
		res = append(res, m.licenseAudit[i])
	}
	return res, nil
}

func (m *MemoryRepository) RecordSystemTime(ctx context.Context, now time.Time) (time.Time, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	prev := m.lastSeenClock
	if m.lastSeenClock.IsZero() || now.After(m.lastSeenClock) {
		m.lastSeenClock = now
	}
	return prev, nil
}

func (m *MemoryRepository) SaveMeteringRecord(ctx context.Context, record *MarketplaceMeteringRecord) error {
	if record == nil || record.RecordID == "" {
		return ErrInvalidPayload
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	recCopy := *record
	if recCopy.CreatedAt.IsZero() {
		recCopy.CreatedAt = time.Now().UTC()
	}
	m.metering[recCopy.RecordID] = recCopy
	return nil
}

func (m *MemoryRepository) GetMeteringRecord(ctx context.Context, recordID string) (*MarketplaceMeteringRecord, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	rec, ok := m.metering[recordID]
	if !ok {
		return nil, ErrNotFound
	}
	recCopy := rec
	return &recCopy, nil
}

func (m *MemoryRepository) ListUndeliveredMeteringRecords(ctx context.Context, limit int) ([]MarketplaceMeteringRecord, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	var results []MarketplaceMeteringRecord
	for _, rec := range m.metering {
		if !rec.Delivered {
			results = append(results, rec)
			if limit > 0 && len(results) >= limit {
				break
			}
		}
	}
	return results, nil
}

func (m *MemoryRepository) MarkMeteringRecordDelivered(ctx context.Context, recordID string, deliveredAt time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	rec, ok := m.metering[recordID]
	if !ok {
		return ErrNotFound
	}
	rec.Delivered = true
	rec.DeliveredAt = &deliveredAt
	m.metering[recordID] = rec
	return nil
}

func (m *MemoryRepository) UpdateMeteringRecordAttempt(ctx context.Context, recordID string, lastError string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	rec, ok := m.metering[recordID]
	if !ok {
		return ErrNotFound
	}
	rec.Attempts++
	rec.LastError = lastError
	m.metering[recordID] = rec
	return nil
}

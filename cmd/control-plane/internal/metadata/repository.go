// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package metadata

import (
	"context"
	"errors"
	"time"
)

var (
	ErrNotFound       = errors.New("metadata kaydı bulunamadı")
	ErrDuplicateKey   = errors.New("kayıt zaten mevcut (duplicate key)")
	ErrInvalidSource  = errors.New("geçersiz kanonik kaynak tipi")
	ErrInvalidPayload = errors.New("geçersiz veri yükü")
)

// Repository is the interface that abstracts the metadata, asset, checkpoint and quarantine operations.
type Repository interface {
	Init(ctx context.Context) error
	Close() error
	Ping(ctx context.Context) error

	// Asset (DB Asset) Management
	RegisterAsset(ctx context.Context, a *Asset) error
	GetAsset(ctx context.Context, id string) (*Asset, error)
	ListAssets(ctx context.Context, filter AssetFilter) ([]Asset, error)
	UpdateAsset(ctx context.Context, a *Asset) error
	DeleteAsset(ctx context.Context, id string) error

	// Checkpoint (Stream Position) Management
	SaveCheckpoint(ctx context.Context, cp *Checkpoint) error
	GetCheckpoint(ctx context.Context, sourceID, streamOrTopic, partitionOrShard string) (*Checkpoint, error)

	// Quarantine (Parse / Schema Errors) Management
	SaveQuarantine(ctx context.Context, q *QuarantinedEvent) error
	GetQuarantine(ctx context.Context, id string) (*QuarantinedEvent, error)
	ListQuarantine(ctx context.Context, limit, offset int) ([]QuarantinedEvent, error)

	// License Management (EE-01)
	SaveLicense(ctx context.Context, lic *StoredLicense) error
	GetActiveLicense(ctx context.Context) (*StoredLicense, error)
	ListLicenseAudit(ctx context.Context, limit int) ([]LicenseAuditEntry, error)
	SaveLicenseAudit(ctx context.Context, audit *LicenseAuditEntry) error
	RecordSystemTime(ctx context.Context, now time.Time) (lastSeen time.Time, err error)

	// Marketplace Metering (MKT-04)
	SaveMeteringRecord(ctx context.Context, record *MarketplaceMeteringRecord) error
	GetMeteringRecord(ctx context.Context, recordID string) (*MarketplaceMeteringRecord, error)
	ListUndeliveredMeteringRecords(ctx context.Context, limit int) ([]MarketplaceMeteringRecord, error)
	MarkMeteringRecordDelivered(ctx context.Context, recordID string, deliveredAt time.Time) error
	UpdateMeteringRecordAttempt(ctx context.Context, recordID string, lastError string) error
}

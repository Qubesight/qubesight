// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package license

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"
)

// AWS Marketplace entitlement check in a cluster (docs/aws-marketplace/ha-design.md section 7.1):
//   - The marketplace setting (product SKU, entitlement name, region) is only in the first node's .env (written at first boot). At startup that node writes the setting to
//     PostgreSQL (system_settings 'aws_marketplace'); nodes with no setting in their .env (those joining the cluster) read it from there. This way
//     every node's control-plane and worker trust the stored AWS marketplace record and can run the check.
//   - Only one node runs the check at a time: the control-plane holding the PostgreSQL advisory lock. If the node holding the lock goes down its session closes,
//     the lock is released and another node takes it in the next check round (the check continues even if node-1 is permanently lost).

// SettingAWSMarketplace is the system_settings key of the marketplace setting in the cluster.
const SettingAWSMarketplace = "aws_marketplace"

// marketplaceLeaderLockKey: advisory lock of the node that runs the marketplace check ("QSAWSLM").
const marketplaceLeaderLockKey int64 = 0x5153415753_4c4d

type storedMarketplaceConfig struct {
	Provider    string `json:"provider"`
	ProductSKU  string `json:"product_sku"`
	Entitlement string `json:"entitlement"`
	Region      string `json:"region"`
}

// StoreAWSMarketplaceConfig writes the setting that came from .env to the cluster (the node-specific instance ID is not written).
func StoreAWSMarketplaceConfig(ctx context.Context, db *sql.DB, c AWSMarketplaceConfig) error {
	if db == nil {
		return errors.New("ayar veritabanı yok")
	}
	b, _ := json.Marshal(storedMarketplaceConfig{Provider: string(ProviderAWS), ProductSKU: c.ProductSKU, Entitlement: c.Entitlement, Region: c.Region})
	_, err := db.ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, SettingAWSMarketplace, string(b))
	return err
}

// LoadAWSMarketplaceConfig reads the setting in the cluster (ok=false if there is none). nodeID: this node's instance ID (may be empty).
func LoadAWSMarketplaceConfig(ctx context.Context, db *sql.DB, nodeID string) (AWSMarketplaceConfig, bool, error) {
	if db == nil {
		return AWSMarketplaceConfig{}, false, errors.New("ayar veritabanı yok")
	}
	var raw []byte
	err := db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, SettingAWSMarketplace).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return AWSMarketplaceConfig{}, false, nil
	}
	if err != nil {
		return AWSMarketplaceConfig{}, false, err
	}
	var s storedMarketplaceConfig
	if err := json.Unmarshal(raw, &s); err != nil {
		return AWSMarketplaceConfig{}, false, err
	}
	if !strings.EqualFold(s.Provider, string(ProviderAWS)) {
		return AWSMarketplaceConfig{}, false, nil
	}
	return AWSMarketplaceConfig{ProductSKU: s.ProductSKU, Entitlement: s.Entitlement, Region: s.Region, NodeID: strings.TrimSpace(nodeID)}.normalize(), true, nil
}

// ResolveAWSMarketplaceConfig: if .env has a setting it uses it and writes it to the cluster (if it cannot write, it still uses it); otherwise it reads the setting in the cluster.
// source: "env" | "cluster" | "".
func ResolveAWSMarketplaceConfig(ctx context.Context, db *sql.DB, getenv func(string) string) (AWSMarketplaceConfig, bool, string) {
	if c, ok := AWSMarketplaceConfigFromEnv(getenv); ok {
		if db != nil {
			_ = StoreAWSMarketplaceConfig(ctx, db, c)
		}
		return c, true, "env"
	}
	if db == nil {
		return AWSMarketplaceConfig{}, false, ""
	}
	c, ok, err := LoadAWSMarketplaceConfig(ctx, db, getenv("QUBESIGHT_AWS_INSTANCE_ID"))
	if err != nil || !ok {
		return AWSMarketplaceConfig{}, false, ""
	}
	return c, true, "cluster"
}

// PGLeader elects a single "checker" across the cluster with a PostgreSQL advisory lock. The lock is held on a dedicated connection; if the connection
// breaks (the node or the PostgreSQL primary changed) it is retried on the next call.
type PGLeader struct {
	db  func() *sql.DB
	key int64

	mu   sync.Mutex
	conn *sql.Conn
}

// NewPGLeader: db returns the current pool on every call (the pool can be refreshed).
func NewPGLeader(db func() *sql.DB, key int64) *PGLeader {
	return &PGLeader{db: db, key: key}
}

// NewMarketplaceLeader creates the leader for the marketplace check.
func NewMarketplaceLeader(db func() *sql.DB) *PGLeader {
	return NewPGLeader(db, marketplaceLeaderLockKey)
}

// IsLeader: whether this process holds the lock (if not, it tries to acquire it).
func (l *PGLeader) IsLeader(ctx context.Context) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.conn != nil {
		pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := l.conn.PingContext(pctx)
		cancel()
		if err == nil {
			return true
		}
		_ = l.conn.Close()
		l.conn = nil
	}
	db := l.db()
	if db == nil {
		return false
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	conn, err := db.Conn(cctx)
	if err != nil {
		return false
	}
	var got bool
	if err := conn.QueryRowContext(cctx, `SELECT pg_try_advisory_lock($1)`, l.key).Scan(&got); err != nil || !got {
		_ = conn.Close()
		return false
	}
	l.conn = conn
	return true
}

// Release releases the lock (on shutdown).
func (l *PGLeader) Release() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.conn != nil {
		_ = l.conn.Close()
		l.conn = nil
	}
}

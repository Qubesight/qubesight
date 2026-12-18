// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"github.com/qubesight/control-plane/internal/metadata"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/qubesight/control-plane/internal/capabilities"
)

// CapabilitiesManager maintains system capabilities, module registry, and dynamic ingest states.
type CapabilitiesManager struct {
	conn      driver.Conn
	pg        func() *sql.DB // the settings database (the integrations are in PostgreSQL)
	registry  *capabilities.Registry
	mu        sync.RWMutex
	cached    *capabilities.SystemCapabilities
	cacheTime time.Time
	cacheTTL  time.Duration
}

// NewCapabilitiesManager creates a new CapabilitiesManager with default capabilities.
func NewCapabilitiesManager(conn driver.Conn) *CapabilitiesManager {
	return &CapabilitiesManager{
		conn:     conn,
		registry: capabilities.DefaultRegistry(),
		cacheTTL: 30 * time.Second,
	}
}

// SetMetadataDB gives the PostgreSQL provider the settings are read from.
func (cm *CapabilitiesManager) SetMetadataDB(f func() *sql.DB) { cm.pg = f }

// Registry returns the underlying capabilities.Registry.
func (cm *CapabilitiesManager) Registry() *capabilities.Registry {
	return cm.registry
}

// InvalidateCache clears cached capabilities.
func (cm *CapabilitiesManager) InvalidateCache() {
	cm.mu.Lock()
	defer cm.mu.Unlock()
	cm.cached = nil
}

func (cm *CapabilitiesManager) getCapabilities(ctx context.Context) (capabilities.SystemCapabilities, error) {
	cm.mu.RLock()
	if cm.cached != nil && time.Since(cm.cacheTime) < cm.cacheTTL {
		res := *cm.cached
		cm.mu.RUnlock()
		return res, nil
	}
	cm.mu.RUnlock()

	cm.mu.Lock()
	defer cm.mu.Unlock()
	if cm.cached != nil && time.Since(cm.cacheTime) < cm.cacheTTL {
		return *cm.cached, nil
	}

	caps := capabilities.SystemCapabilities{
		SchemaVersion:   capabilities.CapabilitySchemaVersion,
		Edition:         cm.registry.Edition(),
		Capabilities:    cm.registry.ToMap(),
		Modules:         cm.registry.GetAll(),
		FilebeatEnabled: true,
		Timestamp:       time.Now().Unix(),
	}

	// Integration states: Guardium live/archive, the Filebeat key (on if there is no record), Azure Event Hub / AWS Kinesis (the settings are in PostgreSQL)
	if cm.pg != nil {
		if dbx := cm.pg(); dbx != nil {
			if on, err := metadata.FilebeatEnabled(ctx, dbx); err == nil {
				caps.FilebeatEnabled = on
			}
			// 1. Is the Guardium live stream (Central Manager) connected?
			if err := dbx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM guardium_cm_settings WHERE cm_ip != '')`).Scan(&caps.HasGuardiumLive); err != nil {
				log.Printf("[capabilities] could not read the Guardium integration state: %v", err)
				if cm.cached != nil {
					return *cm.cached, nil
				}
				return caps, err
			}
			// 2. Is the Guardium archive (restore) environment defined?
			_ = dbx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM guardium_restore_envs)`).Scan(&caps.HasGuardiumArchive)
			caps.HasGuardium = caps.HasGuardiumLive || caps.HasGuardiumArchive
			_ = dbx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM eventhub_integrations WHERE enabled)`).Scan(&caps.EventHubEnabled)
			_ = dbx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM kinesis_integrations WHERE enabled)`).Scan(&caps.KinesisEnabled)
		}
	}

	cm.cached = &caps
	cm.cacheTime = time.Now()
	return caps, nil
}

// CapabilitiesHandler GET /api/v1/system/capabilities
func (cm *CapabilitiesManager) CapabilitiesHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("yöntem desteklenmiyor", "method not allowed"))
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	caps, err := cm.getCapabilities(ctx)
	if err != nil {
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, L("Modül durumları geçici olarak alınamadı", "Module states are temporarily unavailable"))
		return
	}
	// An (old, strict) UI that does not declare itself forward compatible gets only the frozen set it recognises; otherwise it would lock up during a patch.
	if r.URL.Query().Get("forward_compatible") != "1" {
		caps = caps.ForLegacyClient()
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(caps)
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/guardiumsync"
)

const (
	guardiumHealthLeaseTargetType guardiumsync.TargetType = "guardium_health"
	guardiumBufferUsageLeaseID                            = "buffer_usage_monitor"
	guardiumHealthLeaseTTL                                = 9 * time.Minute
)

// GuardiumHealthLeaseProvider keeps the ten-minute online-report scheduler
// exclusive when a deployment has more than one worker. It is deliberately
// separate from the report data itself: the durable lease is stored in
// PostgreSQL by the control-plane, while samples remain in ClickHouse.
type GuardiumHealthLeaseProvider interface {
	AcquireHealthLease(ctx context.Context, owner string, ttl time.Duration) (func(), error)
}

// SetHealthLeaseProvider configures the worker's durable lease channel. A nil
// provider is useful only for isolated unit tests and legacy single-process
// deployments.
func (gm *GuardiumManager) SetHealthLeaseProvider(provider GuardiumHealthLeaseProvider, owner string) {
	if gm == nil {
		return
	}
	gm.healthLeaseProvider = provider
	gm.healthLeaseOwner = strings.TrimSpace(owner)
}

func (gm *GuardiumManager) acquireBufferUsageLease(ctx context.Context) (func(), error) {
	if gm.healthLeaseProvider == nil {
		manager := gm.GetSyncEngine().LeaseMgr
		if manager == nil {
			return nil, fmt.Errorf("Guardium health lease yöneticisi hazır değil")
		}
		lease, err := manager.Acquire(guardiumHealthLeaseTargetType, guardiumBufferUsageLeaseID, "guardium-control-plane", guardiumHealthLeaseTTL)
		if err != nil {
			return nil, err
		}
		return func() { _ = manager.Release(lease.ID) }, nil
	}
	owner := gm.healthLeaseOwner
	if owner == "" {
		owner = "guardium-health-worker"
	}
	return gm.healthLeaseProvider.AcquireHealthLease(ctx, owner, guardiumHealthLeaseTTL)
}

// GuardiumHealthLeaseHandler is an internal-only endpoint used by background
// workers. It has a fixed target so the internal caller cannot lease arbitrary
// Guardium objects.
func (gm *GuardiumManager) GuardiumHealthLeaseHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	leaseManager := gm.GetSyncEngine().LeaseMgr
	if leaseManager == nil {
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, L("sağlık lease yöneticisi hazır değil", "the health lease manager is not ready"))
		return
	}

	switch r.Method {
	case http.MethodPost:
		var req struct {
			Owner      string `json:"owner"`
			TTLSeconds int    `json:"ttl_seconds"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req); err != nil {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("geçersiz lease isteği", "invalid lease request"))
			return
		}
		owner := strings.TrimSpace(req.Owner)
		if owner == "" {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("owner zorunludur", "owner is required"))
			return
		}
		ttl := guardiumHealthLeaseTTL
		if req.TTLSeconds > 0 {
			ttl = time.Duration(req.TTLSeconds) * time.Second
		}
		if ttl <= 0 || ttl > 15*time.Minute {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("ttl_seconds 1 ile 900 arasında olmalıdır", "ttl_seconds must be between 1 and 900"))
			return
		}
		lease, err := leaseManager.Acquire(guardiumHealthLeaseTargetType, guardiumBufferUsageLeaseID, owner, ttl)
		if err != nil {
			writeJSONErrorLoc(w, http.StatusConflict, L("Buff Usage Monitor toplama işlemi zaten çalışıyor", "Buff Usage Monitor collection is already running"))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"status":     "acquired",
			"lease_id":   lease.ID,
			"expires_at": lease.ExpiresAt,
		})

	case http.MethodDelete:
		var req struct {
			LeaseID string `json:"lease_id"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req); err != nil || strings.TrimSpace(req.LeaseID) == "" {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("lease_id zorunludur", "lease_id is required"))
			return
		}
		_ = leaseManager.Release(strings.TrimSpace(req.LeaseID))
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "released"})

	default:
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("POST veya DELETE gerekli", "POST or DELETE required"))
	}
}

// HTTPGuardiumHealthLeaseProvider uses the authenticated control-plane route,
// so the worker never needs database network access or credentials.
type HTTPGuardiumHealthLeaseProvider struct {
	baseURL string
	token   string
	client  *http.Client
}

func NewHTTPGuardiumHealthLeaseProvider(baseURL, token string) *HTTPGuardiumHealthLeaseProvider {
	return &HTTPGuardiumHealthLeaseProvider{
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		token:   token,
		client:  &http.Client{Timeout: 10 * time.Second},
	}
}

func (p *HTTPGuardiumHealthLeaseProvider) AcquireHealthLease(ctx context.Context, owner string, ttl time.Duration) (func(), error) {
	if p == nil || p.baseURL == "" || strings.TrimSpace(p.token) == "" {
		return nil, fmt.Errorf("durable Guardium health lease yapılandırılmamış")
	}
	payload, _ := json.Marshal(map[string]interface{}{
		"owner":       owner,
		"ttl_seconds": int(ttl.Seconds()),
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL+"/api/v1/internal/guardium-health/lease", bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("health lease isteği oluşturulamadı: %w", err)
	}
	p.addHeaders(req)
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("health lease isteği başarısız: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, fmt.Errorf("health lease HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var result struct {
		LeaseID string `json:"lease_id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil || strings.TrimSpace(result.LeaseID) == "" {
		return nil, fmt.Errorf("health lease yanıtı geçersiz")
	}
	return func() { p.release(result.LeaseID) }, nil
}

func (p *HTTPGuardiumHealthLeaseProvider) release(leaseID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	body, _ := json.Marshal(map[string]string{"lease_id": leaseID})
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, p.baseURL+"/api/v1/internal/guardium-health/lease", bytes.NewReader(body))
	if err != nil {
		return
	}
	p.addHeaders(req)
	resp, err := p.client.Do(req)
	if err == nil && resp != nil {
		_ = resp.Body.Close()
	}
}

func (p *HTTPGuardiumHealthLeaseProvider) addHeaders(req *http.Request) {
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Internal-Token", p.token)
	req.Header.Set("Authorization", "Bearer "+p.token)
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/capabilities"
)

// License gate: Enterprise ingest sources (Event Hub, Kinesis / Database Activity Streams, CloudWatch Logs direct read) are read only while Enterprise
// is active (a valid license, Azure/AWS marketplace entitlement or an ongoing trial). If the license ends or the trial expires, reading pauses LOSSLESSLY:
// events already read are written and their positions processed, then no new event is pulled and the position/cursor does not advance - events wait at the source (Event Hub retention,
// Kinesis retention, CloudWatch log group). When the license returns, reading continues where it left off. Community sources (syslog, Filebeat,
// Guardium) do not pass through this gate and never stop.
//
// Paused sources are written to PostgreSQL (system_settings 'ingest_license_pause/<worker>'); the license status screen and Pipeline -> Flow show them.

var (
	// enterpriseLicensed: the license check that tests can substitute.
	enterpriseLicensed = capabilities.Licensed
	licenseGatePoll    = 15 * time.Second
	licensePersistGap  = 5 * time.Minute

	licPauseMu   sync.Mutex
	licPaused    = map[string]time.Time{} // source label -> pause time
	licPersistAt time.Time
)

// PausedSource is an ingest source paused because a license is required.
type PausedSource struct {
	Source string    `json:"source"`
	Since  time.Time `json:"since"`
}

// LicensePausedSources are the sources paused in this worker (sorted).
func LicensePausedSources() []PausedSource {
	licPauseMu.Lock()
	defer licPauseMu.Unlock()
	out := make([]PausedSource, 0, len(licPaused))
	for s, t := range licPaused {
		out = append(out, PausedSource{Source: s, Since: t})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Source < out[j].Source })
	return out
}

// waitForEnterprise returns true immediately if Enterprise is active. Otherwise it writes what has been read (flush; processes the positions), marks the source as paused
// and waits until the license returns (it pulls no new events). False if the context ends. onPause(true/false) writes the source's own status row.
func waitForEnterprise(ctx context.Context, label string, flush func(context.Context) error, onPause func(paused bool)) bool {
	if enterpriseLicensed() {
		return true
	}
	if flush != nil {
		fctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		_ = flush(fctx)
		cancel()
	}
	licPauseMu.Lock()
	licPaused[label] = time.Now().UTC()
	licPauseMu.Unlock()
	log.Printf("[license] %s: no Enterprise license - reading paused (the position does not advance, the events wait at the source; it resumes where it left off when the license arrives)", label)
	if onPause != nil {
		onPause(true)
	}
	persistLicensePause(ctx, true)
	for !enterpriseLicensed() {
		if !sleepCtx(ctx, licenseGatePoll) {
			return false
		}
		persistLicensePause(ctx, false)
	}
	licPauseMu.Lock()
	delete(licPaused, label)
	licPauseMu.Unlock()
	log.Printf("[license] %s: Enterprise is active - reading resumes where it left off", label)
	if onPause != nil {
		onPause(false)
	}
	persistLicensePause(ctx, true)
	return true
}

// persistLicensePause writes the pause list to PostgreSQL (when it changes or every 5 minutes). If the list is empty the record is deleted.
func persistLicensePause(ctx context.Context, force bool) {
	licPauseMu.Lock()
	if !force && time.Since(licPersistAt) < licensePersistGap {
		licPauseMu.Unlock()
		return
	}
	licPersistAt = time.Now()
	list := make([]PausedSource, 0, len(licPaused))
	for s, t := range licPaused {
		list = append(list, PausedSource{Source: s, Since: t})
	}
	licPauseMu.Unlock()
	dbx := ConfigDB()
	if dbx == nil {
		return
	}
	host, _ := os.Hostname()
	key := "ingest_license_pause/" + host
	c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if len(list) == 0 {
		_, _ = dbx.ExecContext(c, `DELETE FROM system_settings WHERE key = $1`, key)
		return
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Source < list[j].Source })
	b, _ := json.Marshal(map[string]any{"sources": list, "seen_at": time.Now().UTC()})
	_, _ = dbx.ExecContext(c, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, key, string(b))
}

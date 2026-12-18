// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// fakeScan drives the scan flow without SSH/ClickHouse: it waits until release is closed (or the context
// is cancelled), then returns the given body.
func fakeScan(t *testing.T, release <-chan struct{}, body map[string]interface{}) {
	t.Helper()
	oldEnv, oldRun, oldWait := restoreScanEnv, restoreScanRun, scanSyncWait
	t.Cleanup(func() {
		restoreScanEnv, restoreScanRun, scanSyncWait = oldEnv, oldRun, oldWait
		scanStateMu.Lock()
		if scanCancelFn != nil {
			scanCancelFn()
		}
		scanRunning, scanCancelFn = false, nil
		scanStateMu.Unlock()
	})
	restoreScanEnv = func(_ *GuardiumManager, _ context.Context, id string) (*GuardiumRestoreEnvFull, error) {
		e := &GuardiumRestoreEnvFull{}
		e.EnvID = id
		e.SourceType = ArchiveSourceLocal
		return e, nil
	}
	restoreScanRun = func(_ *GuardiumManager, ctx context.Context, _ *GuardiumRestoreEnvFull, _ string, _ bool) scanOutcome {
		select {
		case <-release:
		case <-ctx.Done():
			return scanOutcome{http.StatusOK, map[string]interface{}{"status": "cancelled", "cancelled": true}}
		}
		return scanOutcome{http.StatusOK, body}
	}
}

func postScan(gm *GuardiumManager, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	gm.RestoreScanHandler(rec, httptest.NewRequest(http.MethodPost, "/api/v1/guardium/restore/scan", strings.NewReader(body)))
	return rec
}

func waitScanStopped(t *testing.T) GuardiumScanProgress {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if p := getScanProgress(); !p.Running {
			return p
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("tarama durmadı")
	return GuardiumScanProgress{}
}

// A scan that finishes successfully must show "done"; previously defer called cancel() first,
// so every scan showed "cancelled".
func TestRestoreScanFinishedPhaseIsDone(t *testing.T) {
	release := make(chan struct{})
	close(release)
	fakeScan(t, release, map[string]interface{}{
		"status": "success", "files": []GuardiumRestoreFile{{FileName: "a"}}, "available_count": 1, "cancelled": false,
	})
	rec := postScan(&GuardiumManager{}, `{"env_id":"env-1"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("kod %d, gövde %s", rec.Code, rec.Body)
	}
	var resp map[string]interface{}
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp["status"] != "success" || resp["files"] == nil {
		t.Fatalf("eşzamanlı yanıt eski biçimde olmalı: %v", resp)
	}
	p := waitScanStopped(t)
	if p.Phase != "done" {
		t.Fatalf("faz %q, done bekleniyordu", p.Phase)
	}
	if p.Result == nil || p.Result["available_count"] != 1 {
		t.Fatalf("sonuç özeti eksik: %v", p.Result)
	}
	if _, ok := p.Result["files"]; ok {
		t.Fatal("ilerleme sonucu dosya listesini taşımamalı")
	}
	if p.FinishedAt == nil || p.FinishedAt.IsZero() {
		t.Fatal("finished_at boş")
	}
}

// A long-running scan does not hold the request: it returns 202, the scan continues in the background and
// its result appears in the progress (previously it was cut off after 10 minutes).
func TestRestoreScanLongRunGoesAsync(t *testing.T) {
	release := make(chan struct{})
	fakeScan(t, release, map[string]interface{}{"status": "success", "tested_count": 2432, "cancelled": false})
	scanSyncWait = 20 * time.Millisecond

	rec := postScan(&GuardiumManager{}, `{"env_id":"env-1"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("kod %d, 202 bekleniyordu", rec.Code)
	}
	var resp map[string]interface{}
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp["async"] != true || resp["status"] != "running" {
		t.Fatalf("yanıt: %v", resp)
	}
	if p := getScanProgress(); !p.Running {
		t.Fatal("tarama arka planda sürmeli")
	}
	// The second request sees the conflict.
	if rec2 := postScan(&GuardiumManager{}, `{"env_id":"env-1"}`); rec2.Code != http.StatusConflict {
		t.Fatalf("ikinci tarama kodu %d, 409 bekleniyordu", rec2.Code)
	}
	close(release)
	p := waitScanStopped(t)
	if p.Phase != "done" || p.Result["tested_count"] != 2432 {
		t.Fatalf("faz %q sonuç %v", p.Phase, p.Result)
	}
}

func TestRestoreScanCancelEndpointMarksCancelled(t *testing.T) {
	release := make(chan struct{})
	fakeScan(t, release, map[string]interface{}{"status": "success"})
	scanSyncWait = 20 * time.Millisecond
	gm := &GuardiumManager{}
	if rec := postScan(gm, `{"env_id":"env-1"}`); rec.Code != http.StatusAccepted {
		t.Fatalf("kod %d", rec.Code)
	}
	gm.RestoreScanCancelHandler(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/api/v1/guardium/restore/scan/cancel", nil))
	p := waitScanStopped(t)
	if p.Phase != "cancelled" {
		t.Fatalf("faz %q, cancelled bekleniyordu", p.Phase)
	}
}

// In a scan restarted with force, the completion of the old scan does not overwrite the state of the new one.
func TestRestoreScanForceRestartKeepsNewScanState(t *testing.T) {
	release := make(chan struct{})
	fakeScan(t, release, map[string]interface{}{"status": "success"})
	scanSyncWait = 20 * time.Millisecond
	gm := &GuardiumManager{}
	if rec := postScan(gm, `{"env_id":"env-1"}`); rec.Code != http.StatusAccepted {
		t.Fatalf("ilk tarama kodu %d", rec.Code)
	}
	if rec := postScan(gm, `{"env_id":"env-2","force":true}`); rec.Code != http.StatusAccepted {
		t.Fatalf("ikinci tarama kodu %d", rec.Code)
	}
	time.Sleep(50 * time.Millisecond) // let the completion of the old scan after cancellation be processed
	p := getScanProgress()
	if !p.Running || p.EnvID != "env-2" {
		t.Fatalf("yeni tarama sürmeli: %+v", p)
	}
	scanStateMu.Lock()
	running := scanRunning
	scanStateMu.Unlock()
	if !running {
		t.Fatal("eski taramanın bitişi scanRunning'i sıfırladı")
	}
	close(release)
	if p := waitScanStopped(t); p.Phase != "done" || p.EnvID != "env-2" {
		t.Fatalf("faz %q env %q", p.Phase, p.EnvID)
	}
}

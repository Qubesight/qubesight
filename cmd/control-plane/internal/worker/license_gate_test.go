// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"
)

func withLicenseSwitch(t *testing.T, initial bool) *atomic.Bool {
	t.Helper()
	var on atomic.Bool
	on.Store(initial)
	prevL, prevP := enterpriseLicensed, licenseGatePoll
	enterpriseLicensed = on.Load
	licenseGatePoll = 10 * time.Millisecond
	t.Cleanup(func() {
		enterpriseLicensed, licenseGatePoll = prevL, prevP
		licPauseMu.Lock()
		licPaused = map[string]time.Time{}
		licPauseMu.Unlock()
	})
	return &on
}

func ehTestPayload(t *testing.T, sql string) []byte {
	t.Helper()
	b, err := json.Marshal([]RawLog{{SqlTimestamp: "2026-11-12 10:00:00", DbUser: "a", SqlQuery: sql, IsParsed: true}})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func waitUntil(t *testing.T, d time.Duration, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("zaman aşımı: " + what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

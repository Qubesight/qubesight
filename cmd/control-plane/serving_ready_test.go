// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func servingTest(meta, ch error, fallback bool) (*servingReadiness, *atomic.Int64) {
	var calls atomic.Int64
	s := newServingReadiness(
		func(context.Context) error { calls.Add(1); return meta },
		func(context.Context) error { return ch },
		func() bool { return fallback })
	return s, &calls
}

func TestServingReadinessCoversMetadataAndClickHouse(t *testing.T) {
	boom := errors.New("down")
	for _, c := range []struct {
		name     string
		meta, ch error
		fallback bool
		want     int
	}{
		{"all ok", nil, nil, false, 200},
		{"clickhouse down", nil, boom, false, 503},
		{"metadata down", boom, nil, false, 503},
		{"in-memory fallback", nil, nil, true, 503},
	} {
		s, _ := servingTest(c.meta, c.ch, c.fallback)
		rec := httptest.NewRecorder()
		s.handler(rec, httptest.NewRequest(http.MethodGet, "/readyz?scope=serving", nil))
		if rec.Code != c.want {
			t.Errorf("%s: got %d, want %d", c.name, rec.Code, c.want)
		}
		body := rec.Body.String()
		if strings.Contains(body, "clickhouse") || strings.Contains(body, "metadata") || strings.Contains(body, "version") {
			t.Errorf("%s: the answer must be information-poor, got %q", c.name, body)
		}
	}
}

func TestServingReadinessIsCachedAndTimeBounded(t *testing.T) {
	s, calls := servingTest(nil, nil, false)
	now := time.Unix(1000, 0)
	s.now = func() time.Time { return now }
	for i := 0; i < 5; i++ {
		s.check(context.Background())
	}
	if calls.Load() != 1 {
		t.Fatalf("five probes inside the ttl must cost one evaluation, got %d", calls.Load())
	}
	now = now.Add(3 * time.Second)
	s.check(context.Background())
	if calls.Load() != 2 {
		t.Fatalf("after the ttl it must re-evaluate, got %d", calls.Load())
	}

	// a frozen dependency is cut off by the hard timeout and counts as not ready
	frozen := newServingReadiness(
		func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() },
		func(context.Context) error { return nil },
		nil)
	frozen.timeout = 100 * time.Millisecond
	start := time.Now()
	if res := frozen.check(context.Background()); res.Ready {
		t.Fatal("a frozen metadata store must not be ready")
	}
	if time.Since(start) > time.Second {
		t.Fatalf("the check must be bounded by its timeout, took %v", time.Since(start))
	}
}

func TestServingReadinessNilDependenciesAreNotReady(t *testing.T) {
	s := newServingReadiness(nil, nil, nil)
	if s.check(context.Background()).Ready {
		t.Fatal("unconfigured dependencies must not be ready")
	}
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package main

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestRetryNetRetriesOnlyTransientNetworkErrors(t *testing.T) {
	old := netRetryWaits
	netRetryWaits = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
	defer func() { netRetryWaits = old }()

	calls := 0
	v, err := retryNet(context.Background(), "test", func() (string, error) {
		calls++
		if calls < 3 {
			return "", fmt.Errorf(`Head "http://192.0.2.183:9400/qubesight-worm/backups/keys/b2761732.json": dial tcp 192.0.2.183:9400: i/o timeout`)
		}
		return "ok", nil
	})
	if err != nil || v != "ok" || calls != 3 {
		t.Fatalf("geçici hata yeniden denenmeli: v=%q err=%v calls=%d", v, err, calls)
	}

	calls = 0
	_, err = retryNet(context.Background(), "test", func() (int, error) {
		calls++
		return 0, errors.New("yedek parolası yanlış (bu yedeğin anahtarıyla eşleşmiyor)")
	})
	if err == nil || calls != 1 {
		t.Fatalf("kalıcı hata yeniden denenmemeli: calls=%d", calls)
	}

	calls = 0
	_, err = retryNet(context.Background(), "test", func() (int, error) {
		calls++
		return 0, errors.New("dial tcp 10.0.0.1:9400: connect: connection refused")
	})
	if err == nil || calls != 4 {
		t.Fatalf("hep düşen bağlantı sınırlı sayıda denenmeli: calls=%d", calls)
	}
}

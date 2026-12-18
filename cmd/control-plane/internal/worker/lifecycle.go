// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"context"
	"sync"
)

// Watchers stay registered until cancelled, so their children can be added
// while shutdown waits. Start watchers before calling WaitCloudConsumers.
var cloudConsumers sync.WaitGroup

func startCloudConsumer(run func()) {
	cloudConsumers.Add(1)
	go func() { defer cloudConsumers.Done(); run() }()
}

func WaitCloudConsumers(ctx context.Context) error {
	done := make(chan struct{})
	go func() { cloudConsumers.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

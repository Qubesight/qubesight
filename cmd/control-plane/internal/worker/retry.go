// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"context"
	"math/rand"
	"time"
)

// drainBeforeFetch prevents a failed batch from growing during a sink outage.
// The caller must clear its buffer only after both persistence and acknowledgement.
func drainBeforeFetch(ctx context.Context, flush func(context.Context) error) error {
	delay := 100 * time.Millisecond
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		attempt, cancel := context.WithTimeout(ctx, 15*time.Second)
		err := flush(attempt)
		cancel()
		if err == nil {
			return nil
		}
		timer := time.NewTimer(delay + time.Duration(rand.Int63n(int64(delay/2))))
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		if delay < 4*time.Second {
			delay *= 2
		}
	}
}

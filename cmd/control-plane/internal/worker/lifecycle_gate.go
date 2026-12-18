// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"context"
	"errors"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/qubesight/control-plane/internal/lifecycle"
)

// Disk protection (Settings -> Data Lifecycle). The control-plane makes the decision and writes it with an expiry to storage_lifecycle_state; the worker reads it every 10 s.
//   - hold (pause): events are not written, flushBatch returns ErrStoragePaused; the batch stays in memory, the Kafka/Event Hub/Kinesis position is
//     not advanced, and when the buffer fills reading stops. Events wait at the source and are written when space is freed: there is no loss.
//   - drop: if the customer chose it knowingly, events are not written, they are counted per DB user and the position is advanced (the events are lost).
// The state is recorded with an expiry; even if it cannot be read, writing resumes by itself when its expiry (tracked locally) passes.

// ErrStoragePaused: disk protection is holding incoming events; the batch was not written and the position was not advanced (it will be retried).
var ErrStoragePaused = errors.New("disk koruması: olaylar kaynakta bekletiliyor")

var (
	lifecycleHold    atomic.Value // string: lifecycle.Hold*
	lifecycleExpires atomic.Int64 // end of the state's validity (unix nano); also checked on a read error

	lifecycleDropped  atomic.Uint64 // events dropped in this process
	lifecycleRecorded atomic.Uint64 // whose count could be written

	droppedMu      sync.Mutex
	droppedPending = map[lifecycle.DroppedKey]uint64{} // counts that could not be written: retried at the next opportunity
	pausedLogAt    atomic.Int64
)

// LifecycleHold returns the current write mode ("" | pause | drop). An expired state is ignored.
func LifecycleHold() string {
	h, _ := lifecycleHold.Load().(string)
	if h == "" || time.Now().UnixNano() >= lifecycleExpires.Load() {
		return lifecycle.HoldNone
	}
	return h
}

// StartLifecycleWatcher, yazma kipini izler.
func StartLifecycleWatcher(ctx context.Context, chConn ehConnIface) {
	if err := lifecycle.EnsureTables(ctx, chConn); err != nil {
		log.Printf("[lifecycle] could not prepare the tables: %v", err)
	}
	go func() {
		t := time.NewTicker(10 * time.Second)
		defer t.Stop()
		for {
			refreshLifecycleState(ctx, chConn)
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
}

func refreshLifecycleState(ctx context.Context, chConn ehConnIface) {
	prev := LifecycleHold()
	st, err := lifecycle.ReadState(ctx, chConn, time.Now())
	if err != nil {
		// If it cannot be read, the last state is valid only until its own expiry passes (LifecycleHold checks the expiry).
		return
	}
	lifecycleHold.Store(st.Hold)
	lifecycleExpires.Store(st.ExpiresAt.UnixNano())
	if now := LifecycleHold(); now != prev {
		switch now {
		case lifecycle.HoldPause:
			log.Printf("[lifecycle] DISK PROTECTION: incoming events are held at the source, no loss (%s)", st.Reason)
		case lifecycle.HoldDrop:
			log.Printf("[lifecycle] DISK PROTECTION: incoming events are not written, only counted per DB user (%s)", st.Reason)
		default:
			log.Printf("[lifecycle] disk protection lifted: events are being written again")
		}
	}
}

// pauseFlush waits without writing the batch in hold mode and returns ErrStoragePaused (the caller keeps the batch and does not advance the position).
func pauseFlush(ctx context.Context) error {
	if last := pausedLogAt.Load(); time.Since(time.Unix(0, last)) > time.Minute {
		pausedLogAt.Store(time.Now().UnixNano())
		log.Printf("[lifecycle] disk full: events are not written, they wait at the source")
	}
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second): // so as not to strain ClickHouse with a tight loop
	}
	return ErrStoragePaused
}

// dropBatch counts the rows of a batch to be kept, per DB user and source, in drop mode. If the count cannot be written (disk full) it
// accumulates in memory and is written again on the next call.
func (w *IngestionWorker) dropBatch(ctx context.Context, batch []RawLog, kept []int, defaultSource string) {
	minute := time.Now().UTC().Truncate(time.Minute)
	droppedMu.Lock()
	for _, i := range kept {
		u := strings.TrimSpace(batch[i].DbUser)
		if u == "" {
			u = "(bilinmiyor)"
		}
		src := batch[i].Source
		if src == "" {
			src = defaultSource
		}
		droppedPending[lifecycle.DroppedKey{Minute: minute, DBUser: u, Source: src}]++
	}
	counts := droppedPending
	droppedPending = map[lifecycle.DroppedKey]uint64{}
	droppedMu.Unlock()
	lifecycleDropped.Add(uint64(len(kept)))

	var n uint64
	for _, c := range counts {
		n += c
	}
	if err := lifecycle.RecordDropped(ctx, w.chConn, counts); err != nil {
		log.Printf("[lifecycle] could not write the count of the %d dropped events, will retry: %v", n, err)
		droppedMu.Lock()
		for k, c := range counts {
			droppedPending[k] += c
		}
		droppedMu.Unlock()
		return
	}
	lifecycleRecorded.Add(n)
}

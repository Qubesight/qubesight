// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package jobs

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// DefaultMinDiskFreeBytes is the minimum free scratch space required (500 MB)
// to prevent disk starvation of live ingest or database engines.
const DefaultMinDiskFreeBytes uint64 = 500 * 1024 * 1024

// DefaultMaxScratchBytes is the default cumulative scratch write limit (50 GB)
// per restore job to prevent disk exhaustion.
const DefaultMaxScratchBytes uint64 = 50 * 1024 * 1024 * 1024

// CheckDiskQuota verifies that the filesystem hosting the given path has at least
// minFreeBytes of available disk space.
func CheckDiskQuota(path string, minFreeBytes uint64) (uint64, error) {
	target := path
	if target == "" {
		target = os.TempDir()
	}

	// If directory does not exist yet, inspect the closest existing parent
	for {
		if _, err := os.Stat(target); err == nil {
			break
		}
		parent := filepath.Dir(target)
		if parent == target {
			target = os.TempDir()
			break
		}
		target = parent
	}

	freeBytes, err := getDiskFreeSpace(target)
	if err != nil {
		return 0, err
	}

	if freeBytes < minFreeBytes {
		return freeBytes, ErrDiskQuotaExceed
	}

	return freeBytes, nil
}

// RestoreQuotaLimiter ensures that heavy restore jobs run in an isolated queue
// with strictly bounded concurrency and voluntary rate throttling so live ingestion
// and UI remain within their performance profile.
type RestoreQuotaLimiter struct {
	mu           sync.Mutex
	maxActive    int
	activeJobs   int
	throttleWait time.Duration
}

func NewRestoreQuotaLimiter(maxActive int, throttleWait time.Duration) *RestoreQuotaLimiter {
	if maxActive <= 0 {
		maxActive = 1
	}
	return &RestoreQuotaLimiter{
		maxActive:    maxActive,
		throttleWait: throttleWait,
	}
}

var ErrQuotaExceeded = errors.New("maximum concurrent restore jobs reached")

func (l *RestoreQuotaLimiter) AcquireSlot() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.activeJobs >= l.maxActive {
		return ErrQuotaExceeded
	}
	l.activeJobs++
	return nil
}

func (l *RestoreQuotaLimiter) ReleaseSlot() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.activeJobs > 0 {
		l.activeJobs--
	}
}

func (l *RestoreQuotaLimiter) Throttle(ctx context.Context) error {
	if l.throttleWait <= 0 {
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(l.throttleWait):
		return nil
	}
}

// CumulativeDiskTracker monitors cumulative disk usage across multiple files in a job
// and ensures small files or cumulative writes cannot bypass disk quota checks.
type CumulativeDiskTracker struct {
	mu              sync.Mutex
	dir             string
	minFreeBytes    uint64
	maxScratchBytes uint64 // optional cumulative scratch bytes ceiling
	totalWritten    int64
	bytesSinceChk   int64
	checkInterval   int64
}

func NewCumulativeDiskTracker(dir string, minFreeBytes uint64) *CumulativeDiskTracker {
	return &CumulativeDiskTracker{
		dir:           dir,
		minFreeBytes:  minFreeBytes,
		checkInterval: 5 * 1024 * 1024, // 5MB interval
	}
}

// NewCumulativeDiskTrackerWithLimit creates a tracker with both minimum free disk space
// and a cumulative scratch write byte limit.
func NewCumulativeDiskTrackerWithLimit(dir string, minFreeBytes, maxScratchBytes uint64) *CumulativeDiskTracker {
	return &CumulativeDiskTracker{
		dir:             dir,
		minFreeBytes:    minFreeBytes,
		maxScratchBytes: maxScratchBytes,
		checkInterval:   5 * 1024 * 1024,
	}
}

// SetMaxScratchBytes sets a cumulative scratch ceiling. If total writes exceed this,
// ErrDiskQuotaExceed is returned.
func (c *CumulativeDiskTracker) SetMaxScratchBytes(max uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.maxScratchBytes = max
}

// SetCheckInterval adjusts the frequency of filesystem free space checks.
func (c *CumulativeDiskTracker) SetCheckInterval(interval int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.checkInterval = interval
}

// TotalWritten returns the cumulative bytes tracked so far.
func (c *CumulativeDiskTracker) TotalWritten() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.totalWritten
}

// ResetWritten resets: it is called after the scratch files of an archive have been cleaned. The quota must apply not to the job's
// total writes but to the scratch space on disk at that moment; otherwise a long job of thousands of
// archives exceeds the cumulative limit even when the disk is empty.
func (c *CumulativeDiskTracker) ResetWritten() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.totalWritten = 0
	c.bytesSinceChk = 0
}

// Check verifies disk quota immediately against both free space and cumulative limits.
func (c *CumulativeDiskTracker) Check() (uint64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.maxScratchBytes > 0 && uint64(c.totalWritten) >= c.maxScratchBytes {
		return 0, ErrDiskQuotaExceed
	}
	c.bytesSinceChk = 0
	return CheckDiskQuota(c.dir, c.minFreeBytes)
}

// AddBytes adds written bytes across files and checks disk quota when threshold is reached
// or if cumulative scratch limit is exceeded.
func (c *CumulativeDiskTracker) AddBytes(n int64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.totalWritten += n
	if c.maxScratchBytes > 0 && uint64(c.totalWritten) > c.maxScratchBytes {
		return ErrDiskQuotaExceed
	}
	c.bytesSinceChk += n
	if c.bytesSinceChk >= c.checkInterval {
		if _, err := CheckDiskQuota(c.dir, c.minFreeBytes); err != nil {
			return err
		}
		c.bytesSinceChk = 0
	}
	return nil
}

// QuotaCheckingWriter wraps an io.Writer and verifies available disk space using a cumulative tracker or local counter.
type QuotaCheckingWriter struct {
	w             io.Writer
	dir           string
	minFreeBytes  uint64
	bytesWritten  int64
	checkInterval int64
	tracker       *CumulativeDiskTracker
}

func NewQuotaCheckingWriter(w io.Writer, dir string, minFreeBytes uint64) *QuotaCheckingWriter {
	return &QuotaCheckingWriter{
		w:             w,
		dir:           dir,
		minFreeBytes:  minFreeBytes,
		checkInterval: 5 * 1024 * 1024, // verify every 5MB written
	}
}

func NewQuotaCheckingWriterWithTracker(w io.Writer, tracker *CumulativeDiskTracker) *QuotaCheckingWriter {
	if tracker == nil {
		return NewQuotaCheckingWriter(w, "", DefaultMinDiskFreeBytes)
	}
	return &QuotaCheckingWriter{
		w:             w,
		dir:           tracker.dir,
		minFreeBytes:  tracker.minFreeBytes,
		tracker:       tracker,
		checkInterval: tracker.checkInterval,
	}
}

// SetCheckInterval adjusts the frequency of filesystem free space checks.
func (q *QuotaCheckingWriter) SetCheckInterval(interval int64) {
	q.checkInterval = interval
}

func (q *QuotaCheckingWriter) Write(p []byte) (int, error) {
	if q.tracker != nil {
		if err := q.tracker.AddBytes(int64(len(p))); err != nil {
			return 0, err
		}
		return q.w.Write(p)
	}

	q.bytesWritten += int64(len(p))
	if q.bytesWritten >= q.checkInterval {
		if _, err := CheckDiskQuota(q.dir, q.minFreeBytes); err != nil {
			return 0, err
		}
		q.bytesWritten = 0
	}
	return q.w.Write(p)
}

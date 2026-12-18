// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"crypto/sha256"
	"errors"
	"sync"
	"time"
)

// Facts-hybrid report count as ONE background job per identical request (2.0.140).
//
// Before: the Reports screen polls `count_only` until the total is exact. The facts-hybrid count (factsHybridCount: facts for the exact days, a raw
// FINAL count for the remainder) ran INSIDE every poll with the request's context, so a slow remainder was cancelled at the end of the poll (50 s
// statement limit / 60 s handler limit / the client's 30 s timeout) and started again by the next poll: lab, one-year INSERT, 54 cancelled
// statements of up to 8 GiB and no number in 440 s.
// Now: the first poll starts one job on a detached context (10 minute hard limit); a poll waits for it a few seconds and otherwise answers "pending";
// every further poll with the same filters attaches to the running job (no new statement); the finished result is kept for hybridCountKeep so the
// polls pick it up. A job that finishes inside the wait is not kept (the next request counts fresh, as before).

var (
	// hybridCountWait: how long one request waits for the job before it answers "pending".
	hybridCountWait = 6 * time.Second
	// hybridCountLimit: hard upper limit of one count job.
	hybridCountLimit = 10 * time.Minute
	// hybridCountKeep: how long a finished (polled) result or failure stays for the polls of the same filters.
	hybridCountKeep = 30 * time.Second
	// hybridCountFailKeep: how long a failure is shown to the polls before a new job may start.
	hybridCountFailKeep = 15 * time.Second
	// hybridCountStartHook: test seam, called inside the job before the count runs.
	hybridCountStartHook func()
)

const hybridCountMaxJobs = 16

type hybridCountOutcome struct {
	count   uint64
	ok      bool // the facts path applied; false = not applicable, the caller continues with the direct count
	archive bool
	err     error
}

type hybridCountJob struct {
	done      chan struct{}
	out       hybridCountOutcome
	started   time.Time
	completed time.Time
	gen       uint64
	polled    bool // a request was answered "pending" for this job: keep the result for the polls
}

type hybridCountStore struct {
	mu   sync.Mutex
	jobs map[[32]byte]*hybridCountJob
	gen  uint64
	// runs counts started jobs (tests: N polls = one run).
	runs int64
}

var hybridCounts = &hybridCountStore{jobs: map[[32]byte]*hybridCountJob{}}

func (s *hybridCountStore) clear() {
	s.mu.Lock()
	s.gen++
	s.jobs = map[[32]byte]*hybridCountJob{}
	s.mu.Unlock()
}

func (s *hybridCountStore) runCount() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.runs
}

// elapsed: age of the running job for the key (0 when none), for the pending answer.
func (s *hybridCountStore) elapsed(key string) time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	if j := s.jobs[sha256.Sum256([]byte(key))]; j != nil {
		return time.Since(j.started)
	}
	return 0
}

// get: result of the job for key, starting it with fn when none runs (or the kept result is older than hybridCountKeep). fn gets a context that is
// detached from the request (values kept) and ends at hybridCountLimit. finished=false: still running after wait (or the request ended).
func (s *hybridCountStore) get(reqCtx context.Context, key string, wait time.Duration, fn func(ctx context.Context) hybridCountOutcome) (out hybridCountOutcome, finished bool) {
	h := sha256.Sum256([]byte(key))
	s.mu.Lock()
	j := s.jobs[h]
	if j != nil && !j.completed.IsZero() && (time.Since(j.completed) >= hybridCountKeep || (j.out.err != nil && time.Since(j.completed) >= hybridCountFailKeep)) {
		delete(s.jobs, h)
		j = nil
	}
	if j == nil {
		running := 0
		for _, o := range s.jobs {
			if o.completed.IsZero() {
				running++
			}
		}
		if running >= hybridCountMaxJobs {
			s.mu.Unlock()
			return hybridCountOutcome{err: errL("rapor sayımı kuyruğu dolu", "the report count queue is full")}, true
		}
		j = &hybridCountJob{done: make(chan struct{}), started: time.Now(), gen: s.gen}
		s.jobs[h] = j
		s.runs++
		gen := s.gen
		jobCtx, cancel := context.WithTimeout(context.WithoutCancel(reqCtx), hybridCountLimit)
		go func() {
			defer cancel()
			if hybridCountStartHook != nil {
				hybridCountStartHook()
			}
			res := fn(jobCtx)
			if res.err != nil && (errors.Is(res.err, context.DeadlineExceeded) || errors.Is(res.err, context.Canceled)) {
				res.err = errL("Sayım 10 dakikalık üst sınıra ulaştı; süzgeci ya da zaman aralığını daraltın",
					"The count reached the 10-minute limit; narrow the filter or the time range")
			}
			s.mu.Lock()
			j.out, j.completed = res, time.Now()
			if !j.polled && s.jobs[h] == j {
				delete(s.jobs, h) // nobody is waiting for it later: not kept
			}
			if s.gen != gen {
				delete(s.jobs, h)
			}
			close(j.done)
			s.mu.Unlock()
		}()
	}
	s.mu.Unlock()
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-j.done:
		return j.out, true
	case <-timer.C:
	case <-reqCtx.Done():
	}
	s.mu.Lock()
	j.polled = true
	if !j.completed.IsZero() && s.jobs[h] != j && j.gen == s.gen {
		s.jobs[h] = j // finished between the wait and now: keep it for the next poll
	}
	s.mu.Unlock()
	select {
	case <-j.done:
		return j.out, true
	default:
		return hybridCountOutcome{}, false
	}
}

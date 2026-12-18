// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"
)

// Self-audit disk spool (2.0.116): a record that was enqueued but not yet written to PostgreSQL (a database outage, or a crash between enqueue and
// flush) survives a control-plane restart. Write-ahead: Enqueue appends the record (with its final event id) to a per-process file BEFORE the
// asynchronous writer sees it; once PostgreSQL has the record it is acknowledged, and when nothing is outstanding the file is truncated. On start,
// files of dead processes are replayed in order and removed. Replay is idempotent: audit_events.event_id is unique and recordBatch skips ids that
// are already stored, so a record written just before a crash is not duplicated.
//
// Durability: every append is a write(2) to the file (survives a process crash); fsync is batched every 200 ms so the request path never waits for
// the disk (a power loss can lose at most the last 200 ms). Files are 0600 in a 0700 directory and hold only what the audit record holds.
// Size cap: appends beyond the cap are refused and the record is counted as dropped (the "records dropped" alert). Every writer holds an flock on
// its own file, so a second control-plane replica on the same volume (blue/green patch) never touches a live sibling's file.

const (
	auditSpoolPrefix = "audit-spool-"
	auditSpoolSync   = 200 * time.Millisecond
	// auditSpoolMaxBytes: about 100,000 typical records.
	auditSpoolMaxBytes = 64 << 20
)

type auditDisk struct {
	mu    sync.Mutex
	dir   string
	path  string
	f     *os.File
	max   int64
	size  int64
	live  map[string]struct{}
	dirty bool
	stop  chan struct{}
}

// openAuditDisk creates this process's spool file and returns the records left by dead processes (oldest file first, line order kept) after
// re-persisting them into its own file; the old files are removed only after that.
func openAuditDisk(dir string, max int64) (*auditDisk, []AuditEvent, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, nil, err
	}
	_ = os.Chmod(dir, 0o700)
	names, _ := filepath.Glob(filepath.Join(dir, auditSpoolPrefix+"*.jsonl"))
	sort.Strings(names)
	type old struct {
		path string
		f    *os.File
	}
	var olds []old
	var replay []AuditEvent
	for _, p := range names {
		f, err := os.OpenFile(p, os.O_RDWR, 0o600)
		if err != nil {
			continue
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			f.Close() // a live sibling owns it
			continue
		}
		replay = append(replay, readSpoolEvents(f)...)
		olds = append(olds, old{p, f})
	}
	path := filepath.Join(dir, fmt.Sprintf("%s%d-%d.jsonl", auditSpoolPrefix, time.Now().UnixNano(), os.Getpid()))
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		for _, o := range olds {
			o.f.Close()
		}
		return nil, nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, nil, err
	}
	d := &auditDisk{dir: dir, path: path, f: f, max: max, live: map[string]struct{}{}, stop: make(chan struct{})}
	for _, ev := range replay {
		d.append(ev) // beyond the cap a replayed record is still written from memory; it just is not kept on disk twice
	}
	_ = f.Sync()
	for _, o := range olds {
		_ = os.Remove(o.path)
		o.f.Close()
	}
	go d.syncLoop()
	return d, replay, nil
}

// readSpoolEvents reads valid lines; a corrupted or torn line (crash mid-write) is skipped, never fatal.
func readSpoolEvents(f *os.File) []AuditEvent {
	var out []AuditEvent
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var ev AuditEvent
		if json.Unmarshal(line, &ev) != nil || ev.EventID == "" || ev.Category == "" || ev.Action == "" {
			continue
		}
		out = append(out, ev)
	}
	return out
}

func (d *auditDisk) syncLoop() {
	t := time.NewTicker(auditSpoolSync)
	defer t.Stop()
	for {
		select {
		case <-d.stop:
			return
		case <-t.C:
			d.mu.Lock()
			if d.dirty {
				_ = d.f.Sync()
				d.dirty = false
			}
			d.mu.Unlock()
		}
	}
}

// append writes the record. ok=false: not on disk; full=true means the size cap was hit (the caller counts the record as dropped); a plain
// write error (disk full, volume gone) returns full=false so the record still travels the in-memory path.
func (d *auditDisk) append(ev AuditEvent) (ok, full bool) {
	if ev.EventID == "" {
		return false, false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, dup := d.live[ev.EventID]; dup {
		return true, false
	}
	b, err := json.Marshal(ev)
	if err != nil {
		return false, false
	}
	b = append(b, '\n')
	if d.size+int64(len(b)) > d.max {
		return false, true
	}
	if _, err := d.f.Write(b); err != nil {
		log.Printf("[self-audit] spool write failed (record continues in memory): %v", err)
		return false, false
	}
	d.size += int64(len(b))
	d.live[ev.EventID] = struct{}{}
	d.dirty = true
	return true, false
}

// ack marks records as stored (or deliberately dropped); the file is truncated once nothing is outstanding.
func (d *auditDisk) ack(ids []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, id := range ids {
		delete(d.live, id)
	}
	if len(d.live) == 0 && d.size > 0 {
		if err := d.f.Truncate(0); err == nil {
			d.size = 0
			d.dirty = false
		}
	}
}

func (d *auditDisk) close() {
	select {
	case <-d.stop:
		return
	default:
		close(d.stop)
	}
	d.mu.Lock()
	_ = d.f.Sync()
	_ = d.f.Close()
	d.mu.Unlock()
}

// ---- AuditService glue ----

// EnableSpool turns the disk spool on (dir empty: memory only, the alert then comes sooner) and queues the records left by a previous run.
func (s *AuditService) EnableSpool(dir string, max int64) error {
	if strings.TrimSpace(dir) == "" {
		return nil
	}
	if max <= 0 {
		max = auditSpoolMaxBytes
	}
	d, replay, err := openAuditDisk(dir, max)
	if err != nil {
		log.Printf("[self-audit] disk spool unavailable (%v): records are kept in memory only", err)
		return err
	}
	s.diskMu.Lock()
	s.disk = d
	s.diskMu.Unlock()
	if len(replay) > 0 {
		log.Printf("[self-audit] %d record(s) from a previous run are replayed", len(replay))
		s.pending.Add(int64(len(replay)))
		s.spoolEvents(replay)
	}
	return nil
}

func (s *AuditService) diskSpool() *auditDisk {
	s.diskMu.Lock()
	defer s.diskMu.Unlock()
	return s.disk
}

// persist gives the record its final identity and writes it ahead to disk. ok=false: the size cap was hit, the record is dropped and counted.
func (s *AuditService) persist(ev AuditEvent) (AuditEvent, bool) {
	if ev.EventID == "" {
		ev.EventID = uuid.NewString()
	}
	if ev.OccurredAt.IsZero() {
		ev.OccurredAt = time.Now()
	}
	d := s.diskSpool()
	if d == nil {
		return ev, true
	}
	if _, full := d.append(ev); full {
		s.countDropped(1)
		log.Printf("[self-audit] disk spool is full: record dropped (%s.%s)", ev.Category, ev.Action)
		return ev, false
	}
	return ev, true
}

func (s *AuditService) ackDisk(evs ...AuditEvent) {
	if d := s.diskSpool(); d != nil {
		ids := make([]string, 0, len(evs))
		for _, e := range evs {
			ids = append(ids, e.EventID)
		}
		d.ack(ids)
	}
}

// BacklogAlertAfter: how long a backlog may wait before the alert; shorter without a disk spool because a crash would lose it.
func (s *AuditService) BacklogAlertAfter() time.Duration {
	if s.diskSpool() != nil {
		return time.Minute
	}
	return 20 * time.Second
}

// SpoolOnDisk reports whether the disk spool is active.
func (s *AuditService) SpoolOnDisk() bool { return s.diskSpool() != nil }

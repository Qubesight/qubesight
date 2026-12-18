// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
)

var (
	patchIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$`)
	runIDRe   = regexp.MustCompile(`^r-[0-9]{14}-[0-9a-f]{4}$`)
)

// Store is the updater's durable state directory:
//
//	patches/<id>/   staged payload + manifest + record.json
//	runs/<id>/      run.json + events.jsonl
//	backups/<run>/  pre-patch snapshots (.env, compose file, metadata dump)
//	trust/          extra *.pub keys the operator trusts
//	uploads/<id>/   a resumable upload: upload.json + the partial package (uploads.go)
//	history.json    one entry per finished run
//	release.json    installed release and what it replaced
//	upstreams.json  gateway routing (written for the gateway, read-only there)
//	run.lock        held while a run executes
type Store struct {
	Dir string
	mu  sync.Mutex
}

// OpenStore creates the directory layout.
func OpenStore(dir string) (*Store, error) {
	s := &Store{Dir: dir}
	for _, d := range []string{"", "patches", "runs", "backups", "trust", "tmp", "uploads"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
			return nil, err
		}
	}
	// The gateway reads upstreams.json through a read-only mount of this directory, so the root must be traversable.
	_ = os.Chmod(dir, 0o755)
	return s, nil
}

func (s *Store) PatchDir(id string) string  { return filepath.Join(s.Dir, "patches", id) }
func (s *Store) RunDir(id string) string    { return filepath.Join(s.Dir, "runs", id) }
func (s *Store) BackupDir(id string) string { return filepath.Join(s.Dir, "backups", id) }
func (s *Store) TrustDir() string           { return filepath.Join(s.Dir, "trust") }
func (s *Store) TmpDir() string             { return filepath.Join(s.Dir, "tmp") }
func (s *Store) UploadsDir() string         { return filepath.Join(s.Dir, "uploads") }
func (s *Store) UpstreamsFile() string      { return filepath.Join(s.Dir, "upstreams.json") }
func (s *Store) lockFile() string           { return filepath.Join(s.Dir, "run.lock") }
func (s *Store) historyFile() string        { return filepath.Join(s.Dir, "history.json") }
func (s *Store) releaseFile() string        { return filepath.Join(s.Dir, "release.json") }

func atomicWrite(path string, data []byte, perm os.FileMode) error {
	return atomicWriteOwned(path, data, perm, -1, -1)
}

// atomicWritePreserving replaces a file that belongs to the operator (the project's .env) and keeps its owner, group and
// mode. The updater runs as root; a plain rewrite would leave the file root-owned, so the account that runs
// `docker compose` and install.sh could no longer read it. A file that does not exist yet gets defaultPerm.
func atomicWritePreserving(path string, data []byte, defaultPerm os.FileMode) error {
	perm, uid, gid := defaultPerm, -1, -1
	if fi, err := os.Stat(path); err == nil {
		perm = fi.Mode().Perm()
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			uid, gid = int(st.Uid), int(st.Gid)
		}
	}
	return atomicWriteOwned(path, data, perm, uid, gid)
}

// atomicWriteOwned writes through a temporary file in the same directory and renames it into place. uid/gid < 0 keep
// the creating process's ownership; otherwise ownership is applied best effort (only root may hand a file to someone else).
func atomicWriteOwned(path string, data []byte, perm os.FileMode, uid, gid int) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if uid >= 0 && gid >= 0 {
		_ = tmp.Chown(uid, gid)
	}
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		return err
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
	return nil
}

func writeJSON(path string, v any, perm os.FileMode) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return atomicWrite(path, data, perm)
}

// ---- run lock ----

// RunLock is an exclusive advisory lock on the state directory: only one run executes at a time, even across
// processes (a second updater started during a self-update cannot start a competing run).
type RunLock struct{ f *os.File }

// LockRun takes the run lock without blocking; ErrBusy means another run holds it.
func (s *Store) LockRun() (*RunLock, error) {
	f, err := os.OpenFile(s.lockFile(), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrBusy
		}
		return nil, err
	}
	return &RunLock{f: f}, nil
}

// Unlock releases the lock.
func (l *RunLock) Unlock() {
	if l != nil && l.f != nil {
		_ = syscall.Flock(int(l.f.Fd()), syscall.LOCK_UN)
		_ = l.f.Close()
		l.f = nil
	}
}

// ErrBusy: another run is in progress.
var ErrBusy = errors.New("another update is already running")

// ---- runs ----

// SaveRun persists the run record atomically.
func (s *Store) SaveRun(r *Run) error {
	if !runIDRe.MatchString(r.ID) {
		return fmt.Errorf("invalid run id %q", r.ID)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(s.RunDir(r.ID), 0o700); err != nil {
		return err
	}
	return writeJSON(filepath.Join(s.RunDir(r.ID), "run.json"), r, 0o600)
}

// LoadRun reads a run record.
func (s *Store) LoadRun(id string) (*Run, error) {
	if !runIDRe.MatchString(id) {
		return nil, os.ErrNotExist
	}
	data, err := os.ReadFile(filepath.Join(s.RunDir(id), "run.json"))
	if err != nil {
		return nil, err
	}
	var r Run
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// ListRuns returns all runs, newest first.
func (s *Store) ListRuns() ([]*Run, error) {
	entries, err := os.ReadDir(filepath.Join(s.Dir, "runs"))
	if err != nil {
		return nil, err
	}
	var runs []*Run
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		r, err := s.LoadRun(e.Name())
		if err != nil {
			continue
		}
		runs = append(runs, r)
	}
	sort.Slice(runs, func(i, j int) bool { return runs[i].ID > runs[j].ID })
	return runs, nil
}

// AppendEvent appends one journal line and flushes it to disk.
func (s *Store) AppendEvent(runID string, e Event) error {
	if !runIDRe.MatchString(runID) {
		return fmt.Errorf("invalid run id %q", runID)
	}
	line, err := json.Marshal(e)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(s.RunDir(runID), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(s.RunDir(runID), "events.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Write(append(line, '\n')); err != nil {
		return err
	}
	return f.Sync()
}

// Events returns the journal lines with Seq > after (at most limit when limit > 0).
func (s *Store) Events(runID string, after, limit int) ([]Event, error) {
	if !runIDRe.MatchString(runID) {
		return nil, os.ErrNotExist
	}
	f, err := os.Open(filepath.Join(s.RunDir(runID), "events.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return []Event{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	out := []Event{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		var e Event
		if json.Unmarshal(sc.Bytes(), &e) != nil || e.Seq <= after {
			continue
		}
		out = append(out, e)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, sc.Err()
}

// LastSeq returns the highest Seq in the run's journal.
func (s *Store) LastSeq(runID string) int {
	evs, err := s.Events(runID, 0, 0)
	if err != nil || len(evs) == 0 {
		return 0
	}
	return evs[len(evs)-1].Seq
}

// ---- patches ----

const recordFile = "record.json"

// SavePatchRecord persists the staged patch's record.
func (s *Store) SavePatchRecord(rec *PatchRecord) error {
	if !patchIDRe.MatchString(rec.ID) {
		return fmt.Errorf("invalid patch id %q", rec.ID)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return writeJSON(filepath.Join(s.PatchDir(rec.ID), recordFile), rec, 0o600)
}

// LoadPatchRecord reads a staged patch record.
func (s *Store) LoadPatchRecord(id string) (*PatchRecord, error) {
	if !patchIDRe.MatchString(id) {
		return nil, os.ErrNotExist
	}
	data, err := os.ReadFile(filepath.Join(s.PatchDir(id), recordFile))
	if err != nil {
		return nil, err
	}
	var rec PatchRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, err
	}
	return &rec, nil
}

// ListPatches returns the staged patches, newest upload first.
func (s *Store) ListPatches() ([]*PatchRecord, error) {
	entries, err := os.ReadDir(filepath.Join(s.Dir, "patches"))
	if err != nil {
		return nil, err
	}
	var out []*PatchRecord
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if rec, err := s.LoadPatchRecord(e.Name()); err == nil {
			out = append(out, rec)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UploadedAt > out[j].UploadedAt })
	return out, nil
}

// DeletePatch removes a staged patch directory.
func (s *Store) DeletePatch(id string) error {
	if !patchIDRe.MatchString(id) {
		return os.ErrNotExist
	}
	return os.RemoveAll(s.PatchDir(id))
}

// ---- history and release ----

// AppendHistory adds a finished run to the audit trail.
func (s *Store) AppendHistory(h HistoryEntry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	all, _ := s.readHistoryLocked()
	all = append(all, h)
	if len(all) > 500 {
		all = all[len(all)-500:]
	}
	return writeJSON(s.historyFile(), all, 0o600)
}

func (s *Store) readHistoryLocked() ([]HistoryEntry, error) {
	data, err := os.ReadFile(s.historyFile())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var all []HistoryEntry
	if err := json.Unmarshal(data, &all); err != nil {
		return nil, err
	}
	return all, nil
}

// History returns finished runs, newest first.
func (s *Store) History() ([]HistoryEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	all, err := s.readHistoryLocked()
	if err != nil {
		return nil, err
	}
	out := make([]HistoryEntry, len(all))
	for i, h := range all {
		out[len(all)-1-i] = h
	}
	return out, nil
}

// LoadRelease returns the installed release record, or nil when none was written yet.
func (s *Store) LoadRelease() (*Release, error) {
	data, err := os.ReadFile(s.releaseFile())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var r Release
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// SaveRelease persists the installed release record.
func (s *Store) SaveRelease(r *Release) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return writeJSON(s.releaseFile(), r, 0o600)
}

// PruneBackups keeps the newest keep backup directories.
func (s *Store) PruneBackups(keep int) {
	entries, err := os.ReadDir(filepath.Join(s.Dir, "backups"))
	if err != nil {
		return
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() && runIDRe.MatchString(e.Name()) {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	for len(names) > keep {
		_ = os.RemoveAll(filepath.Join(s.Dir, "backups", names[0]))
		names = names[1:]
	}
}

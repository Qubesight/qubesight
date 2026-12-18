// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"crypto/rand"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Advisory-lock keys for control-plane background work that must run in only one instance at a time. During a
// blue/green update two control-plane replicas run side by side for a while; without these locks both would roll up the
// dashboard, evaluate alert rules or poll appliances at the same moment.
const (
	lockDashRollup   int64 = 0x5153444153480001 // "QSDASH"
	lockAlertEngine  int64 = 0x5153414c52540002 // "QSALRT"
	lockSNMPHealth   int64 = 0x51534e4d50480003 // "QSNMPH"
	lockIgnoreExpiry int64 = 0x5153494758500004 // "QSIGXP"
	// Those added for cluster mode (and blue/green patch): these do harm if they run on two copies at the same time.
	lockBackupTick      int64 = 0x5153424b55500005 // "QSBKUP": the scheduled backup and rehearsal would be taken twice
	lockLifecycle       int64 = 0x51534c4946450006 // "QSLIFE": disk protection could delete an extra month
	lockAuditForward    int64 = 0x5153415544460007 // "QSAUDF": audit records would go to the SIEM twice
	lockGuardiumReports int64 = 0x5153475248520008 // "QSGRHR": the Guardium health report round would run twice
	lockClusterJob      int64 = 0x5153434c55530009 // "QSCLUS": a single cluster install/removal job at a time
	lockGuardiumHealth  int64 = 0x515347484c54000a // "QSGHLT": the Guardium device/S-TAP health round would repeat on every worker (duplicate rows)
	lockRestoreSched    int64 = 0x5153525354530b0b // "QSRSTS": the built-in archive scheduler would start the same scan on every worker
	lockColdTier        int64 = 0x5153434f4c440c0c // "QSCOLD": cold tier transfer and verification would write the same block on two copies
	lockOffsiteLogs     int64 = 0x5153534654500d0d // "QSSFTP": the SFTP log copy would write the same day on two copies
	lockBackupNow       int64 = 0x5153424e4f570e0e // "QSBNOW": the "Back up now" job is single in the cluster; the lock stays with the process running the job
	lockEgressWatch     int64 = 0x5153454752530f0f // "QSEGRS": egress IP monitoring is single in the cluster (so the notification does not go twice)
	lockAnalysis        int64 = 0x5153414e4c5a1010 // "QSANLZ": the analysis engine's pattern indexing is single in the cluster (so the same pattern is not processed twice)
	lockWitnessFacts    int64 = 0x5153574954460012 // "QSWITF": the witness node measurement (SSH) is single in the cluster
	lockSIEMForward     int64 = 0x5153534945461111 // "QSSIEF": SIEM forwarding of DB events is single in the cluster (so the cursor does not advance on two copies and an event does not go twice)
	lockRestoreDrill    int64 = 0x5153524456440013 // "QSRDVD": the restore drill rehearses in the shared qs_drill schema; two nodes at once would drop each other's tables
	lockCHHeal          int64 = 0x5153434848450014 // "QSCHHE": the repair of a stuck ClickHouse replication queue entry (DETACH/ATTACH PARTITION) runs on one node at a time
)

// heldLocks remembers, for the locks THIS process holds, who took them and when. PostgreSQL only knows which session holds an advisory lock (and the session
// can be a pooled connection that is hours old), so a refusal such as "another job is running" could not say which job or since when. The registry is
// filled where a lock is taken and emptied where it is given back or dropped (2.0.141 lab cluster run, defect 2).
var heldLocks = struct {
	sync.Mutex
	m map[int64]heldLock
}{m: map[int64]heldLock{}}

type heldLock struct {
	since  time.Time
	holder string // the function that took the lock (for the cluster lock, which has no name of its own)
}

func noteHeld(key int64, holder string) {
	heldLocks.Lock()
	heldLocks.m[key] = heldLock{since: time.Now().UTC(), holder: holder}
	heldLocks.Unlock()
}

func noteReleased(keys ...int64) {
	heldLocks.Lock()
	for _, k := range keys {
		delete(heldLocks.m, k)
	}
	heldLocks.Unlock()
}

func heldBy(key int64) (heldLock, bool) {
	heldLocks.Lock()
	defer heldLocks.Unlock()
	h, ok := heldLocks.m[key]
	return h, ok
}

// lockCaller names the first function outside this file on the stack: the one that asked for the lock.
func lockCaller() string {
	pcs := make([]uintptr, 8)
	n := runtime.Callers(2, pcs)
	frames := runtime.CallersFrames(pcs[:n])
	for {
		f, more := frames.Next()
		if f.Function != "" && !strings.HasSuffix(f.File, "joblock_shared.go") {
			name := f.Function
			if i := strings.LastIndex(name, "/"); i >= 0 {
				name = name[i+1:]
			}
			return strings.TrimPrefix(name, "api.")
		}
		if !more {
			return ""
		}
	}
}

// suiteOwnLock is the cluster lock of the infrastructure suite run that is going on in this process (nil: none). The jobs the suite itself holds on its session
// (the ClickHouse step's repair and exclusion locks) must never count as "another job" for the suite's own later steps (busyJobs skips its keys).
var suiteOwnLock atomic.Pointer[fencedLock]

// clusterTryLock takes the PostgreSQL session-level advisory lock for key on a dedicated connection. ok=false means
// another instance holds it right now. release must be called when the work is done; if the lock cannot be released
// cleanly the connection is discarded so the lock cannot leak into the pool. Without PostgreSQL (db == nil, single
// instance development setups) the lock is a no-op that always succeeds.
func clusterTryLock(ctx context.Context, db *sql.DB, key int64) (release func(), ok bool, err error) {
	l, ok, err := clusterTryLockFenced(ctx, db, key)
	if err != nil || !ok {
		return nil, ok, err
	}
	return l.Release, true, nil
}

// fencedLock is a held advisory lock: a session lock pinned to one connection.
type fencedLock struct {
	conn *sql.Conn // nil: single instance mode (no PostgreSQL), the lock always holds
	key  int64
	also []int64 // further keys held on the same session (TryAlso): they fall, and are terminated, together

	fenceOnce sync.Once // the infrastructure suite's shared check (fenceOf): one "lost stays lost" memory for every service of a run
	fenceFn   func(context.Context) error
	fenceMu   sync.Mutex
	fenceLost bool
}

// clusterTryLockFenced is clusterTryLock for long-running single-writer work that must verify, before every write that
// is not idempotent, that it is still the writer (fencing, see Alive).
func clusterTryLockFenced(ctx context.Context, db *sql.DB, key int64) (*fencedLock, bool, error) {
	if db == nil {
		return &fencedLock{key: key}, true, nil
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, false, err
	}
	var got bool
	if err := conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock($1)`, key).Scan(&got); err != nil {
		// The server may have granted the lock before the client saw the error (e.g. the context was cancelled
		// mid-flight); drop the connection instead of returning it to the pool with a lock attached.
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		_ = conn.Close()
		return nil, false, err
	}
	if !got {
		_ = conn.Close()
		return nil, false, nil
	}
	noteHeld(key, lockCaller())
	return &fencedLock{conn: conn, key: key}, true, nil
}

// Alive verifies on the same pinned session that the lock is still held there and that the session still talks to a
// primary. A session lock disappears silently with its session: a Patroni failover, a proxy or network cut or an
// administrator's pg_terminate_backend ends the session, and another instance can take the lock while this one is still
// working. Any error (a failed check included) must be treated as "lost": stop writing and leave the work to the new holder.
// Every key taken with TryAlso must be held too.
func (l *fencedLock) Alive(ctx context.Context) error {
	if l == nil || l.conn == nil {
		return nil
	}
	for _, key := range l.keys() {
		hi, lo := advisoryKeyParts(key)
		var held bool
		err := l.conn.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks WHERE locktype = 'advisory' AND pid = pg_backend_pid() AND granted
			AND classid::bigint = $1 AND objid::bigint = $2 AND objsubid = 1) AND NOT pg_is_in_recovery()`, hi, lo).Scan(&held)
		if err != nil {
			return fmt.Errorf("lock session check failed: %w", err)
		}
		if !held {
			return errors.New("the lock is no longer held by this session")
		}
	}
	return nil
}

// Retake takes every key of the lock again on a NEW session. It exists for one case: this process itself ended the session on purpose, by handing over
// the PostgreSQL leader (the infrastructure suite's Patroni step; a switchover ends every session of the old leader, and a session lock goes with its
// session). Before the switchover the lock was proven held (Alive); afterwards the same process asks for the same keys on the new leader. A lock that
// another process took in that gap is NOT taken over: Retake then fails and the lost lock stays lost (the caller stops touching nodes). Connection errors
// and a session that lands on a standby are retried until wait has passed; the answer "held elsewhere" is final at once.
func (l *fencedLock) Retake(ctx context.Context, db *sql.DB, wait time.Duration) (err error) {
	if l == nil || db == nil {
		return nil
	}
	keys := l.keys()
	l.Discard() // the old session is gone (or about to be): drop it without talking to it
	defer func() {
		if err != nil { // a lock without a session must never read as "single instance, always held": the fence keeps saying lost
			l.fenceMu.Lock()
			l.fenceLost = true
			l.fenceMu.Unlock()
		}
	}()
	deadline := time.Now().Add(wait)
	var last error
	for {
		conn, got, rerr := retakeOnce(ctx, db, keys)
		switch {
		case rerr == nil && got:
			l.conn = conn
			l.key, l.also = keys[0], append([]int64(nil), keys[1:]...)
			for _, k := range keys {
				noteHeld(k, "retake")
			}
			l.fenceMu.Lock()
			l.fenceLost = false
			l.fenceMu.Unlock()
			return nil
		case rerr == nil:
			return errors.New("the lock was taken by another process while the PostgreSQL leader changed")
		}
		last = rerr
		if ctx.Err() != nil || time.Now().After(deadline) {
			return fmt.Errorf("the lock could not be taken again on the new PostgreSQL leader: %w", last)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
}

// retakeOnce opens one session on a primary and takes all keys. got=false with a nil error: a key is held by someone else (everything taken so far is released).
func retakeOnce(ctx context.Context, db *sql.DB, keys []int64) (conn *sql.Conn, got bool, err error) {
	conn, err = db.Conn(ctx)
	if err != nil {
		return nil, false, err
	}
	bad := func(e error) (*sql.Conn, bool, error) {
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		_ = conn.Close()
		return nil, false, e
	}
	var inRecovery bool
	if err := conn.QueryRowContext(ctx, `SELECT pg_is_in_recovery()`).Scan(&inRecovery); err != nil {
		return bad(err)
	}
	if inRecovery {
		return bad(errors.New("the session is on a standby"))
	}
	for _, key := range keys {
		var ok bool
		if err := conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock($1)`, key).Scan(&ok); err != nil {
			return bad(err)
		}
		if !ok {
			// held by another process: closing the session releases what this one took
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
			_ = conn.Close()
			return nil, false, nil
		}
	}
	return conn, true, nil
}

// TryAlso takes one more advisory lock on the same session. Locks that belong to one piece of work then live and die with one
// session: if their holder disappears without closing the connection (power loss), one pg_terminate_backend frees all of them
// (terminateIdleLockHolder). ok=false: another instance holds key; the locks already held stay held. On an error the session
// is discarded and every lock of l is gone.
func (l *fencedLock) TryAlso(ctx context.Context, key int64) (bool, error) {
	if l == nil || l.conn == nil {
		return true, nil
	}
	var got bool
	if err := l.conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock($1)`, key).Scan(&got); err != nil {
		// As in clusterTryLockFenced: the lock may have been granted; the session must not keep it unnoticed.
		_ = l.conn.Raw(func(any) error { return driver.ErrBadConn })
		_ = l.conn.Close()
		l.conn = nil
		noteReleased(l.keys()...)
		return false, err
	}
	if got {
		l.also = append(l.also, key)
		noteHeld(key, lockCaller())
	}
	return got, nil
}

// ReleaseAlso gives back keys that were taken with TryAlso while the main lock stays: a step of a longer run that needed extra exclusion (the ClickHouse
// step) must not keep it for the steps after it (they would find it "running" and refuse; 2.0.141 lab cluster run, defect 2). A key that is not held on
// this session is ignored; if the session cannot answer it is dropped (the main lock goes with it and the fence reports it lost).
func (l *fencedLock) ReleaseAlso(keys ...int64) {
	if l == nil || l.conn == nil {
		return
	}
	for _, key := range keys {
		idx := -1
		for i, k := range l.also {
			if k == key {
				idx = i
			}
		}
		if idx < 0 {
			continue
		}
		var unlocked bool
		if err := l.conn.QueryRowContext(context.Background(), `SELECT pg_advisory_unlock($1)`, key).Scan(&unlocked); err != nil {
			l.Discard()
			return
		}
		l.also = append(l.also[:idx], l.also[idx+1:]...)
		noteReleased(key)
	}
}

func (l *fencedLock) keys() []int64 { return append([]int64{l.key}, l.also...) }

// advisoryKeyParts: pg_locks shows a bigint advisory key as classid (high 32 bits) and objid (low 32 bits) with objsubid = 1.
func advisoryKeyParts(key int64) (int64, int64) {
	return int64(uint32(uint64(key) >> 32)), int64(uint32(uint64(key)))
}

// Release gives the locks back; if that cannot be done cleanly the connection is discarded so no lock can leak into the pool.
func (l *fencedLock) Release() {
	if l == nil || l.conn == nil {
		return
	}
	defer noteReleased(l.keys()...)
	for _, key := range l.keys() {
		var unlocked bool
		if err := l.conn.QueryRowContext(context.Background(), `SELECT pg_advisory_unlock($1)`, key).Scan(&unlocked); err != nil || !unlocked {
			_ = l.conn.Raw(func(any) error { return driver.ErrBadConn })
			break
		}
	}
	_ = l.conn.Close()
	l.conn = nil
}

// Discard drops the session without talking to it (after a failed Alive the peer may be gone and a query could hang until
// TCP gives up); the server frees the locks when the session ends.
func (l *fencedLock) Discard() {
	if l == nil || l.conn == nil {
		return
	}
	noteReleased(l.keys()...)
	_ = l.conn.Raw(func(any) error { return driver.ErrBadConn })
	_ = l.conn.Close()
	l.conn = nil
}

// terminateIdleLockHolder ends the PostgreSQL session that holds the advisory lock key when that session has been idle for
// longer than idleFor. A holder that lost power or its network never closes its connection: the server keeps the session, and
// the lock, until TCP keepalive gives up (about two hours by default). Callers must have independent evidence that the holder
// is dead (e.g. a heartbeat record that stopped), and a live holder must touch its lock session (Alive) more often than idleFor,
// so a live holder is never idle that long. The session's other locks (TryAlso) go with it. Returns whether a session was
// signalled; the lock is free a moment later, once that backend has exited.
func terminateIdleLockHolder(ctx context.Context, db *sql.DB, key int64, idleFor time.Duration) (bool, error) {
	if db == nil {
		return false, nil
	}
	hi, lo := advisoryKeyParts(key)
	var done bool
	err := db.QueryRowContext(ctx, `SELECT COALESCE(bool_or(pg_terminate_backend(l.pid)), false) FROM pg_locks l JOIN pg_stat_activity a ON a.pid = l.pid
		WHERE l.locktype = 'advisory' AND l.granted AND l.classid::bigint = $1 AND l.objid::bigint = $2 AND l.objsubid = 1
		AND l.database = (SELECT oid FROM pg_database WHERE datname = current_database()) AND l.pid <> pg_backend_pid() AND a.state = 'idle' AND a.state_change < NOW() - make_interval(secs => $3)`,
		hi, lo, idleFor.Seconds()).Scan(&done)
	return done, err
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

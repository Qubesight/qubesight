// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/capabilities"
	"github.com/qubesight/control-plane/internal/chbackup"
	"github.com/qubesight/control-plane/internal/humantime"
)

// "Back up now": a full backup with a single button. On the server, as a job, the settings (PostgreSQL), ClickHouse and - when the backup location is SFTP -
// the daily copies of the activity logs are taken in order. The job is independent of the browser (it continues even if the page is closed); its state is kept in PostgreSQL
// (system_settings -> backup_now_job) and is read from every node in a cluster.
//
//   - A single job at a time: in a cluster the job lock (lockBackupNow) stays in the process running the job. While the job runs the scheduled backup lock (lockBackupTick) is
//     also in it: the nightly backup and the restore rehearsal do not start at the same time; if a scheduled backup or rehearsal is running the job does not start. The two locks are in a single
//     PostgreSQL session (backupNowLocks): if the session drops (a Patroni failover) both drop together and are re-acquired; the scheduled round also looks at
//     the job record (it does not take a backup while there is a job whose record is being refreshed, even if the lock is free).
//   - The job reports that it is alive by refreshing the record's updated_at (the database clock; node clocks do not mix) at every heartbeat (20 s).
//     A job that has been silent longer than backupNowStale and whose lock nobody holds is closed as "interrupted" (the process died, the node shut down).
//     If the node lost power its connection does not close, the lock session stays in PostgreSQL for hours: if the record and the lock session are both as
//     silent as dead, the session is terminated and the job is closed anyway.
//   - The failure of a stage does not stop the next ones (even if the settings backup cannot be taken the log data is backed up); the job counts as failed at the end.
//   - The settings backup contains the job's own record as "running"; on restore this record is closed without writing an audit record
//     (SettleRestoredBackupNow, state "restored").

const (
	settingBackupNow = "backup_now_job"
	backupNowStale   = 2 * time.Minute

	// backupNowRestored: the job was running in the settings backup this server returned from; the settings stage is that backup, the result of the rest is not in the backup.
	backupNowRestored = "restored"

	nowStagePostgres   = "postgres"
	nowStageClickHouse = "clickhouse"
	nowStageLogs       = "offsite_logs"
)

// backupNowStageTimeout: the upper bound of the stages (even the largest ClickHouse backup fits).
var backupNowStageTimeout = map[string]time.Duration{nowStagePostgres: 2 * time.Hour, nowStageClickHouse: 6 * time.Hour, nowStageLogs: 3 * time.Hour}

// backupNowTimings are the job's wait times (shortened in tests with BackupService.nowTimes).
type backupNowTimings struct {
	heartbeat time.Duration // the record refresh interval
	busyWait  time.Duration // the stage waits at most this long for another backup run (e.g. a manually started single backup) to finish
	busyPoll  time.Duration
	// tickWait: the wait for the scheduled backup lock. The minute round takes the lock for a short check too; a request that collides at that moment must not be rejected.
	// If the lock is held longer than this a scheduled backup or rehearsal is really running.
	tickWait time.Duration
	// dead: the executor of a job whose record has not been refreshed for this long and whose lock session has been idle this long is dead (even if the lock is held). A living job
	// probes the lock session at every heartbeat (backupNowLocks); its session is never idle this long.
	dead time.Duration
}

var defaultBackupNowTimings = backupNowTimings{heartbeat: 20 * time.Second, busyWait: 15 * time.Minute, busyPoll: 10 * time.Second, tickWait: 5 * time.Second,
	dead: 10 * time.Minute}

func (s *BackupService) nowTimings() backupNowTimings {
	if s.nowTimes != nil {
		return *s.nowTimes
	}
	return defaultBackupNowTimings
}

// BackupNowStage is a stage of the "Back up now" job.
type BackupNowStage struct {
	Name        string         `json:"name"`   // postgres | clickhouse | offsite_logs
	Status      string         `json:"status"` // pending | running | success | failed | skipped
	StartedAt   *time.Time     `json:"started_at,omitempty"`
	FinishedAt  *time.Time     `json:"finished_at,omitempty"`
	DurationSec float64        `json:"duration_seconds"`
	RunID       int64          `json:"run_id,omitempty"` // the backup run (backup_runs); absent for the log copy
	Error       string         `json:"error,omitempty"`
	Reason      string         `json:"reason,omitempty"` // the reason if skipped
	Detail      map[string]any `json:"detail,omitempty"`
	// ErrorEN / ReasonEN: their English (only in the response, derived when read; empty if unknown). See backup_now_i18n.go.
	ErrorEN  string `json:"error_en,omitempty"`
	ReasonEN string `json:"reason_en,omitempty"`
}

// BackupNowJob is the "Back up now" job (only the latest job is kept; its history is the backup runs and the audit records).
type BackupNowJob struct {
	ID          string           `json:"id"`
	Status      string           `json:"status"`          // running | success | failed | interrupted | restored
	Stage       string           `json:"stage,omitempty"` // the stage running while it runs
	Stages      []BackupNowStage `json:"stages"`
	StartedBy   string           `json:"started_by"`
	StartedAt   time.Time        `json:"started_at"`
	FinishedAt  *time.Time       `json:"finished_at,omitempty"`
	DurationSec float64          `json:"duration_seconds"`
	Node        string           `json:"node,omitempty"` // the control-plane running the job (cluster node or machine name)
	Error       string           `json:"error,omitempty"`
	ErrorEN     string           `json:"error_en,omitempty"` // only in the response (backup_now_i18n.go)
	// HeartbeatAt: the last refresh of the record (the database clock). Not stored; filled from updated_at when read.
	HeartbeatAt *time.Time `json:"heartbeat_at,omitempty"`
}

// ErrBackupNowBusy: the job did not start (another job, a scheduled backup or a disaster recovery is in progress). Reason is shown on screen; Job is the running
// job (if known).
type ErrBackupNowBusy struct {
	Reason   string
	ReasonEN string // the English of Reason (2.0.111: the 409 response stayed Turkish in the English UI)
	Job      *BackupNowJob
}

func (e *ErrBackupNowBusy) Error() string     { return e.Reason }
func (e *ErrBackupNowBusy) Loc() auth.LocText { return auth.LocText{TR: e.Reason, EN: e.ReasonEN} }

func newBackupNowBusy(cur *BackupNowJob) *ErrBackupNowBusy {
	l := backupNowBusyLoc(cur)
	return &ErrBackupNowBusy{Reason: l.TR, ReasonEN: l.EN, Job: cur}
}

func backupNowNode() string {
	if n := nodeNameFromEnv(); n != "" {
		return n
	}
	h, _ := os.Hostname()
	return h
}

// lifeCtx is the service's life context (given at Start; background if absent). Background jobs are not tied to the request context.
func (s *BackupService) lifeCtx() context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.life != nil {
		return s.life
	}
	return context.Background()
}

// loadBackupNow returns the latest job and the record's age (by the database clock); nil if there is no job at all.
func (s *BackupService) loadBackupNow(ctx context.Context) (*BackupNowJob, time.Duration, error) {
	var raw []byte
	var hb time.Time
	var age float64
	err := s.db().QueryRowContext(ctx, `SELECT value, updated_at, EXTRACT(EPOCH FROM (NOW() - updated_at))::float8 FROM system_settings WHERE key = $1`,
		settingBackupNow).Scan(&raw, &hb, &age)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	var j BackupNowJob
	if err := json.Unmarshal(raw, &j); err != nil {
		return nil, 0, err
	}
	t := hb.UTC()
	j.HeartbeatAt = &t
	return &j, time.Duration(age * float64(time.Second)), nil
}

// nowSave is who writes the job record; the record changes only when it is in a state it allows.
type nowSave int

const (
	nowSaveOwn   nowSave = iota // the job itself: only its own record; it does not bring a closed record ("interrupted") back as "running", it writes its real result
	nowSaveBegin                // a new job: when there is no running job record
	nowSaveClose                // closing an interrupted job: while the record is still that job's and "running"
)

// errBackupNowTaken: the record was not written; another job started or this job was closed.
var errBackupNowTaken = errors.New("iş kaydı başka bir işin ya da bu iş kapatıldı")

// saveBackupNow writes the job (updated_at = the database clock: the heartbeat). The write is conditional (mode): an old job that lost its lock cannot write "running" over a new job or
// over its own closed record. It uses a short context independent of the cancelled job context: so that the final state can be written while shutting down
// too.
func (s *BackupService) saveBackupNow(j BackupNowJob, mode nowSave) error {
	j.HeartbeatAt = nil
	b, err := json.Marshal(j)
	if err != nil {
		return err
	}
	cond := `system_settings.value->>'id' = EXCLUDED.value->>'id' AND (system_settings.value->>'status' = 'running' OR EXCLUDED.value->>'status' <> 'running')`
	switch mode {
	case nowSaveBegin:
		cond = `system_settings.value->>'status' IS DISTINCT FROM 'running'`
	case nowSaveClose:
		cond = `system_settings.value->>'id' = EXCLUDED.value->>'id' AND system_settings.value->>'status' = 'running'`
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	res, err := s.db().ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW() WHERE `+cond, settingBackupNow, string(b))
	if err != nil {
		log.Printf("[backup-now] could not save the job state: %v", err)
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errBackupNowTaken
	}
	return nil
}

// backupNowActive returns the running job (whose record is being refreshed); nil if none.
func (s *BackupService) backupNowActive(ctx context.Context) *BackupNowJob {
	if s.db() == nil {
		return nil
	}
	j, age, err := s.loadBackupNow(ctx)
	if err != nil || j == nil || j.Status != "running" || age > backupNowStale {
		return nil
	}
	return j
}

// OffsiteState is the saved state of the SFTP log copy (the control-plane -run-backup output).
func (s *BackupService) OffsiteState(ctx context.Context) OffsiteLogsState {
	return s.loadOffsiteState(ctx)
}

func backupNowBusyLoc(j *BackupNowJob) Loc {
	if j == nil {
		return L("başka bir \"Şimdi yedekle\" işi sürüyor", "another \"Back up now\" job is running")
	}
	at := j.StartedAt.UTC()
	return L(fmt.Sprintf("\"Şimdi yedekle\" işi sürüyor (%s başlattı, %s UTC, %s)", j.StartedBy, humantime.DateTimeSec(at, "tr"), j.Node), fmt.Sprintf("a \"Back up now\" job is running (started by %s, %s UTC, %s)", j.StartedBy, humantime.DateTimeSec(at, "en"), j.Node))
}

// BackupNowStatus returns the latest job; first closes a job whose executor died as "interrupted".
func (s *BackupService) BackupNowStatus(ctx context.Context) (*BackupNowJob, error) {
	if s.db() == nil {
		return nil, errNoDB
	}
	s.closeInterruptedBackupNow(ctx)
	j, _, err := s.loadBackupNow(ctx)
	return j, err
}

// StartBackupNow starts the "Back up now" job and returns at once; the job continues in the background in the service's life context. If it does not start *ErrBackupNowBusy.
func (s *BackupService) StartBackupNow(ctx context.Context, by string) (BackupNowJob, error) {
	j, locks, err := s.beginBackupNow(ctx, by)
	if err != nil {
		return j, err
	}
	go s.runBackupNow(s.lifeCtx(), j, locks)
	return j, nil
}

// RunBackupNow runs the job in this call and returns when it finishes (control-plane -run-backup --kind all). The locks and the record are the same as on screen:
// the running job is visible on screen, a second job does not start.
func (s *BackupService) RunBackupNow(ctx context.Context, by string) (BackupNowJob, error) {
	j, locks, err := s.beginBackupNow(ctx, by)
	if err != nil {
		return j, err
	}
	return s.runBackupNow(ctx, j, locks), nil
}

// beginBackupNow takes the locks and records the job as "running". The job releases the locks with locks.release at the end.
func (s *BackupService) beginBackupNow(ctx context.Context, by string) (BackupNowJob, *backupNowLocks, error) {
	db := s.db()
	if db == nil {
		return BackupNowJob{}, nil, errNoDB
	}
	if restoreHold(ctx, db, "backup now") {
		return BackupNowJob{}, nil, &ErrBackupNowBusy{Reason: "felaketten dönüş sürüyor: yedek, veri tamamen döndükten sonra alınabilir",
			ReasonEN: "a disaster recovery is running: a backup can be taken once the data is fully restored"}
	}
	if coldWriterHold(ctx, db, "backup now") {
		return BackupNowJob{}, nil, &ErrBackupNowBusy{Reason: "kilitli depo güncelleniyor (Altyapıyı güncelle): yedek, güncelleme bitince alınabilir",
			ReasonEN: "the locked store is being updated (Update infrastructure): a backup can be taken when the update is done"}
	}
	s.closeInterruptedBackupNow(ctx)
	// The lock may have been lost (the PostgreSQL primary changed) but the job continues: while there is a job whose record is being refreshed a second one does not start.
	if cur := s.backupNowActive(ctx); cur != nil {
		return *cur, nil, newBackupNowBusy(cur)
	}
	lk, ok, err := clusterTryLockFenced(ctx, db, lockBackupNow)
	if err != nil {
		return BackupNowJob{}, nil, err
	}
	if !ok {
		cur := s.backupNowActive(ctx)
		return BackupNowJob{}, nil, newBackupNowBusy(cur)
	}
	if ok, err = s.waitTickLock(ctx, lk); err != nil || !ok {
		lk.Release()
		if err != nil {
			return BackupNowJob{}, nil, err
		}
		return BackupNowJob{}, nil, &ErrBackupNowBusy{Reason: "zamanlanmış yedek ya da geri yükleme provası şu an sürüyor; bitince yeniden deneyin",
			ReasonEN: "a scheduled backup or restore drill is running now; try again when it has finished"}
	}
	cfg := s.Config(ctx)
	j := BackupNowJob{ID: uuid.NewString(), Status: "running", StartedBy: by, StartedAt: s.now().UTC(), Node: backupNowNode(),
		Stages: []BackupNowStage{{Name: nowStagePostgres, Status: "pending"}, {Name: nowStageClickHouse, Status: "pending"}}}
	if cfg.Method == BackupMethodSFTP {
		j.Stages = append(j.Stages, BackupNowStage{Name: nowStageLogs, Status: "pending"})
	}
	j.Stage = j.Stages[0].Name
	if err := s.saveBackupNow(j, nowSaveBegin); err != nil {
		lk.Release()
		if errors.Is(err, errBackupNowTaken) {
			cur := s.backupNowActive(ctx)
			return BackupNowJob{}, nil, newBackupNowBusy(cur)
		}
		return BackupNowJob{}, nil, err
	}
	log.Printf("[backup-now] job %s started (%s, %s): %d stages", j.ID, by, j.Node, len(j.Stages))
	return j, s.watchBackupNowLocks(lk), nil
}

// waitTickLock takes the scheduled backup lock in the job lock's session, waiting at most tickWait.
func (s *BackupService) waitTickLock(ctx context.Context, lk *fencedLock) (bool, error) {
	deadline := time.Now().Add(s.nowTimings().tickWait)
	for {
		ok, err := lk.TryAlso(ctx, lockBackupTick)
		if err != nil || ok {
			return ok, err
		}
		if time.Now().After(deadline) || !pauseCtx(ctx, 250*time.Millisecond) {
			return false, nil
		}
	}
}

// backupNowLocks: the job's two locks (job and scheduled backup) are in a single PostgreSQL session and only a watcher goroutine uses that session.
// The watcher probes the session at every heartbeat (Alive; the session does not stay idle, closeInterruptedBackupNow does not take the living job for dead). If the session
// dropped (a Patroni failover, a network outage) it re-acquires the locks in a new session; if it cannot, err() stops the job at the start of a stage. Session queries that could
// hang on a dead peer do not hold up the job itself and the heartbeat.
type backupNowLocks struct {
	stop, done chan struct{}
	mu         sync.Mutex
	lost       error
}

// err is the reason if the locks are not in this process right now.
func (l *backupNowLocks) err() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lost
}

// release stops the watcher; the watcher releases the locks. If the session is stuck on a dead peer it waits at most 15 s (when the server closes the session the
// locks drop anyway).
func (l *backupNowLocks) release() {
	if l == nil {
		return
	}
	close(l.stop)
	select {
	case <-l.done:
	case <-time.After(15 * time.Second):
		log.Printf("[backup-now] the lock session is not responding; the locks are released when the session closes")
	}
}

func (s *BackupService) watchBackupNowLocks(lk *fencedLock) *backupNowLocks {
	l := &backupNowLocks{stop: make(chan struct{}), done: make(chan struct{})}
	db, every := s.db(), s.nowTimings().heartbeat
	go func() {
		defer close(l.done)
		defer func() { lk.Release() }()
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-l.stop:
				return
			case <-t.C:
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			var lost error
			if lk != nil {
				if lost = lk.Alive(ctx); lost != nil {
					lk.Discard() // the session may be dead: released without talking to it
					lk = nil
				}
			}
			if lk == nil {
				nl, ok, err := clusterTryLockFenced(ctx, db, lockBackupNow)
				if err == nil && ok {
					if ok, err = nl.TryAlso(ctx, lockBackupTick); err == nil && ok {
						lk = nl
						log.Printf("[backup-now] the locks were taken again in a new session (previous: %v)", lost)
					} else {
						nl.Release()
					}
				}
				switch {
				case lk != nil:
					lost = nil
				case err != nil:
					lost = fmt.Errorf("kilit oturumu kurulamadı: %w", err)
				default:
					lost = errors.New("iş kilidi kayboldu ve şu an başka bir süreçte")
				}
			}
			cancel()
			l.mu.Lock()
			l.lost = lost
			l.mu.Unlock()
		}
	}()
	return l
}

// awaitBackupNowLocks: before a stage the locks must be in this process. If they were lost it waits a few heartbeats for the watcher to re-acquire them.
func (s *BackupService) awaitBackupNowLocks(ctx context.Context, l *backupNowLocks) error {
	tm := s.nowTimings()
	until := time.Now().Add(3 * tm.heartbeat)
	for {
		err := l.err()
		if err == nil || time.Now().After(until) || !pauseCtx(ctx, tm.heartbeat/4) {
			return err
		}
	}
}

// pauseCtx waits for d; false if the context ends.
func pauseCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// runBackupNow runs the stages in order, records the result, releases the locks and writes an audit record. Before each stage it checks that the locks are still in this
// process and that the record belongs to this job; if not (the lock is in another process, the job was closed as "interrupted") the remaining stages do not start.
func (s *BackupService) runBackupNow(ctx context.Context, j BackupNowJob, locks *backupNowLocks) (out BackupNowJob) {
	hbDone, id, every := make(chan struct{}), j.ID, s.nowTimings().heartbeat
	go func() {
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-hbDone:
				return
			case <-t.C:
			}
			hctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			_, _ = s.db().ExecContext(hctx, `UPDATE system_settings SET updated_at = NOW() WHERE key = $1 AND value->>'id' = $2 AND value->>'status' = 'running'`, settingBackupNow, id)
			cancel()
		}
	}()
	finished := false
	defer func() {
		if p := recover(); p != nil && !finished {
			log.Printf("[backup-now] job %s crashed: %v", j.ID, p)
			for i := range j.Stages {
				if j.Stages[i].Status == "running" || j.Stages[i].Status == "pending" {
					j.Stages[i].Status, j.Stages[i].Error = "failed", fmt.Sprintf("iç hata: %v", p)
				}
			}
			s.finishBackupNow(&j, ctx)
		}
		close(hbDone)
		locks.release()
		s.emitBackupNowEvent(j)
		s.a.invalidateDR()
		out = j
	}()
	stopped := false
	for i := range j.Stages {
		st := &j.Stages[i]
		if ctx.Err() != nil || stopped {
			st.Status, st.Reason = "skipped", "iş durduruldu"
			continue
		}
		if s.nowBeforeStage != nil {
			s.nowBeforeStage(st.Name)
		}
		if err := s.awaitBackupNowLocks(ctx, locks); err != nil {
			st.Status, st.Error, stopped = "failed", "aşama başlatılmadı: "+err.Error(), true
			log.Printf("[backup-now] job %s stopped: %v", j.ID, err)
			continue
		}
		start := s.now().UTC()
		st.Status, st.StartedAt, j.Stage = "running", &start, st.Name
		if err := s.saveBackupNow(j, nowSaveOwn); errors.Is(err, errBackupNowTaken) {
			st.Status, st.Error, stopped = "failed", "aşama başlatılmadı: iş kaydı başka bir işe geçti ya da iş yarıda kaldı olarak kapatıldı", true
			log.Printf("[backup-now] job %s stopped: the record no longer belongs to this job", j.ID)
			continue
		}
		sctx, cancel := context.WithTimeout(ctx, backupNowStageTimeout[st.Name])
		// A long ClickHouse BACKUP shows its progress in the stage detail (the record is saved from this goroutine, the one that runs the stage).
		sctx = chbackup.WithProgress(sctx, backupNowProgress(st, func() { _ = s.saveBackupNow(j, nowSaveOwn) }))
		s.runBackupNowStage(sctx, j.StartedBy, st)
		cancel()
		fin := s.now().UTC()
		st.FinishedAt, st.DurationSec = &fin, round2(fin.Sub(start).Seconds())
		if st.Status == "failed" {
			log.Printf("[backup-now] job %s, stage %s failed: %s", j.ID, st.Name, st.Error)
		}
		_ = s.saveBackupNow(j, nowSaveOwn)
	}
	s.finishBackupNow(&j, ctx)
	finished = true
	return j // the deferred function turns out into j again
}

// finishBackupNow determines the overall result of the job and records it.
func (s *BackupService) finishBackupNow(j *BackupNowJob, ctx context.Context) {
	fin := s.now().UTC()
	j.FinishedAt, j.DurationSec, j.Stage, j.Status, j.Error = &fin, round2(fin.Sub(j.StartedAt).Seconds()), "", "success", ""
	for _, st := range j.Stages {
		if st.Status == "failed" {
			j.Status = "failed"
			if j.Error == "" {
				j.Error = st.Name + ": " + st.Error
			}
		}
	}
	if ctx.Err() != nil && !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		// the control-plane is shutting down: the stage left half-done did not create a backup.
		j.Status = "interrupted"
		if j.Error == "" {
			j.Error = "control-plane durduruldu; iş yarıda kaldı"
		}
	}
	if err := s.saveBackupNow(*j, nowSaveOwn); errors.Is(err, errBackupNowTaken) {
		log.Printf("[backup-now] job %s: could not save the result, the record now belongs to another job", j.ID)
	}
	log.Printf("[backup-now] job %s finished: %s (%.0f s)", j.ID, j.Status, j.DurationSec)
}

// runBackupNowStage runs a stage and writes its result into st.
func (s *BackupService) runBackupNowStage(ctx context.Context, by string, st *BackupNowStage) {
	switch st.Name {
	case nowStagePostgres:
		s.backupNowRun(ctx, st, by, s.RunPostgres)
	case nowStageClickHouse:
		cfg := s.chConfig(ctx)
		if !cfg.ClickHouse.Enabled || (!cfg.S3.Enabled && cfg.Method != BackupMethodSFTP) {
			st.Status, st.Reason = "skipped", "ClickHouse yedeği devre dışı (Yedek ayarları → ClickHouse yedeği)"
			return
		}
		s.backupNowRun(ctx, st, by, s.RunClickHouse)
	case nowStageLogs:
		s.backupNowLogs(ctx, st)
	default:
		st.Status, st.Error = "failed", "bilinmeyen aşama"
	}
}

// backupNowRun takes a backup run (PostgreSQL or ClickHouse). If another run is in progress at the same time (a manually started single backup) it waits for it to finish for
// busyWait.
func (s *BackupService) backupNowRun(ctx context.Context, st *BackupNowStage, by string, run func(context.Context, string, string) (BackupRun, error)) {
	tm := s.nowTimings()
	until := time.Now().Add(tm.busyWait)
	for {
		r, err := run(ctx, "manual", by)
		if r.ID != 0 {
			st.RunID = r.ID
			st.Detail = map[string]any{"size_bytes": r.SizeBytes, "tables": r.Tables, "rows": r.Rows, "verified": r.VerifyOK}
			switch {
			case err != nil:
				st.Status, st.Error = "failed", trunc(err.Error(), 1000)
			case r.Status != "success":
				st.Status, st.Error = "failed", trunc(r.Error, 1000)
			default:
				st.Status = "success"
			}
			return
		}
		if isBackupBusy(err) && time.Now().Before(until) && pauseCtx(ctx, tm.busyPoll) {
			continue
		}
		st.Status, st.Error = "failed", trunc(errString(err), 1000)
		return
	}
}

// backupNowLogs writes the missing daily log copies when the backup location is SFTP. It is a manually requested full backup: automatic backup being off does not
// stop it (the ClickHouse stage leaves the activity table to the log copies on SFTP; if the copies are not taken the full backup does not contain that data). A round takes at most
// five minutes; it repeats while copies remain in the queue and the round writes new copies (the background continues the rest). The remaining count is not
// a measure of progress (in the ClickHouse source months and days are counted mixed). If the copy is being written in the background or on another node right now it waits for it
// to finish. Only a copy that will not be made because of the configuration (the location is no longer SFTP) is "skipped"; every other reason makes the stage fail.
func (s *BackupService) backupNowLogs(ctx context.Context, st *BackupNowStage) {
	tm := s.nowTimings()
	until := time.Now().Add(tm.busyWait)
	round := s.nowLogsRound
	if round == nil {
		round = func(ctx context.Context) (OffsiteLogsState, error) { return s.offsiteLogsRound(ctx, true, true) }
	}
	rounds := 0
	for {
		res, err := round(ctx)
		var skipped *ErrOffsiteSkipped
		if errors.As(err, &skipped) {
			if skipped.Busy && time.Now().Before(until) && pauseCtx(ctx, tm.busyPoll) {
				continue
			}
			switch {
			case skipped.Excluded:
				st.Status, st.Reason = "skipped", skipped.Reason
			case skipped.Busy:
				st.Status, st.Error = "failed", skipped.Reason
			default:
				st.Status, st.Error = "failed", "aktivite logları kopyalanmadı: "+skipped.Reason
			}
			return
		}
		rounds++
		st.Detail = map[string]any{"source": res.Source, "days": res.Days, "files": res.Files, "bytes": res.Bytes, "rows": res.Rows, "pending": res.Pending, "rounds": rounds}
		if err != nil {
			st.Status, st.Error = "failed", trunc(err.Error(), 1000)
			return
		}
		if res.Pending == 0 || ctx.Err() != nil || res.copied == 0 {
			st.Status = "success"
			return
		}
	}
}

// closeInterruptedBackupNow: a "running" job whose record has not been refreshed longer than backupNowStale, if nobody holds the job lock (the executing process died, the node
// shut down) is closed as "interrupted". Called when the state is read, when a job is started and in the minute round.
//
// If the executing node lost power or its network dropped its connection does not close: PostgreSQL holds the lock session until TCP keepalive gives up
// (~2 hours by default), the job appears "running", scheduled backups are skipped on every node. If the record has not been refreshed for dead and the session holding the lock
// has also been idle for dead, that session is terminated (both locks drop with it) and the job is closed. A living job refreshes both at every heartbeat:
// the heartbeat the record, the watcher the lock session; a living job is never terminated under any condition.
func (s *BackupService) closeInterruptedBackupNow(ctx context.Context) {
	db := s.db()
	if db == nil {
		return
	}
	j, age, err := s.loadBackupNow(ctx)
	if err != nil || j == nil || j.Status != "running" || age <= backupNowStale {
		return
	}
	release, ok, err := clusterTryLock(ctx, db, lockBackupNow)
	if err != nil {
		return
	}
	if !ok {
		dead := s.nowTimings().dead
		if age <= dead {
			return // the executing process is alive (the heartbeat is late)
		}
		killed, err := terminateIdleLockHolder(ctx, db, lockBackupNow, dead)
		if err != nil || !killed {
			if err != nil {
				log.Printf("[backup-now] job %s: could not terminate the dead session that holds the lock: %v", j.ID, err)
			}
			return
		}
		log.Printf("[backup-now] job %s: its record has been silent for longer than %s and the lock session for longer than %s; the runner (%s) is unreachable, the session was terminated", j.ID,
			age.Round(time.Second), dead, j.Node)
		// The terminated server process will exit shortly; the lock is then released.
		for i := 0; i < 20 && !ok; i++ {
			if !pauseCtx(ctx, 250*time.Millisecond) {
				return
			}
			if release, ok, err = clusterTryLock(ctx, db, lockBackupNow); err != nil {
				return
			}
		}
		if !ok {
			return
		}
	}
	defer release()
	if j, age, err = s.loadBackupNow(ctx); err != nil || j == nil || j.Status != "running" || age <= backupNowStale {
		return
	}
	for i := range j.Stages {
		switch j.Stages[i].Status {
		case "running":
			j.Stages[i].Status, j.Stages[i].Error = "failed", "yarıda kaldı"
		case "pending":
			j.Stages[i].Status, j.Stages[i].Reason = "skipped", "iş yarıda kaldı"
		}
	}
	fin := s.now().UTC()
	if j.HeartbeatAt != nil {
		fin = *j.HeartbeatAt // the last sign of life
	}
	j.Status, j.Stage, j.FinishedAt, j.DurationSec = "interrupted", "", &fin, round2(fin.Sub(j.StartedAt).Seconds())
	j.Error = fmt.Sprintf("İş yarıda kaldı: yürüten control-plane (%s) durdu, yeniden başladı ya da ulaşılamaz oldu. Yarım kalan aşama yedek oluşturmadı; yeniden başlatın.", j.Node)
	if s.saveBackupNow(*j, nowSaveClose) == nil {
		log.Printf("[backup-now] job %s was interrupted: closed", j.ID)
		s.emitBackupNowEvent(*j)
	}
}

// SettleRestoredBackupNow: every settings backup taken with "Back up now" contains the job that took it as "running" (the job record is written before the settings
// stage). On restore (disaster recovery, a DR standby server) it is closed in the transaction in which the backup is loaded: otherwise the minute round would close it
// as "interrupted" and write backup_now_failed at high severity - yet the job did not fail, its result is not in the backup. No audit record is
// written. The settings stage is successful if the backup has a settings run started by this stage (running at that moment): that is the backup that was returned from. The result of the remaining stages
// is not in the backup ("skipped", with the reason); the job becomes "restored". If there is no record or the job has finished it does nothing.
func SettleRestoredBackupNow(ctx context.Context, tx *sql.Tx) error {
	var raw []byte
	var hb time.Time
	err := tx.QueryRowContext(ctx, `SELECT value, updated_at FROM system_settings WHERE key = $1`, settingBackupNow).Scan(&raw, &hb)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var j BackupNowJob
	if err := json.Unmarshal(raw, &j); err != nil {
		return err
	}
	if j.Status != "running" {
		return nil
	}
	for i := range j.Stages {
		st := &j.Stages[i]
		if st.Status != "running" && st.Status != "pending" {
			continue
		}
		if st.Name == nowStagePostgres && st.Status == "running" && st.StartedAt != nil {
			// A settings run opened by the same administrator after the stage started, running while the backup is taken. A manually started
			// run the stage is waiting to finish started before the stage: the backup, however, has an unknown stage result.
			var id int64
			err := tx.QueryRowContext(ctx, `SELECT id FROM backup_runs WHERE kind = 'postgres' AND status = 'running' AND trigger = 'manual'
				AND performed_by = $1 AND started_at >= $2 ORDER BY id DESC LIMIT 1`, j.StartedBy, st.StartedAt.UTC()).Scan(&id)
			if err == nil {
				st.Status, st.RunID, st.Detail = "success", id, map[string]any{"restored_from": true}
				continue
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		st.Status, st.Reason = "skipped", "sonucu dönülen ayar yedeğinde yok: yedek bu aşama bitmeden alındı"
	}
	fin := hb.UTC() // the last sign of life in the backup
	j.Status, j.Stage, j.FinishedAt, j.DurationSec, j.Error, j.HeartbeatAt = backupNowRestored, "", &fin, round2(fin.Sub(j.StartedAt).Seconds()), "", nil
	b, err := json.Marshal(j)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE system_settings SET value = $2::jsonb, updated_at = NOW() WHERE key = $1`, settingBackupNow, string(b))
	return err
}

// emitBackupNowEvent writes the job's result to the audit record.
func (s *BackupService) emitBackupNowEvent(j BackupNowJob) {
	if s.a.Audit == nil || j.Status == "running" {
		return
	}
	action, outcome, sev := "backup_now_completed", "success", "info"
	if j.Status != "success" {
		action, outcome, sev = "backup_now_failed", "failure", "high"
	}
	stages := make([]map[string]any, 0, len(j.Stages))
	for _, st := range j.Stages {
		m := map[string]any{"name": st.Name, "status": st.Status, "duration_s": st.DurationSec}
		if st.RunID != 0 {
			m["run_id"] = st.RunID
		}
		if st.Error != "" {
			m["error"] = trunc(st.Error, 300)
		}
		if st.Reason != "" {
			m["reason"] = st.Reason
		}
		stages = append(stages, m)
	}
	system := j.StartedBy == "system" || j.StartedBy == "cli"
	s.a.Audit.Enqueue(AuditEvent{Category: AuditCatBackup, Action: action, Outcome: outcome, Severity: sev, Actor: j.StartedBy,
		ActorRole: map[bool]string{true: "system", false: "admin"}[system], AuthMethod: map[bool]string{true: "system", false: "session"}[system],
		TargetType: "backup_now", TargetID: j.ID, Details: map[string]any{"status": j.Status, "stages": stages, "node": j.Node, "duration_s": j.DurationSec, "error": j.Error}})
}

// ---- HTTP ----

func (a *Assurance) registerBackupNowRoutes(mux *http.ServeMux, cap func(capabilities.CapabilityID, http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("GET /api/v1/assurance/backup/now", cap(capabilities.CapBackup, a.handleBackupNowGet))
	mux.HandleFunc("POST /api/v1/assurance/backup/now", cap(capabilities.CapBackup, a.handleBackupNowStart))
}

// handleBackupNowGet: GET /api/v1/assurance/backup/now. The latest "Back up now" job (job: null if none); the UI asks often while the job runs.
func (a *Assurance) handleBackupNowGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, backupReaderRoles...); !ok {
		return
	}
	s := a.backupSvc(w)
	if s == nil {
		return
	}
	j, err := s.BackupNowStatus(r.Context())
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"job": localizeBackupNowJob(j), "running": j != nil && j.Status == "running", "server_time": time.Now().UTC()})
}

// handleBackupNowStart: POST /api/v1/assurance/backup/now. Starts the job and returns with 202; the job continues independently of the browser. Administrator only;
// written to the audit.
func (a *Assurance) handleBackupNowStart(w http.ResponseWriter, r *http.Request) {
	u, ok := requireRole(w, r, auth.RoleAdmin)
	if !ok {
		return
	}
	s := a.backupSvc(w)
	if s == nil {
		return
	}
	j, err := s.StartBackupNow(r.Context(), u.Username)
	var busy *ErrBackupNowBusy
	switch {
	case errors.As(err, &busy):
		a.auditReq(r, AuditCatBackup, "backup_now_requested", "failure", "backup_now", "", map[string]any{"error": busy.Reason})
		writeJSON(w, http.StatusConflict, map[string]any{"status": "failed", "error": busy.Reason, "detail": busy.Reason, "error_en": busy.ReasonEN,
			"detail_en": busy.ReasonEN, "job": localizeBackupNowJob(busy.Job)})
		return
	case err != nil:
		a.auditReq(r, AuditCatBackup, "backup_now_requested", "failure", "backup_now", "", map[string]any{"error": err.Error()})
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	names := make([]string, len(j.Stages))
	for i, st := range j.Stages {
		names[i] = st.Name
	}
	a.auditReq(r, AuditCatBackup, "backup_now_requested", "success", "backup_now", j.ID, map[string]any{"stages": names, "node": j.Node})
	writeJSON(w, http.StatusAccepted, map[string]any{"job": localizeBackupNowJob(&j), "running": true})
}

// refuseWhileBackupNow stops the individual backup buttons with 409 while the "Back up now" job runs (the job takes the same runs in order; so that a second ClickHouse backup on another
// node does not run at the same time). If it returns true a response has been written.
func (a *Assurance) refuseWhileBackupNow(w http.ResponseWriter, r *http.Request, s *BackupService) bool {
	j := s.backupNowActive(r.Context())
	if j == nil {
		return false
	}
	b := backupNowBusyLoc(j)
	writeJSONErrorLoc(w, http.StatusConflict, L(b.TR+"; bitince yeniden deneyin", b.EN+"; try again when it has finished"))
	return true
}

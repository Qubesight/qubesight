// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/infraupg"
)

// postgresDriver moves the metadata PostgreSQL of a single server to the image of 2.0.141 (infraupg.MetadataDBTargetRef: the vendor's 16.x-alpine3.25 image with the Alpine
// packages upgraded and gosu replaced; same major version, minor refresh, the data directory is opened unchanged). It is driven by the update service, not by the control plane: the
// control plane itself needs this database, so the step must not depend on it and tolerates it being unavailable.
//
//	check -> image -> stop (CHECKPOINT, graceful stop) -> swap (compose line, recreate on the same volume) -> verify
//
// Verify: the server accepts connections, reports the same system identifier and the same timeline as before, and the application role reconnects. A failure at any point after the stop
// puts the old image line back and starts the old image on the same volume (the step is a minor refresh: the old binaries read the same data directory). Every mutating step is written
// to a journal first, so a power loss or an update-service restart in the middle is finished or rolled back at the next start (recoverPostgres).
type postgresDriver struct{ e *Engine }

func (d *postgresDriver) id() infraupg.ServiceID { return infraupg.SvcPostgres }

var postgresSteps = []InfraStep{
	{Key: "check", TR: "Compose tanımını, çalışan veritabanını ve kimliğini oku", EN: "Read the compose definition, the running database and its identity", State: "pending"},
	{Key: "image", TR: "Yeni PostgreSQL imajını hazırla ve imzalı kayıtla doğrula", EN: "Prepare the new PostgreSQL image and verify it against the signed record", State: "pending"},
	{Key: "stop", TR: "CHECKPOINT al ve veritabanını düzgünce durdur", EN: "Take a CHECKPOINT and stop the database cleanly", State: "pending"},
	{Key: "swap", TR: "Yeni imaj satırını yaz ve aynı veri hacmiyle yeniden oluştur", EN: "Write the new image line and recreate on the same data volume", State: "pending"},
	{Key: "verify", TR: "Doğrula: bağlantı, aynı sistem kimliği, aynı zaman çizgisi, uygulama yeniden bağlandı", EN: "Verify: connections, same system identifier, same timeline, the application reconnected", State: "pending"},
}

func (d *postgresDriver) steps() []InfraStep { return append([]InfraStep(nil), postgresSteps...) }

var (
	infraPostgresWait   = 3 * time.Minute
	infraPostgresStopTO = 2 * time.Minute
	infraPostgresApp    = 60 * time.Second // how long the application role may take to reconnect
)

const pgJournalName = "postgres-update.json"

// Phases of the journal: prepared (nothing changed) -> stopping -> swapped (new line written) -> started -> verified -> done | rolledback.
const (
	pgPhasePrepared = "prepared"
	pgPhaseStopping = "stopping"
	pgPhaseSwapped  = "swapped"
	pgPhaseStarted  = "started"
	pgPhaseVerified = "verified"
	pgPhaseDone     = "done"
	pgPhaseRolled   = "rolledback"
)

type pgJournal struct {
	RunID    string `json:"run_id"`
	Phase    string `json:"phase"`
	OldRef   string `json:"old_ref"`
	NewRef   string `json:"new_ref"`
	SystemID string `json:"system_identifier"`
	Timeline string `json:"timeline"`
	Started  string `json:"started_at"`
}

func (j pgJournal) open() bool {
	switch j.Phase {
	case pgPhasePrepared, pgPhaseStopping, pgPhaseSwapped, pgPhaseStarted, pgPhaseVerified:
		return true
	}
	return false
}

func (e *Engine) pgJournalPath() string { return filepath.Join(e.Store.Dir, pgJournalName) }

func (e *Engine) loadPGJournal() (pgJournal, bool) {
	var j pgJournal
	b, err := os.ReadFile(e.pgJournalPath())
	if err != nil || json.Unmarshal(b, &j) != nil || j.Phase == "" {
		return pgJournal{}, false
	}
	return j, true
}

func (e *Engine) savePGJournal(j *pgJournal) error {
	return writeJSON(e.pgJournalPath(), j, 0o600)
}

type pgData struct{ supply ownSupply }

func (d *postgresDriver) probe(ctx context.Context, req InfraRequest) (infraupg.State, any) {
	e := d.e
	st := infraupg.State{ID: infraupg.SvcPostgres, Present: true, Target: infraupg.MetadataDBTargetLabel}
	if e.Cfg.ExternalInfra["metadata-db"] != "" {
		st.Present = false // the database runs outside this installation: not ours to update
		return st, nil
	}
	reps, err := e.Docker.Replicas(ctx, "metadata-db")
	if err != nil || len(reps) == 0 {
		st.Present = false
		return st, nil
	}
	rep := reps[0]
	st.Running, st.Known = shortImage(rep.Image), rep.Running()
	st.Behind = !sameImageRef(rep.Image, infraupg.MetadataDBTargetRef)
	if !st.Behind {
		return st, pgData{}
	}
	sup := e.ownProbeFor(ctx, req, infraupg.MetadataDBTargetRef)
	st.Image = sup.Source
	if sup.Source == "channel" {
		st.ImageRef = infraupg.MetadataDBTargetRef
	}
	st.Blocks = append(st.Blocks, ownBlock(sup, func(c, dt string) infraupg.Text { return infraupg.PostgresBlockText(c, dt) }, "")...)
	if !rep.Running() {
		st.Blocks = append(st.Blocks, blockOf(infraupg.PostgresBlockText("not_running", ""), "", "not_running", ""))
	}
	if j, ok := e.loadPGJournal(); ok && j.open() {
		st.Blocks = append(st.Blocks, blockOf(infraupg.PostgresBlockText("journal", j.Phase), "", "journal", j.Phase))
	}
	if content, rerr := os.ReadFile(e.installPath(infraComposeFile)); rerr == nil {
		if _, _, cerr := infraupg.SetComposeServiceImage(string(content), "metadata-db", infraupg.MetadataDBTargetRef); cerr != nil {
			st.Blocks = append(st.Blocks, blockOf(infraupg.PostgresBlockText("compose_not_ours", cerr.Error()), "", "compose_not_ours", cerr.Error()))
		}
	} else {
		st.Blocks = append(st.Blocks, blockOf(infraupg.PostgresBlockText("compose_not_ours", rerr.Error()), "", "compose_not_ours", rerr.Error()))
	}
	st.Notes = []infraupg.Text{{
		TR: "Üst veri veritabanı yaklaşık 10-30 saniye yanıt vermez; arayüz ve API bu sürede hata verebilir. Log alımı ve ClickHouse etkilenmez. Başarısız olursa eski imaj aynı veri hacmiyle geri gelir.",
		EN: "The metadata database does not answer for about 10-30 seconds; the UI and the API can return errors in that time. Log intake and ClickHouse are not affected. On failure the old image comes back on the same data volume.",
	}}
	return st, pgData{supply: sup}
}

// shortImage is a reference as the screen shows it (the registry prefix dropped).
func shortImage(ref string) string {
	return strings.TrimPrefix(strings.TrimPrefix(ref, "docker.io/library/"), "docker.io/")
}

// pgFacts reads what identifies the cluster: the system identifier and the timeline of the last checkpoint.
func (e *Engine) pgFacts(ctx context.Context, id string) (sysid, timeline string, err error) {
	out, err := e.Docker.Exec(ctx, id, "psql", "-U", e.Cfg.PGUser, "-d", e.Cfg.PGDatabase, "-v", "ON_ERROR_STOP=1", "-At", "-F", "|", "-c",
		"SELECT (SELECT system_identifier FROM pg_control_system()), (SELECT timeline_id FROM pg_control_checkpoint())")
	if err != nil {
		return "", "", err
	}
	f := strings.Split(strings.TrimSpace(out), "|")
	if len(f) != 2 || f[0] == "" || f[1] == "" {
		return "", "", fmt.Errorf("unexpected answer: %q", truncate(out, 80))
	}
	return f[0], f[1], nil
}

// pgAppConnected: at least one session of the application role exists (the control plane and the worker reconnect by themselves).
func (e *Engine) pgAppConnected(ctx context.Context, id string) (bool, error) {
	out, err := e.Docker.Exec(ctx, id, "psql", "-U", e.Cfg.PGUser, "-d", e.Cfg.PGDatabase, "-v", "ON_ERROR_STOP=1", "-At", "-c",
		"SELECT count(*) FROM pg_stat_activity WHERE usename = 'qubesight_app'")
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(out) != "0" && strings.TrimSpace(out) != "", nil
}

func (e *Engine) pgReplica(ctx context.Context) (Replica, bool) {
	reps, err := e.Docker.Replicas(ctx, "metadata-db")
	if err != nil || len(reps) == 0 {
		return Replica{}, false
	}
	return reps[0], true
}

// pgWaitReady waits until the container is healthy and the server answers a query.
func (e *Engine) pgWaitReady(ctx context.Context, timeout time.Duration) (Replica, error) {
	var rep Replica
	err := infraWait(ctx, timeout, func() (bool, string) {
		r, ok := e.pgReplica(ctx)
		if !ok || !r.Ready() {
			return false, "the PostgreSQL container is not healthy yet"
		}
		if _, err := e.Docker.Exec(ctx, r.ID, "psql", "-U", e.Cfg.PGUser, "-d", e.Cfg.PGDatabase, "-At", "-c", "SELECT 1"); err != nil {
			return false, "the server does not answer queries yet"
		}
		rep = r
		return true, ""
	})
	return rep, err
}

// pgBack puts the old image line back and starts the old image on the same volume. It is used by a failed run and by the recovery. It never deletes anything.
func (e *Engine) pgBack(ctx context.Context, j *pgJournal) error {
	path := e.installPath(infraComposeFile)
	if cur, err := os.ReadFile(path); err == nil {
		if next, _, serr := infraupg.SetComposeServiceImage(string(cur), "metadata-db", j.OldRef); serr == nil && next != string(cur) {
			if err := atomicWritePreserving(path, []byte(next), 0o644); err != nil {
				return fmt.Errorf("the old compose line could not be written back: %w", err)
			}
		}
	}
	if rep, ok := e.pgReplica(ctx); ok && rep.Running() {
		if err := e.Docker.Stop(ctx, rep.ID, infraPostgresStopTO); err != nil {
			return fmt.Errorf("the new container could not be stopped: %w", err)
		}
	}
	if err := e.Docker.Recreate(ctx, "metadata-db", nil); err != nil {
		return fmt.Errorf("the old image could not be started: %w", err)
	}
	rep, err := e.pgWaitReady(ctx, infraPostgresWait)
	if err != nil {
		return fmt.Errorf("the old image did not come up: %w", err)
	}
	if sid, tl, err := e.pgFacts(ctx, rep.ID); err != nil || sid != j.SystemID || tl != j.Timeline {
		return fmt.Errorf("after the way back the database identity is not the recorded one (%v)", err)
	}
	j.Phase = pgPhaseRolled
	return e.savePGJournal(j)
}

func (d *postgresDriver) run(ctx context.Context, sub *InfraRun, data any, req InfraRequest) (infraOutcome, error) {
	e := d.e
	pd, _ := data.(pgData)
	path := e.installPath(infraComposeFile)
	fail := func(step string, err error, rolled bool, tr, en string) (infraOutcome, error) {
		e.infraStep(sub, step, "failed", "")
		return infraOutcome{}, &svcFail{RolledBack: rolled, Err: err, TR: tr, EN: en}
	}
	// ---- check
	e.infraStep(sub, "check", "running", "")
	rep, ok := e.pgReplica(ctx)
	if !ok || !rep.Running() {
		return fail("check", errors.New("not running"), false, "metadata-db çalışmıyor; hiçbir şey değiştirilmedi", "metadata-db is not running; nothing was changed")
	}
	cur, err := os.ReadFile(path)
	if err != nil {
		return fail("check", err, false, "docker-compose.yml okunamadı; hiçbir şey değiştirilmedi", "docker-compose.yml could not be read; nothing was changed")
	}
	next, oldRef, err := infraupg.SetComposeServiceImage(string(cur), "metadata-db", infraupg.MetadataDBTargetRef)
	if err != nil {
		return fail("check", err, false, "metadata-db tanımı docker-compose.yml'de güncellenemedi; hiçbir şey değiştirilmedi", "The metadata-db definition of docker-compose.yml cannot be updated; nothing was changed")
	}
	if prev := rep.Image; prev != "" {
		oldRef = prev // what the container really runs is what the way back must start
	}
	sid, tl, err := e.pgFacts(ctx, rep.ID)
	if err != nil {
		return fail("check", err, false, fmt.Sprintf("Veritabanı kimliği okunamadı (%v); hiçbir şey değiştirilmedi", err), fmt.Sprintf("The database identity could not be read (%v); nothing was changed", err))
	}
	e.infraStep(sub, "check", "done", "system identifier "+sid+", timeline "+tl)
	// ---- image
	e.infraStep(sub, "image", "running", "")
	if err := e.ownDeliver(ctx, pd.supply); err != nil {
		return fail("image", err, false, fmt.Sprintf("Yeni PostgreSQL imajı hazırlanamadı (%v); hiçbir şey değiştirilmedi", err), fmt.Sprintf("The new PostgreSQL image could not be prepared (%v); nothing was changed", err))
	}
	e.infraStep(sub, "image", "done", "")
	j := &pgJournal{RunID: sub.ID, Phase: pgPhasePrepared, OldRef: oldRef, NewRef: infraupg.MetadataDBTargetRef, SystemID: sid, Timeline: tl, Started: time.Now().UTC().Format(time.RFC3339)}
	if err := e.savePGJournal(j); err != nil {
		return fail("image", err, false, "Günlük dosyası yazılamadı; hiçbir şey değiştirilmedi", "The journal could not be written; nothing was changed")
	}
	// ---- stop
	e.infraStep(sub, "stop", "running", "")
	if _, err := e.Docker.Exec(ctx, rep.ID, "psql", "-U", e.Cfg.PGUser, "-d", e.Cfg.PGDatabase, "-At", "-c", "CHECKPOINT"); err != nil {
		j.Phase = pgPhaseRolled
		_ = e.savePGJournal(j)
		return fail("stop", err, false, fmt.Sprintf("CHECKPOINT alınamadı (%v); hiçbir şey değiştirilmedi", err), fmt.Sprintf("CHECKPOINT failed (%v); nothing was changed", err))
	}
	j.Phase = pgPhaseStopping
	_ = e.savePGJournal(j)
	start := time.Now()
	if err := e.Docker.Stop(ctx, rep.ID, infraPostgresStopTO); err != nil {
		bctx := context.WithoutCancel(ctx)
		rolled := e.pgBack(bctx, j) == nil
		return fail("stop", err, rolled, fmt.Sprintf("Veritabanı durdurulamadı (%v); eski durum geri kuruldu", err), fmt.Sprintf("The database could not be stopped (%v); the old state was restored", err))
	}
	e.infraStep(sub, "stop", "done", "")
	// ---- swap
	e.infraStep(sub, "swap", "running", "")
	bctx := context.WithoutCancel(ctx)
	if err := infraupg.BackupFiles([]string{path}); err != nil {
		rolled := e.pgBack(bctx, j) == nil
		return fail("swap", err, rolled, "docker-compose.yml yedeklenemedi; eski durum geri kuruldu", "docker-compose.yml could not be backed up; the old state was restored")
	}
	if err := atomicWritePreserving(path, []byte(next), 0o644); err != nil {
		rolled := e.pgBack(bctx, j) == nil
		return fail("swap", err, rolled, "docker-compose.yml yazılamadı; eski durum geri kuruldu", "docker-compose.yml could not be written; the old state was restored")
	}
	j.Phase = pgPhaseSwapped
	_ = e.savePGJournal(j)
	if err := e.Docker.ConfigCheck(ctx, nil); err != nil {
		rolled := e.pgBack(bctx, j) == nil
		return fail("swap", err, rolled, fmt.Sprintf("Düzenlenen compose dosyası doğrulanamadı (%v); eski durum geri kuruldu", err), fmt.Sprintf("The edited compose file does not validate (%v); the old state was restored", err))
	}
	if err := e.Docker.Recreate(ctx, "metadata-db", nil); err != nil {
		rolled := e.pgBack(bctx, j) == nil
		return fail("swap", err, rolled, fmt.Sprintf("Yeni imaj başlatılamadı (%v); eski imaj geri kondu", err), fmt.Sprintf("The new image could not be started (%v); the old image was put back", err))
	}
	j.Phase = pgPhaseStarted
	_ = e.savePGJournal(j)
	e.infraStep(sub, "swap", "done", "")
	// ---- verify
	e.infraStep(sub, "verify", "running", "")
	nrep, err := e.pgWaitReady(ctx, infraPostgresWait)
	if err == nil {
		var nsid, ntl string
		if nsid, ntl, err = e.pgFacts(ctx, nrep.ID); err == nil && (nsid != j.SystemID || ntl != j.Timeline) {
			err = fmt.Errorf("the database identity changed (system identifier %s -> %s, timeline %s -> %s)", j.SystemID, nsid, j.Timeline, ntl)
		}
		if err == nil {
			err = infraWait(ctx, infraPostgresApp, func() (bool, string) {
				c, cerr := e.pgAppConnected(ctx, nrep.ID)
				if cerr != nil {
					return false, cerr.Error()
				}
				return c, "the application has not reconnected yet"
			})
		}
	}
	oc := infraOutcome{Outage: time.Since(start)}
	if err != nil {
		rolled := e.pgBack(bctx, j) == nil
		e.infraStep(sub, "verify", "failed", "")
		return oc, &svcFail{RolledBack: rolled, Err: err,
			TR: fmt.Sprintf("Yeni PostgreSQL imajı doğrulanamadı (%v); eski imaj geri konuldu ve aynı veri hacminde yeniden açıldı", err),
			EN: fmt.Sprintf("The new PostgreSQL image did not verify (%v); the old image was put back and opened on the same data volume again", err)}
	}
	j.Phase = pgPhaseDone
	_ = e.savePGJournal(j)
	e.infraStep(sub, "verify", "done", fmt.Sprintf("outage %ds", int(oc.Outage.Seconds())))
	return oc, nil
}

// recoverPostgres finishes or rolls back an update that was cut off (power loss, update-service restart). A journal that is open means the database may be stopped or on either
// image: the safe answer is always the way back to the old image on the same volume (a re-run then does the update from the beginning), except for a journal at "verified", where
// everything had passed and only the record is closed.
func (e *Engine) recoverPostgres(ctx context.Context) {
	if e.Store == nil {
		return
	}
	j, ok := e.loadPGJournal()
	if !ok || !j.open() {
		return
	}
	log.Printf("[updater] PostgreSQL update journal found in phase %q", j.Phase)
	var lock *RunLock
	for i := 0; i < 60; i++ {
		l, err := e.Store.LockRun()
		if err == nil {
			lock = l
			break
		}
		if ctx.Err() != nil {
			return
		}
		sleepCtx(ctx, 5*time.Second)
	}
	if lock == nil {
		log.Printf("[updater] PostgreSQL recovery: the run lock stayed busy; it is retried at the next start")
		return
	}
	defer lock.Unlock()
	var err error
	for i := 0; i < 24; i++ {
		if _, err = e.Docker.Ping(ctx); err == nil {
			break
		}
		sleepCtx(ctx, 5*time.Second)
	}
	if err != nil {
		log.Printf("[updater] PostgreSQL recovery: the container daemon does not answer: %v", err)
		return
	}
	j, _ = e.loadPGJournal()
	if !j.open() {
		return
	}
	switch j.Phase {
	case pgPhasePrepared:
		j.Phase = pgPhaseRolled // nothing had been changed
		_ = e.savePGJournal(&j)
	case pgPhaseVerified:
		j.Phase = pgPhaseDone
		_ = e.savePGJournal(&j)
	default:
		if err := e.pgBack(ctx, &j); err != nil {
			log.Printf("[updater] PostgreSQL recovery failed in phase %q: %v", j.Phase, err)
			return
		}
	}
	log.Printf("[updater] PostgreSQL recovery done: phase %q", j.Phase)
}

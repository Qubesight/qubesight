// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/infraupg"
	"github.com/qubesight/control-plane/internal/ownimages"
	"github.com/qubesight/control-plane/internal/patch"
)

// The single-server PostgreSQL step (infra_postgres.go) and the helper-image step (infra_helpers.go) over the simulator: order of the operations, the health gate, the way
// back, the journal after a power loss, and the refusals.

const pgSimCompose = simCompose + `  metadata-db:
    restart: unless-stopped
    image: postgres:16-alpine
    volumes:
      - metadata_pgdata:/var/lib/postgresql/data
  restore-mysql:
    profiles: ["restore"]
    image: mysql:8.4
`

const (
	pgOldRef = "postgres:16-alpine"
	pgSysID  = "7719465694222254120"
)

// pgSim is the PostgreSQL of the simulator: it answers the identity query, the session count and the health query, and starts whatever image the compose file names.
type pgSim struct {
	*sim
	sysid       string // what the server reports (a changed identity is a different cluster)
	timeline    string
	appSessions int   // sessions of the application role the new server shows
	recreateErr error // the compose recreate fails for the NEW image
	checkpoint  bool
	order       []string
}

func (p *pgSim) Exec(ctx context.Context, id string, argv ...string) (string, error) {
	if p.serviceOf(id) == "metadata-db" && argv[0] == "psql" {
		q := argv[len(argv)-1]
		switch {
		case strings.Contains(q, "pg_control_system"):
			return p.sysid + "|" + p.timeline + "\n", nil
		case strings.Contains(q, "pg_stat_activity"):
			return string(rune('0'+p.appSessions)) + "\n", nil
		case q == "CHECKPOINT":
			p.op("checkpoint")
			return "CHECKPOINT\n", nil
		case q == "SELECT 1":
			return "1\n", nil
		}
	}
	return p.sim.Exec(ctx, id, argv...)
}

func (p *pgSim) Recreate(ctx context.Context, service string, env map[string]string) error {
	switch service {
	case "metadata-db":
		img := p.composeImage("metadata-db")
		p.op("recreate metadata-db %s", img)
		if p.recreateErr != nil && img == infraupg.MetadataDBTargetRef {
			return p.recreateErr
		}
		p.replace("metadata-db", img, "healthy")
		return nil
	case "restore-mysql":
		img := p.composeImage("restore-mysql")
		p.op("recreate restore-mysql %s", img)
		p.replace("restore-mysql", img, "healthy")
		return nil
	}
	return p.sim.Recreate(ctx, service, env)
}

func (p *pgSim) ConfigCheck(ctx context.Context, env map[string]string) error {
	p.op("config-check")
	return p.sim.ConfigCheck(ctx, env)
}

// signRecord installs a signed record listing the given images (the engine trusts the test key).
func signRecord(t *testing.T, e *Engine, dir string, imgs ...ownimages.Image) {
	t.Helper()
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	e.Trust = patch.NewTrustStore(patch.TrustedKey{Name: "test", Key: pub})
	rec := ownimages.Record{Schema: ownimages.Schema, Release: "2.0.141", Arch: "amd64", Images: imgs}
	raw, err := rec.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	sig, _ := ownimages.Sign(priv, raw)
	if err := ownimages.Save(dir, raw, sig); err != nil {
		t.Fatal(err)
	}
}

func pgEngine(t *testing.T, withRecord, withImage bool) (*pgSim, *Engine) {
	t.Helper()
	s, eng := newSim(t)
	p := &pgSim{sim: s, sysid: pgSysID, timeline: "1", appSessions: 2}
	oldW, oldS, oldA := infraPostgresWait, infraPostgresStopTO, infraPostgresApp
	infraPostgresWait, infraPostgresStopTO, infraPostgresApp = 2*time.Second, time.Second, 300*time.Millisecond
	t.Cleanup(func() { infraPostgresWait, infraPostgresStopTO, infraPostgresApp = oldW, oldS, oldA })
	if err := os.WriteFile(filepath.Join(s.dir, infraComposeFile), []byte(pgSimCompose), 0o644); err != nil {
		t.Fatal(err)
	}
	s.fakeDocker.services = append(s.fakeDocker.services, "metadata-db", "restore-mysql")
	s.replace("metadata-db", pgOldRef, "healthy")
	id := fakeID("metadata-db-new")
	if withImage {
		s.fakeDocker.mu.Lock()
		s.fakeDocker.images[infraupg.MetadataDBTargetRef] = id
		s.fakeDocker.known[id] = true
		s.fakeDocker.mu.Unlock()
	}
	if withRecord {
		signRecord(t, eng, filepath.Join(s.dir, ownimages.ReleaseDir), ownimages.Image{Ref: infraupg.MetadataDBTargetRef, ID: id, Layers: recLayers},
			ownimages.Image{Ref: infraupg.RestoreDBTargetRef, ID: fakeID("restore-db-new"), Layers: recLayers})
	}
	eng.Docker = p
	eng.drivers = []infraDriver{&postgresDriver{eng}}
	return p, eng
}

func pgReq() InfraRequest { return InfraRequest{Services: []string{"postgres"}, Operator: "tester"} }

func TestInfraPostgres_PreviewShowsTheRowAndNeedsNoConfirmation(t *testing.T) {
	_, eng := pgEngine(t, true, true)
	v, err := eng.InfraPreview(context.Background(), pgReq())
	if err != nil {
		t.Fatal(err)
	}
	row := rowOf(t, v.Overview, infraupg.SvcPostgres)
	if !row.Behind || !row.Runnable || len(row.Confirm) != 0 || !v.OK || row.Target != infraupg.MetadataDBTargetLabel || row.Image != "present" || len(row.Notes) == 0 {
		t.Fatalf("row: %+v ok=%v", row, v.OK)
	}
}

func TestInfraPostgres_HappyPathOrderOnlyTheImageLineChangesAndTheOutageIsReported(t *testing.T) {
	p, eng := pgEngine(t, true, true)
	run := startSuite(t, eng, pgReq())
	if run.State != "succeeded" || svcState(run, "postgres") != "succeeded" {
		t.Fatalf("state=%s err=%s", run.State, run.ErrorEN)
	}
	got := p.file(t, infraComposeFile)
	want := strings.Replace(pgSimCompose, "image: postgres:16-alpine", "image: "+infraupg.MetadataDBTargetRef, 1)
	if got != want {
		t.Fatalf("only the image line of metadata-db may change:\n%s", got)
	}
	if p.file(t, infraComposeFile+".qs-prev") != pgSimCompose {
		t.Fatal("the previous file must stay as .qs-prev")
	}
	ops := strings.Join(p.opLog(), ",")
	if !strings.Contains(ops, "checkpoint,stop metadata-db") || !strings.Contains(ops, "config-check,recreate metadata-db "+infraupg.MetadataDBTargetRef) {
		t.Fatalf("order: checkpoint, stop, edit + validate, recreate: %s", ops)
	}
	if strings.Index(ops, "checkpoint") > strings.Index(ops, "stop metadata-db") {
		t.Fatalf("CHECKPOINT must come before the stop: %s", ops)
	}
	j, ok := eng.loadPGJournal()
	if !ok || j.Phase != pgPhaseDone || j.OldRef != pgOldRef || j.SystemID != pgSysID {
		t.Fatalf("journal: %+v", j)
	}
	if st := eng.InfraState(context.Background()); st.Overview.Notice.Active {
		t.Fatalf("nothing is behind after the run: %+v", st.Overview.Notice)
	}
}

func TestInfraPostgres_ChangedSystemIdentifierFailsTheGateAndPutsTheOldImageBack(t *testing.T) {
	p, eng := pgEngine(t, true, true)
	// the server that comes up on the new image reports another identity; the old image reports the recorded one again after the way back
	eng.Docker = &pgIdentityFlip{pgSim: p, good: pgSysID}
	run := startSuite(t, eng, pgReq())
	if run.State != "rolled_back" || svcState(run, "postgres") != "rolled_back" {
		t.Fatalf("state=%s err=%s", run.State, run.ErrorEN)
	}
	if p.file(t, infraComposeFile) != pgSimCompose {
		t.Fatal("the old definition must be back, byte for byte")
	}
	reps, _ := p.Replicas(context.Background(), "metadata-db")
	if len(reps) != 1 || reps[0].Image != pgOldRef || !reps[0].Ready() {
		t.Fatalf("the old image must run again: %+v", reps)
	}
	if j, _ := eng.loadPGJournal(); j.Phase != pgPhaseRolled {
		t.Fatalf("journal: %+v", j)
	}
}

// pgIdentityFlip reports the wrong identity while the NEW image runs and the right one once the old image is back.
type pgIdentityFlip struct {
	*pgSim
	good string
}

func (f *pgIdentityFlip) Exec(ctx context.Context, id string, argv ...string) (string, error) {
	if f.serviceOf(id) == "metadata-db" && argv[0] == "psql" && strings.Contains(argv[len(argv)-1], "pg_control_system") {
		reps, _ := f.Replicas(ctx, "metadata-db")
		if len(reps) > 0 && reps[0].Image == infraupg.MetadataDBTargetRef {
			return "1|1\n", nil
		}
		return f.good + "|1\n", nil
	}
	return f.pgSim.Exec(ctx, id, argv...)
}

func TestInfraPostgres_ApplicationThatNeverReconnectsRollsBack(t *testing.T) {
	p, eng := pgEngine(t, true, true)
	p.appSessions = 0
	run := startSuite(t, eng, pgReq())
	if run.State != "rolled_back" {
		t.Fatalf("state=%s err=%s", run.State, run.ErrorEN)
	}
	if p.file(t, infraComposeFile) != pgSimCompose {
		t.Fatal("the old definition must be back")
	}
	if !strings.Contains(run.ErrorEN, "reconnected") {
		t.Fatalf("the reason must say the application did not reconnect: %s", run.ErrorEN)
	}
}

func TestInfraPostgres_NewImageThatCannotStartRollsBack(t *testing.T) {
	p, eng := pgEngine(t, true, true)
	p.recreateErr = errors.New("cannot start")
	run := startSuite(t, eng, pgReq())
	if run.State != "rolled_back" {
		t.Fatalf("state=%s err=%s", run.State, run.ErrorEN)
	}
	if p.file(t, infraComposeFile) != pgSimCompose {
		t.Fatal("the old definition must be back")
	}
	reps, _ := p.Replicas(context.Background(), "metadata-db")
	if len(reps) != 1 || reps[0].Image != pgOldRef || !reps[0].Ready() {
		t.Fatalf("the old image must run again: %+v", reps)
	}
}

func TestInfraPostgres_WithoutASignedRecordNothingIsTouched(t *testing.T) {
	p, eng := pgEngine(t, false, true)
	v, _ := eng.InfraPreview(context.Background(), pgReq())
	row := rowOf(t, v.Overview, infraupg.SvcPostgres)
	if row.Runnable || len(row.Blocks) == 0 || row.Blocks[0].Code != "no_record" {
		t.Fatalf("row: %+v", row)
	}
	if p.has("stop") || p.has("checkpoint") {
		t.Fatal("nothing may be touched")
	}
}

func TestInfraPostgres_ImageNeitherPresentNorInAnArchiveIsRefusedWithTheStageHint(t *testing.T) {
	_, eng := pgEngine(t, true, false)
	v, _ := eng.InfraPreview(context.Background(), pgReq())
	row := rowOf(t, v.Overview, infraupg.SvcPostgres)
	if row.Runnable || len(row.Blocks) == 0 || row.Blocks[0].Code != "no_image" || !strings.Contains(row.Blocks[0].EN, "--stage-infra-images") {
		t.Fatalf("row: %+v", row)
	}
}

func TestInfraPostgres_ComposeLineThatIsNotLiteralIsRefused(t *testing.T) {
	p, eng := pgEngine(t, true, true)
	nl := strings.Replace(pgSimCompose, "image: postgres:16-alpine", "image: ${PG_IMAGE:-postgres:16-alpine}", 1)
	if err := os.WriteFile(filepath.Join(p.dir, infraComposeFile), []byte(nl), 0o644); err != nil {
		t.Fatal(err)
	}
	v, _ := eng.InfraPreview(context.Background(), pgReq())
	row := rowOf(t, v.Overview, infraupg.SvcPostgres)
	if row.Runnable || len(row.Blocks) == 0 || row.Blocks[0].Code != "compose_not_ours" {
		t.Fatalf("row: %+v", row)
	}
}

func TestInfraPostgres_AbsentWhenTheDatabaseIsExternal(t *testing.T) {
	p, eng := pgEngine(t, true, true)
	eng.Cfg.ExternalInfra = map[string]string{"metadata-db": "someone-elses-postgres"}
	v, _ := eng.InfraPreview(context.Background(), pgReq())
	for _, r := range v.Rows {
		if r.ID == infraupg.SvcPostgres {
			t.Fatalf("an external database has no row: %+v", r)
		}
	}
	if p.has("stop") {
		t.Fatal("nothing may be touched")
	}
}

func TestInfraPostgres_AlreadyOnTheTargetIsNotBehind(t *testing.T) {
	p, eng := pgEngine(t, true, true)
	p.replace("metadata-db", infraupg.MetadataDBTargetRef, "healthy")
	v, _ := eng.InfraPreview(context.Background(), pgReq())
	if row := rowOf(t, v.Overview, infraupg.SvcPostgres); row.Behind {
		t.Fatalf("a server on the target image is not behind: %+v", row)
	}
}

// ---- power loss: the journal ----

func pgJournalAt(t *testing.T, eng *Engine, phase string) {
	t.Helper()
	if err := eng.savePGJournal(&pgJournal{RunID: "i-1", Phase: phase, OldRef: pgOldRef, NewRef: infraupg.MetadataDBTargetRef, SystemID: pgSysID, Timeline: "1"}); err != nil {
		t.Fatal(err)
	}
}

func TestRecoverPostgres_CutOffAfterTheSwapGoesBackToTheOldImage(t *testing.T) {
	for _, phase := range []string{pgPhaseStopping, pgPhaseSwapped, pgPhaseStarted} {
		t.Run(phase, func(t *testing.T) {
			p, eng := pgEngine(t, true, true)
			// the state a power loss leaves: the compose file names the new image, the container was stopped / runs the new image
			nc := strings.Replace(pgSimCompose, "image: postgres:16-alpine", "image: "+infraupg.MetadataDBTargetRef, 1)
			if err := os.WriteFile(filepath.Join(p.dir, infraComposeFile), []byte(nc), 0o644); err != nil {
				t.Fatal(err)
			}
			p.replace("metadata-db", infraupg.MetadataDBTargetRef, "healthy")
			pgJournalAt(t, eng, phase)
			eng.recoverPostgres(context.Background())
			if p.file(t, infraComposeFile) != pgSimCompose {
				t.Fatalf("the old line must be back:\n%s", p.file(t, infraComposeFile))
			}
			reps, _ := p.Replicas(context.Background(), "metadata-db")
			if len(reps) != 1 || reps[0].Image != pgOldRef || !reps[0].Ready() {
				t.Fatalf("the old image must run: %+v", reps)
			}
			if j, _ := eng.loadPGJournal(); j.Phase != pgPhaseRolled {
				t.Fatalf("journal: %+v", j)
			}
		})
	}
}

func TestRecoverPostgres_PreparedAndVerifiedJournalsAreOnlyClosed(t *testing.T) {
	p, eng := pgEngine(t, true, true)
	pgJournalAt(t, eng, pgPhasePrepared)
	eng.recoverPostgres(context.Background())
	if j, _ := eng.loadPGJournal(); j.Phase != pgPhaseRolled || p.has("recreate") {
		t.Fatalf("prepared: %+v ops=%v", j, p.opLog())
	}
	pgJournalAt(t, eng, pgPhaseVerified)
	eng.recoverPostgres(context.Background())
	if j, _ := eng.loadPGJournal(); j.Phase != pgPhaseDone || p.has("recreate") {
		t.Fatalf("verified: %+v ops=%v", j, p.opLog())
	}
}

func TestInfraPostgres_OpenJournalRefusesANewRun(t *testing.T) {
	_, eng := pgEngine(t, true, true)
	pgJournalAt(t, eng, pgPhaseSwapped)
	v, _ := eng.InfraPreview(context.Background(), pgReq())
	row := rowOf(t, v.Overview, infraupg.SvcPostgres)
	if row.Runnable || len(row.Blocks) == 0 || row.Blocks[0].Code != "journal" {
		t.Fatalf("row: %+v", row)
	}
}

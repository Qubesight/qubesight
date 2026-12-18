// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/qubesight/control-plane/internal/gateway"
	"github.com/qubesight/control-plane/internal/gwstate"
	"github.com/qubesight/control-plane/internal/imageid"
	"github.com/qubesight/control-plane/internal/patch"
)

func (e *Engine) info(rr *runtimeRun, step, key string, args map[string]string, msg string) {
	e.logEvent(rr, "info", step, key, args, msg)
}

func (e *Engine) warn(rr *runtimeRun, step, key string, args map[string]string, msg string) {
	e.logEvent(rr, "warn", step, key, args, msg)
}

// ---- preflight ----

func (e *Engine) stepPreflight(ctx context.Context, rr *runtimeRun) error {
	run := rr.run
	info, err := e.Docker.Ping(ctx)
	if err != nil {
		return err
	}
	e.info(rr, "preflight", "preflight.docker", map[string]string{"docker": info.DockerVersion, "compose": info.ComposeVersion, "arch": info.Arch},
		fmt.Sprintf("Docker %s, Compose %s (%s)", info.DockerVersion, info.ComposeVersion, info.Arch))

	if rr.man != nil {
		installed := e.InstalledVersion()
		if run.Kind == KindPatch && installed != run.FromVersion {
			return fmt.Errorf("the installed release changed from %s to %s since the run was planned", run.FromVersion, installed)
		}
		if err := rr.man.CheckFor(run.FromVersion, info.Arch, patch.CheckOptions{SourceSwitch: rr.rec != nil && rr.rec.SourceSwitch}); err != nil {
			return err
		}
	}

	if free, err := freeBytes(e.Store.Dir); err == nil && free < uint64(e.Cfg.MinFreeBytes) {
		return fmt.Errorf("only %d MiB are free in the updater state directory; at least %d MiB are required", free>>20, e.Cfg.MinFreeBytes>>20)
	}

	names, err := e.Docker.Services(ctx)
	if err != nil {
		return fmt.Errorf("reading the compose project: %w", err)
	}
	have := map[string]bool{}
	for _, n := range names {
		have[n] = true
	}
	needGateway := false
	for _, ps := range run.Services {
		if !have[ps.Name] {
			return fmt.Errorf("service %s is not part of this installation (compose project %s)", ps.Name, e.Cfg.Project)
		}
		if meta[ps.Name].GW != "" {
			needGateway = true
		}
	}
	for _, s := range infraServices {
		reps, err := e.infraReplicas(ctx, s)
		if err != nil {
			return err
		}
		ready := false
		for _, r := range reps {
			ready = ready || r.Ready()
		}
		if !ready {
			if slices.Contains(run.AcceptedInfra, s) {
				// the administrator accepted it by name: its Update infrastructure run is failed or unfinished and this patch is the way to fix it
				e.warn(rr, "preflight", "preflight.infra_accepted", map[string]string{"service": s}, s+" is not healthy; continuing because its failed or unfinished infrastructure run was accepted")
				continue
			}
			return fmt.Errorf("%s is not healthy; fix it before updating", s)
		}
	}
	if needGateway {
		if e.GW == nil {
			return fmt.Errorf("the gateway is required for a zero-downtime UI/API update but is not configured")
		}
		if _, err := e.GW.Snapshot(ctx); err != nil {
			return fmt.Errorf("the gateway is not reachable (%w); the UI and API cannot be switched without it", err)
		}
	}

	for i := range run.Services {
		ps := &run.Services[i]
		reps, err := e.Docker.Replicas(ctx, ps.Name)
		if err != nil {
			return err
		}
		var running []Replica
		for _, r := range reps {
			if r.Running() {
				running = append(running, r)
			}
		}
		if len(running) == 0 {
			return fmt.Errorf("service %s is not running", ps.Name)
		}
		if meta[ps.Name].GW != "" && ps.Strategy == patch.StrategyBlueGreen {
			distinct := map[string]bool{}
			for _, r := range running {
				distinct[r.ImageID] = true
			}
			if len(running) != 1 && !(len(running) > 1 && len(distinct) == 1 && run.Resumes > 0) {
				if run.Resumes == 0 {
					return fmt.Errorf("service %s runs %d replicas; the gateway switches exactly one", ps.Name, len(running))
				}
			}
		}
		if ps.Previous.ID == "" {
			// the oldest running replica is the release being replaced
			prev := running[0]
			idx := i
			rr.with(e.Store, func(r *Run) { r.Services[idx].Previous = ImageRef{Ref: prev.Image, ID: prev.ImageID} })
		}
		if ps.Target.Same(ps.Previous.ID) {
			e.info(rr, "preflight", "preflight.unchanged", map[string]string{"service": ps.Name}, ps.Name+" already runs the target image")
		}
	}
	if rr.man != nil && run.Kind == KindPatch {
		all := true
		for _, ps := range run.Services {
			all = all && ps.Target.Same(ps.Previous.ID)
		}
		if all && run.Resumes == 0 {
			return fmt.Errorf("every service already runs the images of this patch")
		}
	}
	if run.Kind == KindRollback {
		for _, ps := range run.Services {
			if ps.Target.ID == "" {
				return fmt.Errorf("the earlier image of %s is unknown", ps.Name)
			}
			if _, _, err := e.Docker.InspectImage(ctx, ps.Target.ID); err != nil {
				// the ID of a container's image is what the runtime that ran it called it; where that is not a name the runtime resolves, the tag may still stand for the same image
				if id, _, err2 := e.Docker.InspectImage(ctx, ps.Target.Ref); ps.Target.Ref == "" || err2 != nil || !ps.Target.Same(id) {
					return fmt.Errorf("the earlier image of %s (%s) is no longer on this host: %w", ps.Name, short(ps.Target.ID), err)
				}
			}
		}
	}
	if srcs, err := e.deltaSources(ctx, rr); err != nil {
		return err
	} else if len(srcs) > 0 {
		e.info(rr, "preflight", "preflight.delta", nil, "Delta patch: every unchanged image layer it leaves out is available on this host")
	}
	e.info(rr, "preflight", "preflight.ok", nil, "The system is healthy and the update can start")
	return nil
}

func short(id string) string {
	id = strings.TrimPrefix(id, "sha256:")
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

func freeBytes(dir string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return st.Bavail * uint64(st.Bsize), nil
}

// ---- verify ----

// verifyStaged re-checks the staged copy on disk against the signature and every signed digest, and against what was
// verified at upload time.
func (e *Engine) verifyStaged(rr *runtimeRun) (*patch.Verification, error) {
	ver, err := patch.VerifyDir(e.Store.PatchDir(rr.run.PatchID), e.trust())
	if err != nil {
		return nil, err
	}
	if rr.rec != nil && rr.rec.Verification != nil && ver.ManifestSHA256 != rr.rec.Verification.ManifestSHA256 {
		return nil, fmt.Errorf("%w: the manifest changed after it was uploaded", patch.ErrDigestMismatch)
	}
	return ver, nil
}

func (e *Engine) stepVerify(ctx context.Context, rr *runtimeRun) error {
	ver, err := e.verifyStaged(rr)
	if err != nil {
		return err
	}
	e.info(rr, "verify", "verify.ok", map[string]string{"files": fmt.Sprint(len(ver.Files)), "signer": ver.SignerName, "key": ver.SignerKeyID},
		fmt.Sprintf("Signature of key %s verified; %d payload files match the signed digests", ver.SignerKeyID, len(ver.Files)))
	return nil
}

// ---- backup ----

func (e *Engine) stepBackup(ctx context.Context, rr *runtimeRun) error {
	run := rr.run
	dir := e.Store.BackupDir(run.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	rr.with(e.Store, func(r *Run) { r.BackupDir = dir })
	if err := copyFile(e.Cfg.EnvFile, filepath.Join(dir, "env.snapshot"), 0o600); err != nil {
		return fmt.Errorf("snapshot of .env: %w", err)
	}
	if err := copyFile(filepath.Join(e.Cfg.StackDir, "docker-compose.yml"), filepath.Join(dir, "compose.snapshot.yml"), 0o600); err != nil {
		return fmt.Errorf("snapshot of docker-compose.yml: %w", err)
	}
	prev, err := json.MarshalIndent(run.Services, "", "  ")
	if err != nil {
		return fmt.Errorf("snapshot of images: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "images.json"), prev, 0o600); err != nil {
		return fmt.Errorf("snapshot of images: %w", err)
	}
	// The release record as it was before this run, so a failed or rolled-back run can restore it exactly. A record that cannot be read
	// (other than "not there yet") stops the run: an empty snapshot would make a rollback delete a valid record.
	rel, err := e.Store.LoadRelease()
	if err != nil {
		return fmt.Errorf("snapshot of release record: %w", err)
	}
	if rel == nil {
		rel = &Release{}
	}
	relJSON, err := json.MarshalIndent(rel, "", "  ")
	if err != nil {
		return fmt.Errorf("snapshot of release record: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "release.snapshot.json"), relJSON, 0o600); err != nil {
		return fmt.Errorf("snapshot of release record: %w", err)
	}

	dump := filepath.Join(dir, "metadata.dump")
	if fi, err := os.Stat(dump); err == nil && fi.Size() > 0 {
		e.info(rr, "backup", "backup.reuse", nil, "A database dump from an earlier attempt of this run is reused")
		return nil
	}
	reps, err := e.infraReplicas(ctx, "metadata-db")
	if err != nil {
		return err
	}
	var db *Replica
	for i := range reps {
		if reps[i].Ready() {
			db = &reps[i]
			break
		}
	}
	if db == nil {
		return fmt.Errorf("the metadata database is not available for a backup")
	}
	tmp := "/tmp/qs-prepatch-" + run.ID + ".dump"
	if _, err := e.Docker.Exec(ctx, db.ID, "pg_dump", "-U", e.Cfg.PGUser, "-d", e.Cfg.PGDatabase, "-Fc", "-f", tmp); err != nil {
		return fmt.Errorf("pg_dump: %w", err)
	}
	defer func() { _, _ = e.Docker.Exec(context.Background(), db.ID, "rm", "-f", tmp) }()
	if _, err := e.Docker.Exec(ctx, db.ID, "pg_restore", "-l", tmp); err != nil {
		return fmt.Errorf("the metadata dump does not validate: %w", err)
	}
	// Copy under a temporary name and rename only a complete, non-empty file: an interrupted copy must never be
	// mistaken for a finished backup when the run resumes (the check above reuses an existing metadata.dump).
	partial := dump + ".partial"
	_ = os.Remove(partial)
	if err := e.Docker.CopyFrom(ctx, db.ID, tmp, partial); err != nil {
		_ = os.Remove(partial)
		return fmt.Errorf("copying the dump: %w", err)
	}
	if err := os.Chmod(partial, 0o600); err != nil {
		return err
	}
	fi, err := os.Stat(partial)
	if err != nil || fi.Size() == 0 {
		_ = os.Remove(partial)
		return fmt.Errorf("the metadata dump is empty")
	}
	if err := os.Rename(partial, dump); err != nil {
		return err
	}
	e.Store.PruneBackups(3)
	e.info(rr, "backup", "backup.ok", map[string]string{"bytes": fmt.Sprint(fi.Size())}, fmt.Sprintf("Configuration and metadata database backed up (%d bytes)", fi.Size()))
	return nil
}

func readFileLimited(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, 16<<20))
}

func copyFile(src, dst string, perm os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	data, err := io.ReadAll(io.LimitReader(in, 16<<20))
	if err != nil {
		return err
	}
	return atomicWrite(dst, data, perm)
}

// ---- images ----

func (e *Engine) stepLoadImages(ctx context.Context, rr *runtimeRun) error {
	run, man := rr.run, rr.man
	if man == nil {
		return fmt.Errorf("no manifest for this run")
	}
	// The backup step lies between the verification and this point and can take minutes: check the payload once more
	// right before it is handed to the Docker daemon.
	if _, err := e.verifyStaged(rr); err != nil {
		return fmt.Errorf("the staged package changed before its images were loaded: %w", err)
	}
	info, _ := e.Docker.Ping(ctx)
	deltas, err := e.deltaSources(ctx, rr)
	if err != nil {
		return err
	}
	// Load every archive first, then check every signed reference: an archive loaded later could otherwise move a tag
	// that an earlier archive had set, and a check made right after each archive would not notice.
	loaded := map[string]bool{}
	for _, sp := range man.OrderedServices() {
		if loaded[sp.Image.File] {
			continue
		}
		path, err := patch.PayloadPath(e.Store.PatchDir(run.PatchID), sp.Image.File)
		if err != nil {
			return err
		}
		load, cleanup := path, func() {}
		if srcs, ok := deltas[sp.Image.File]; ok {
			if load, cleanup, err = e.assembleDelta(ctx, rr, path, srcs); err != nil {
				return err
			}
		}
		e.info(rr, "load_images", "images.loading", map[string]string{"file": filepath.Base(path)}, "Loading "+filepath.Base(path))
		_, err = e.Docker.LoadImage(ctx, load)
		cleanup()
		if err != nil {
			return fmt.Errorf("docker load %s: %w", filepath.Base(path), err)
		}
		loaded[sp.Image.File] = true
	}
	for _, sp := range man.OrderedServices() {
		id, arch, err := e.Docker.InspectImage(ctx, sp.Image.Ref)
		if err != nil {
			return fmt.Errorf("image %s was not loaded: %w", sp.Image.Ref, err)
		}
		if imageid.NormID(id) != imageid.NormID(sp.Image.ID) {
			// Docker with the containerd image store calls a loaded image by its MANIFEST digest, not by the configuration digest the manifest signs: the image is accepted only after the
			// archive of the patch (whose SHA-256 the signature covers) is read and the host's layer list equals it.
			if err := e.imageMatchesSigned(ctx, rr, sp, id); err != nil {
				return err
			}
		}
		if info.Arch != "" && arch != "" && arch != info.Arch {
			return fmt.Errorf("image %s is built for %s but this host runs %s", sp.Image.Ref, arch, info.Arch)
		}
		e.info(rr, "load_images", "images.ok", map[string]string{"service": sp.Name, "image": sp.Image.Ref, "id": short(id)},
			fmt.Sprintf("%s: %s matches the signed image id %s", sp.Name, sp.Image.Ref, short(id)))
	}
	return nil
}

// imageMatchesSigned decides an image whose runtime ID (id) is not the signed configuration digest. It is accepted when
//   - the archive of the patch carries a configuration whose digest IS the signed ID (so the archive is the signed image), and
//   - the layer list the runtime reports for the loaded image equals the archive's rootfs.diff_ids (non-empty),
//
// and then the ID the runtime uses is recorded in the plan (ImageRef.Held) so that every later comparison of a container's image with the target uses it. A delta archive lists every layer
// in its configuration too. Anything else - an unreadable archive, another configuration, another layer list - is the mismatch the step always refused.
func (e *Engine) imageMatchesSigned(ctx context.Context, rr *runtimeRun, sp patch.ServiceSpec, id string) error {
	mismatch := func(why string) error {
		return fmt.Errorf("%w: %s loaded as %s but the signed manifest says %s%s", patch.ErrDigestMismatch, sp.Image.Ref, short(id), short(sp.Image.ID), why)
	}
	path, err := patch.PayloadPath(e.Store.PatchDir(rr.run.PatchID), sp.Image.File)
	if err != nil {
		return err
	}
	info, err := patch.InspectArchive(path, sp.Image.Ref)
	if err != nil {
		return mismatch(" (the archive of the patch could not be read to tell why: " + err.Error() + ")")
	}
	if imageid.NormID(info.ID) != imageid.NormID(sp.Image.ID) {
		return mismatch(" (the archive of the patch carries image " + short(info.ID) + ")")
	}
	want, err := patch.ArchiveDiffIDs(path)
	if err != nil || len(want) == 0 {
		return mismatch(" (the layer list of the archive could not be read)")
	}
	held, err := e.Docker.InspectHeld(ctx, sp.Image.Ref)
	if err != nil {
		return fmt.Errorf("image %s was not loaded: %w", sp.Image.Ref, err)
	}
	if imageid.JoinLayers(held.Layers) != imageid.JoinLayers(want) {
		return mismatch(" (its layer list does not equal the archive's either)")
	}
	rr.with(e.Store, func(r *Run) {
		for i := range r.Services {
			if r.Services[i].Target.Ref == sp.Image.Ref {
				r.Services[i].Target.Held = imageid.NormID(held.ID)
			}
		}
	})
	e.info(rr, "load_images", "images.runtime_id", map[string]string{"image": sp.Image.Ref, "id": short(held.ID), "signed": short(sp.Image.ID)},
		fmt.Sprintf("%s: this host's container engine calls the image %s (the signed configuration digest is %s); its layer list equals the archive's", sp.Image.Ref, short(held.ID), short(sp.Image.ID)))
	return nil
}

// verifiedTag re-checks, right before a container is created from it, that the tag still points to the image the signed
// manifest names. Nothing is pulled (--pull never), so a moved tag could otherwise start an image nobody verified.
func (e *Engine) verifiedTag(ctx context.Context, ps *PlanService) error {
	id, _, err := e.Docker.InspectImage(ctx, ps.Target.Ref)
	if err != nil {
		return fmt.Errorf("image %s is not available: %w", ps.Target.Ref, err)
	}
	if !ps.Target.Same(id) {
		return fmt.Errorf("%w: %s now points to %s but the signed manifest says %s", patch.ErrDigestMismatch, ps.Target.Ref, short(id), short(ps.Target.ID))
	}
	return nil
}

// ---- migrations ----

type migrateResult struct {
	Before  int   `json:"before"`
	After   int   `json:"after"`
	Applied []int `json:"applied"`
}

func (e *Engine) stepMigrate(ctx context.Context, rr *runtimeRun) error {
	run, man := rr.run, rr.man
	cp := planService(run, "control-plane")
	if cp == nil || man == nil {
		return fmt.Errorf("a schema change needs the control-plane image")
	}
	mctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	name := "qs-migrate-" + strings.TrimPrefix(run.ID, "r-")
	out, err := e.Docker.RunOnce(mctx, "control-plane", name, map[string]string{meta["control-plane"].Var: cp.Target.Ref}, "./control-plane", "-migrate-only")
	if err != nil {
		return fmt.Errorf("schema migration failed (the database was not changed by a partial step; migrations are transactional): %w", err)
	}
	var res migrateResult
	line := lastJSONLine(out)
	if line == "" || json.Unmarshal([]byte(line), &res) != nil {
		return fmt.Errorf("the migration runner returned no result: %s", truncate(out, 200))
	}
	if res.After != man.Schema.Target {
		return fmt.Errorf("schema is at version %d after migrating but the patch promises %d", res.After, man.Schema.Target)
	}
	rr.with(e.Store, func(r *Run) { r.SchemaBefore, r.SchemaAfter = res.Before, res.After })
	e.info(rr, "migrate", "migrate.ok", map[string]string{"before": fmt.Sprint(res.Before), "after": fmt.Sprint(res.After), "applied": fmt.Sprint(len(res.Applied))},
		fmt.Sprintf("Schema %d → %d applied online (expand-only); the previous release keeps working against it", res.Before, res.After))
	return nil
}

func lastJSONLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(lines[i]); strings.HasPrefix(l, "{") && strings.HasSuffix(l, "}") {
			return l
		}
	}
	return ""
}

// ---- commit ----

// managedServices are the application services whose image the updater pins in .env.
var managedServices = []string{"control-plane", "worker", "ui", "snmp-trap", "gateway", "updater"}

// commitEnv returns the .env entries that make the new release permanent. EVERY managed service is pinned explicitly:
// services the patch replaces get their new image, all others keep the image they run right now. Without that, writing
// the new QUBESIGHT_VERSION would change the default tag of the untouched services and the next `docker compose up -d`
// would try to rebuild or replace them at an unplanned moment (for the SNMP receiver, which follows the worker image, that
// means an unannounced listener gap).
func (e *Engine) commitEnv(ctx context.Context, rr *runtimeRun) map[string]string {
	kv := map[string]string{"QUBESIGHT_VERSION": rr.run.ToVersion, "QUBESIGHT_RELEASE": rr.run.ToVersion}
	inPlan := map[string]PlanService{}
	for _, ps := range rr.run.Services {
		inPlan[ps.Name] = ps
	}
	for _, name := range managedServices {
		m := meta[name]
		if m.Var == "" {
			continue
		}
		if ps, ok := inPlan[name]; ok {
			ref := ps.Target.Ref
			if rr.run.Kind == KindRollback || ref == "" {
				// A tag may have moved on since the earlier release was installed: pin by tag only while it still
				// resolves to the recorded image, otherwise by image id.
				if id, _, err := e.Docker.InspectImage(ctx, ref); ref == "" || err != nil || !ps.Target.Same(id) {
					ref = ps.Target.PinRef()
				}
			}
			kv[m.Var] = ref
			continue
		}
		reps, err := e.Docker.Replicas(ctx, name)
		if err != nil {
			continue
		}
		for _, r := range reps {
			if !r.Running() {
				continue
			}
			ref := r.Image
			if ref == "" || strings.HasPrefix(ref, "sha256:") {
				ref = r.ImageID
			}
			kv[m.Var] = ref
			break
		}
	}
	return kv
}

func (e *Engine) stepCommit(ctx context.Context, rr *runtimeRun) error {
	run := rr.run
	kv := e.commitEnv(ctx, rr)
	orig, err := UpdateEnvFile(e.Cfg.EnvFile, kv)
	if err != nil {
		return fmt.Errorf("updating .env: %w", err)
	}
	if err := e.Docker.ConfigCheck(ctx, nil); err != nil {
		// the new .env does not render a valid project: put the old one back
		_ = atomicWritePreserving(e.Cfg.EnvFile, orig, 0o600)
		return fmt.Errorf("the compose project does not validate with the new image references: %w", err)
	}
	rr.with(e.Store, func(r *Run) { r.Committed = true })

	rel := &Release{Version: run.ToVersion, Since: nowUTC(), RunID: run.ID, PatchID: run.PatchID}
	if run.Kind == KindPatch {
		rel.Previous = &struct {
			Version      string        `json:"version"`
			Services     []PlanService `json:"services"`
			RollbackSafe bool          `json:"rollback_safe"`
		}{Version: run.FromVersion, Services: run.Services, RollbackSafe: run.RollbackSafe}
	}
	if err := e.Store.SaveRelease(rel); err != nil {
		return err
	}
	if err := EnsureInstallReadme(e.Cfg.StackDir); err != nil { // never fails the patch; installs made by older versions get the marker here
		e.warn(rr, "commit", "commit.install_readme", map[string]string{"error": err.Error()}, "Could not write "+InstallReadmeName+": "+err.Error())
	}
	// the signed identities of the images the release built itself, if the patch carries them (never fails the patch)
	e.recordOwnImages(rr, run)
	if err := syncVersionFile(e.Cfg.StackDir, run.ToVersion); err != nil { // never fails the patch
		e.warn(rr, "commit", "commit.version_file", map[string]string{"error": err.Error()}, "Could not update the VERSION file: "+err.Error())
	}
	if e.GW != nil {
		if err := e.clearPins(ctx); err != nil {
			e.warn(rr, "commit", "commit.gateway", map[string]string{"error": err.Error()}, "Could not return the gateway to DNS routing: "+err.Error())
		}
	}
	e.info(rr, "commit", "commit.ok", map[string]string{"version": run.ToVersion}, "The new release is now the configured one ("+run.ToVersion+")")
	return nil
}

// clearPins returns the gateway to DNS routing and waits for it to confirm. A pin that stays behind would keep routing
// by one replica's name and break the day that container is recreated, so a failure is retried before it is reported.
func (e *Engine) clearPins(ctx context.Context) error {
	var last error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(5 * e.Cfg.Timeouts.Poll):
			}
		}
		gen, err := e.GW.ClearPins(ctx)
		if err != nil {
			last = err
			continue
		}
		if err := e.GW.WaitApplied(ctx, gen, e.Cfg.Timeouts.GatewayAck); err != nil {
			last = err
			continue
		}
		return nil
	}
	return last
}

// verifyGateway checks, after the commit, that the gateway routes by service name again and that it sees every service
// healthy. An unreachable gateway is retried and then reported: skipping the check would hide a stuck pin.
func (e *Engine) verifyGateway(ctx context.Context) error {
	var snap gateway.Snapshot
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		if snap, err = e.GW.Snapshot(ctx); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * e.Cfg.Timeouts.Poll):
		}
	}
	if err != nil {
		return fmt.Errorf("the gateway cannot be reached to verify its routing: %w", err)
	}
	if snap.Mode != gwstate.ModeDNS {
		return fmt.Errorf("the gateway still routes by replica name after the update (mode %q)", snap.Mode)
	}
	for name, s := range snap.Services {
		if !s.Primary.Healthy {
			return fmt.Errorf("the gateway reports %s unhealthy after the update", name)
		}
	}
	return nil
}

// ---- post verification ----

func (e *Engine) stepPostVerify(ctx context.Context, rr *runtimeRun) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(e.Cfg.Timeouts.Settle):
	}
	for _, ps := range rr.run.Services {
		if ps.Strategy == patch.StrategySelf {
			continue
		}
		reps, err := e.Docker.Replicas(ctx, ps.Name)
		if err != nil {
			return err
		}
		ready := 0
		for _, r := range reps {
			if r.Running() && !ps.Target.Same(r.ImageID) {
				return fmt.Errorf("%s still has a replica on the previous image (%s)", ps.Name, r.Name)
			}
			if r.Running() && ps.Target.Same(r.ImageID) && r.Ready() && !restarting(r) {
				ready++
			}
		}
		if ready == 0 {
			return fmt.Errorf("%s has no healthy replica on the new image", ps.Name)
		}
	}
	for _, s := range infraServices {
		reps, _ := e.infraReplicas(ctx, s)
		ok := false
		for _, r := range reps {
			ok = ok || r.Ready()
		}
		if !ok {
			return fmt.Errorf("%s became unhealthy after the update", s)
		}
	}
	if e.GW != nil {
		if err := e.verifyGateway(ctx); err != nil {
			return err
		}
	}
	e.followCompanions(ctx, rr)
	e.info(rr, "post_verify", "post.ok", nil, "All services are healthy on the new release")
	return nil
}

func restarting(r Replica) bool { return r.State == "restarting" }

// ---- cleanup ----

func (e *Engine) stepCleanup(ctx context.Context, rr *runtimeRun) error {
	e.Store.PruneBackups(3)
	e.pruneImages(ctx, rr)
	if rr.rec != nil && rr.run.Kind == KindPatch {
		rr.rec.Applied = true
		_ = e.Store.SavePatchRecord(rr.rec)
		e.adoptOwnImagesOfAppliedPatches() // this run may have been committed by an older update service that did not keep the signed image record
	}
	return nil
}

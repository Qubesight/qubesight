// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/gwstate"
	"github.com/qubesight/control-plane/internal/patch"
	"github.com/qubesight/control-plane/internal/rpupgrade"
	"github.com/qubesight/control-plane/internal/vectorup"
)

// Config configures an Engine.
type Config struct {
	StackDir      string // absolute compose project directory
	Project       string
	EnvFile       string // default <StackDir>/.env
	ConsumerGroup string // Kafka consumer group of the worker
	PGUser        string
	PGDatabase    string
	Limits        patch.Limits
	Timeouts      Timeouts
	MinFreeBytes  int64
	// AssumedVersion is used when neither release.json nor .env tell the installed release.
	AssumedVersion string
	// ExternalInfra maps an infrastructure service (clickhouse, redpanda, metadata-db) to the name of a container that is NOT
	// part of the compose project: an installation whose databases and broker run separately is observed by container name
	// instead of compose labels. The updater still never touches them.
	ExternalInfra map[string]string
}

func (c *Config) defaults() {
	if c.EnvFile == "" {
		c.EnvFile = filepath.Join(c.StackDir, ".env")
	}
	if c.ConsumerGroup == "" {
		c.ConsumerGroup = "qubesight-enrichment-group-v2"
	}
	if c.PGUser == "" {
		c.PGUser = "qubesight_admin"
	}
	if c.PGDatabase == "" {
		c.PGDatabase = "qubesight_metadata"
	}
	if c.Timeouts.Poll == 0 {
		c.Timeouts = DefaultTimeouts()
	}
	if c.MinFreeBytes == 0 {
		c.MinFreeBytes = 512 << 20
	}
}

// Engine runs patches.
type Engine struct {
	Cfg    Config
	Store  *Store
	Docker DockerAPI
	GW     GatewayCtl
	// Trust holds the always-trusted keys; keys the operator drops into TrustDir (*.pub) are picked up on every use,
	// so adding a vendor key never needs a restart of the updater.
	Trust    *patch.TrustStore
	TrustDir string

	rootCtx context.Context

	// ownStage: the archives of the self-built images downloaded from the update channel (own_image_stage.go)
	ownStage ownStager

	mu  sync.Mutex
	cur *runtimeRun

	stateMu    sync.Mutex
	stateCache *State
	stateAt    time.Time

	archMu sync.Mutex
	arch   string

	// stageMu serializes replacing a staged patch directory (two uploads of the same patch id must not interleave).
	stageMu sync.Mutex

	// VectorWatch restarts Vector when it did not load the configuration on disk (vectorwatch.go); kicked when a run ends.
	VectorWatch *VectorWatch
	// BrokerReport keeps the Redpanda usage report switched off (broker_report.go); kicked when a run ends.
	BrokerReport *BrokerReportWatch

	// infra is the state of the single-node "Update infrastructure" action (infra.go).
	infra infraState
	// minio is the hand-off of the local MinIO step to the control plane (infra_minio.go); minioCopy replaces `cp -a` in tests.
	minio     minioState
	minioCopy func(ctx context.Context, src, dst string) error
	// suite: the cached overview of "Update infrastructure"; drivers: the services (tests replace them), see infra_suite.go.
	suite   suiteCache
	drivers []infraDriver
	// vectorRunner holds the timing of the Vector swap (zero value: the defaults); tests shorten it
	vectorRunner vectorup.Runner
	// rpDrainTimeout bounds the Redpanda drain proof (zero: the runner default of 30 minutes); tests shorten it
	rpDrainTimeout time.Duration
	// rpNow / rpSleep are the clock of the Redpanda drain proof (nil: the real one); tests run a virtual clock
	rpNow   func() time.Time
	rpSleep func(context.Context, time.Duration) error
	// rpAuto: the unattended continuation of an interrupted Redpanda job is pending or running (infra_redpanda_continue.go); rpCommitRetry bounds its repeats past the commit point (zero: the default)
	rpAuto        rpAutoState
	rpCommitRetry rpupgrade.CommitRetry
}

// Busy reports whether an update or rollback is in progress (the Vector watch leaves the stack alone meanwhile).
func (e *Engine) Busy() bool {
	r := e.Current()
	return r != nil && (r.State == RunRunning || r.State == RunRollingBack)
}

// NewEngine builds an Engine; ctx bounds every run goroutine (cancelled on shutdown, which leaves runs resumable).
func NewEngine(ctx context.Context, cfg Config, st *Store, d DockerAPI, gw GatewayCtl, trust *patch.TrustStore) *Engine {
	return newEngine(ctx, cfg, st, d, gw, trust)
}

// newEngine is NewEngine with hooks (tests) applied before the start-up recovery goroutine runs: a field a test sets after NewEngine returned is read by that goroutine
// at the same time (a data race), a field set by a hook is not.
func newEngine(ctx context.Context, cfg Config, st *Store, d DockerAPI, gw GatewayCtl, trust *patch.TrustStore, hooks ...func(*Engine)) *Engine {
	cfg.defaults()
	e := &Engine{Cfg: cfg, Store: st, Docker: d, GW: gw, Trust: trust, rootCtx: ctx}
	for _, h := range hooks {
		h(e)
	}
	e.healVersionFile()
	e.rpAutoInit() // before recoverInfra (its text says whether the job continues by itself) and before anything can start a run
	e.recoverInfra()
	if st != nil {
		go e.recoverMinio(ctx)        // takes the run lock and waits for the daemon; see infra_minio.go
		go e.recoverPostgres(ctx)     // same for the PostgreSQL swap; see infra_postgres.go
		go e.recoverRedpandaDoor(ctx) // an orphan record of the closed Kafka port; see infra_redpanda_door.go
	}
	return e
}

// healVersionFile makes <stack dir>/VERSION follow the installed release record at updater start (2.0.115 -> 2.0.116: a patch applied by an OLDER
// updater (2.0.112 on AWS/Azure) ran the old commit step without the VERSION sync, and nothing corrected the file afterwards; the newer updater, which
// replaces the old one as the last step of that same patch, starts here and fixes it). Best effort: only an existing file is rewritten, errors are
// only logged.
func (e *Engine) healVersionFile() {
	if e.Store == nil || e.Cfg.StackDir == "" {
		return
	}
	rel, err := e.Store.LoadRelease()
	if err != nil || rel == nil || !validVersionText(rel.Version) {
		return
	}
	if err := syncVersionFile(e.Cfg.StackDir, rel.Version); err != nil {
		log.Printf("[updater] VERSION file could not be corrected to %s: %v", rel.Version, err)
	}
}

type runtimeRun struct {
	run  *Run
	man  *patch.Manifest
	rec  *PatchRecord
	lock *RunLock
	seq  int
	pins map[string]gwstate.Upstream
	mu   sync.Mutex
}

// with applies a mutation to the run under its lock and persists the result.
func (rr *runtimeRun) with(st *Store, f func(r *Run)) {
	rr.mu.Lock()
	defer rr.mu.Unlock()
	f(rr.run)
	_ = st.SaveRun(rr.run)
}

// aborted reports an operator abort request that can still be honoured: the run is still going forward and has not
// been committed. Once the rollback has begun the flag must not fire again, or every wait of the rollback itself would
// give up at its first unsatisfied poll and leave the system half restored.
func (rr *runtimeRun) aborted() bool {
	rr.mu.Lock()
	defer rr.mu.Unlock()
	return rr.run.AbortRequest && !rr.run.Committed && rr.run.State == RunRunning
}

func (rr *runtimeRun) isCommitted() bool {
	rr.mu.Lock()
	defer rr.mu.Unlock()
	return rr.run.Committed
}

func copyRun(r *Run) *Run {
	cp := *r
	cp.Steps = append([]Step(nil), r.Steps...)
	cp.Services = append([]PlanService(nil), r.Services...)
	return &cp
}

var (
	errSkip     = errors.New("step skipped")
	errAborted  = errors.New("aborted by the operator")
	errHandoff  = errors.New("handing over to the new updater")
	ErrNotFound = errors.New("not found")
)

// ---- service metadata ----

type svcMeta struct {
	Var     string // compose image variable
	Port    int
	Grace   time.Duration
	GW      string // gateway logical service ("" = not routed through the gateway)
	Ready   []string
	Version []string
	Worker  bool
}

var meta = map[string]svcMeta{
	"control-plane": {Var: "CONTROL_PLANE_IMAGE", Port: 8080, Grace: 40 * time.Second, GW: gwstate.ServiceCP,
		Ready: []string{"curl", "-fsS", "--max-time", "5", "http://127.0.0.1:8080/readyz"}, Version: []string{"curl", "-fsS", "--max-time", "5", "http://127.0.0.1:8080/healthz"}},
	"ui": {Var: "UI_IMAGE", Port: 3000, Grace: 20 * time.Second, GW: gwstate.ServiceUI,
		Ready: []string{"wget", "-q", "-O", "-", "http://127.0.0.1:3000/"}, Version: []string{"wget", "-q", "-O", "-", "http://127.0.0.1:3000/version.json"}},
	"worker": {Var: "WORKER_IMAGE", Port: 8088, Grace: 100 * time.Second, Worker: true,
		Ready: []string{"curl", "-fsS", "--max-time", "5", "http://127.0.0.1:8088/readyz"}, Version: []string{"curl", "-fsS", "--max-time", "5", "http://127.0.0.1:8088/healthz"}},
	"snmp-trap": {Var: "SNMP_TRAP_IMAGE", Port: 8088, Grace: 30 * time.Second,
		Ready: []string{"curl", "-fsS", "--max-time", "5", "http://127.0.0.1:8088/readyz"}, Version: []string{"curl", "-fsS", "--max-time", "5", "http://127.0.0.1:8088/healthz"}},
	"gateway": {Var: "GATEWAY_IMAGE", Grace: 20 * time.Second},
	"updater": {Var: "UPDATER_IMAGE", Grace: 60 * time.Second},
}

// infraServices must be healthy before and after a run; the updater never touches them.
var infraServices = []string{"clickhouse", "redpanda", "metadata-db"}

// ParseExternalInfra reads "clickhouse=qubesight_clickhouse,redpanda=qubesight_redpanda,metadata-db=qubesight_metadata_db" (the
// UPDATER_EXTERNAL_INFRA setting): which containers outside the compose project play the infrastructure roles.
func ParseExternalInfra(spec string) (map[string]string, error) {
	out := map[string]string{}
	for _, part := range strings.Split(spec, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		role, name, ok := strings.Cut(part, "=")
		role, name = strings.TrimSpace(role), strings.TrimSpace(name)
		if !ok || role == "" || name == "" {
			return nil, fmt.Errorf("external infrastructure entry %q must look like ROLE=CONTAINER", part)
		}
		known := false
		for _, s := range infraServices {
			known = known || s == role
		}
		if !known {
			return nil, fmt.Errorf("external infrastructure role %q is not one of %s", role, strings.Join(infraServices, ", "))
		}
		if !nameRe.MatchString(name) {
			return nil, fmt.Errorf("invalid container name %q for %s", name, role)
		}
		out[role] = name
	}
	return out, nil
}

// infraReplicas returns the replicas of an infrastructure service: the container named in Config.ExternalInfra, or the compose
// service of the same name.
func (e *Engine) infraReplicas(ctx context.Context, service string) ([]Replica, error) {
	if name := e.Cfg.ExternalInfra[service]; name != "" {
		r, err := e.Docker.Container(ctx, name)
		if err != nil || r == nil {
			return nil, err
		}
		r.Service = service
		return []Replica{*r}, nil
	}
	return e.Docker.Replicas(ctx, service)
}

// ---- planning ----

func titleKey(id string) string { return "patch.step." + id }

// planSteps lists the checklist for a patch. kind is KindPatch or KindRollback.
func planSteps(kind string, services []PlanService, hasMigration bool) []Step {
	var s []Step
	add := func(id, svc string) {
		key := id
		if svc != "" {
			key = id[strings.LastIndex(id, ".")+1:]
		}
		s = append(s, Step{ID: id, TitleKey: titleKey(key), Service: svc, Status: StepPending})
	}
	add("preflight", "")
	if kind == KindPatch {
		add("verify", "")
	}
	add("backup", "")
	if kind == KindPatch {
		add("load_images", "")
		if hasMigration {
			add("migrate", "")
		}
	}
	for _, ps := range services {
		switch ps.Strategy {
		case patch.StrategyBlueGreen:
			for _, a := range []string{"start", "healthy", "canary"} {
				add(ps.Name+"."+a, ps.Name)
			}
			if meta[ps.Name].GW != "" {
				add(ps.Name+".switch", ps.Name)
			}
			add(ps.Name+".drain", ps.Name)
			add(ps.Name+".retire", ps.Name)
		case patch.StrategyRecreate:
			add(ps.Name+".recreate", ps.Name)
		}
	}
	add("commit", "")
	add("post_verify", "")
	for _, ps := range services {
		if ps.Strategy == patch.StrategySelf {
			add(ps.Name+".self", ps.Name)
		}
	}
	add("cleanup", "")
	return s
}

func servicesFromManifest(m *patch.Manifest) []PlanService {
	var out []PlanService
	for _, sp := range m.OrderedServices() {
		out = append(out, PlanService{Name: sp.Name, Strategy: sp.Strategy, Target: ImageRef{Ref: sp.Image.Ref, ID: sp.Image.ID}})
	}
	return out
}

// trust returns the effective trust store: the built-in keys plus every *.pub in TrustDir.
func (e *Engine) trust() *patch.TrustStore {
	base := e.Trust
	if base == nil { // an engine built without a trust store (tests) trusts the embedded release keys, as a started service does
		base = patch.DefaultTrustStore()
	}
	ts := patch.NewTrustStore(base.Keys()...)
	if e.TrustDir != "" {
		if err := patch.LoadTrustDir(ts, e.TrustDir); err != nil {
			log.Printf("[updater] trust directory ignored: %v", err)
		}
	}
	return ts
}

func newRunID() string {
	b := make([]byte, 2)
	_, _ = rand.Read(b)
	return "r-" + time.Now().UTC().Format("20060102150405") + "-" + hex.EncodeToString(b)
}

// ---- version bookkeeping ----

// InstalledVersion is the release the stack is on: release.json, else QUBESIGHT_VERSION from .env, else the assumed one.
func (e *Engine) InstalledVersion() string {
	if r, err := e.Store.LoadRelease(); err == nil && r != nil && r.Version != "" {
		return r.Version
	}
	if v := ReadEnvValue(e.Cfg.EnvFile, "QUBESIGHT_VERSION"); v != "" {
		if _, err := patch.ParseVersion(v); err == nil {
			return v
		}
	}
	return e.Cfg.AssumedVersion
}

// ---- staging ----

// hostArch returns the Docker host architecture (cached after the first successful probe).
func (e *Engine) hostArch(ctx context.Context) string {
	e.archMu.Lock()
	defer e.archMu.Unlock()
	if e.arch != "" {
		return e.arch
	}
	if info, err := e.Docker.Ping(ctx); err == nil {
		e.arch = info.Arch
	}
	return e.arch
}

// refresh recomputes what depends on the CURRENT installation. A staged package can outlive the release it was checked
// against (another patch may have been applied since), so compatibility is never trusted from upload time.
func (e *Engine) refresh(ctx context.Context, rec *PatchRecord) *PatchRecord {
	cp := *rec
	cp.Installed = e.InstalledVersion()
	cp.Compatible, cp.CompatError = true, ""
	if cp.Verification != nil {
		if err := cp.Verification.Manifest.CheckFor(cp.Installed, e.hostArch(ctx), patch.CheckOptions{SourceSwitch: cp.SourceSwitch}); err != nil {
			cp.Compatible, cp.CompatError = false, err.Error()
		}
	}
	return &cp
}

// MarkSourceSwitch flags a staged package as the official build that replaces a source build of the same (or an older) version. Refused
// when the package is older than the installed release.
func (e *Engine) MarkSourceSwitch(ctx context.Context, id string) (*PatchRecord, error) {
	rec, err := e.Store.LoadPatchRecord(id)
	if err != nil {
		return nil, fmt.Errorf("patch %q: %w", id, ErrNotFound)
	}
	if rec.Verification == nil || patch.CompareVersions(rec.Verification.Manifest.Version, e.InstalledVersion()) < 0 {
		return nil, fmt.Errorf("%w: a source-to-official switch needs a package of the installed version or newer", patch.ErrIncompatible)
	}
	rec.SourceSwitch = true
	if err := e.Store.SavePatchRecord(rec); err != nil {
		return nil, err
	}
	return e.Patch(ctx, id)
}

// Patches lists the staged patches with up-to-date compatibility.
func (e *Engine) Patches(ctx context.Context) ([]*PatchRecord, error) {
	recs, err := e.Store.ListPatches()
	if err != nil {
		return nil, err
	}
	out := make([]*PatchRecord, 0, len(recs))
	for _, r := range recs {
		out = append(out, e.refresh(ctx, r))
	}
	return out, nil
}

// Patch returns one staged patch with up-to-date compatibility.
func (e *Engine) Patch(ctx context.Context, id string) (*PatchRecord, error) {
	rec, err := e.Store.LoadPatchRecord(id)
	if err != nil {
		return nil, ErrNotFound
	}
	return e.refresh(ctx, rec), nil
}

// Stage reads an uploaded package, verifies signature and digests, checks compatibility and stores it as a staged patch.
func (e *Engine) Stage(ctx context.Context, body io.Reader, filename, uploadedBy, wantSHA256 string) (*PatchRecord, error) {
	tmpRoot, err := os.MkdirTemp(e.Store.TmpDir(), "up-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpRoot)
	stage := filepath.Join(tmpRoot, "stage")
	v, err := patch.Extract(body, stage, e.trust(), e.Cfg.Limits, wantSHA256)
	if err != nil {
		return nil, err
	}
	id := v.Manifest.ID

	e.stageMu.Lock()
	defer e.stageMu.Unlock()
	e.mu.Lock()
	cur := e.cur
	e.mu.Unlock()
	if cur != nil {
		cur.mu.Lock()
		busy := cur.run.PatchID == id && !cur.run.Terminal()
		cur.mu.Unlock()
		if busy {
			return nil, fmt.Errorf("patch %s is being applied right now", id)
		}
	}
	dest := e.Store.PatchDir(id)
	if err := os.RemoveAll(dest); err != nil {
		return nil, err
	}
	if err := os.Rename(stage, dest); err != nil {
		return nil, err
	}

	rec := &PatchRecord{
		ID: id, Filename: sanitizeFilename(filename), UploadedAt: nowUTC(), UploadedBy: uploadedBy,
		Verification: v, Installed: e.InstalledVersion(),
	}
	fresh := e.refresh(ctx, rec)
	rec.Compatible, rec.CompatError, rec.Installed = fresh.Compatible, fresh.CompatError, fresh.Installed
	svcs := servicesFromManifest(&v.Manifest)
	rec.Plan = planSteps(KindPatch, svcs, v.Manifest.Schema.Target > 0)
	rec.Warnings = planWarnings(&v.Manifest)
	if err := e.Store.SavePatchRecord(rec); err != nil {
		return nil, err
	}
	return rec, nil
}

func sanitizeFilename(n string) string {
	n = filepath.Base(strings.ReplaceAll(n, "\\", "/"))
	var b strings.Builder
	for _, r := range n {
		if r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
		if b.Len() >= 120 {
			break
		}
	}
	return b.String()
}

func planWarnings(m *patch.Manifest) []string {
	var w []string
	if m.Schema.Target > 0 {
		w = append(w, "schema_expand")
	}
	if !m.RollbackSafe {
		w = append(w, "not_rollback_safe")
	}
	for _, s := range m.Services {
		switch s.Strategy {
		case patch.StrategyRecreate:
			w = append(w, "edge_gap:"+s.Name)
		case patch.StrategySelf:
			w = append(w, "self_update:"+s.Name)
		}
	}
	return w
}

// ---- starting runs ----

// StartOptions are the explicit decisions an administrator can add to a start.
type StartOptions struct {
	// AcceptUnhealthy names the infrastructure services (container names: clickhouse, redpanda, metadata-db) the administrator accepts as not healthy for this run.
	// It only has an effect for a service whose "Update infrastructure" run is failed or unfinished; for every other unhealthy service the refusal stays.
	AcceptUnhealthy []string
	// UnfinishedInfra names services the caller knows have a failed or unfinished "Update infrastructure" run (a cluster keeps that record in the control
	// plane's database, which the update service of a node cannot read). It is added to what this server's own records say.
	UnfinishedInfra []string
}

// Start begins applying a staged patch. It returns as soon as the run is persisted; the run continues in the background.
func (e *Engine) Start(ctx context.Context, patchID, operator string) (*Run, error) {
	return e.StartWith(ctx, patchID, operator, StartOptions{})
}

// StartWith is Start with the administrator's explicit decisions. An unhealthy infrastructure service that has a failed or unfinished "Update infrastructure" run
// stops the start with *InfraConfirmError until the administrator accepts it by name (the patch is often the fix); an unhealthy service without such a run is still
// refused by the preflight, as before.
func (e *Engine) StartWith(ctx context.Context, patchID, operator string, opts StartOptions) (*Run, error) {
	rec, err := e.Patch(ctx, patchID)
	if err != nil {
		return nil, fmt.Errorf("patch %q: %w", patchID, ErrNotFound)
	}
	if !rec.Compatible {
		return nil, fmt.Errorf("%w: %s", patch.ErrIncompatible, rec.CompatError)
	}
	lock, err := e.Store.LockRun()
	if err != nil {
		return nil, err
	}
	// Re-verify from disk right away: the staged copy must still be exactly what was signed.
	ver, verr := patch.VerifyDir(e.Store.PatchDir(patchID), e.trust())
	if verr != nil {
		lock.Unlock()
		return nil, verr
	}
	man := ver.Manifest
	accepted, cerr := e.infraConfirm(ctx, opts)
	if cerr != nil {
		lock.Unlock()
		return nil, cerr
	}
	installed := e.InstalledVersion()
	svcs := servicesFromManifest(&man)
	run := &Run{
		AcceptedInfra: accepted,
		ID:            newRunID(), Kind: KindPatch, PatchID: patchID, Operator: operator,
		FromVersion: installed, ToVersion: man.Version, State: RunRunning, StartedAt: nowUTC(),
		Services: svcs, Steps: planSteps(KindPatch, svcs, man.Schema.Target > 0), RollbackSafe: man.RollbackSafe,
	}
	rr := &runtimeRun{run: run, man: &man, rec: rec, lock: lock, pins: map[string]gwstate.Upstream{}}
	if err := e.Store.SaveRun(run); err != nil {
		lock.Unlock()
		return nil, err
	}
	e.logEvent(rr, "info", "", "run.started", map[string]string{"patch": patchID, "from": installed, "to": man.Version, "operator": operator},
		fmt.Sprintf("Update %s → %s started by %s", installed, man.Version, operator))
	snapshot := copyRun(run) // the live run belongs to the engine goroutine from here on
	e.launch(rr)
	return snapshot, nil
}

// Rollback starts a run that returns to the previous release recorded by the last successful patch.
func (e *Engine) Rollback(ctx context.Context, operator string) (*Run, error) {
	// The release record is read under the run lock: a patch that finishes while this call is being made would
	// otherwise be rolled back with the previous release's record.
	lock, err := e.Store.LockRun()
	if err != nil {
		return nil, err
	}
	rel, err := e.Store.LoadRelease()
	if err != nil || rel == nil || rel.Previous == nil {
		lock.Unlock()
		return nil, fmt.Errorf("%w: there is no earlier release to return to", patch.ErrIncompatible)
	}
	if !rel.Previous.RollbackSafe {
		lock.Unlock()
		return nil, fmt.Errorf("%w: the last patch declared that it cannot be rolled back automatically", patch.ErrIncompatible)
	}
	// The recorded images are only the right thing to return to while the installation is still what the updater left.
	if cur := ReadEnvValue(e.Cfg.EnvFile, "QUBESIGHT_VERSION"); cur != "" && cur != rel.Version {
		lock.Unlock()
		return nil, fmt.Errorf("%w: the installation was changed outside the updater (release record %s, .env %s); an automatic rollback could overwrite that change", patch.ErrIncompatible, rel.Version, cur)
	}
	// The previous images must still be on the host; a cleanup may have removed them (nothing is started before this check).
	if miss := e.missingRollbackImages(ctx, rel.Previous.Services); len(miss) > 0 {
		lock.Unlock()
		return nil, &RollbackImagesError{Version: rel.Previous.Version, Missing: miss}
	}
	var svcs []PlanService
	for i := len(rel.Previous.Services) - 1; i >= 0; i-- {
		p := rel.Previous.Services[i]
		// swap: the old images become the target, the current ones the thing a failed rollback returns to
		svcs = append(svcs, PlanService{Name: p.Name, Strategy: p.Strategy, Target: p.Previous, Previous: p.Target})
	}
	run := &Run{
		ID: newRunID(), Kind: KindRollback, PatchID: rel.PatchID, Operator: operator,
		FromVersion: rel.Version, ToVersion: rel.Previous.Version, State: RunRunning, StartedAt: nowUTC(),
		Services: svcs, Steps: planSteps(KindRollback, svcs, false), RollbackSafe: false,
	}
	rr := &runtimeRun{run: run, lock: lock, pins: map[string]gwstate.Upstream{}}
	if err := e.Store.SaveRun(run); err != nil {
		lock.Unlock()
		return nil, err
	}
	e.logEvent(rr, "info", "", "run.started", map[string]string{"patch": rel.PatchID, "from": rel.Version, "to": rel.Previous.Version, "operator": operator},
		fmt.Sprintf("Rollback %s → %s started by %s", rel.Version, rel.Previous.Version, operator))
	snapshot := copyRun(run)
	e.launch(rr)
	return snapshot, nil
}

// maxResumes is how often an interrupted run is resumed before it is rolled back instead.
const maxResumes = 3

// Recover resumes a run that was interrupted by an updater restart (including the planned self-update hand-over).
// A run that cannot be continued safely is rolled back from its journal rather than abandoned half way: the rollback
// needs only the image ids the journal recorded, never the package.
func (e *Engine) Recover() {
	e.adoptOwnImagesOfAppliedPatches()
	runs, err := e.Store.ListRuns()
	if err != nil {
		return
	}
	for _, r := range runs {
		if r.Terminal() {
			continue
		}
		lock, err := e.Store.LockRun()
		if err != nil {
			return
		}
		rr := &runtimeRun{run: r, lock: lock, pins: map[string]gwstate.Upstream{}}
		rr.seq = e.Store.LastSeq(r.ID)
		if r.Kind == KindPatch {
			rr.rec, _ = e.Store.LoadPatchRecord(r.PatchID)
		}
		if r.Kind == KindPatch && r.State == RunRunning {
			ver, verr := patch.VerifyDir(e.Store.PatchDir(r.PatchID), e.trust())
			switch {
			case verr == nil:
				rr.man = &ver.Manifest
			case r.Committed:
				// The package was verified before the commit and its images are in place; what is left (health check,
				// self-update, cleanup) is driven by the journal and does not read the package.
				e.logEvent(rr, "warn", "", "run.package_unverified", map[string]string{"error": truncate(verr.Error(), 120)},
					"The staged package can no longer be verified; the committed update is completed from its journal")
			default:
				e.rollbackInterrupted(rr, "the staged patch can no longer be verified: "+verr.Error())
				return
			}
		}
		r.Resumes++
		if r.Resumes > maxResumes {
			if r.State == RunRunning {
				e.rollbackInterrupted(rr, "the update was interrupted repeatedly")
			} else {
				rr.with(e.Store, func(r *Run) { r.Error = "the rollback was interrupted repeatedly; manual intervention is needed" })
				e.finish(rr, RunFailed, "")
			}
			return
		}
		_ = e.Store.SaveRun(r)
		e.logEvent(rr, "warn", "", "run.resumed", map[string]string{"n": fmt.Sprint(r.Resumes)}, "The updater restarted; resuming the run from its journal")
		e.launch(rr)
		return
	}
}

// rollbackInterrupted turns an interrupted run that cannot go forward into a rollback and starts it.
func (e *Engine) rollbackInterrupted(rr *runtimeRun, reason string) {
	msg := redact(reason)
	rr.with(e.Store, func(r *Run) {
		r.State, r.Error, r.Resumes = RunRollingBack, msg, 1
	})
	e.logEvent(rr, "warn", "", "run.recover_rollback", map[string]string{"reason": truncate(msg, 160)}, "The interrupted update cannot continue and is rolled back: "+msg)
	e.launch(rr)
}

// Abort asks the current run to stop; it takes effect between steps and rolls everything back. It is refused after commit.
func (e *Engine) Abort(runID string) error {
	e.mu.Lock()
	rr := e.cur
	e.mu.Unlock()
	if rr == nil {
		return ErrNotFound
	}
	rr.mu.Lock()
	defer rr.mu.Unlock()
	if rr.run.ID != runID || rr.run.Terminal() {
		return ErrNotFound
	}
	if rr.run.Committed {
		return errors.New("the run is already committed; use rollback instead")
	}
	rr.run.AbortRequest = true
	_ = e.Store.SaveRun(rr.run)
	return nil
}

func (e *Engine) launch(rr *runtimeRun) {
	e.mu.Lock()
	e.cur = rr
	e.mu.Unlock()
	go func() {
		defer func() {
			if rec := recover(); rec != nil {
				rr.with(e.Store, func(r *Run) {
					r.State, r.Error = RunFailed, fmt.Sprintf("internal error: %v", rec)
					r.FinishedAt = nowUTC()
				})
			}
			rr.lock.Unlock()
		}()
		e.execute(e.rootCtx, rr)
	}()
}

// Current returns a copy of the active (or most recently active) run in memory.
func (e *Engine) Current() *Run {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.cur == nil {
		return nil
	}
	e.cur.mu.Lock()
	defer e.cur.mu.Unlock()
	return copyRun(e.cur.run)
}

// ---- execution ----

func (e *Engine) execute(ctx context.Context, rr *runtimeRun) {
	run := rr.run
	if run.State == RunRollingBack {
		e.rollback(ctx, rr)
		return
	}
	for i := range run.Steps {
		step := &run.Steps[i]
		if step.Status == StepDone || step.Status == StepSkipped {
			continue
		}
		if ctx.Err() != nil {
			// updater shutting down: leave the run resumable
			return
		}
		if rr.aborted() {
			e.failRun(ctx, rr, step, errAborted)
			return
		}
		e.markStep(rr, step, StepRunning, "")
		err := e.runStep(ctx, rr, step)
		switch {
		case err == nil:
			e.markStep(rr, step, StepDone, "")
		case errors.Is(err, errSkip):
			e.markStep(rr, step, StepSkipped, "already on the target image")
		case errors.Is(err, errHandoff):
			return // the new updater continues from the journal
		case errors.As(err, new(errGatewayKeptOld)):
			e.markStep(rr, step, StepSkipped, err.Error())
			e.warn(rr, step.ID, "self.gateway_kept_old", map[string]string{"step": step.ID}, "The release is in place; "+err.Error())
		case ctx.Err() != nil && errors.Is(err, context.Canceled):
			return
		default:
			e.failRun(ctx, rr, step, err)
			return
		}
	}
	e.finish(rr, RunSucceeded, "")
}

func (e *Engine) failRun(ctx context.Context, rr *runtimeRun, step *Step, cause error) {
	msg := redact(cause.Error())
	e.markStep(rr, step, StepFailed, msg)
	aborted := errors.Is(cause, errAborted)
	rr.with(e.Store, func(r *Run) {
		r.Error, r.ErrorStep = msg, step.ID
		r.State = RunRollingBack
		r.Aborted = aborted
	})
	e.logEvent(rr, "error", step.ID, "step.failed", map[string]string{"step": step.ID, "error": msg}, "Step "+step.ID+" failed: "+msg)
	e.rollback(ctx, rr)
}

func (e *Engine) finish(rr *runtimeRun, state, errMsg string) {
	rr.mu.Lock()
	run := copyRun(rr.run)
	rr.mu.Unlock()
	finishedAt := nowUTC()
	if errMsg == "" {
		errMsg = run.Error
	}
	h := HistoryEntry{
		RunID: run.ID, Kind: run.Kind, PatchID: run.PatchID, FromVersion: run.FromVersion, ToVersion: run.ToVersion, Operator: run.Operator,
		State: state, Error: errMsg, StartedAt: run.StartedAt, FinishedAt: finishedAt, Services: run.Services,
		RollbackSafe: run.RollbackSafe, SchemaBefore: run.SchemaBefore, SchemaAfter: run.SchemaAfter,
	}
	if rr.rec != nil && rr.rec.Verification != nil {
		h.PackageSHA256, h.SignerKeyID = rr.rec.Verification.PackageSHA256, rr.rec.Verification.SignerKeyID
	}
	_ = e.Store.AppendHistory(h)
	key, lvl := "run.succeeded", "info"
	msg := "Update completed"
	if state != RunSucceeded {
		key, lvl, msg = "run."+state, "error", "Update did not complete: "+state
	}
	e.logEvent(rr, lvl, "", key, map[string]string{"from": run.FromVersion, "to": run.ToVersion}, msg)
	// Everything a watcher might read afterwards (history, journal, the run lock) is settled before the terminal
	// state becomes visible; the state itself is therefore the last thing written.
	rr.lock.Unlock()
	rr.with(e.Store, func(r *Run) {
		r.State = state
		if errMsg != "" {
			r.Error = errMsg
		}
		r.FinishedAt = finishedAt
		if state == RunSucceeded {
			r.Pct = 100
		}
	})
	e.invalidateState()
	// The new (or restored) control plane rewrites the Vector configuration shortly; check right away and then every minute that Vector
	// actually loaded it (a reload can be refused while the disk buffer is locked).
	e.VectorWatch.Kick()
	e.BrokerReport.Kick()
}

func (e *Engine) markStep(rr *runtimeRun, step *Step, status, msg string) {
	rr.mu.Lock()
	step.Status = status
	if msg != "" {
		step.Message = msg
	}
	now := nowUTC()
	switch status {
	case StepRunning:
		step.StartedAt = now
	case StepDone, StepFailed, StepSkipped, StepRolledBack:
		step.FinishedAt = now
	}
	done := 0
	for _, s := range rr.run.Steps {
		if s.Status == StepDone || s.Status == StepSkipped {
			done++
		}
	}
	if len(rr.run.Steps) > 0 && rr.run.State == RunRunning {
		rr.run.Pct = done * 100 / len(rr.run.Steps)
	}
	_ = e.Store.SaveRun(rr.run)
	rr.mu.Unlock()
	e.invalidateState()
}

func (e *Engine) logEvent(rr *runtimeRun, level, step, key string, args map[string]string, msg string) {
	rr.mu.Lock()
	rr.seq++
	ev := Event{Seq: rr.seq, Time: nowUTC(), Step: step, Level: level, Key: "patch.ev." + key, Args: args, Message: redact(msg)}
	id := rr.run.ID
	rr.mu.Unlock()
	_ = e.Store.AppendEvent(id, ev)
}

// wait polls cond until it reports done, the timeout passes, the run is aborted or ctx ends.
func (e *Engine) wait(ctx context.Context, rr *runtimeRun, timeout time.Duration, what string, cond func() (bool, string, error)) error {
	deadline := time.Now().Add(timeout)
	last := ""
	for {
		done, detail, err := cond()
		if err != nil {
			return err
		}
		if done {
			return nil
		}
		if detail != "" {
			last = detail
		}
		if rr.aborted() {
			return errAborted
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out after %s waiting for %s (%s)", timeout.Round(time.Second), what, last)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(e.Cfg.Timeouts.Poll):
		}
	}
}

func (e *Engine) invalidateState() {
	e.stateMu.Lock()
	e.stateCache = nil
	e.stateMu.Unlock()
}

// runStep dispatches one checklist entry.
func (e *Engine) runStep(ctx context.Context, rr *runtimeRun, step *Step) error {
	switch step.ID {
	case "preflight":
		return e.stepPreflight(ctx, rr)
	case "verify":
		return e.stepVerify(ctx, rr)
	case "backup":
		return e.stepBackup(ctx, rr)
	case "load_images":
		return e.stepLoadImages(ctx, rr)
	case "migrate":
		return e.stepMigrate(ctx, rr)
	case "commit":
		return e.stepCommit(ctx, rr)
	case "post_verify":
		return e.stepPostVerify(ctx, rr)
	case "cleanup":
		return e.stepCleanup(ctx, rr)
	}
	ps := planService(rr.run, step.Service)
	if ps == nil {
		return fmt.Errorf("unknown step %q", step.ID)
	}
	if ps.Previous.ID != "" && ps.Target.Same(ps.Previous.ID) && !strings.HasSuffix(step.ID, ".self") {
		return errSkip
	}
	action := step.ID[strings.LastIndex(step.ID, ".")+1:]
	switch action {
	case "start":
		return e.svcStart(ctx, rr, ps)
	case "healthy":
		return e.svcHealthy(ctx, rr, ps)
	case "canary":
		return e.svcCanary(ctx, rr, ps)
	case "switch":
		return e.svcSwitch(ctx, rr, ps)
	case "drain":
		return e.svcDrain(ctx, rr, ps)
	case "retire":
		return e.svcRetire(ctx, rr, ps)
	case "recreate":
		return e.svcRecreate(ctx, rr, ps)
	case "self":
		return e.svcSelf(ctx, rr, ps)
	}
	return fmt.Errorf("unknown step %q", step.ID)
}

func planService(run *Run, name string) *PlanService {
	for i := range run.Services {
		if run.Services[i].Name == name {
			return &run.Services[i]
		}
	}
	return nil
}

// ---- state for the UI ----

// PublicStatus is the coarse, unauthenticated status the gateway relays.
func (e *Engine) PublicStatus() PublicStatus {
	ps := PublicStatus{State: "idle", UpdatedAt: nowUTC()}
	cur := e.Current()
	if cur == nil {
		if runs, err := e.Store.ListRuns(); err == nil && len(runs) > 0 {
			cur = runs[0]
		}
	}
	if cur != nil && !cur.Terminal() {
		ps.State, ps.Pct = "running", cur.Pct
		if cur.State == RunRollingBack {
			ps.State = "rolling_back"
		}
	}
	return ps
}

// State assembles the dashboard view. It is cached briefly because polling clients call it every couple of seconds.
func (e *Engine) State(ctx context.Context) *State {
	e.stateMu.Lock()
	if e.stateCache != nil && time.Since(e.stateAt) < 1500*time.Millisecond {
		cp := *e.stateCache
		e.stateMu.Unlock()
		cp.CurrentRun = e.currentSummary()
		cp.BrokerReport = e.BrokerReport.View()
		return &cp
	}
	e.stateMu.Unlock()

	st := &State{InstalledVersion: e.InstalledVersion(), MaxUploadBytes: e.Cfg.Limits.MaxPackageBytes, DockerOK: true}
	if rel, _ := e.Store.LoadRelease(); rel != nil {
		st.Since = rel.Since
		if rel.Previous != nil && rel.Previous.RollbackSafe {
			st.CanRollback, st.RollbackTo = true, rel.Previous.Version
			if miss := e.missingRollbackImages(ctx, rel.Previous.Services); len(miss) > 0 {
				st.CanRollback, st.RollbackBlocked, st.RollbackMissing = false, "images_missing", miss
			}
		}
	}
	for _, k := range e.trust().Keys() {
		st.TrustedKeys = append(st.TrustedKeys, KeyView{ID: k.ID, Name: k.Name})
	}
	if e.GW != nil {
		v := e.GW.View()
		st.Gateway = &v
	}
	if _, err := e.Docker.Ping(ctx); err != nil {
		st.DockerOK, st.DockerError = false, redact(err.Error())
	} else {
		for _, name := range driftServices() {
			reps, err := e.Docker.Replicas(ctx, name)
			if err != nil || len(reps) == 0 {
				continue
			}
			st.Services = append(st.Services, viewOf(name, reps))
		}
		if cur := e.currentSummary(); cur == nil {
			st.ImageDrift = e.imageDrift(ctx)
		}
	}
	if e.Cfg.StackDir != "" {
		st.InstallDir, st.InstallMissing = e.Cfg.StackDir, MissingInstallPaths(e.Cfg.StackDir)
	}
	if runs, _ := e.Store.ListRuns(); len(runs) > 0 {
		s := runs[0].Summary()
		st.LastRun = &s
	}
	e.stateMu.Lock()
	e.stateCache, e.stateAt = st, time.Now()
	e.stateMu.Unlock()
	cp := *st
	cp.CurrentRun = e.currentSummary()
	cp.BrokerReport = e.BrokerReport.View()
	return &cp
}

func (e *Engine) currentSummary() *Summary {
	if cur := e.Current(); cur != nil && !cur.Terminal() {
		s := cur.Summary()
		return &s
	}
	// A run started from the command line (another process) is visible through the shared state directory.
	if e.Current() == nil {
		if runs, err := e.Store.ListRuns(); err == nil && len(runs) > 0 && !runs[0].Terminal() {
			s := runs[0].Summary()
			return &s
		}
	}
	return nil
}

func viewOf(name string, reps []Replica) ServiceView {
	v := ServiceView{Name: name}
	imgs := map[string]bool{}
	running := 0
	for _, r := range reps {
		if r.Running() {
			imgs[r.ImageID] = true
			running++
		}
	}
	// With two images running the newer container (by creation time) is "new" and the other "old".
	var newest time.Time
	for _, r := range reps {
		if r.Created.After(newest) {
			newest = r.Created
		}
	}
	for _, r := range reps {
		role := "current"
		if len(imgs) > 1 && r.Running() {
			role = "old"
			if r.Created.Equal(newest) {
				role = "new"
			}
		}
		short := r.ID
		if len(short) > 12 {
			short = short[:12]
		}
		img := r.ImageID
		if len(img) > 19 {
			img = img[:19]
		}
		v.Replicas = append(v.Replicas, ReplicaView{Name: r.Name, ShortID: short, Image: r.Image, ImageID: img, State: r.State, Health: r.Health, Created: r.Created.UTC().Format(time.RFC3339), Role: role})
	}
	return v
}

// GetRun returns a run by id (the in-memory copy while it is active).
func (e *Engine) GetRun(id string) (*Run, error) {
	if cur := e.Current(); cur != nil && cur.ID == id {
		return cur, nil
	}
	r, err := e.Store.LoadRun(id)
	if err != nil {
		return nil, ErrNotFound
	}
	return r, nil
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/infraupg"
)

// "Update infrastructure" of a single server, as a suite (2.0.141, docs/plans/INFRA_UPGRADE_MECHANISM.md): every infrastructure service of this installation
// (ClickHouse, Vector, Redpanda, the assistant start script) is probed read-only, listed with its running version and the target, and moved in the safe order of
// infraupg.Order, one confirmation per irreversible step, stopping at the first failure. The suite is a loop over drivers; the decisions (plans, gates, drain
// rules, the order) are pure functions in infraupg, internal/vectorup and internal/rpupgrade, shared with the cluster executor. A re-run after a failure probes
// again: a finished service is no longer behind and is not run twice; Redpanda resumes from its own saved step list.

// infraDriver is one service on this server.
type infraDriver interface {
	id() infraupg.ServiceID
	// probe is read-only: what runs, what the target is, whether the service is behind, what refuses the step. data is handed to run.
	probe(ctx context.Context, req InfraRequest) (infraupg.State, any)
	// run moves the service. sub is the checklist of this service (steps are appended as they are reported). A *svcFail error says how it ended; any
	// other error is a failure after which nothing was rolled back.
	run(ctx context.Context, sub *InfraRun, data any, req InfraRequest) (infraOutcome, error)
	// steps is the checklist shown before the service runs (empty: steps appear as they are reported).
	steps() []InfraStep
}

type infraOutcome struct{ Outage time.Duration }

// svcFail is how a driver reports the end of a failed run.
type svcFail struct {
	RolledBack bool
	TR, EN     string
	Err        error
}

func (f *svcFail) Error() string { return f.EN + ": " + fmt.Sprint(f.Err) }
func (f *svcFail) Unwrap() error { return f.Err }

func (e *Engine) infraDrivers() []infraDriver {
	if e.drivers != nil {
		return e.drivers
	}
	return []infraDriver{&postgresDriver{e}, &chDriver{e}, &vectorDriver{e}, &redpandaDriver{e}, &minioDriver{e}, &helpersDriver{e}, &assistantDriver{e}, &gatewayDriver{e}}
}

func (e *Engine) driverFor(id infraupg.ServiceID) infraDriver {
	for _, d := range e.infraDrivers() {
		if d.id() == id {
			return d
		}
	}
	return nil
}

// suiteCache keeps the last overview: the screen polls, and the standing notice of every page reads it. A probe costs a few container commands.
type suiteCache struct {
	mu sync.Mutex
	ov *infraupg.Overview
	at time.Time
}

const infraCacheTTL = 2 * time.Minute

func (e *Engine) infraInvalidate() {
	e.suite.mu.Lock()
	e.suite.ov = nil
	e.suite.mu.Unlock()
}

// probeAll runs every driver's probe and builds the overview.
func (e *Engine) probeAll(ctx context.Context, req InfraRequest) (infraupg.Overview, map[infraupg.ServiceID]any) {
	var states []infraupg.State
	data := map[infraupg.ServiceID]any{}
	for _, d := range e.infraDrivers() {
		st, dat := d.probe(ctx, req)
		st.ID = d.id()
		if st.Target == "" {
			st.Target = infraupg.TargetLabel(st.ID)
		}
		states = append(states, st)
		data[st.ID] = dat
	}
	// the services that exist only as catalogue entries (a manual or pending placeholder) are not probed on a single server
	return infraupg.BuildOverview("single", states), data
}

// InfraSuiteState is what GET /v1/infra answers.
type InfraSuiteState struct {
	Mode      string             `json:"mode"`
	Available bool               `json:"available"` // at least one service can be moved from the screen
	CheckedAt string             `json:"checked_at,omitempty"`
	Overview  *infraupg.Overview `json:"overview,omitempty"`
	Run       *InfraRun          `json:"run,omitempty"`
}

// InfraState is the overview (cached for a short time, never probed while a run is active) and the last run. It never changes anything.
func (e *Engine) InfraState(ctx context.Context) InfraSuiteState {
	st := InfraSuiteState{Mode: "single", Run: e.loadInfraRun()}
	e.suite.mu.Lock()
	ov, at := e.suite.ov, e.suite.at
	e.suite.mu.Unlock()
	running := st.Run != nil && st.Run.State == "running"
	if ov == nil || (!running && time.Since(at) > infraCacheTTL) {
		if running && ov == nil {
			return st
		}
		fresh, _ := e.probeAll(ctx, InfraRequest{})
		ov, at = &fresh, time.Now()
		e.suite.mu.Lock()
		e.suite.ov, e.suite.at = ov, at
		e.suite.mu.Unlock()
	}
	st.Overview, st.CheckedAt = ov, at.UTC().Format(time.RFC3339)
	st.Available = len(ov.Order) > 0
	return st
}

// InfraPreviewView is the read-only preview of a selection.
type InfraPreviewView struct {
	infraupg.Overview
	Selected []infraupg.ServiceID `json:"selected"`
	Missing  []string             `json:"missing_confirm"` // confirmations the selection needs and the request did not carry
	OK       bool                 `json:"ok"`
	Backup   InfraText            `json:"backup"`
	Run      *InfraRun            `json:"run,omitempty"`
}

func atoServices(in []string) []infraupg.ServiceID {
	var out []infraupg.ServiceID
	for _, s := range in {
		out = append(out, infraupg.ServiceID(strings.TrimSpace(s)))
	}
	return out
}

// selection resolves the requested services against the overview: the order, and what stops the start.
func selection(ov infraupg.Overview, req InfraRequest) (order []infraupg.ServiceID, blocks []InfraBlock) {
	want := atoServices(req.Services)
	if len(want) == 0 {
		want = ov.Order
	}
	rows := map[infraupg.ServiceID]infraupg.Row{}
	for _, r := range ov.Rows {
		rows[r.ID] = r
	}
	var ok []infraupg.ServiceID
	for _, id := range want {
		r, found := rows[id]
		switch {
		case !found:
			blocks = append(blocks, InfraBlock{Code: "unknown_service", Detail: string(id), Reason: "Bilinmeyen servis: " + string(id), ReasonEN: "Unknown service: " + string(id)})
		case !r.Behind && !r.Unfinished:
			blocks = append(blocks, InfraBlock{Code: "not_behind", Detail: string(id), Reason: r.TitleTR + ": zaten güncel", ReasonEN: r.TitleEN + ": already current"})
		case r.Auto != infraupg.AutoYes:
			blocks = append(blocks, InfraBlock{Code: "not_automated", Detail: string(id), Reason: r.TitleTR + ": " + r.ManualTR, ReasonEN: r.TitleEN + ": " + r.ManualEN})
		case !r.Runnable:
			for _, b := range r.Blocks {
				blocks = append(blocks, InfraBlock{Code: b.Code, Detail: b.Detail, Reason: b.TR, ReasonEN: b.EN})
			}
			if len(r.Blocks) == 0 {
				blocks = append(blocks, InfraBlock{Code: "blocked", Detail: string(id), Reason: r.TitleTR + ": başlatılamıyor", ReasonEN: r.TitleEN + ": cannot start"})
			}
		default:
			ok = append(ok, id)
		}
	}
	return infraupg.Order(ok), blocks
}

// unfinishedOnly: the service is on the target and only its last check and cleanup are left.
func unfinishedOnly(ov infraupg.Overview, id infraupg.ServiceID) bool {
	for _, r := range ov.Rows {
		if r.ID == id {
			return r.Unfinished && !r.Behind
		}
	}
	return false
}

func missingConfirm(ov infraupg.Overview, order []infraupg.ServiceID, req InfraRequest) []string {
	rows := map[infraupg.ServiceID][]string{}
	for _, r := range ov.Rows {
		rows[r.ID] = r.Confirm
	}
	given := map[string]bool{}
	for _, c := range req.Confirm {
		given[c] = true
	}
	var miss []string
	for _, id := range order {
		for _, k := range rows[id] {
			if !given[k] {
				miss = append(miss, k)
			}
		}
	}
	return miss
}

func suiteHash(ov infraupg.Overview, order []infraupg.ServiceID) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s|%v", ov.Hash, order)
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// InfraPreview probes everything and reports the selection: the order, what each step costs, the confirmations still missing, the refusals.
func (e *Engine) InfraPreview(ctx context.Context, req InfraRequest) (InfraPreviewView, error) {
	ov, _ := e.probeAll(ctx, req)
	e.suite.mu.Lock()
	e.suite.ov, e.suite.at = &ov, time.Now()
	e.suite.mu.Unlock()
	order, blocks := selection(ov, req)
	v := InfraPreviewView{Overview: ov, Selected: order, Missing: missingConfirm(ov, order, req), Run: e.loadInfraRun()}
	v.Hash = suiteHash(ov, order)
	if jb := e.minioJournalBlock(); jb != nil { // an unfinished MinIO swap refuses every infrastructure run
		blocks = append(blocks, *jb)
	}
	v.OK = len(blocks) == 0 && len(order) > 0 && len(v.Missing) == 0
	v.Backup = InfraText{
		TR: "Güncellemeden önce yedek alın (Ayarlar > Yedekleme: \"Şimdi yedekle\") ve ClickHouse veri hacminin ve Redpanda veri dizininin ikinci bir kopyasını güvenli bir yerde tutun; geri alınamayan adımlar yeni sürüm veriyi açtıktan sonra geri dönüş bırakmaz.",
		EN: "Take a backup before the update (Settings > Backup: \"Back up now\") and keep a second copy of the ClickHouse data volume and the Redpanda data directory somewhere safe; the irreversible steps leave no way back once the new version has opened the data."}
	// refusals are part of the view so the screen can list them; the confirmations are the checkboxes, not errors
	for _, b := range blocks {
		v.Rows = withBlock(v.Rows, b)
	}
	return v, nil
}

// withBlock attaches a selection-level refusal to the row it names (or the first row) so the screen shows it next to the service.
func withBlock(rows []infraupg.Row, b InfraBlock) []infraupg.Row {
	for i := range rows {
		if string(rows[i].ID) == b.Detail {
			rows[i].Blocks = append(rows[i].Blocks, infraupg.BlockView{Code: b.Code, Detail: b.Detail, TR: b.Reason, EN: b.ReasonEN})
			return rows
		}
	}
	return rows
}

// InfraStart starts the confirmed selection in the background.
func (e *Engine) InfraStart(ctx context.Context, req InfraRequest) (*InfraRun, error) {
	if e.rpAutoActive() {
		return nil, ErrInfraAutoContinue // the update service is continuing an interrupted Redpanda job: one continuation at a time
	}
	lock, err := e.Store.LockRun()
	if err != nil {
		return nil, err // ErrBusy
	}
	ov, data := e.probeAll(ctx, req)
	order, blocks := selection(ov, req)
	if jb := e.minioJournalBlock(); jb != nil {
		blocks = append(blocks, *jb)
	}
	if len(blocks) == 0 && len(order) == 0 {
		blocks = append(blocks, InfraBlock{Code: "nothing_to_do", Reason: "Güncellenecek bir şey yok", ReasonEN: "There is nothing to update"})
	}
	for _, id := range order {
		if id != infraupg.SvcClickHouse || unfinishedOnly(ov, id) {
			continue // an unfinished ClickHouse only runs its gate: it writes no settings file
		}
		for _, n := range []string{"users.xml", "memory.xml"} {
			if err := infraupg.CheckClickHouseConfig(n, req.ConfigFiles[n]); err != nil {
				lock.Unlock()
				return nil, fmt.Errorf("%w: %v", ErrInfraNoConfig, err)
			}
		}
	}
	if req.PlanHash == "" || suiteHash(ov, order) != req.PlanHash {
		lock.Unlock()
		return nil, ErrInfraChanged
	}
	if miss := missingConfirm(ov, order, req); len(miss) > 0 {
		for _, k := range miss {
			t := infraupg.ConfirmText(k)
			blocks = append(blocks, InfraBlock{Code: "confirm", Detail: k, Reason: t.TR, ReasonEN: t.EN})
		}
	}
	if len(blocks) > 0 {
		lock.Unlock()
		return nil, &InfraRefusal{Blocks: blocks}
	}
	return e.startRun(lock, order, data, req, nil), nil
}

// startRun records the run, starts it in the background and returns the record of the answer. The caller holds lock; the run gives it back with its terminal record.
// onEnd (optional) runs after the run has finished and released the lock.
func (e *Engine) startRun(lock *RunLock, order []infraupg.ServiceID, data map[infraupg.ServiceID]any, req InfraRequest, onEnd func()) *InfraRun {
	run := &InfraRun{ID: "i-" + time.Now().UTC().Format("20060102150405"), Service: "suite", Operator: req.Operator, State: "running",
		StartedAt: time.Now().UTC().Format(time.RFC3339)}
	for _, id := range order {
		run.Services = append(run.Services, InfraSvcRun{ID: string(id), State: "pending", Steps: e.driverFor(id).steps()})
	}
	e.saveInfraRun(run)
	// the copy for the answer is taken before the goroutine starts: it changes the run (a deep copy: the step lists are written meanwhile)
	e.infra.mu.Lock()
	cp := cloneInfraRun(run)
	e.infra.mu.Unlock()
	var once sync.Once
	release := func() { once.Do(lock.Unlock) }
	go func() {
		defer func() {
			if onEnd != nil {
				onEnd()
			}
		}()
		defer release()
		defer e.infraInvalidate()
		e.runSuite(e.rootCtx, run, order, data, req, release)
	}()
	return &cp
}

// runSuite runs the services in order. release gives the run lock back together with the terminal record (saveInfraRunRelease): whoever sees the run finished can start the next one, and a next run's record can never be overwritten by this one.
func (e *Engine) runSuite(ctx context.Context, run *InfraRun, order []infraupg.ServiceID, data map[infraupg.ServiceID]any, req InfraRequest, release func()) {
	var outage time.Duration
	finishSvc := func(i int, state string, tr, en string) {
		e.infra.mu.Lock()
		sv := &run.Services[i]
		sv.State, sv.Error, sv.ErrorEN, sv.FinishedAt = state, tr, en, time.Now().UTC().Format(time.RFC3339)
		for j := range sv.Steps {
			if sv.Steps[j].State == "running" {
				// a step still "running" when its service ends is the one that was running when it failed; in a service that succeeded it is a step whose last
				// event was progress text (hold, apply, gate), so it is done (2.0.141 AWS: a succeeded ClickHouse step listed hold/apply/gate as failed)
				if state == "succeeded" {
					sv.Steps[j].State = "done"
				} else {
					sv.Steps[j].State = "failed"
				}
			}
		}
		e.infra.mu.Unlock()
		e.infraInvalidate() // the next read probes again: what the service reports now is what the screen must show
		e.saveInfraRun(run)
		e.logAudit("infra_update", string(order[i])+"/"+state, run.Operator, run.ID)
	}
	for i, id := range order {
		d := e.driverFor(id)
		e.infra.mu.Lock()
		run.Services[i].State, run.Services[i].StartedAt = "running", time.Now().UTC().Format(time.RFC3339)
		sub := &InfraRun{ID: run.ID, Service: string(id), Operator: run.Operator, State: "running", Steps: append([]InfraStep(nil), run.Services[i].Steps...), parent: run, idx: i}
		e.infra.mu.Unlock()
		e.saveInfraRun(run)
		oc, err := d.run(ctx, sub, data[id], req)
		e.infra.mu.Lock()
		run.Services[i].OutageSec = int(oc.Outage.Seconds())
		e.infra.mu.Unlock()
		outage += oc.Outage
		if err == nil {
			finishSvc(i, "succeeded", "", "")
			continue
		}
		var f *svcFail
		state, tr, en := "failed", err.Error(), err.Error()
		if errors.As(err, &f) {
			tr, en = f.TR, f.EN
			if f.RolledBack {
				state = "rolled_back"
			}
		}
		finishSvc(i, state, tr, en)
		for j := i + 1; j < len(order); j++ {
			e.infra.mu.Lock()
			run.Services[j].State = "skipped"
			e.infra.mu.Unlock()
		}
		e.infra.mu.Lock() // loadInfraRun copies the record under this lock while it is the current one
		run.State = state
		run.Error, run.ErrorEN = tr, en
		run.FinishedAt = time.Now().UTC().Format(time.RFC3339)
		run.OutageSec = int(outage.Seconds())
		e.infra.mu.Unlock()
		e.saveInfraRunRelease(run, release)
		e.logAudit("infra_update", state, run.Operator, run.ID)
		return
	}
	e.infra.mu.Lock()
	run.State = "succeeded"
	run.FinishedAt = time.Now().UTC().Format(time.RFC3339)
	run.OutageSec = int(outage.Seconds())
	e.infra.mu.Unlock()
	e.saveInfraRunRelease(run, release)
	e.logAudit("infra_update", run.State, run.Operator, run.ID)
}

// saveInfraRunRelease writes the (terminal) record and gives the run lock back in one critical section of the record: a reader gets the finished record only
// after the lock is free, and a run started right afterwards writes its own record after this one.
func (e *Engine) saveInfraRunRelease(r *InfraRun, release func()) {
	e.infra.mu.Lock()
	defer e.infra.mu.Unlock()
	e.infra.cur = r
	cp := cloneInfraRun(r)
	_ = writeJSON(e.infraFile(), &cp, 0o600)
	release()
}

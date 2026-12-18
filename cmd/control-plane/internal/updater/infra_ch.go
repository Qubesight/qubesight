// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/qubesight/control-plane/internal/infraupg"
)

// chDriver is the ClickHouse server of this installation as a service of the suite: the plan, the hooks and the engine are the ones of infra.go.
type chDriver struct{ e *Engine }

func (d *chDriver) id() infraupg.ServiceID { return infraupg.SvcClickHouse }

func (d *chDriver) steps() []InfraStep { return append([]InfraStep(nil), infraSteps...) }

// infraNodeName is the name of the one node of a single server in the plans.
const infraNodeName = "this server"

type chData struct {
	view InfraView
	ic   *infraCtx
}

func (d *chDriver) probe(ctx context.Context, req InfraRequest) (infraupg.State, any) {
	e := d.e
	st := infraupg.State{ID: infraupg.SvcClickHouse, Present: true, Target: infraupg.ClickHouseTargetLabel}
	view, ic, err := e.infraGather(ctx, req)
	if err != nil {
		st.Blocks = []infraupg.BlockView{{Code: "lock", TR: "Sürüm kilidi okunamadı", EN: err.Error()}}
		return st, nil
	}
	for _, b := range view.Blocks {
		if b.Code == "external" {
			st.Present = false // runs outside this installation: not ours to update
			return st, nil
		}
	}
	st.Image = view.Image
	if view.Image == "channel" {
		st.ImageRef = infraupg.ClickHouseTargetRef
	}
	st.Known = ic != nil && ic.facts.Server
	if ic != nil {
		st.Running = ic.facts.Version.String()
		if ic.facts.Version == (infraupg.Version{}) {
			st.Running = ""
		} else if ic.facts.Version == infraupg.ClickHouseTargetVersion() && !ic.facts.ImageCurrent {
			st.Running += " (vendor image)" // the same version on the vendor image: behind by the image only
		}
		st.Behind = len(ic.plan.Plan.Order) > 0
		if st.Behind && !ic.plan.RollbackAck {
			st.NotNeeded = []string{"no_rollback"}
		}
		if !st.Behind && st.Known && e.hasUnfinished(infraupg.SvcClickHouse) {
			// The new version runs but the run that moved it stopped at the health gate: only the gate and the cleanup are left (2.0.141 AWS test, defect 1).
			st.Unfinished = true
			ic.plan.Plan.Verify = []string{infraNodeName}
			if def, ok := infraupg.DefOf(infraupg.SvcClickHouse); ok {
				st.NotNeeded = def.Cost.Confirm["single"] // nothing irreversible happens: the gate and the cleanup only
			}
		}
	}
	if st.Behind || !st.Known {
		for _, b := range view.Blocks {
			if b.Code == infraupg.CHBlockNeedConfirm {
				continue // the confirmations are the checkboxes, not refusals
			}
			st.Blocks = append(st.Blocks, infraupg.BlockView{Code: b.Code, Detail: b.Detail, TR: b.Reason, EN: b.ReasonEN})
		}
	}
	if st.Behind {
		for _, n := range view.Notes {
			st.Notes = append(st.Notes, infraupg.Text{TR: n.TR, EN: n.EN})
		}
	}
	return st, chData{view: view, ic: ic}
}

func (d *chDriver) run(ctx context.Context, sub *InfraRun, data any, req InfraRequest) (infraOutcome, error) {
	e := d.e
	cd, _ := data.(chData)
	if cd.ic == nil {
		return infraOutcome{}, errors.New("ClickHouse could not be probed")
	}
	e.infraStep(sub, "check", "done", "")
	h := &infraHooks{e: e, ic: cd.ic, run: sub, req: req}
	res, err := infraupg.Run(ctx, cd.ic.plan.Plan, h, func(ev infraupg.Event) { e.infraEvent(sub, ev) }, time.Now)
	oc := infraOutcome{Outage: res.Outage}
	switch {
	case err == nil:
		_ = e.setUnfinished(infraupg.SvcClickHouse, nil)
		e.infraStepText(sub, "finish", "done", infraupg.Text{TR: "Tamamlandı; ClickHouse " + cd.ic.plan.To.String() + " sürümünde, " + infraupg.ClickHouseTargetRef + " imajıyla çalışıyor", EN: "Done; ClickHouse runs " + cd.ic.plan.To.String() + " on the image " + infraupg.ClickHouseTargetRef})
		return oc, nil
	case errors.Is(err, infraupg.ErrRolledBack) && len(cd.ic.plan.Refresh) > 0:
		_ = e.setUnfinished(infraupg.SvcClickHouse, nil)
		return oc, &svcFail{RolledBack: true, Err: err,
			TR: fmt.Sprintf("ClickHouse imaj değişikliği başarısız oldu; eski imaj geri kondu. ClickHouse sürümü hiç değişmedi, hiçbir veri etkilenmedi. (%v)", err),
			EN: fmt.Sprintf("The ClickHouse image change failed; the old image was put back. The ClickHouse version never changed and no data was affected. (%v)", err)}
	case errors.Is(err, infraupg.ErrRolledBack):
		_ = e.setUnfinished(infraupg.SvcClickHouse, nil)
		return oc, &svcFail{RolledBack: true, Err: err,
			TR: fmt.Sprintf("ClickHouse güncellemesi, yeni sürüm veriyi açmadan başarısız oldu; eski sürüm geri kondu. Hiçbir veri etkilenmedi. (%v)", err),
			EN: fmt.Sprintf("The ClickHouse update failed before the new version opened the data; the old version was put back. No data was affected. (%v)", err)}
	default:
		if errors.Is(err, infraupg.ErrPointOfNoReturn) {
			// the new version runs; the record makes the next probe call the step unfinished (it is on the target, so nothing else would)
			_ = e.setUnfinished(infraupg.SvcClickHouse, &infraMark{RunID: sub.ID, TR: err.Error(), EN: err.Error()})
		}
		return oc, &svcFail{Err: err,
			TR: fmt.Sprintf("Yeni ClickHouse veri dizinini açmış olabilir; eski sürüme dönüş desteklenmez, iş durduruldu. ClickHouse günlüğüne bakın (docker compose logs clickhouse), sorunu giderip işi yeniden başlatın. (%v)", err),
			EN: fmt.Sprintf("The new ClickHouse may have opened the data directory; going back to the old version is not supported and the job stopped. Read the ClickHouse log (docker compose logs clickhouse), fix the cause and start the job again. (%v)", err)}
	}
}

// infraEvent maps the engine's events to the checklist of the ClickHouse run.
func (e *Engine) infraEvent(run *InfraRun, ev infraupg.Event) {
	key := ev.Step
	switch ev.Step {
	case "prepare", "quiesce":
		key = "hold"
	case "rollback":
		key = "apply"
	case "commit":
		key = "gate"
	}
	state := "running"
	if ev.Level == "error" {
		state = "failed"
	}
	e.infraStepText(run, key, state, ev.Text)
}

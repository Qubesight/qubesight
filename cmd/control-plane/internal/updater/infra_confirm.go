// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"context"
	"slices"
	"strings"

	"github.com/qubesight/control-plane/internal/infraupg"
)

// 2.0.141 AWS test, defect 6: a Redpanda left broken by a failed "Update infrastructure" run blocked the very patch that fixes it ("redpanda is not healthy; fix it before
// updating"). The refusal stays for the ordinary case. When the unhealthy service has a failed or unfinished infrastructure run, the start asks the administrator to
// confirm by name, with the risk written out, and the run records that the preflight may continue for that service.

// InfraConfirmError stops a start until the administrator accepts the named services.
type InfraConfirmError struct {
	Services []string // container names, as the preflight names them
}

func (e *InfraConfirmError) Error() string {
	return strings.Join(e.Services, ", ") + " is not healthy and its infrastructure update run is failed or unfinished: confirmation is required"
}

// infraConfirmKey is the wire form of the confirmation ("infra_unhealthy:redpanda").
func infraConfirmKey(service string) string { return "infra_unhealthy:" + service }

// infraServiceID maps the container name the preflight uses to the suite's service id.
func infraServiceID(container string) infraupg.ServiceID {
	if container == "metadata-db" {
		return infraupg.SvcPostgres
	}
	return infraupg.ServiceID(container)
}

// infraRunUnfinished says whether the last "Update infrastructure" run of the service on this server was left failed or unfinished: its own record of an open step
// (the ClickHouse record, the Redpanda saved state), or the last run record naming it failed or interrupted. Services the caller names are added by the caller.
func (e *Engine) infraRunUnfinished(container string) bool {
	id := infraServiceID(container)
	if e.hasUnfinished(id) {
		return true
	}
	if container == "redpanda" {
		if saved, ok, _ := (rpStore{e.rpStatePath()}).Load(); ok && !saved.RolledBack {
			return true
		}
	}
	if r := e.loadInfraRun(); r != nil {
		for _, sv := range r.Services {
			if sv.ID == string(id) && (sv.State == "failed" || sv.State == "interrupted") {
				return true
			}
		}
		if r.Service == string(id) && (r.State == "failed" || r.State == "interrupted") {
			return true
		}
	}
	return false
}

// infraConfirm is the start-time check. It returns the services accepted for this run, or *InfraConfirmError naming those that still need the administrator's word.
func (e *Engine) infraConfirm(ctx context.Context, o StartOptions) (accepted []string, err error) {
	var need []string
	for _, s := range infraServices {
		reps, rerr := e.infraReplicas(ctx, s)
		if rerr != nil {
			continue // the preflight reports what it cannot read
		}
		ready := false
		for _, r := range reps {
			ready = ready || r.Ready()
		}
		if ready {
			continue
		}
		if !slices.Contains(o.UnfinishedInfra, s) && !e.infraRunUnfinished(s) {
			continue // not a failed update run: the ordinary refusal of the preflight stays
		}
		if slices.Contains(o.AcceptUnhealthy, s) {
			accepted = append(accepted, s)
			continue
		}
		need = append(need, s)
	}
	if len(need) > 0 {
		return nil, &InfraConfirmError{Services: need}
	}
	return accepted, nil
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"context"
	"errors"

	"github.com/qubesight/control-plane/internal/infraupg"
)

// gatewayDriver is the single-server view of the front door in "Update infrastructure". It only probes: the gateway is a product image that the signed patch carries
// (patch.ServicePolicy, strategy "self"), so this screen shows an old one (the standing notice and the Assurance item list it) and does not move it
// (docs/plans/GATEWAY_PATCH_DELIVERY.md). The catalogue marks the row as manual; run is never reached.
type gatewayDriver struct{ e *Engine }

func (d *gatewayDriver) id() infraupg.ServiceID { return infraupg.SvcGateway }

func (d *gatewayDriver) probe(ctx context.Context, req InfraRequest) (infraupg.State, any) {
	reps, err := d.e.Docker.Replicas(ctx, "gateway")
	if err != nil || len(reps) == 0 {
		return infraupg.State{ID: infraupg.SvcGateway}, nil // not present (or not readable): the row is left out, "unknown" is not "behind"
	}
	rep := reps[0]
	for _, r := range reps {
		if r.Running() {
			rep = r
			break
		}
	}
	return infraupg.GatewayState(rep.Image), nil
}

func (d *gatewayDriver) run(ctx context.Context, sub *InfraRun, data any, req InfraRequest) (infraOutcome, error) {
	return infraOutcome{}, errors.New("the gateway is renewed by the signed patch, not by Update infrastructure")
}

func (d *gatewayDriver) steps() []InfraStep { return nil }

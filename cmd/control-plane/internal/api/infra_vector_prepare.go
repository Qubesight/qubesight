// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"strings"
	"time"
)

// vectorPreparer renders and installs the Vector configuration of this release (implemented by *PolicyManager).
type vectorPreparer interface {
	// PrepareVectorConfig installs the current rendering in this server's own configuration directory (no grace period).
	PrepareVectorConfig(ctx context.Context) (changed bool, err error)
	// RenderVectorConfig returns the current rendering without writing it (a cluster node's directory is written over SSH).
	RenderVectorConfig(ctx context.Context) ([]byte, error)
}

// Why this exists (2.0.141, D10, found on the AWS single-server proof): a signed patch moves the control plane at once, but pipeline/vector/vector.yaml is a file
// the control plane renders, and its background loop deliberately waits vectorTemplateGrace (4 minutes after its start) before it writes a new TEMPLATE, so that the
// previous release's control plane, still running during the side-by-side switch, cannot write its own rendering back. "Update infrastructure" within those minutes
// found the previous release's rendering on disk and the new Vector (0.64) rejected it in `vector validate` with a raw VRL error; the step refused safely, but for no
// reason of the administrator's. The fix is a prepare that runs BEFORE the update service looks at the file: on every single-server route of the screen
// (list, preview, start) the control plane installs the current rendering when no patch run is active (an ended run means the previous copy is retired, which is
// what the grace period waits for). The cluster executor does the same per node in its own Prepare (infra_vector_cluster_ee.go).

// patchRunActive says whether the update service has a patch run in progress. Unknown (the service does not answer) is reported as active=false with ok=false.
func (p *patchAdmin) patchRunActive(ctx context.Context) (active, ok bool) {
	status, data, err := p.do(ctx, http.MethodGet, "/v1/state", nil, -1, nil)
	if err != nil || status != http.StatusOK {
		return false, false
	}
	var st struct {
		CurrentRun *struct {
			State string `json:"state"`
		} `json:"current_run"`
	}
	if json.Unmarshal(data, &st) != nil {
		return false, false
	}
	return st.CurrentRun != nil && (st.CurrentRun.State == "" || st.CurrentRun.State == "running" || st.CurrentRun.State == "rolling_back"), true
}

// prepareVectorConfig installs the current Vector configuration before the update service reads it. nil: nothing to do, or done. A non-nil error means the
// configuration cannot be rendered (the caller refuses in the administrator's language; nothing was changed by this call).
func (p *patchAdmin) prepareVectorConfig(ctx context.Context) error {
	if p == nil || p.a == nil || p.a.vectorPrep == nil {
		return nil
	}
	if active, ok := p.patchRunActive(ctx); !ok || active {
		return nil // a patch is in progress (the previous copy may still run) or the service is not reachable: the normal loop and the update service decide
	}
	pctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	changed, err := p.a.vectorPrep.PrepareVectorConfig(pctx)
	if err != nil {
		return err
	}
	if changed {
		log.Printf("[infra-update] the Vector configuration was replaced with this release's rendering before the Update infrastructure step looked at it")
	}
	return nil
}

// vectorPrepareRefusal is the message of a refused request whose Vector configuration could not be rendered.
func vectorPrepareRefusal(err error) Loc {
	detail := "?"
	if err != nil {
		detail = strings.TrimSpace(err.Error())
		if len(detail) > 300 {
			detail = detail[:300]
		}
	}
	return L("Vector yapılandırması bu sürümün biçiminde çizilemedi ("+detail+"); hiçbir şey değiştirilmedi. Veritabanına (PostgreSQL) ulaşıldığından emin olup yeniden deneyin.",
		"The Vector configuration could not be rendered in this release's form ("+detail+"); nothing was changed. Make sure the database (PostgreSQL) is reachable and try again.")
}

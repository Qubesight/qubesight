// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"strings"
	"testing"
)

func TestParseExternalInfra(t *testing.T) {
	got, err := ParseExternalInfra(" clickhouse=qubesight_clickhouse , redpanda=qubesight_redpanda,metadata-db=qubesight_metadata_db ")
	if err != nil || len(got) != 3 || got["clickhouse"] != "qubesight_clickhouse" || got["redpanda"] != "qubesight_redpanda" || got["metadata-db"] != "qubesight_metadata_db" {
		t.Fatalf("parse: %v %v", got, err)
	}
	if got, err := ParseExternalInfra(""); err != nil || len(got) != 0 {
		t.Fatalf("empty setting means compose-managed infrastructure: %v %v", got, err)
	}
	for _, bad := range []string{"clickhouse", "clickhouse=", "=name", "ui=qubesight_ui", "clickhouse=Bad Name", "clickhouse=../x", "redpanda=a"} {
		if _, err := ParseExternalInfra(bad); err == nil {
			t.Errorf("%q must be rejected", bad)
		}
	}
}

// moveInfraOutsideCompose turns the harness's compose-labelled infrastructure into containers that carry no compose service label
// (what a separately installed ClickHouse, Redpanda and PostgreSQL look like) and returns their fixed names.
func moveInfraOutsideCompose(h *harness) map[string]string {
	external := map[string]string{}
	for _, c := range h.d.cs {
		for _, s := range infraServices {
			if c.service == s {
				c.service = "" // no longer found through compose labels
				c.name = "qsext_" + strings.ReplaceAll(s, "-", "_")
				external[s] = c.name
			}
		}
	}
	return external
}

func TestExternalInfra_ObservedByContainerName_FullPatchSucceeds(t *testing.T) {
	h := newHarness(t)
	h.eng.Cfg.ExternalInfra = moveInfraOutsideCompose(h)
	run := h.waitRun(h.start(h.stage(h.buildPatch(patchOpts{}))).ID)
	if run.State != RunSucceeded {
		t.Fatalf("a patch must run when the infrastructure lives outside the compose project: state=%s step=%s err=%s", run.State, run.ErrorStep, run.Error)
	}
	// the worker's consumer-group canary runs rpk inside the external broker container
	for _, ev := range h.events(run.ID) {
		if ev.Key == "canary.group_unchecked" {
			t.Fatalf("the consumer group must be inspectable through the external broker: %s", ev.Message)
		}
	}
}

func TestExternalInfra_WithoutTheSetting_ComposeLabelsDoNotFindIt(t *testing.T) {
	h := newHarness(t)
	moveInfraOutsideCompose(h) // nothing configured
	run := h.waitRun(h.start(h.stage(h.buildPatch(patchOpts{}))).ID)
	if run.State != RunRolledBack || run.ErrorStep != "preflight" || !strings.Contains(run.Error, "not healthy") {
		t.Fatalf("infrastructure the updater cannot see must stop the run before anything changes: state=%s step=%s err=%s", run.State, run.ErrorStep, run.Error)
	}
	if len(h.d.callLog()) != 0 {
		t.Fatalf("a refused preflight must not change anything: %v", h.d.callLog())
	}
}

func TestExternalInfra_UnhealthyOrMissingContainerBlocksThePatch(t *testing.T) {
	h := newHarness(t)
	h.eng.Cfg.ExternalInfra = moveInfraOutsideCompose(h)
	h.d.infraDown["qsext_clickhouse"] = true
	run := h.waitRun(h.start(h.stage(h.buildPatch(patchOpts{}))).ID)
	if run.State != RunRolledBack || run.ErrorStep != "preflight" || !strings.Contains(run.Error, "clickhouse is not healthy") {
		t.Fatalf("unhealthy external ClickHouse: state=%s step=%s err=%s", run.State, run.ErrorStep, run.Error)
	}

	h2 := newHarness(t)
	ext := moveInfraOutsideCompose(h2)
	ext["redpanda"] = "qsext_does_not_exist"
	h2.eng.Cfg.ExternalInfra = ext
	run = h2.waitRun(h2.start(h2.stage(h2.buildPatch(patchOpts{}))).ID)
	if run.State != RunRolledBack || run.ErrorStep != "preflight" || !strings.Contains(run.Error, "redpanda is not healthy") {
		t.Fatalf("a container that is not there is not healthy: state=%s step=%s err=%s", run.State, run.ErrorStep, run.Error)
	}
}

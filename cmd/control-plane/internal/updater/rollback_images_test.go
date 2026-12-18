// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"errors"
	"net/http"
	"strings"
	"testing"
)

// 2.0.140 nodefix item 7: the lab offered "roll back to 2.0.138" after a cleanup had removed the old images; the rollback would have
// failed half way. The state must not offer it, and the API must refuse it before anything is touched.
func TestRollbackNotOfferedWhenPreviousImagesAreGone(t *testing.T) {
	h := newHarness(t)
	rec := h.stage(h.buildPatch(patchOpts{}))
	if r := h.waitRun(h.start(rec).ID); r.State != RunSucceeded {
		t.Fatalf("setup run: %s %s", r.State, r.Error)
	}
	if st := h.eng.State(h.ctx); !st.CanRollback || st.RollbackBlocked != "" {
		t.Fatalf("images present: rollback must be offered: %+v", st)
	}
	h.eng.stateMu.Lock()
	h.eng.stateCache = nil
	h.eng.stateMu.Unlock()
	// a cleanup removes the old worker image from the host
	oldID := h.old["worker"]
	h.d.mu.Lock()
	delete(h.d.known, oldID)
	for ref, id := range h.d.images {
		if id == oldID {
			delete(h.d.images, ref)
		}
	}
	h.d.mu.Unlock()

	st := h.eng.State(h.ctx)
	if st.CanRollback || st.RollbackBlocked != "images_missing" || len(st.RollbackMissing) != 1 || st.RollbackMissing[0] != "worker" {
		t.Fatalf("state must say why the rollback is not offered: can=%v blocked=%q missing=%v", st.CanRollback, st.RollbackBlocked, st.RollbackMissing)
	}
	before := len(h.d.calls)
	_, err := h.eng.Rollback(h.ctx, "alice")
	var me *RollbackImagesError
	if !errors.As(err, &me) || !errors.Is(err, ErrRollbackImagesMissing) {
		t.Fatalf("rollback must be refused with RollbackImagesError, got %v", err)
	}
	if status, code, _ := classifyError(err); status != http.StatusConflict || code != "rollback_images_missing" {
		t.Fatalf("API answer: %d %s", status, code)
	}
	// the service writes English only (the control plane translates it); no Turkish may sit in the English text (lab round 4, F4)
	if msg := err.Error(); !strings.Contains(msg, "is not possible") || strings.ContainsAny(msg, "çğıöşüÇĞİÖŞÜ") || strings.Contains(msg, " / ") {
		t.Fatalf("the service message must be English only: %q", msg)
	}
	if len(h.d.calls) != before {
		t.Fatalf("nothing may be started: %v", h.d.calls[before:])
	}
	if h.envValue("QUBESIGHT_VERSION") == oldVersion {
		t.Fatal("the installation must not have changed")
	}
}

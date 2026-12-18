// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRetiredIngestModeCannotDisableSources(t *testing.T) {
	// No repository: the retired route must neither read nor write global state.
	gm := &GuardiumManager{}
	for _, method := range []string{"GET", "POST"} {
		r := httptest.NewRequest(method, "/api/v1/guardium/ingest/mode", strings.NewReader(`{"mode":"archive"}`))
		w := httptest.NewRecorder()
		gm.IngestModeHandler(w, r)
		if w.Code != 410 || !strings.Contains(w.Body.String(), "system_mode_removed") {
			t.Fatalf("%s: %d %s", method, w.Code, w.Body.String())
		}
	}
}

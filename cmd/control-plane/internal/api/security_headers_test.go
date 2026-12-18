// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/qubesight/control-plane/internal/db"
)

func TestEveryAPIResponseCarriesNosniff(t *testing.T) {
	h := CorrelationAndTimingMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/csv")
		_, _ = w.Write([]byte("=1+1"))
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, nosniff olmalı", got)
	}
}

func TestSetDisplayZoneRefusesAnythingThatIsNotAZoneName(t *testing.T) {
	before := db.DisplayZone()
	defer db.SetDisplayZone(before)
	for _, bad := range []string{"Europe/Istanbul'); DROP TABLE x; --", "a b", "x\ny", "1abc", "", "UTC'"} {
		db.SetDisplayZone(bad)
		if got := db.DisplayZone(); got != before {
			t.Fatalf("%q saat dilimi olarak kabul edildi: %q", bad, got)
		}
	}
	for _, ok := range []string{"Europe/Istanbul", "America/Argentina/Buenos_Aires", "Etc/GMT+3", "UTC"} {
		db.SetDisplayZone(ok)
		if got := db.DisplayZone(); got != ok {
			t.Fatalf("meşru saat dilimi reddedildi: %q (şimdi %q)", ok, got)
		}
	}
}

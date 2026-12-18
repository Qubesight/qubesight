// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/vectorcheck"
)

// Reload verification relies on the qs_cfg digest on the metrics endpoint; the Docker API (remote-docker) is not needed (2.0.105 lab: on the docker node reprocessing at rule save did not start because of the
// "lookup remote-docker" error).
func TestVectorReloadedFromMetricsComparesTheLoadedDigest(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "vector.yaml")
	cfg := vectorcheck.Stamp([]byte("# qs-config-hash: " + vectorcheck.Placeholder + "\nsources: {}\n"))
	if err := os.WriteFile(cfgPath, cfg, 0o644); err != nil {
		t.Fatal(err)
	}
	want := vectorcheck.ConfigHash(string(cfg))
	if want == "" {
		t.Fatal("damgalı yapılandırmada özet yok")
	}
	loaded := "0000000000000000"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`vector_component_received_events_total{component_id="x",qs_cfg="` + loaded + `"} 1 1795154800000` + "\n"))
	}))
	defer srv.Close()
	t.Setenv("VECTOR_CONFIG_PATH", cfgPath)
	t.Setenv("VECTOR_METRICS_URL", srv.URL)

	ok, err := vectorReloadedFromMetrics(context.Background(), time.Now())
	if err != nil || ok {
		t.Fatalf("eski özet yüklüyken: ok=%v err=%v (beklenen false, nil)", ok, err)
	}
	loaded = want
	ok, err = vectorReloadedFromMetrics(context.Background(), time.Now())
	if err != nil || !ok {
		t.Fatalf("yeni özet yüklüyken: ok=%v err=%v (beklenen true, nil)", ok, err)
	}
	// Configuration without a digest: cannot be verified from the metrics endpoint (the caller falls to the log).
	if err := os.WriteFile(cfgPath, []byte("sources: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := vectorReloadedFromMetrics(context.Background(), time.Now()); err != errNoConfigHash {
		t.Fatalf("özetsiz yapılandırmada errNoConfigHash bekleniyordu, %v", err)
	}
}

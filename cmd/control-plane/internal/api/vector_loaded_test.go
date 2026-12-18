// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/vectorcheck"
)

func TestTemplateOnlyChange(t *testing.T) {
	cases := []struct {
		cur, want string
		only      bool
	}{
		{"enforce-aa p=11 t=old i=on", "enforce-aa p=11 t=new i=on", true},
		{"off p=11 t=old", "off p=11 t=new", true},
		{"off p=11 t=old", "off p=22 t=new", false},               // the policy changed too: not awaited
		{"enforce-aa p=11 t=old", "enforce-bb p=11 t=new", false}, // the allow list changed too
		{"off", "off p=11 t=new", false},                          // the first file of the installation (marker without digest)
		{"off p=11 t=old", "off p=11 t=new i=on", false},          // the external ingest TLS stage changed
	}
	for _, c := range cases {
		if got := templateOnlyChange(c.cur, c.want); got != c.only {
			t.Errorf("templateOnlyChange(%q, %q) = %v, want %v", c.cur, c.want, got, c.only)
		}
	}
}

// 2.0.101 -> 2.0.102 lab installation: in the side-by-side switch the old and new control-plane wrote their templates one after the other, Vector's disk buffer stayed locked on
// reload and the new configuration was rejected. If the metrics endpoint does not answer the alarm condition must arise; if it answers, or the file is new, or
// it is an old template (no qs_metrics_out), it must not.
func TestVectorConfigNotLoaded(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "vector.yaml")
	write := func(content string, age time.Duration) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		mt := time.Now().Add(-age)
		if err := os.Chtimes(path, mt, mt); err != nil {
			t.Fatal(err)
		}
	}
	up := true
	body := "vector_uptime_seconds 10\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !up {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	t.Setenv("VECTOR_METRICS_URL", srv.URL)
	ctx := context.Background()

	newCfg := "sinks:\n  qs_metrics_out:\n    type: prometheus_exporter\n"
	write(newCfg, 10*time.Minute)
	if _, bad := vectorConfigNotLoaded(ctx, path); bad {
		t.Fatal("ölçüm ucu yanıt verirken sorun bildirildi")
	}
	up = false
	p, bad := vectorConfigNotLoaded(ctx, path)
	if !bad || !strings.Contains(p.TR, "yüklemedi") || !strings.Contains(p.EN, "did not load") {
		t.Fatalf("ölçüm ucu yokken sorun bildirilmeli: %v %+v", bad, p)
	}
	write(newCfg, 30*time.Second)
	if _, bad := vectorConfigNotLoaded(ctx, path); bad {
		t.Fatal("yeni yazılmış yapılandırma için beklenmeli (Vector henüz yüklüyor olabilir)")
	}
	write("sinks:\n  redpanda_out:\n    type: kafka\n", 10*time.Minute)
	if _, bad := vectorConfigNotLoaded(ctx, path); bad {
		t.Fatal("ölçüm çıkışı olmayan (eski) yapılandırmada ölçüm ucu beklenmez")
	}
	if _, bad := vectorConfigNotLoaded(ctx, filepath.Join(dir, "yok.yaml")); bad {
		t.Fatal("dosya yokken sorun bildirilmemeli")
	}

	// 2.0.103: stamped configuration; even if the metrics endpoint answers, if the loaded digest differs (the reload was rejected) it is a problem.
	stamped := string(vectorcheck.Stamp([]byte("# qs-config-hash: " + vectorcheck.Placeholder + "\nsinks:\n  qs_metrics_out:\n    type: prometheus_exporter\n")))
	h := vectorcheck.ConfigHash(stamped)
	write(stamped, 10*time.Minute)
	up, body = true, `vector_uptime_seconds{qs_cfg="`+h+`"} 10`+"\n"
	if _, bad := vectorConfigNotLoaded(ctx, path); bad {
		t.Fatal("yüklü özet diskteki özetle aynıyken sorun bildirildi")
	}
	body = `vector_uptime_seconds{qs_cfg="00000000deadbeef"} 10` + "\n"
	p, bad = vectorConfigNotLoaded(ctx, path)
	if !bad || !strings.Contains(p.TR, h) || !strings.Contains(p.EN, "not the one Vector has loaded") {
		t.Fatalf("eski özet yüklüyken sorun bildirilmeli: %v %+v", bad, p)
	}
}

func TestVectorMetricsURLFromEnv(t *testing.T) {
	t.Setenv("VECTOR_METRICS_URL", "")
	t.Setenv("VECTOR_SYSLOG_ADDR", "")
	t.Setenv("VECTOR_ADDR", "")
	if got := vectorMetricsURL(); got != "http://vector:9598/metrics" {
		t.Fatal(got)
	}
	t.Setenv("VECTOR_ADDR", "qubesight_vector:5140")
	if got := vectorMetricsURL(); got != "http://qubesight_vector:9598/metrics" {
		t.Fatal(got)
	}
}

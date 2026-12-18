// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

// Lines taken from Vector 0.38 prometheus_exporter output (label order and timestamps in the real format).
const vectorMetricsSample = `# HELP vector_component_discarded_events_total component_discarded_events_total
# TYPE vector_component_discarded_events_total counter
vector_component_discarded_events_total{component_id="redpanda_out",component_kind="sink",component_type="kafka",host="a1b2",intentional="false"} 7 1763452800000
vector_component_discarded_events_total{component_id="source_route",component_kind="transform",component_type="route",host="a1b2",intentional="true"} 40 1763452800000
vector_component_discarded_events_total{component_id="parse_raw",component_kind="transform",component_type="remap",host="a1b2",intentional="false"} 3 1763452800000
vector_buffer_discarded_events_total{buffer_type="disk",component_id="redpanda_out",component_kind="sink",component_type="kafka",host="a1b2",intentional="false",stage="0"} 2 1763452800000
vector_buffer_discarded_events_total{buffer_type="memory",component_id="qs_metrics_out",component_kind="sink",component_type="prometheus_exporter",host="a,b",intentional="true",stage="0"} 5 1763452800000
# TYPE vector_uptime_seconds gauge
vector_uptime_seconds{host="a1b2"} 1234 1763452800000
`

func TestParseVectorLossCountsOnlyUnintentionalSinkDiscards(t *testing.T) {
	s, err := parseVectorLoss(strings.NewReader(vectorMetricsSample))
	if err != nil {
		t.Fatal(err)
	}
	if s.Uptime != 1234 {
		t.Fatalf("uptime = %v", s.Uptime)
	}
	// redpanda_out: 7 (sink) + 2 (disk buffer) = 9; what transforms drop and what is dropped deliberately are not counted.
	if len(s.Lost) != 1 || s.Lost["redpanda_out"] != 9 {
		t.Fatalf("lost = %v, want only redpanda_out=9", s.Lost)
	}
}

func TestVectorLossDelta(t *testing.T) {
	st := vectorDropState{last: map[string]float64{}}
	// First reading, Vector running for a long time: the baseline is taken (the previous worker counted it).
	if d := st.delta(vectorLossSample{Uptime: 3600, Lost: map[string]float64{"redpanda_out": 9}}); len(d) != 0 {
		t.Fatalf("ilk okuma taban olmalı, sayıldı: %v", d)
	}
	if d := st.delta(vectorLossSample{Uptime: 3630, Lost: map[string]float64{"redpanda_out": 12}}); d["redpanda_out"] != 3 {
		t.Fatalf("artış 3 olmalı: %v", d)
	}
	if d := st.delta(vectorLossSample{Uptime: 3660, Lost: map[string]float64{"redpanda_out": 12}}); len(d) != 0 {
		t.Fatalf("değişmeyen sayaç sayılmamalı: %v", d)
	}
	// Vector restarted (uptime went backwards): the whole of the new value is the increase.
	if d := st.delta(vectorLossSample{Uptime: 20, Lost: map[string]float64{"redpanda_out": 4}}); d["redpanda_out"] != 4 {
		t.Fatalf("yeniden başlamada tüm değer sayılmalı: %v", d)
	}
	// A newly appeared component.
	if d := st.delta(vectorLossSample{Uptime: 50, Lost: map[string]float64{"redpanda_out": 4, "other": 2}}); d["other"] != 2 || d["redpanda_out"] != 0 {
		t.Fatalf("yeni bileşen: %v", d)
	}

	// First reading, Vector just started: the current losses are counted (they may have happened before the worker).
	fresh := vectorDropState{last: map[string]float64{}}
	if d := fresh.delta(vectorLossSample{Uptime: 40, Lost: map[string]float64{"redpanda_out": 5}}); d["redpanda_out"] != 5 {
		t.Fatalf("yeni başlamış Vector'de ilk okuma sayılmalı: %v", d)
	}
}

func TestScrapeVectorLossAddsToDropCounter(t *testing.T) {
	var lost atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`vector_uptime_seconds{host="h"} 30
vector_component_discarded_events_total{component_id="redpanda_out",component_kind="sink",component_type="kafka",host="h",intentional="false"} ` + strconv.FormatInt(lost.Load(), 10) + "\n"))
	}))
	defer srv.Close()
	t.Setenv("VECTOR_METRICS_URL", srv.URL)
	vecDrops = vectorDropState{last: map[string]float64{}}
	_ = takeDrops()
	defer func() { vecDrops = vectorDropState{last: map[string]float64{}}; _ = takeDrops() }()

	scrapeVectorLoss(context.Background()) // 0 loss: no counter
	if m := takeDrops(); len(m) != 0 {
		t.Fatalf("kayıp yokken sayaç: %v", m)
	}
	lost.Store(6)
	scrapeVectorLoss(context.Background())
	var got int64
	for k, n := range takeDrops() {
		if k.Kind != DropKindVectorLoss || k.Rule != "redpanda_out" {
			t.Fatalf("beklenmeyen anahtar %+v", k)
		}
		got += n
	}
	if got != 6 {
		t.Fatalf("vector_loss = %d, want 6", got)
	}
}

func TestVectorMetricsURL(t *testing.T) {
	t.Setenv("VECTOR_METRICS_URL", "")
	t.Setenv("VECTOR_SYSLOG_ADDR", "vector:5140")
	if got := vectorMetricsURL(); got != "http://vector:9598/metrics" {
		t.Fatal(got)
	}
	t.Setenv("VECTOR_SYSLOG_ADDR", "")
	if got := vectorMetricsURL(); got != "http://vector:9598/metrics" {
		t.Fatal(got)
	}
}

// Real Vector 0.38 output (local measurement, 18.11.2026): the old configuration (5 min message_timeout, memory buffer) dropped 2083 of 4000 events
// in a 400 s broker outage; exactly 2083 events were missing in the consumed topic and the counter was also 2083. This file was taken in the middle of that run (at 420 s,
// with the counter at 1916): the format (label order, intentional, timestamp) is real output.
func TestParseVectorLossRealVector038Output(t *testing.T) {
	f, err := os.Open("testdata/vector-0.38-metrics-after-drop.prom")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	s, err := parseVectorLoss(f)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Lost) != 1 || s.Lost["out"] != 1916 {
		t.Fatalf("lost = %v, want out=1916", s.Lost)
	}
	if s.Uptime <= 0 {
		t.Fatalf("uptime okunmadı: %v", s.Uptime)
	}
}

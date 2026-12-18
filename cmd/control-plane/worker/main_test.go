// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWorkerHealthzLiveness(t *testing.T) {
	mux := createWorkerMux(nil, nil, nil, nil, nil, "clickhouse:9000", nil, parseWorkerRole(""))

	// Normal running state
	isDraining.Store(false)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d: %s", rec.Code, rec.Body.String())
	}

	var res map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if res["status"] != "ok" || res["service"] != "qubesight_worker" {
		t.Fatalf("unexpected response: %+v", res)
	}

	// Draining state
	isDraining.Store(true)
	defer isDraining.Store(false)

	recDraining := httptest.NewRecorder()
	mux.ServeHTTP(recDraining, httptest.NewRequest("GET", "/healthz", nil))
	if recDraining.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 Service Unavailable when draining, got %d", recDraining.Code)
	}
}

func TestWorkerReadyzNotReadyWhenUninitialized(t *testing.T) {
	isDraining.Store(false)
	mux := createWorkerMux(nil, nil, nil, nil, nil, "clickhouse:9000", nil, parseWorkerRole(""))

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/readyz", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when dependencies uninitialized, got %d", rec.Code)
	}

	var res map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if res["status"] != "not_ready" {
		t.Fatalf("expected status 'not_ready', got %v", res["status"])
	}
}

func TestWorkerStatusEndpoint(t *testing.T) {
	isDraining.Store(false)
	logBuf := newWorkerLogBuffer(10)
	logBuf.Write([]byte("test log line 1\n"))

	mux := createWorkerMux(nil, nil, nil, nil, logBuf, "clickhouse:9000", nil, parseWorkerRole(""))

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/worker/status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d: %s", rec.Code, rec.Body.String())
	}

	var status map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if status["service"] != "qubesight_worker" {
		t.Fatalf("expected service qubesight_worker, got %v", status["service"])
	}

	// Test worker logs endpoint
	recLogs := httptest.NewRecorder()
	mux.ServeHTTP(recLogs, httptest.NewRequest("GET", "/api/v1/worker/logs?tail=5", nil))
	if recLogs.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d: %s", recLogs.Code, recLogs.Body.String())
	}
	if !strings.Contains(recLogs.Body.String(), "test log line 1") {
		t.Fatalf("expected log line in response, got %s", recLogs.Body.String())
	}
}

func TestWorkerLogBuffer(t *testing.T) {
	buf := newWorkerLogBuffer(3)
	buf.Write([]byte("line 1\nline 2\n"))

	lines := buf.GetLines(10)
	if len(lines) != 2 || lines[0] != "line 1" || lines[1] != "line 2" {
		t.Fatalf("unexpected lines: %+v", lines)
	}

	// Test circular buffer eviction
	buf.Write([]byte("line 3\nline 4\n"))
	lines2 := buf.GetLines(10)
	if len(lines2) != 3 {
		t.Fatalf("expected max 3 lines, got %d", len(lines2))
	}
	if lines2[0] != "line 2" || lines2[1] != "line 3" || lines2[2] != "line 4" {
		t.Fatalf("unexpected evicted lines: %+v", lines2)
	}

	// Test subscription
	ch := buf.Subscribe()
	defer buf.Unsubscribe(ch)

	buf.Write([]byte("streamed line\n"))
	select {
	case msg := <-ch:
		if msg != "streamed line" {
			t.Fatalf("expected 'streamed line', got %s", msg)
		}
	default:
		t.Fatalf("expected message on subscription channel")
	}
}

func TestParseWorkerRole(t *testing.T) {
	cases := map[string]workerRole{
		"":           {name: "all", processing: true, snmp: true},
		"all":        {name: "all", processing: true, snmp: true},
		"processing": {name: "processing", processing: true},
		" SNMP ":     {name: "snmp", snmp: true},
		"nonsense":   {name: "all", processing: true, snmp: true},
	}
	for in, want := range cases {
		if got := parseWorkerRole(in); got != want {
			t.Errorf("parseWorkerRole(%q) = %+v, want %+v", in, got, want)
		}
	}
}

// The processing replicas must be replaceable one at a time without a UDP port: their readiness must not depend on the
// SNMP listener, and the dedicated trap process must report not ready when it cannot hold the port.
func TestWorkerReadyzIsRoleAware(t *testing.T) {
	isDraining.Store(false)
	readyz := func(role string) map[string]interface{} {
		mux := createWorkerMux(nil, nil, nil, nil, nil, "clickhouse:9000", nil, parseWorkerRole(role))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", "/readyz", nil))
		var res map[string]interface{}
		if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
			t.Fatalf("role %q: invalid json: %v", role, err)
		}
		return res
	}
	proc := readyz("processing")["checks"].(map[string]interface{})
	if _, has := proc["snmp"]; has {
		t.Fatalf("a processing replica must not report on the SNMP listener: %v", proc)
	}
	if _, has := proc["ingestion"]; !has {
		t.Fatalf("a processing replica reports on ingestion: %v", proc)
	}
	trap := readyz("snmp")["checks"].(map[string]interface{})
	if _, has := trap["ingestion"]; has {
		t.Fatalf("the trap process has no ingestion: %v", trap)
	}
	if trap["snmp"] != "listener not running" {
		t.Fatalf("a trap process without a listener must say so: %v", trap)
	}
}

func TestWorkerHealthzReportsVersionAndRole(t *testing.T) {
	isDraining.Store(false)
	old := buildVersion
	buildVersion = "9.8.7"
	defer func() { buildVersion = old }()
	mux := createWorkerMux(nil, nil, nil, nil, nil, "clickhouse:9000", nil, parseWorkerRole("processing"))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/healthz", nil))
	var res map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || res["version"] != "9.8.7" || res["role"] != "processing" || res["status"] != "ok" {
		t.Fatalf("healthz: %v %s", err, rec.Body.String())
	}
}

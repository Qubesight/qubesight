// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/lib/pq"
)

func TestCorrelationAndTimingMiddleware_GeneratesRequestID(t *testing.T) {
	handler := CorrelationAndTimingMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqID := r.Header.Get("X-Request-ID")
		if reqID == "" {
			t.Errorf("expected X-Request-ID on request")
		}
		time.Sleep(5 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("ok"))
	}))

	req := httptest.NewRequest(http.MethodGet, "/test", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}

	respReqID := rec.Header().Get("X-Request-ID")
	if respReqID == "" {
		t.Fatalf("expected X-Request-ID on response")
	}
	if !strings.HasPrefix(respReqID, "req-") {
		t.Errorf("expected req- prefix, got %s", respReqID)
	}

	respTime := rec.Header().Get("X-Response-Time")
	if respTime == "" {
		t.Fatalf("expected X-Response-Time on response")
	}
	if !strings.HasSuffix(respTime, "ms") {
		t.Errorf("expected ms suffix, got %s", respTime)
	}
}

func TestCorrelationAndTimingMiddleware_PreservesExistingRequestID(t *testing.T) {
	customID := "client-trace-12345"
	handler := CorrelationAndTimingMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("pong"))
	}))

	req := httptest.NewRequest(http.MethodGet, "/ping", nil)
	req.Header.Set("X-Request-ID", customID)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Header().Get("X-Request-ID") != customID {
		t.Errorf("expected %s, got %s", customID, rec.Header().Get("X-Request-ID"))
	}
}

// The reason for 5xx responses must be written to the log; if the client dropped the connection that must be stated too (a 5xx caused by changing the page
// is not a server fault and must be distinguishable).
func TestMiddlewareLogsServerErrorBodyAndClientGone(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)
	handler := CorrelationAndTimingMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSONError(w, http.StatusInternalServerError, "veritabanı sorgusu başarısız: boom")
	}))

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/x", nil))
	out := buf.String()
	if !strings.Contains(out, "[API_5XX] GET /api/v1/x status=500") || !strings.Contains(out, "boom") || !strings.Contains(out, "client_gone=false") {
		t.Fatalf("5xx günlüğü: %q", out)
	}

	buf.Reset()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/y", nil).WithContext(ctx))
	// 2.0.130: a request abandoned by the client is not counted as 5xx: [API_CLIENT_CANCEL] status=499, no API_5XX.
	if out := buf.String(); !strings.Contains(out, "[API_CLIENT_CANCEL] GET /api/v1/y status=499") || !strings.Contains(out, "client_gone=true") || strings.Contains(out, "API_5XX") {
		t.Fatalf("iptal edilen istek: %q", out)
	}

	buf.Reset()
	ok := CorrelationAndTimingMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) }))
	ok.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/z", nil))
	if strings.Contains(buf.String(), "API_5XX") {
		t.Fatalf("başarılı istek 5xx olarak günlüğe yazılmamalı: %q", buf.String())
	}
}

// 2.0.117 F1: a handler answering 500 with a raw PostgreSQL connectivity error gets 503 service_unavailable + Retry-After, the node addresses
// stay out of the body (server log only); ordinary errors keep their status and body.
func TestCorrelationMiddleware_DBConnectivityBecomes503(t *testing.T) {
	raw := "pq: could not connect to any of the hosts:\nconnecting to 192.0.2.10:5432: dial tcp 192.0.2.10:5432: connect: connection refused\nconnecting to 192.0.2.11:5432: timeout"
	var logbuf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logbuf)
	defer log.SetOutput(old)

	for name, write := range map[string]func(w http.ResponseWriter){
		"json 500": func(w http.ResponseWriter) {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": raw})
		},
		"http.Error": func(w http.ResponseWriter) { http.Error(w, raw, http.StatusInternalServerError) },
		"loc error": func(w http.ResponseWriter) {
			writeJSONErrorFrom(w, http.StatusInternalServerError, errLf("kaydedilemedi: %w", "saving failed: %w", errors.New(raw)))
		},
	} {
		h := CorrelationAndTimingMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { write(w) }))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/system/ingest-allowlist", nil))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s: status %d, want 503", name, rec.Code)
		}
		if rec.Header().Get("Retry-After") == "" {
			t.Errorf("%s: no Retry-After", name)
		}
		body := rec.Body.String()
		if !strings.Contains(body, `"service_unavailable"`) {
			t.Errorf("%s: body %q", name, body)
		}
		for _, bad := range []string{"192.0.2", "pq:", "dial tcp", "5432"} {
			if strings.Contains(body, bad) {
				t.Errorf("%s: body leaks %q: %s", name, bad, body)
			}
		}
	}
	if !strings.Contains(logbuf.String(), "API_DB_UNAVAILABLE") || !strings.Contains(logbuf.String(), "192.0.2.10") {
		t.Errorf("raw detail must be logged server-side: %s", logbuf.String())
	}
}

func TestCorrelationMiddleware_OrdinaryErrorsUnchanged(t *testing.T) {
	cases := []struct {
		code int
		body string
	}{
		{http.StatusInternalServerError, `{"error":"report render failed: template error"}`},
		{http.StatusInternalServerError, `{"error":"dial tcp 203.0.113.5:25: connect: connection refused"}`}, // user-configured SMTP host, not the database
		{http.StatusBadRequest, `{"error":"invalid input"}`},
		{http.StatusNotFound, `{"error":"not found"}`},
		{http.StatusBadGateway, `upstream failed`},
	}
	for _, c := range cases {
		h := CorrelationAndTimingMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(c.code)
			_, _ = w.Write([]byte(c.body))
		}))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
		if rec.Code != c.code || rec.Body.String() != c.body || rec.Header().Get("Retry-After") != "" {
			t.Errorf("%d %q changed: %d %q retry=%q", c.code, c.body, rec.Code, rec.Body.String(), rec.Header().Get("Retry-After"))
		}
	}
	// a 500 without any body is still delivered
	h := CorrelationAndTimingMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
	if rec.Code != 500 {
		t.Errorf("empty 500 became %d", rec.Code)
	}
}

func TestIsDBConnectivityError(t *testing.T) {
	for _, e := range []error{
		errors.New("pq: could not connect to any of the hosts: x"),
		fmt.Errorf("wrap: %w", driver.ErrBadConn),
		fmt.Errorf("wrap: %w", sql.ErrConnDone),
		&pq.Error{Code: "57P01"}, &pq.Error{Code: "08006"}, &pq.Error{Code: "25006"},
		errors.New("pq: cannot execute INSERT in a read-only transaction"),
	} {
		if !IsDBConnectivityError(e) {
			t.Errorf("%v must be connectivity", e)
		}
	}
	for _, e := range []error{nil, errors.New("pq: duplicate key value"), &pq.Error{Code: "23505"}, errors.New("dial tcp 1.2.3.4:25: connection refused"), sql.ErrNoRows} {
		if IsDBConnectivityError(e) {
			t.Errorf("%v must not be connectivity", e)
		}
	}
}

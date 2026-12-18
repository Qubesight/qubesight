// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func decodeB64(s string) ([]byte, error) { return base64.StdEncoding.DecodeString(s) }

type hookReq struct {
	Path   string
	Body   string
	Header http.Header
}

type hookServer struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []hookReq
	// Status is the HTTP status to return (default 200).
	Status int
}

func newHookServer(t *testing.T) *hookServer {
	t.Helper()
	h := &hookServer{Status: 200}
	h.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		h.mu.Lock()
		h.reqs = append(h.reqs, hookReq{Path: r.URL.Path, Body: string(b), Header: r.Header.Clone()})
		st := h.Status
		h.mu.Unlock()
		w.WriteHeader(st)
	}))
	t.Cleanup(h.Server.Close)
	return h
}

func (h *hookServer) Requests() []hookReq {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]hookReq(nil), h.reqs...)
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package gateway

import (
	"context"
	"io"
	"net/http"
	"time"
)

// readyTimeout bounds the upstream question. It stays below the 2 s the cluster's virtual-IP check allows its HTTP probe.
const readyTimeout = 1700 * time.Millisecond

// handleReady is /_qs/ready, the public, unauthenticated answer to "does the control plane behind this gateway serve right now"
// (virtual-IP health check, docs/plans/VIP_HEALTH_TRACKING.md). It asks the control plane for /readyz?scope=serving (PostgreSQL
// metadata + ClickHouse, cached there) through the normal replica selection, so during a blue/green switch it follows the replica
// that takes traffic. The answer is a status code and one fixed word: 200 "ready" or 503 "not ready"; no version, no detail.
// /_qs/healthz stays the gateway's own liveness ("ok", it never asks the control plane).
func (g *Gateway) handleReady(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if g.controlPlaneServing(r.Context()) {
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, "ready\n")
		}
		return
	}
	w.WriteHeader(http.StatusServiceUnavailable)
	if r.Method == http.MethodGet {
		_, _ = io.WriteString(w, "not ready\n")
	}
}

func (g *Gateway) controlPlaneServing(parent context.Context) bool {
	ctx, cancel := context.WithTimeout(parent, readyTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://control-plane/readyz?scope=serving", nil)
	if err != nil {
		return false
	}
	resp, err := (&failoverTransport{g: g, p: g.cp}).RoundTrip(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	return resp.StatusCode == http.StatusOK
}

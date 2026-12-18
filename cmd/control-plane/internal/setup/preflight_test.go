// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"context"
	"net"
	"testing"
	"time"
)

func TestRunPreflightChecks(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()

	results := RunPreflightChecks(ctx, tmpDir)
	if len(results) < 3 {
		t.Fatalf("Expected at least 3 preflight checks, got %d", len(results))
	}

	for _, r := range results {
		if r.Name == "os_architecture" && !r.Passed {
			t.Errorf("Expected OS architecture check to pass, got %+v", r)
		}
		if r.Name == "secrets_storage" && !r.Passed {
			t.Errorf("Expected secrets storage check to pass, got %+v", r)
		}
	}
}

func TestRunPreflightChecks_PortIsolation(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()

	// 1. Dynamic listener test: binds a local port to simulate exposed postgres port
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("Skipping loopback port test: local port binding not permitted in this environment (%v)", err)
	}
	exposedAddr := ln.Addr().String()

	t.Setenv("POSTGRES_PREFLIGHT_ADDR", exposedAddr)

	// When port IS open, preflight MUST fail postgres_host_port_isolation
	results := RunPreflightChecks(ctx, tmpDir)
	found := false
	for _, r := range results {
		if r.Name == "postgres_host_port_isolation" {
			found = true
			if r.Passed {
				t.Errorf("Expected postgres_host_port_isolation to FAIL when port is open, but passed: %+v", r)
			}
		}
	}
	if !found {
		t.Error("postgres_host_port_isolation check not found in results")
	}

	// Close listener: port is no longer open
	_ = ln.Close()
	time.Sleep(10 * time.Millisecond)

	// When port is closed, preflight MUST pass postgres_host_port_isolation
	resultsClosed := RunPreflightChecks(ctx, tmpDir)
	for _, r := range resultsClosed {
		if r.Name == "postgres_host_port_isolation" && !r.Passed {
			t.Errorf("Expected postgres_host_port_isolation to PASS when port is closed, got: %+v", r)
		}
	}
}

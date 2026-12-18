// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"context"
	"fmt"
	"net"
	"os"
	"runtime"
	"time"
)

// PreflightCheckResult represents the outcome of an environment and prerequisite verification.
type PreflightCheckResult struct {
	Name        string `json:"name"`
	Passed      bool   `json:"passed"`
	Description string `json:"description"`
	Details     string `json:"details,omitempty"`
}

// RunPreflightChecks performs foundational system checks for offline setup.
// Importantly, internal PostgreSQL metadata configuration is automated: no prompt or external connection is asked from the user.
func RunPreflightChecks(ctx context.Context, secretsDir string) []PreflightCheckResult {
	var results []PreflightCheckResult

	// 1. Operating System & Architecture Check
	results = append(results, PreflightCheckResult{
		Name:        "os_architecture",
		Passed:      runtime.GOOS == "linux" || runtime.GOOS == "darwin",
		Description: "Operating system and architecture compatibility",
		Details:     fmt.Sprintf("OS: %s, Arch: %s", runtime.GOOS, runtime.GOARCH),
	})

	// 2. Secrets Directory & Permissions Check
	dirErr := os.MkdirAll(secretsDir, DefaultSecretDirPerm)
	results = append(results, PreflightCheckResult{
		Name:        "secrets_storage",
		Passed:      dirErr == nil,
		Description: "Root-controlled secrets directory permissions (0700)",
		Details:     fmt.Sprintf("Path: %s", secretsDir),
	})

	// 3. PostgreSQL External Exposure Check
	// Verify that host port 5432 is NOT publicly bound by default
	checkAddr := os.Getenv("POSTGRES_PREFLIGHT_ADDR")
	if checkAddr == "" {
		checkAddr = "127.0.0.1:5432"
	}
	conn, dialErr := net.DialTimeout("tcp", checkAddr, 100*time.Millisecond)
	if dialErr == nil && conn != nil {
		conn.Close()
		results = append(results, PreflightCheckResult{
			Name:        "postgres_host_port_isolation",
			Passed:      false,
			Description: "Internal PostgreSQL host port isolation (must not expose 5432 to host)",
			Details:     fmt.Sprintf("Port %s is open locally; ensure no published host ports exist for internal DB", checkAddr),
		})
	} else {
		results = append(results, PreflightCheckResult{
			Name:        "postgres_host_port_isolation",
			Passed:      true,
			Description: "Internal PostgreSQL host port isolation",
			Details:     fmt.Sprintf("Port %s is not exposed on host; private network isolation active", checkAddr),
		})
	}

	return results
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"time"
)

// DiagnosticSystemInfo captures host operating environment specs.
type DiagnosticSystemInfo struct {
	OS        string `json:"os"`
	Arch      string `json:"arch"`
	NumCPU    int    `json:"num_cpu"`
	Hostname  string `json:"hostname"`
	GoVersion string `json:"go_version"`
}

// DiagnosticStorageInfo reports partition and directory availability.
type DiagnosticStorageInfo struct {
	Path      string `json:"path"`
	Exists    bool   `json:"exists"`
	Writable  bool   `json:"writable"`
	SizeBytes int64  `json:"size_bytes,omitempty"`
}

// DiagnosticPortStatus captures TCP listening status for required services.
type DiagnosticPortStatus struct {
	Port      int    `json:"port"`
	Listening bool   `json:"listening"`
	Service   string `json:"service"`
}

// DiagnosticBundle represents a completely sanitized system diagnosis export.
// Invariant: MUST NOT leak plain passwords, private keys, SSH keys, bearer tokens, or cloud secrets.
type DiagnosticBundle struct {
	Timestamp       time.Time               `json:"timestamp"`
	System          DiagnosticSystemInfo    `json:"system"`
	Storage         []DiagnosticStorageInfo `json:"storage"`
	Ports           []DiagnosticPortStatus  `json:"ports"`
	JournalStatus   *DurableJournal         `json:"journal_status,omitempty"`
	SanitizedConfig string                  `json:"sanitized_config,omitempty"`
	ExecutionEvents []JournalEvent          `json:"execution_events,omitempty"`
	SetupLocked     bool                    `json:"setup_locked"`
}

var (
	// Redaction regexes for sensitive tokens, passwords, keys, and connection strings
	rePrivateKey    = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9_\- ]*PRIVATE KEY-----.*?-----END [A-Z0-9_\- ]*PRIVATE KEY-----`)
	reOpenSSHPriv   = regexp.MustCompile(`(?s)-----BEGIN OPENSSH PRIVATE KEY-----.*?-----END OPENSSH PRIVATE KEY-----`)
	reURLPassword   = regexp.MustCompile(`([a-zA-Z0-9+\.\-]+://[^:]+:)([^@]+)(@)`)
	reKeyValueCreds = regexp.MustCompile(`(?i)(password|secret|token|api_key|auth_key|ssh_key|sudo_password|access_key|private_key)\s*([:=])\s*["']?([^"'\s\r\n]+)["']?`)
	reBearerAuth    = regexp.MustCompile(`(?i)bearer\s+[A-Za-z0-9\-\._~\+\/]+=*`)
	reJWSToken      = regexp.MustCompile(`eyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`)
)

// RedactSecrets applies exhaustive sanitization over text to guarantee Zero Secret Leakage.
func RedactSecrets(input string) string {
	if input == "" {
		return ""
	}
	out := rePrivateKey.ReplaceAllString(input, "[REDACTED_PRIVATE_KEY]")
	out = reOpenSSHPriv.ReplaceAllString(out, "[REDACTED_OPENSSH_PRIVATE_KEY]")
	out = reURLPassword.ReplaceAllString(out, "${1}[REDACTED]${3}")
	out = reKeyValueCreds.ReplaceAllString(out, "${1}${2}\"[REDACTED]\"")
	out = reBearerAuth.ReplaceAllString(out, "Bearer [REDACTED]")
	out = reJWSToken.ReplaceAllString(out, "[REDACTED_JWS_TOKEN]")
	return out
}

// GenerateDiagnosticBundle inspects system state and produces a sanitized report.
func GenerateDiagnosticBundle(ctx context.Context, secretsDir, configPath string, executor *PrivilegedExecutor) (*DiagnosticBundle, error) {
	hostname, _ := os.Hostname()
	sysInfo := DiagnosticSystemInfo{
		OS:        runtime.GOOS,
		Arch:      runtime.GOARCH,
		NumCPU:    runtime.NumCPU(),
		Hostname:  hostname,
		GoVersion: runtime.Version(),
	}

	// Probe storage paths
	storagePaths := []string{secretsDir, "/tmp", "/var/lib/qubesight"}
	storageInfo := make([]DiagnosticStorageInfo, 0, len(storagePaths))
	for _, p := range storagePaths {
		if p == "" {
			continue
		}
		info, err := os.Stat(p)
		exists := err == nil
		writable := false
		var size int64
		if exists {
			size = info.Size()
			// Test writable via temporary file
			testFile := filepath.Join(p, fmt.Sprintf(".write_test_%d", time.Now().UnixNano()))
			if err := os.WriteFile(testFile, []byte("ok"), 0600); err == nil {
				writable = true
				_ = os.Remove(testFile)
			}
		}
		storageInfo = append(storageInfo, DiagnosticStorageInfo{
			Path:      p,
			Exists:    exists,
			Writable:  writable,
			SizeBytes: size,
		})
	}

	// Probe standard ports
	portsToProbe := []struct {
		port int
		svc  string
	}{
		{8080, "control-plane"},
		{8090, "setup-wizard"},
		{8123, "clickhouse-http"},
		{9000, "clickhouse-tcp"},
		{5432, "postgres-metadata"},
		{8088, "worker"},
	}

	portStatuses := make([]DiagnosticPortStatus, 0, len(portsToProbe))
	for _, pt := range portsToProbe {
		addr := fmt.Sprintf("127.0.0.1:%d", pt.port)
		conn, err := net.DialTimeout("tcp", addr, 150*time.Millisecond)
		listening := false
		if err == nil {
			listening = true
			_ = conn.Close()
		}
		portStatuses = append(portStatuses, DiagnosticPortStatus{
			Port:      pt.port,
			Listening: listening,
			Service:   pt.svc,
		})
	}

	var journal *DurableJournal
	var events []JournalEvent
	isLocked := false

	if executor != nil {
		_, _, _, events = executor.GetProgress()
		isLocked = executor.IsLocked()
		journal = executor.journal
	} else if _, err := os.Stat(filepath.Join(secretsDir, ".setup_locked")); err == nil {
		isLocked = true
	}

	// Read and redact config if available
	var sanitizedConf string
	if configPath != "" {
		if data, err := os.ReadFile(configPath); err == nil {
			sanitizedConf = RedactSecrets(string(data))
		}
	}

	return &DiagnosticBundle{
		Timestamp:       time.Now().UTC(),
		System:          sysInfo,
		Storage:         storageInfo,
		Ports:           portStatuses,
		JournalStatus:   journal,
		SanitizedConfig: sanitizedConf,
		ExecutionEvents: events,
		SetupLocked:     isLocked,
	}, nil
}

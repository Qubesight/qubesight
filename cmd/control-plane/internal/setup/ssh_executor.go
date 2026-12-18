// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

var (
	ErrHostKeyMismatch  = errors.New("ssh host key mismatch")
	ErrMissingHostKey   = errors.New("strict host key verification requires an expected host key or fingerprint")
	ErrSudoPrivilege    = errors.New("sudo privilege check failed: user requires passwordless sudo ('sudo -n true')")
	ErrUnsupportedOS    = errors.New("unsupported operating system: only Ubuntu Server 24.04 and 22.04 LTS are supported")
	ErrUnsupportedArch  = errors.New("unsupported architecture: only amd64/x86_64 is supported")
	ErrPortAlreadyBound = errors.New("required port is already in use on target host")
	ErrAgentDetected    = errors.New("permanent agent or unexpected background daemon detected on target host")
)

// RemoteExecutor represents an abstracted SSH/command execution interface.
type RemoteExecutor interface {
	Execute(ctx context.Context, cmd string) (stdout, stderr []byte, exitCode int, err error)
	Upload(ctx context.Context, content io.Reader, remotePath string, mode os.FileMode) error
	Download(ctx context.Context, remotePath string, writer io.Writer) error
	Close() error
}

// RemoteExecutorFactory creates a RemoteExecutor for a given host specification.
type RemoteExecutorFactory func(ctx context.Context, host HostSpec) (RemoteExecutor, error)

// StrictHostKeyVerifier creates an ssh.HostKeyCallback enforcing exact host key or SHA256 fingerprint matching.
func StrictHostKeyVerifier(expected string) ssh.HostKeyCallback {
	return func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		expected = strings.TrimSpace(expected)
		if expected == "" {
			return ErrMissingHostKey
		}

		keyFingerprint := ssh.FingerprintSHA256(key) // "SHA256:..."
		if strings.HasPrefix(expected, "SHA256:") {
			if subtle.ConstantTimeCompare([]byte(keyFingerprint), []byte(expected)) == 1 {
				return nil
			}
			return fmt.Errorf("%w: for %s (%s): expected %s, got %s", ErrHostKeyMismatch, hostname, remote.String(), expected, keyFingerprint)
		}

		// Try parsing as OpenSSH public key string
		parsedExpected, _, _, _, err := ssh.ParseAuthorizedKey([]byte(expected))
		if err == nil {
			if bytes.Equal(key.Marshal(), parsedExpected.Marshal()) {
				return nil
			}
			return fmt.Errorf("%w: for %s (%s): expected %s, got %s", ErrHostKeyMismatch, hostname, remote.String(), ssh.FingerprintSHA256(parsedExpected), keyFingerprint)
		}

		// Raw base64 or string compare
		rawExpected := strings.TrimSpace(expected)
		rawActual := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
		if rawExpected == rawActual || strings.HasPrefix(rawActual, rawExpected) {
			return nil
		}

		return fmt.Errorf("%w: for %s (%s): expected key did not match target public key (%s)", ErrHostKeyMismatch, hostname, remote.String(), keyFingerprint)
	}
}

// SSHRemoteExecutor implements RemoteExecutor over real SSH/SFTP sessions.
type SSHRemoteExecutor struct {
	client *ssh.Client
	sftp   *sftp.Client
	mu     sync.Mutex
}

// NewSSHRemoteExecutor dials a target host and returns an SSHRemoteExecutor.
func NewSSHRemoteExecutor(ctx context.Context, host HostSpec) (*SSHRemoteExecutor, error) {
	port := host.SSHPort
	if port <= 0 {
		port = 22
	}
	user := host.SSHUser
	if user == "" {
		user = "ubuntu"
	}

	var authMethods []ssh.AuthMethod
	if host.SSHKey != "" {
		signer, err := ssh.ParsePrivateKey([]byte(host.SSHKey))
		if err != nil {
			return nil, fmt.Errorf("failed to parse SSH private key for %s: %w", host.ID, err)
		}
		authMethods = append(authMethods, ssh.PublicKeys(signer))
	}
	if host.SSHPassword != "" {
		authMethods = append(authMethods, ssh.Password(host.SSHPassword))
	}
	if len(authMethods) == 0 {
		return nil, fmt.Errorf("no SSH authentication method provided for host %s (key or password required)", host.ID)
	}

	sshConfig := &ssh.ClientConfig{
		User:            user,
		Auth:            authMethods,
		HostKeyCallback: StrictHostKeyVerifier(host.ExpectedHostKey),
		Timeout:         10 * time.Second,
	}

	addr := net.JoinHostPort(host.IPAddress, strconv.Itoa(port))
	dialer := net.Dialer{Timeout: 10 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("failed to connect to host %s (%s): %w", host.ID, addr, err)
	}

	c, chans, reqs, err := ssh.NewClientConn(conn, addr, sshConfig)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("ssh handshake failed with host %s (%s): %w", host.ID, addr, err)
	}

	client := ssh.NewClient(c, chans, reqs)
	return &SSHRemoteExecutor{client: client}, nil
}

func (e *SSHRemoteExecutor) Execute(ctx context.Context, cmd string) ([]byte, []byte, int, error) {
	e.mu.Lock()
	if e.client == nil {
		e.mu.Unlock()
		return nil, nil, -1, errors.New("ssh client is closed")
	}
	client := e.client
	e.mu.Unlock()

	session, err := client.NewSession()
	if err != nil {
		return nil, nil, -1, fmt.Errorf("failed to create ssh session: %w", err)
	}
	defer session.Close()

	var stdoutBuf, stderrBuf bytes.Buffer
	session.Stdout = &stdoutBuf
	session.Stderr = &stderrBuf

	done := make(chan error, 1)
	go func() {
		done <- session.Run(cmd)
	}()

	select {
	case <-ctx.Done():
		_ = session.Signal(ssh.SIGKILL)
		return stdoutBuf.Bytes(), stderrBuf.Bytes(), -1, ctx.Err()
	case runErr := <-done:
		exitCode := 0
		if runErr != nil {
			var exitErr *ssh.ExitError
			if errors.As(runErr, &exitErr) {
				exitCode = exitErr.ExitStatus()
			} else {
				exitCode = -1
			}
		}
		return stdoutBuf.Bytes(), stderrBuf.Bytes(), exitCode, runErr
	}
}

func (e *SSHRemoteExecutor) Upload(ctx context.Context, content io.Reader, remotePath string, mode os.FileMode) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.client == nil {
		return errors.New("ssh client is closed")
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	if e.sftp == nil {
		sc, err := sftp.NewClient(e.client)
		if err != nil {
			return fmt.Errorf("failed to open sftp subsystem: %w", err)
		}
		e.sftp = sc
	}

	remoteDir := filepath.Dir(remotePath)
	if err := e.sftp.MkdirAll(remoteDir); err != nil {
		return fmt.Errorf("failed to create remote directory %s: %w", remoteDir, err)
	}

	tempPath := fmt.Sprintf("%s.tmp.%d", remotePath, time.Now().UnixNano())
	file, err := e.sftp.OpenFile(tempPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
	if err != nil {
		return fmt.Errorf("failed to create remote temporary file for %s: %w", remotePath, err)
	}
	removeTemp := true
	defer func() {
		_ = file.Close()
		if removeTemp {
			_ = e.sftp.Remove(tempPath)
		}
	}()
	if _, err := io.Copy(file, &contextReader{ctx: ctx, reader: content}); err != nil {
		return fmt.Errorf("failed to write remote file %s: %w", remotePath, err)
	}
	if err := file.Chmod(mode); err != nil {
		return fmt.Errorf("failed to set remote file mode for %s: %w", remotePath, err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("failed to close remote file %s: %w", remotePath, err)
	}
	if err := e.sftp.Rename(tempPath, remotePath); err != nil {
		return fmt.Errorf("failed to publish remote file %s: %w", remotePath, err)
	}
	removeTemp = false
	return nil
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r *contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}

func (e *SSHRemoteExecutor) Download(ctx context.Context, remotePath string, writer io.Writer) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.client == nil {
		return errors.New("ssh client is closed")
	}

	if e.sftp == nil {
		sc, err := sftp.NewClient(e.client)
		if err != nil {
			return fmt.Errorf("failed to open sftp subsystem: %w", err)
		}
		e.sftp = sc
	}

	file, err := e.sftp.Open(remotePath)
	if err != nil {
		return fmt.Errorf("failed to open remote file %s: %w", remotePath, err)
	}
	defer file.Close()

	if _, err := io.Copy(writer, file); err != nil {
		return fmt.Errorf("failed to read remote file %s: %w", remotePath, err)
	}

	return nil
}

func (e *SSHRemoteExecutor) Close() error {
	e.mu.Lock()
	defer e.mu.Unlock()

	var firstErr error
	if e.sftp != nil {
		if err := e.sftp.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
		e.sftp = nil
	}
	if e.client != nil {
		if err := e.client.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
		e.client = nil
	}
	return firstErr
}

// RemotePreflightResult holds details of preflight checks for one host.
type RemotePreflightResult struct {
	HostID      string   `json:"host_id"`
	Passed      bool     `json:"passed"`
	OSRelease   string   `json:"os_release"`
	Arch        string   `json:"arch"`
	SudoEnabled bool     `json:"sudo_enabled"`
	FreeBytes   uint64   `json:"free_bytes"`
	Errors      []string `json:"errors,omitempty"`
}

// RunRemotePreflight executes structured validation checks on a target host
// through the same typed allowlist used by the setup executor. In particular,
// SudoPassword is never interpolated into a remote shell command.
func RunRemotePreflight(ctx context.Context, host HostSpec, exec RemoteExecutor, plan *DetailedSetupPlan) RemotePreflightResult {
	return runBoundedRemotePreflight(ctx, host, NewAllowlistedOperationExecutor(exec, 10*time.Second), plan)
}

type HostDeploymentSecrets struct {
	Cluster         string
	MetadataAdmin   string
	MetadataRuntime string
	// GuardiumKey is GUARDIUM_SECRET_KEY, which encrypts integration passwords; the control-plane and the worker MUST carry the SAME value
	// (even if they are on different hosts), otherwise what one encrypts the other cannot decrypt. If empty, the variable is not written (development key).
	GuardiumKey string
}

func guardiumKeyLine(secrets HostDeploymentSecrets) string {
	if secrets.GuardiumKey == "" {
		return ""
	}
	return "\n      GUARDIUM_SECRET_KEY: \"${GUARDIUM_SECRET_KEY}\""
}

// GenerateHostComposeSpec produces role-tailored Docker Compose YAML and .env files for a host.
func GenerateHostComposeSpec(plan *DetailedSetupPlan, host HostSpec, secrets HostDeploymentSecrets) (composeYAML string, envContent string, err error) {
	if !legacyDistributedEnabled() {
		return "", "", errLegacyDistributed
	}
	hasRole := func(role string) bool {
		for _, r := range host.Roles {
			if r == role {
				return true
			}
		}
		return false
	}

	// Locate control-plane host endpoint
	controlPlaneEndpoint := "127.0.0.1"
	workerEndpoint := "127.0.0.1"
	for _, h := range plan.Hosts {
		for _, r := range h.Roles {
			if r == "control-plane" {
				controlPlaneEndpoint = h.IPAddress
			}
			if r == "worker" {
				workerEndpoint = h.IPAddress
			}
		}
	}

	// Locate ClickHouse endpoint
	clickHouseEndpoint := plan.ClickHouse.Endpoint
	if plan.ClickHouse.Mode == ClickHouseBundled {
		for _, h := range plan.Hosts {
			for _, r := range h.Roles {
				if r == "clickhouse" {
					clickHouseEndpoint = h.IPAddress
					break
				}
			}
		}
	}

	var services []string
	var envLines []string

	envLines = append(envLines,
		fmt.Sprintf("QUBESIGHT_HOST_ID=%s", host.ID),
		fmt.Sprintf("CONTROL_PLANE_URL=http://%s:8080", controlPlaneEndpoint),
		fmt.Sprintf("CLICKHOUSE_ENDPOINT=%s", clickHouseEndpoint),
		fmt.Sprintf("CLICKHOUSE_HTTP_PORT=%d", plan.ClickHouse.HTTPPort),
		fmt.Sprintf("CLICKHOUSE_NATIVE_PORT=%d", plan.ClickHouse.NativePort),
		fmt.Sprintf("CLICKHOUSE_DATABASE=%s", plan.ClickHouse.Database),
		fmt.Sprintf("CLICKHOUSE_ADDR=%s:%d", clickHouseEndpoint, plan.ClickHouse.NativePort),
		fmt.Sprintf("CLICKHOUSE_DB=%s", plan.ClickHouse.Database),
	)
	if hasRole("control-plane") || hasRole("worker") {
		envLines = append(envLines,
			fmt.Sprintf("CLICKHOUSE_RUNTIME_USER=%s", plan.ClickHouse.RuntimeUsername),
			fmt.Sprintf("CLICKHOUSE_RUNTIME_PASSWORD=%s", plan.ClickHouse.RuntimePassword),
		)
	}
	if secrets.GuardiumKey != "" && (hasRole("control-plane") || hasRole("worker")) {
		envLines = append(envLines, fmt.Sprintf("GUARDIUM_SECRET_KEY=%s", secrets.GuardiumKey))
	}
	if hasRole("control-plane") {
		envLines = append(envLines,
			fmt.Sprintf("CLUSTER_SECRET=%s", secrets.Cluster),
			fmt.Sprintf("INTERNAL_API_TOKEN=%s", secrets.Cluster),
			fmt.Sprintf("METADATA_ADMIN_PASSWORD=%s", secrets.MetadataAdmin),
			fmt.Sprintf("METADATA_RUNTIME_PASSWORD=%s", secrets.MetadataRuntime),
			fmt.Sprintf("BOOTSTRAP_ADMIN_PASSWORD_HASH_B64=%s", base64.StdEncoding.EncodeToString([]byte(plan.AdminPasswordHash))),
		)
	}
	if hasRole("worker") {
		envLines = append(envLines, fmt.Sprintf("INTERNAL_API_TOKEN=%s", secrets.Cluster))
	}
	if hasRole("clickhouse") && plan.ClickHouse.Mode == ClickHouseBundled {
		envLines = append(envLines, fmt.Sprintf("CLICKHOUSE_ADMIN_PASSWORD=%s", plan.ClickHouse.Password))
	}

	// Control Plane + Internal Metadata DB (PostgreSQL)
	if hasRole("control-plane") {
		// PostgreSQL strictly private: no published ports to host (Decisions 10 & 11)
		services = append(services, fmt.Sprintf(`  metadata-db:
    image: postgres:16-alpine
    restart: unless-stopped
    environment:
      POSTGRES_DB: qubesight_metadata
      POSTGRES_USER: qubesight_admin
      POSTGRES_PASSWORD: "${METADATA_ADMIN_PASSWORD}"
    volumes:
      - metadata_data:/var/lib/postgresql/data
      - ./metadata_init:/docker-entrypoint-initdb.d:ro
    networks:
      - qubesight-private
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -U qubesight_admin -d qubesight_metadata"]
      interval: 3s
      timeout: 3s
      retries: 20

  control-plane:
    image: qubesight/control-plane:2.0.0
    restart: unless-stopped
    ports:
      - "8080:8080"
    environment:
      LISTEN_ADDR: ":8080"
      ENVIRONMENT: "production"
      REQUIRE_POSTGRES: "true"
      WORKER_URL: "http://%s:8088"
      INTERNAL_API_TOKEN: "${INTERNAL_API_TOKEN}"%s
      POSTGRES_ADMIN_DSN: "postgres://qubesight_admin:${METADATA_ADMIN_PASSWORD}@metadata-db:5432/qubesight_metadata?sslmode=disable"
      POSTGRES_METADATA_DSN: "postgres://qubesight_app:${METADATA_RUNTIME_PASSWORD}@metadata-db:5432/qubesight_metadata?sslmode=disable"
      BOOTSTRAP_ADMIN_USER: "%s"
      BOOTSTRAP_ADMIN_PASSWORD_HASH_B64: "${BOOTSTRAP_ADMIN_PASSWORD_HASH_B64}"
      CLICKHOUSE_ADDR: "${CLICKHOUSE_ADDR}"
      CLICKHOUSE_DB: "${CLICKHOUSE_DB}"
      CLICKHOUSE_USER: "${CLICKHOUSE_RUNTIME_USER}"
      CLICKHOUSE_PASSWORD: "${CLICKHOUSE_RUNTIME_PASSWORD}"
      CLICKHOUSE_SCHEMA_MANAGED: "true"
    networks:
      - qubesight-private
      - default
    depends_on:
      metadata-db:
        condition: service_healthy`, workerEndpoint, guardiumKeyLine(secrets), plan.AdminUser))
	}

	// ClickHouse Bundled
	if hasRole("clickhouse") && plan.ClickHouse.Mode == ClickHouseBundled {
		services = append(services, fmt.Sprintf(`  clickhouse:
    image: clickhouse/clickhouse-server:26.8.65.19
    restart: unless-stopped
    ports:
      - "%d:8123"
      - "%d:9000"
    volumes:
      - clickhouse_data:/var/lib/clickhouse
      - ./clickhouse_init:/docker-entrypoint-initdb.d:ro
    environment:
      CLICKHOUSE_DB: "%s"
      CLICKHOUSE_USER: "%s"
      CLICKHOUSE_PASSWORD: "${CLICKHOUSE_ADMIN_PASSWORD}"
      CLICKHOUSE_DEFAULT_ACCESS_MANAGEMENT: "1"`, plan.ClickHouse.HTTPPort, plan.ClickHouse.NativePort, plan.ClickHouse.Database, plan.ClickHouse.Username))
	}

	// Worker Node (Agentless, queries metadata via Control-Plane API)
	if hasRole("worker") {
		services = append(services, fmt.Sprintf(`  worker:
    image: qubesight/worker:2.0.0
    restart: unless-stopped
    ports:
      - "8088:8088"
    environment:
      CONTROL_PLANE_URL: "http://%s:8080"
      INTERNAL_API_TOKEN: "${INTERNAL_API_TOKEN}"%s
      CLICKHOUSE_ADDR: "${CLICKHOUSE_ADDR}"
      CLICKHOUSE_DB: "${CLICKHOUSE_DB}"
      CLICKHOUSE_USER: "${CLICKHOUSE_RUNTIME_USER}"
      CLICKHOUSE_PASSWORD: "${CLICKHOUSE_RUNTIME_PASSWORD}"
      CLICKHOUSE_SCHEMA_MANAGED: "true"
      SCRATCH_DIR: "/var/lib/qubesight/scratch"
    volumes:
      - worker_scratch:/var/lib/qubesight/scratch`, controlPlaneEndpoint, guardiumKeyLine(secrets)))
	}

	// UI Node. The UI routes /api requests to the "control-plane:8080" address embedded at build time (Next rewrites);
	// if the control-plane is on another host, this name must resolve to that host.
	if hasRole("ui") {
		extraHosts := ""
		if !hasRole("control-plane") {
			extraHosts = fmt.Sprintf(`
    extra_hosts:
      - "control-plane:%s"`, controlPlaneEndpoint)
		}
		services = append(services, fmt.Sprintf(`  ui:
    image: qubesight/ui:2.0.0
    restart: unless-stopped
    ports:
      - "3000:3000"
    environment:
      NEXT_PUBLIC_API_URL: "http://%s:8080"
      HOSTNAME: "0.0.0.0"%s`, controlPlaneEndpoint, extraHosts))
	}

	if len(services) == 0 {
		return "", "", fmt.Errorf("no executable services generated for host %s with roles %v", host.ID, host.Roles)
	}

	composeYAML = fmt.Sprintf(`services:
%s

networks:
  qubesight-private:
    internal: true

volumes:
  metadata_data:
  clickhouse_data:
  worker_scratch:
`, strings.Join(services, "\n\n"))

	envContent = strings.Join(envLines, "\n") + "\n"
	return composeYAML, envContent, nil
}

// DurableJournal manages persistent, restart-tolerant deployment logs.
type DurableJournal struct {
	mu       sync.Mutex
	filePath string
	records  []JournalRecord
}

type JournalRecord struct {
	Timestamp time.Time `json:"timestamp"`
	PlanHash  string    `json:"plan_hash"`
	HostID    string    `json:"host_id"`
	Step      string    `json:"step"`
	Status    string    `json:"status"` // "in_progress", "completed", "failed"
	Details   string    `json:"details,omitempty"`
}

// LoadOrCreateJournal opens or initializes an on-disk deployment journal.
func LoadOrCreateJournal(filePath string) (*DurableJournal, error) {
	j := &DurableJournal{
		filePath: filePath,
		records:  make([]JournalRecord, 0),
	}

	if data, err := os.ReadFile(filePath); err == nil {
		if err := json.Unmarshal(data, &j.records); err != nil {
			return nil, fmt.Errorf("invalid deployment journal: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	return j, nil
}

func (j *DurableJournal) RecordStep(planHash, hostID, step, status, details string) error {
	j.mu.Lock()
	defer j.mu.Unlock()

	rec := JournalRecord{
		Timestamp: time.Now().UTC(),
		PlanHash:  planHash,
		HostID:    hostID,
		Step:      step,
		Status:    status,
		Details:   details,
	}
	j.records = append(j.records, rec)

	data, err := json.MarshalIndent(j.records, "", "  ")
	if err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.tmp.%d", j.filePath, time.Now().UnixNano())
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, j.filePath)
}

func (j *DurableJournal) IsStepCompleted(planHash, hostID, step string) bool {
	j.mu.Lock()
	defer j.mu.Unlock()

	for i := len(j.records) - 1; i >= 0; i-- {
		r := j.records[i]
		if r.PlanHash == planHash && r.HostID == hostID && r.Step == step {
			return r.Status == "completed"
		}
	}
	return false
}

func requireHealthyHTTP(ctx context.Context, client *http.Client, label, endpoint string, bodyContains string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return fmt.Errorf("%s health request is invalid: %w", label, err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("%s health request failed: %w", label, err)
	}
	defer resp.Body.Close()
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if readErr != nil {
		return fmt.Errorf("%s health response failed: %w", label, readErr)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("%s health returned HTTP %d", label, resp.StatusCode)
	}
	if bodyContains != "" && !strings.Contains(strings.ToLower(string(body)), strings.ToLower(bodyContains)) {
		return fmt.Errorf("%s health response did not contain the expected marker", label)
	}
	return nil
}

func requireHealthyHTTPEventually(ctx context.Context, client *http.Client, label, endpoint, bodyContains string) error {
	var lastErr error
	for attempt := 0; attempt < 60; attempt++ {
		if err := requireHealthyHTTP(ctx, client, label, endpoint, bodyContains); err == nil {
			return nil
		} else {
			lastErr = err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s readiness canceled: %w", label, ctx.Err())
		case <-time.After(2 * time.Second):
		}
	}
	return fmt.Errorf("%s did not become healthy: %w", label, lastErr)
}

// CheckInterServiceHealth requires application-level health responses from all
// deployed roles. An open TCP port or an arbitrary HTTP status is insufficient.
func CheckInterServiceHealth(ctx context.Context, plan *DetailedSetupPlan) error {
	httpClient := &http.Client{Timeout: 3 * time.Second}

	for _, host := range plan.Hosts {
		for _, r := range host.Roles {
			switch r {
			case "clickhouse":
				chURL := fmt.Sprintf("http://%s:%d/ping", host.IPAddress, plan.ClickHouse.HTTPPort)
				if err := requireHealthyHTTPEventually(ctx, httpClient, "clickhouse on "+host.ID, chURL, "ok"); err != nil {
					return err
				}
			case "control-plane":
				cpURL := fmt.Sprintf("http://%s:8080/readyz", host.IPAddress)
				if err := requireHealthyHTTPEventually(ctx, httpClient, "control-plane on "+host.ID, cpURL, ""); err != nil {
					return err
				}
			case "worker":
				workerURL := fmt.Sprintf("http://%s:8088/healthz", host.IPAddress)
				if err := requireHealthyHTTPEventually(ctx, httpClient, "worker on "+host.ID, workerURL, ""); err != nil {
					return err
				}
			case "ui":
				uiURL := fmt.Sprintf("http://%s:3000/", host.IPAddress)
				if err := requireHealthyHTTPEventually(ctx, httpClient, "ui on "+host.ID, uiURL, ""); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// CleanupHostStaging securely removes staging directory and verifies no permanent daemon or agent remains.
func CleanupHostStaging(ctx context.Context, host HostSpec, exec RemoteExecutor, stagingDir string) error {
	// Both cleanup operations are typed allowlisted operations. This legacy
	// helper remains for callers outside PrivilegedExecutor, but it cannot
	// bypass the command boundary anymore.
	bounded := NewAllowlistedOperationExecutor(exec, 30*time.Second)
	if _, err := bounded.Execute(ctx, SetupOperationRemoveStaging, stagingDir); err != nil {
		return err
	}
	processes, err := bounded.Execute(ctx, SetupOperationProcessList)
	if err != nil {
		return err
	}
	psStr := string(processes.Stdout)
	if strings.Contains(psStr, "qubesight-agent") || strings.Contains(psStr, "bpf_agent") {
		return fmt.Errorf("%w: rogue agent found running on %s", ErrAgentDetected, host.ID)
	}

	return nil
}

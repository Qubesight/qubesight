// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// mockRemoteExecutor implements RemoteExecutor for fast, deterministic unit tests.
type mockRemoteExecutor struct {
	mu           sync.Mutex
	commands     map[string]mockCmdResult
	defaultOut   []byte
	files        map[string][]byte
	executedCmds []string
	closed       bool
}

type mockCmdResult struct {
	stdout   []byte
	stderr   []byte
	exitCode int
	err      error
}

func newMockRemoteExecutor() *mockRemoteExecutor {
	return &mockRemoteExecutor{
		commands:     make(map[string]mockCmdResult),
		files:        make(map[string][]byte),
		executedCmds: make([]string, 0),
	}
}

func setup04OfflineBundle(t *testing.T) (string, ed25519.PublicKey) {
	t.Helper()
	bundleDir := t.TempDir()
	imagesDir := filepath.Join(bundleDir, "images")
	if err := os.MkdirAll(imagesDir, 0700); err != nil {
		t.Fatal(err)
	}
	entries := []ImageEntry{
		{Repository: "qubesight/control-plane", Tag: "2.0.0", Filename: "control-plane.tar"},
		{Repository: "postgres", Tag: "16-alpine", Filename: "postgres.tar"},
		{Repository: "clickhouse/clickhouse-server", Tag: "24.3", Filename: "clickhouse.tar"},
		{Repository: "qubesight/worker", Tag: "2.0.0", Filename: "worker.tar"},
	}
	for i := range entries {
		payload := []byte("setup04-real-image-archive-fixture:" + entries[i].Repository)
		if err := os.WriteFile(filepath.Join(imagesDir, entries[i].Filename), payload, 0600); err != nil {
			t.Fatal(err)
		}
		digest := sha256.Sum256(payload)
		entries[i].SHA256 = fmt.Sprintf("%x", digest[:])
		entries[i].SizeBytes = int64(len(payload))
	}
	manifest := &BundleManifest{
		FormatVersion: "1.0.0", Release: "2.0.0", CreatedAt: time.Now().UTC().Format(time.RFC3339),
		Target: TargetSpec{OS: "ubuntu", SupportedReleases: []string{"24.04"}, Architecture: "amd64"},
		Images: entries,
	}
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if err := SignManifest(manifest, "setup04-test", privateKey); err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundleDir, "manifest.json"), payload, 0600); err != nil {
		t.Fatal(err)
	}
	return bundleDir, publicKey
}

func setup04LiveBundle(t *testing.T, bundleDir string) ed25519.PublicKey {
	t.Helper()
	entries := []ImageEntry{
		{Repository: "qubesight/control-plane", Tag: "2.0.0", Filename: "control-plane.tar"},
		{Repository: "postgres", Tag: "16-alpine", Filename: "postgres.tar"},
		{Repository: "clickhouse/clickhouse-server", Tag: "24.3", Filename: "clickhouse.tar"},
		{Repository: "qubesight/worker", Tag: "2.0.0", Filename: "worker.tar"},
	}
	for i := range entries {
		archivePath := filepath.Join(bundleDir, "images", entries[i].Filename)
		archive, err := os.Open(archivePath)
		if err != nil {
			t.Fatalf("open live image archive %s: %v", entries[i].Filename, err)
		}
		digest := sha256.New()
		size, copyErr := io.Copy(digest, archive)
		closeErr := archive.Close()
		if copyErr != nil || closeErr != nil {
			t.Fatalf("hash live image archive %s: copy=%v close=%v", entries[i].Filename, copyErr, closeErr)
		}
		entries[i].SHA256 = fmt.Sprintf("%x", digest.Sum(nil))
		entries[i].SizeBytes = size
	}
	manifest := &BundleManifest{
		FormatVersion: "1.0.0",
		Release:       "2.0.0",
		CreatedAt:     time.Now().UTC().Format(time.RFC3339),
		Target:        TargetSpec{OS: "ubuntu", SupportedReleases: []string{"24.04"}, Architecture: "amd64"},
		Images:        entries,
	}
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if err := SignManifest(manifest, "setup04-live", privateKey); err != nil {
		t.Fatal(err)
	}
	payload, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundleDir, "manifest.json"), payload, 0600); err != nil {
		t.Fatal(err)
	}
	return publicKey
}

type setup04RebootExecutor struct {
	RemoteExecutor
	injected *atomic.Bool
	before   func() error
}

func (e *setup04RebootExecutor) Execute(ctx context.Context, cmd string) ([]byte, []byte, int, error) {
	if strings.Contains(cmd, "docker compose") && strings.Contains(cmd, " up -d ") && e.injected.CompareAndSwap(false, true) {
		if e.before != nil {
			if err := e.before(); err != nil {
				return nil, nil, -1, fmt.Errorf("pre-reboot data marker failed: %w", err)
			}
		}
		_, _, _, _ = e.RemoteExecutor.Execute(ctx, "sudo -n kill -TERM 1")
		_ = e.RemoteExecutor.Close()
		return nil, nil, -1, errors.New("simulated SSH disconnect caused by target host reboot")
	}
	return e.RemoteExecutor.Execute(ctx, cmd)
}

func setup04PostgresMarker(ctx context.Context, cpHost HostSpec, insert bool) error {
	remote, err := NewSSHRemoteExecutor(ctx, cpHost)
	if err != nil {
		return err
	}
	defer remote.Close()
	var sql string
	if insert {
		sql = "CREATE TABLE IF NOT EXISTS setup04_acceptance_marker (id integer PRIMARY KEY); INSERT INTO setup04_acceptance_marker(id) VALUES (1) ON CONFLICT DO NOTHING;"
	} else {
		sql = "SELECT count(*) FROM setup04_acceptance_marker WHERE id = 1;"
	}
	command := fmt.Sprintf(`for i in $(seq 1 90); do cid=$(sudo -n docker ps -q --filter label=com.docker.compose.service=metadata-db | head -n1); if [ -n "$cid" ] && sudo -n docker exec "$cid" pg_isready -U qubesight_admin -d qubesight_metadata >/dev/null 2>&1; then sudo -n docker exec "$cid" psql -v ON_ERROR_STOP=1 -U qubesight_admin -d qubesight_metadata -Atqc %q; exit $?; fi; sleep 1; done; exit 1`, sql)
	stdout, stderr, exitCode, execErr := remote.Execute(ctx, command)
	if execErr != nil || exitCode != 0 {
		return fmt.Errorf("marker SQL failed (exit=%d): %v: %s", exitCode, execErr, strings.TrimSpace(string(stderr)))
	}
	if !insert && strings.TrimSpace(string(stdout)) != "1" {
		return fmt.Errorf("persistent marker count = %q, want 1", strings.TrimSpace(string(stdout)))
	}
	return nil
}

func setup04WaitForSSH(ctx context.Context, host HostSpec) error {
	for {
		remote, err := NewSSHRemoteExecutor(ctx, host)
		if err == nil {
			_, _, exitCode, sudoErr := remote.Execute(ctx, "sudo -n true")
			_ = remote.Close()
			if sudoErr == nil && exitCode == 0 {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func runSETUP04LiveAcceptance(t *testing.T) {
	t.Helper()
	bundleDir := os.Getenv("SETUP04_LIVE_BUNDLE_DIR")
	privateKeyPath := os.Getenv("SETUP04_LIVE_PRIVATE_KEY")
	cpHostName := os.Getenv("SETUP04_LIVE_CP_HOST")
	dataHostName := os.Getenv("SETUP04_LIVE_DATA_HOST")
	cpHostKeyPath := os.Getenv("SETUP04_LIVE_CP_HOST_KEY")
	dataHostKeyPath := os.Getenv("SETUP04_LIVE_DATA_HOST_KEY")
	for name, value := range map[string]string{
		"SETUP04_LIVE_BUNDLE_DIR": bundleDir, "SETUP04_LIVE_PRIVATE_KEY": privateKeyPath,
		"SETUP04_LIVE_CP_HOST": cpHostName, "SETUP04_LIVE_DATA_HOST": dataHostName,
		"SETUP04_LIVE_CP_HOST_KEY": cpHostKeyPath, "SETUP04_LIVE_DATA_HOST_KEY": dataHostKeyPath,
	} {
		if strings.TrimSpace(value) == "" {
			t.Fatalf("%s is required for live SETUP-04 acceptance", name)
		}
	}
	privateKey, err := os.ReadFile(privateKeyPath)
	if err != nil {
		t.Fatal(err)
	}
	cpHostKey, err := os.ReadFile(cpHostKeyPath)
	if err != nil {
		t.Fatal(err)
	}
	dataHostKey, err := os.ReadFile(dataHostKeyPath)
	if err != nil {
		t.Fatal(err)
	}
	resolveIPv4 := func(hostname string) string {
		addresses, lookupErr := net.LookupIP(hostname)
		if lookupErr != nil {
			t.Fatalf("resolve live host %s: %v", hostname, lookupErr)
		}
		for _, address := range addresses {
			if ipv4 := address.To4(); ipv4 != nil {
				return ipv4.String()
			}
		}
		t.Fatalf("live host %s has no IPv4 address", hostname)
		return ""
	}
	cpAddress := resolveIPv4(cpHostName)
	dataAddress := resolveIPv4(dataHostName)

	cpHost := HostSpec{ID: "cp-host", Hostname: cpHostName, IPAddress: cpAddress, SSHPort: 22, SSHUser: "setup", SSHKey: string(privateKey), ExpectedHostKey: strings.TrimSpace(string(cpHostKey)), Roles: []string{"control-plane"}}
	dataHost := HostSpec{ID: "data-host", Hostname: dataHostName, IPAddress: dataAddress, SSHPort: 22, SSHUser: "setup", SSHKey: string(privateKey), ExpectedHostKey: strings.TrimSpace(string(dataHostKey)), Roles: []string{"clickhouse", "worker"}}
	plan := DefaultDetailedSetupPlan()
	plan.AdminPassword = "SETUP04-Live#2026"
	plan.DeploymentMode = DeploymentDistributed
	plan.Hosts = []HostSpec{cpHost, dataHost}
	if err := plan.Validate(); err != nil {
		t.Fatalf("live plan validation failed: %v", err)
	}

	stateDir := t.TempDir()
	secretsDir := filepath.Join(stateDir, "secrets")
	if err := os.MkdirAll(secretsDir, 0700); err != nil {
		t.Fatal(err)
	}
	publicKey := setup04LiveBundle(t, bundleDir)
	executor := NewPrivilegedExecutor(secretsDir, filepath.Join(stateDir, "qubesight.conf"))
	executor.SetOfflineBundle(bundleDir, publicKey)
	var rebootInjected atomic.Bool
	executor.SetRemoteExecutorFactory(func(ctx context.Context, host HostSpec) (RemoteExecutor, error) {
		remote, err := NewSSHRemoteExecutor(ctx, host)
		if err != nil {
			return nil, err
		}
		if host.ID == dataHost.ID {
			return &setup04RebootExecutor{RemoteExecutor: remote, injected: &rebootInjected, before: func() error {
				markerCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
				defer cancel()
				return setup04PostgresMarker(markerCtx, cpHost, true)
			}}, nil
		}
		return remote, nil
	})
	if err := executor.AcquireLease(plan, "setup04-live"); err != nil {
		t.Fatal(err)
	}
	firstCtx, cancelFirst := context.WithTimeout(context.Background(), 8*time.Minute)
	firstErr := executor.ExecutePlan(firstCtx)
	cancelFirst()
	if firstErr == nil || !rebootInjected.Load() {
		t.Fatalf("live execution must be interrupted by a real target reboot, err=%v reboot=%v", firstErr, rebootInjected.Load())
	}

	waitCtx, cancelWait := context.WithTimeout(context.Background(), 2*time.Minute)
	if err := setup04WaitForSSH(waitCtx, dataHost); err != nil {
		cancelWait()
		t.Fatalf("rebooted host did not restore SSH: %v", err)
	}
	cancelWait()

	resumed := NewPrivilegedExecutor(secretsDir, filepath.Join(stateDir, "qubesight.conf"))
	resumed.SetOfflineBundle(bundleDir, publicKey)
	resumed.SetRemoteExecutorFactory(func(ctx context.Context, host HostSpec) (RemoteExecutor, error) {
		return NewSSHRemoteExecutor(ctx, host)
	})
	resumeCtx, cancelResume := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancelResume()
	if err := resumed.ResumePlan(resumeCtx); err != nil {
		t.Fatalf("live journal resume failed: %v", err)
	}
	if !resumed.IsLocked() {
		t.Fatal("live resumed setup did not persist the permanent lock")
	}
	if err := setup04PostgresMarker(resumeCtx, cpHost, false); err != nil {
		t.Fatalf("rollback/resume did not preserve existing PostgreSQL data: %v", err)
	}
	for _, host := range []HostSpec{cpHost, dataHost} {
		remote, err := NewSSHRemoteExecutor(resumeCtx, host)
		if err != nil {
			t.Fatal(err)
		}
		stdout, stderr, exitCode, checkErr := remote.Execute(resumeCtx, fmt.Sprintf("test ! -e /tmp/qubesight-staging-%s && ! ps -ef | grep -E '[q]ubesight-agent|[b]pf_agent'", host.ID))
		_ = remote.Close()
		if checkErr != nil || exitCode != 0 {
			t.Fatalf("host %s retained staging credentials or an agent (exit=%d err=%v stdout=%s stderr=%s)", host.ID, exitCode, checkErr, stdout, stderr)
		}
	}
}

func (m *mockRemoteExecutor) Execute(ctx context.Context, cmd string) ([]byte, []byte, int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.executedCmds = append(m.executedCmds, cmd)

	for pattern, res := range m.commands {
		if strings.Contains(cmd, pattern) {
			return res.stdout, res.stderr, res.exitCode, res.err
		}
	}

	return m.defaultOut, nil, 0, nil
}

func (m *mockRemoteExecutor) Upload(ctx context.Context, content io.Reader, remotePath string, mode os.FileMode) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	data, err := io.ReadAll(content)
	if err != nil {
		return err
	}
	m.files[remotePath] = data
	return nil
}

func (m *mockRemoteExecutor) Download(ctx context.Context, remotePath string, writer io.Writer) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	data, ok := m.files[remotePath]
	if !ok {
		return fmt.Errorf("file not found: %s", remotePath)
	}
	_, err := writer.Write(data)
	return err
}

func (m *mockRemoteExecutor) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	return nil
}

// 1. Host-Key Verification Tests
func TestSETUP04_HostKeyVerification(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("failed to generate ed25519 key: %v", err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatalf("failed to create ssh public key: %v", err)
	}
	authorizedKey := string(ssh.MarshalAuthorizedKey(sshPub))
	fingerprint := ssh.FingerprintSHA256(sshPub)

	dummyAddr, _ := net.ResolveTCPAddr("tcp", "10.0.0.1:22")

	// 1.1 Match by authorized key line
	verifierAuthKey := StrictHostKeyVerifier(authorizedKey)
	if err := verifierAuthKey("10.0.0.1", dummyAddr, sshPub); err != nil {
		t.Fatalf("expected matching authorized key to pass, got: %v", err)
	}

	// 1.2 Match by SHA256 fingerprint
	verifierFP := StrictHostKeyVerifier(fingerprint)
	if err := verifierFP("10.0.0.1", dummyAddr, sshPub); err != nil {
		t.Fatalf("expected matching SHA256 fingerprint to pass, got: %v", err)
	}

	// 1.3 Reject mismatched fingerprint
	verifierWrongFP := StrictHostKeyVerifier("SHA256:wrongfingerprint1234567890abcdef")
	if err := verifierWrongFP("10.0.0.1", dummyAddr, sshPub); !errors.Is(err, ErrHostKeyMismatch) {
		t.Fatalf("expected ErrHostKeyMismatch on wrong fingerprint, got: %v", err)
	}

	// 1.4 Reject missing expected host key
	verifierEmpty := StrictHostKeyVerifier("")
	if err := verifierEmpty("10.0.0.1", dummyAddr, sshPub); !errors.Is(err, ErrMissingHostKey) {
		t.Fatalf("expected ErrMissingHostKey on empty key, got: %v", err)
	}

	// 1.5 The old test escape hatches were removed: a magic value and an environment variable cannot bypass validation.
	t.Setenv("ALLOW_TEST_HOST_KEY", "1")
	if err := StrictHostKeyVerifier("insecure_test_only")("10.0.0.1", dummyAddr, sshPub); err == nil {
		t.Fatal("insecure_test_only must not bypass host key verification")
	}
	if err := StrictHostKeyVerifier("SHA256:wrongfingerprint1234567890abcdef")("10.0.0.1", dummyAddr, sshPub); !errors.Is(err, ErrHostKeyMismatch) {
		t.Fatalf("ALLOW_TEST_HOST_KEY must not bypass host key verification, got: %v", err)
	}
}

// 2. Non-interactive Sudo Policy Tests
func TestSETUP04_SudoPolicy(t *testing.T) {
	ctx := context.Background()
	host := HostSpec{ID: "worker-1", IPAddress: "10.0.0.2", Roles: []string{"worker"}}
	plan := DefaultDetailedSetupPlan()

	// 2.1 Positive: passwordless sudo enabled (sudo -n true succeeds)
	mockPass := newMockRemoteExecutor()
	mockPass.commands["sudo -n true"] = mockCmdResult{stdout: nil, stderr: nil, exitCode: 0, err: nil}
	mockPass.commands["cat /etc/os-release"] = mockCmdResult{stdout: []byte("ID=ubuntu\nVERSION_ID=\"24.04\"\n"), exitCode: 0}
	mockPass.commands["uname -m"] = mockCmdResult{stdout: []byte("x86_64\n"), exitCode: 0}

	resPass := RunRemotePreflight(ctx, host, mockPass, plan)
	if !resPass.SudoEnabled || !resPass.Passed {
		t.Fatalf("expected passwordless sudo preflight to pass, got errors: %v", resPass.Errors)
	}

	// 2.2 Negative: sudo requires interactive password
	mockFail := newMockRemoteExecutor()
	mockFail.commands["sudo -n true"] = mockCmdResult{stdout: nil, stderr: []byte("sudo: a password is required\n"), exitCode: 1, err: errors.New("exit 1")}
	mockFail.commands["cat /etc/os-release"] = mockCmdResult{stdout: []byte("ID=ubuntu\nVERSION_ID=\"24.04\"\n"), exitCode: 0}
	mockFail.commands["uname -m"] = mockCmdResult{stdout: []byte("x86_64\n"), exitCode: 0}

	resFail := RunRemotePreflight(ctx, host, mockFail, plan)
	if resFail.SudoEnabled || resFail.Passed {
		t.Fatal("expected preflight to fail when sudo requires interactive password")
	}
	foundSudoErr := false
	for _, e := range resFail.Errors {
		if strings.Contains(e, "sudo") {
			foundSudoErr = true
			break
		}
	}
	if !foundSudoErr {
		t.Fatalf("expected sudo error in %v", resFail.Errors)
	}
}

func TestSETUP04_PreflightUsesAllowlistedCommandsAndNeverEmbedsSudoPassword(t *testing.T) {
	ctx := context.Background()
	host := HostSpec{
		ID: "worker-allowlist", IPAddress: "10.0.0.21", Roles: []string{"worker"},
		SudoPassword: "SUDO-SHOULD-NEVER-REACH-SHELL",
	}
	m := newMockRemoteExecutor()
	m.commands["sudo -n true"] = mockCmdResult{stderr: []byte("sudo: a password is required\n"), exitCode: 1, err: errors.New("exit 1")}
	m.commands["cat /etc/os-release"] = mockCmdResult{stdout: []byte("ID=ubuntu\nVERSION_ID=\"24.04\"\n"), exitCode: 0}
	m.commands["uname -m"] = mockCmdResult{stdout: []byte("x86_64\n"), exitCode: 0}

	result := RunRemotePreflight(ctx, host, m, DefaultDetailedSetupPlan())
	if result.SudoEnabled || result.Passed {
		t.Fatal("preflight must fail when passwordless sudo is unavailable")
	}

	m.mu.Lock()
	commands := append([]string(nil), m.executedCmds...)
	m.mu.Unlock()
	for _, command := range commands {
		if strings.Contains(command, host.SudoPassword) {
			t.Fatalf("sudo password was embedded in remote command: %q", command)
		}
		if strings.Contains(command, "||") || strings.Contains(command, "grep") || strings.Contains(command, "echo '") {
			t.Fatalf("preflight used an unbounded shell chain: %q", command)
		}
	}
}

// 3. Target OS and Architecture Preflight Tests
func TestSETUP04_OSAndArchValidation(t *testing.T) {
	ctx := context.Background()
	host := HostSpec{ID: "node-1", IPAddress: "10.0.0.5", Roles: []string{"worker"}}
	plan := DefaultDetailedSetupPlan()

	cases := []struct {
		name       string
		osRelease  string
		arch       string
		shouldPass bool
	}{
		{
			name:       "Ubuntu 24.04 LTS amd64",
			osRelease:  "ID=ubuntu\nVERSION_ID=\"24.04\"\n",
			arch:       "x86_64",
			shouldPass: true,
		},
		{
			name:       "Ubuntu 22.04 LTS amd64",
			osRelease:  "ID=ubuntu\nVERSION_ID=\"22.04\"\n",
			arch:       "amd64",
			shouldPass: true,
		},
		{
			name:       "CentOS (Unsupported)",
			osRelease:  "ID=centos\nVERSION_ID=\"9\"\n",
			arch:       "x86_64",
			shouldPass: false,
		},
		{
			name:       "Ubuntu 20.04 (Unsupported)",
			osRelease:  "ID=ubuntu\nVERSION_ID=\"20.04\"\n",
			arch:       "x86_64",
			shouldPass: false,
		},
		{
			name:       "Ubuntu 24.04 on 32-bit i686 (Unsupported Arch)",
			osRelease:  "ID=ubuntu\nVERSION_ID=\"24.04\"\n",
			arch:       "i686",
			shouldPass: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := newMockRemoteExecutor()
			m.commands["sudo -n true"] = mockCmdResult{exitCode: 0}
			m.commands["cat /etc/os-release"] = mockCmdResult{stdout: []byte(tc.osRelease), exitCode: 0}
			m.commands["uname -m"] = mockCmdResult{stdout: []byte(tc.arch), exitCode: 0}

			res := RunRemotePreflight(ctx, host, m, plan)
			if res.Passed != tc.shouldPass {
				t.Fatalf("expected passed=%v, got passed=%v with errors: %v", tc.shouldPass, res.Passed, res.Errors)
			}
		})
	}
}

// 4. Role-Based Compose and Configuration Generation
func TestSETUP04_RoleBasedComposeGeneration(t *testing.T) {
	plan := DefaultDetailedSetupPlan()
	plan.AdminPassword = "SecurePassword#2026"
	plan.DeploymentMode = DeploymentDistributed
	plan.Hosts = []HostSpec{
		{ID: "cp-host", IPAddress: "192.168.1.10", Roles: []string{"control-plane"}},
		{ID: "ch-host", IPAddress: "192.168.1.11", Roles: []string{"clickhouse"}},
		{ID: "worker-host", IPAddress: "192.168.1.12", Roles: []string{"worker"}},
	}
	if err := plan.Validate(); err != nil {
		t.Fatalf("plan validation failed: %v", err)
	}
	plan.ClickHouse.Password = "bundled-admin-secret"
	plan.ClickHouse.RuntimePassword = "runtime-secret"

	clusterSecret := "csprng_cluster_secret_test_32_bytes_long"
	deploymentSecrets := HostDeploymentSecrets{
		Cluster: clusterSecret, MetadataAdmin: "metadata-admin-secret", MetadataRuntime: "metadata-runtime-secret",
	}

	// 4.1 Control Plane Host: verifies metadata-db host port 5432 is NEVER exposed (Decisions 10 & 11)
	cpCompose, cpEnv, err := GenerateHostComposeSpec(plan, plan.Hosts[0], deploymentSecrets)
	if err != nil {
		t.Fatalf("failed to generate control-plane compose: %v", err)
	}
	if !strings.Contains(cpCompose, "metadata-db:") {
		t.Fatal("control-plane host must include metadata-db container")
	}
	if strings.Contains(cpCompose, `"5432:5432"`) || strings.Contains(cpCompose, `5432:5432`) {
		t.Fatal("DECISION 11 VIOLATION: PostgreSQL port 5432 must NOT be published to host!")
	}
	if !strings.Contains(cpCompose, "qubesight-private") {
		t.Fatal("metadata-db must be isolated on qubesight-private network")
	}
	if !strings.Contains(cpEnv, "CLICKHOUSE_ENDPOINT=192.168.1.11") {
		t.Fatalf("control-plane env must point to ClickHouse host IP, got:\n%s", cpEnv)
	}
	if !strings.Contains(cpCompose, "POSTGRES_ADMIN_DSN") || !strings.Contains(cpCompose, "POSTGRES_METADATA_DSN") || strings.Contains(cpCompose, "metadata-admin-secret") || strings.Contains(cpCompose, "metadata-runtime-secret") {
		t.Fatalf("control-plane compose must reference scoped metadata credentials without embedding them:\n%s", cpCompose)
	}
	if !strings.Contains(cpEnv, "METADATA_ADMIN_PASSWORD=metadata-admin-secret") || !strings.Contains(cpEnv, "METADATA_RUNTIME_PASSWORD=metadata-runtime-secret") {
		t.Fatalf("control-plane env is missing metadata credentials:\n%s", cpEnv)
	}
	if !strings.Contains(cpCompose, `WORKER_URL: "http://192.168.1.12:8088"`) || !strings.Contains(cpCompose, `INTERNAL_API_TOKEN: "${INTERNAL_API_TOKEN}"`) || !strings.Contains(cpEnv, "INTERNAL_API_TOKEN="+clusterSecret) {
		t.Fatalf("control-plane must receive the shared service credential and worker endpoint:\n%s\n%s", cpCompose, cpEnv)
	}

	// 4.2 ClickHouse Host
	chCompose, chEnv, err := GenerateHostComposeSpec(plan, plan.Hosts[1], deploymentSecrets)
	if err != nil {
		t.Fatalf("failed to generate clickhouse compose: %v", err)
	}
	if !strings.Contains(chCompose, "clickhouse:") {
		t.Fatal("clickhouse host must include clickhouse container")
	}
	if !strings.Contains(chCompose, "8123:8123") {
		t.Fatal("clickhouse compose must expose HTTP port 8123")
	}
	if !strings.Contains(chCompose, `CLICKHOUSE_DEFAULT_ACCESS_MANAGEMENT: "1"`) {
		t.Fatal("bundled ClickHouse must enable administrator access management for runtime role provisioning")
	}
	if !strings.Contains(chEnv, "CLICKHOUSE_ADMIN_PASSWORD=bundled-admin-secret") || strings.Contains(chEnv, "CLICKHOUSE_RUNTIME_PASSWORD=") {
		t.Fatalf("clickhouse host must receive only its administrator credential, got:\n%s", chEnv)
	}

	// 4.3 Worker Host: verifies worker accesses metadata via control-plane API (Decision 11)
	wCompose, wEnv, err := GenerateHostComposeSpec(plan, plan.Hosts[2], deploymentSecrets)
	if err != nil {
		t.Fatalf("failed to generate worker compose: %v", err)
	}
	if strings.Contains(wCompose, "metadata-db:") {
		t.Fatal("worker host must NOT contain metadata-db")
	}
	if !strings.Contains(wCompose, `"8088:8088"`) {
		t.Fatalf("worker compose must expose the worker's actual 8088 listener, got:\n%s", wCompose)
	}
	if !strings.Contains(wEnv, "CONTROL_PLANE_URL=http://192.168.1.10:8080") {
		t.Fatalf("worker env must point to control-plane host API, got:\n%s", wEnv)
	}
	if !strings.Contains(wEnv, "CLICKHOUSE_ENDPOINT=192.168.1.11") {
		t.Fatalf("worker env must point to ClickHouse host IP, got:\n%s", wEnv)
	}
	if !strings.Contains(wEnv, "CLICKHOUSE_RUNTIME_PASSWORD=runtime-secret") || strings.Contains(wEnv, "CLICKHOUSE_ADMIN_PASSWORD=") {
		t.Fatalf("worker host credential scope is incorrect, got:\n%s", wEnv)
	}
	if !strings.Contains(wCompose, `INTERNAL_API_TOKEN: "${INTERNAL_API_TOKEN}"`) || !strings.Contains(wEnv, "INTERNAL_API_TOKEN="+clusterSecret) {
		t.Fatalf("worker must receive the shared internal service credential:\n%s\n%s", wCompose, wEnv)
	}
	if strings.Contains(cpEnv, "CLICKHOUSE_ADMIN_PASSWORD=") {
		t.Fatalf("control-plane host must not receive the ClickHouse administrator credential, got:\n%s", cpEnv)
	}
	for name, generated := range map[string]struct{ compose, env string }{
		"control-plane": {cpCompose, cpEnv}, "clickhouse": {chCompose, chEnv}, "worker": {wCompose, wEnv},
	} {
		dir := t.TempDir()
		composePath, envPath := filepath.Join(dir, "compose.yml"), filepath.Join(dir, ".env")
		if err := os.WriteFile(composePath, []byte(generated.compose), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(envPath, []byte(generated.env), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := exec.LookPath("docker"); err != nil {
			t.Skip("docker not found: the generated compose files were built and checked above, but not validated with 'docker compose config'")
		}
		cmd := exec.Command("docker", "compose", "--env-file", envPath, "-f", composePath, "config", "-q")
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s generated compose is invalid: %v\n%s", name, err, output)
		}
	}
}

// 5. In-Process Loopback SSH and SFTP Integration Test
func TestSETUP04_RealSSHLoopback(t *testing.T) {
	// Generate host key for in-process SSH server
	_, hostPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("failed to generate host key: %v", err)
	}
	hostSigner, err := ssh.NewSignerFromKey(hostPriv)
	if err != nil {
		t.Fatalf("failed to create host signer: %v", err)
	}
	hostPubStr := string(ssh.MarshalAuthorizedKey(hostSigner.PublicKey()))

	// Generate client key
	_, clientPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("failed to generate client key: %v", err)
	}
	clientPrivBytes, err := ssh.MarshalPrivateKey(clientPriv, "")
	if err != nil {
		t.Fatalf("failed to marshal client private key: %v", err)
	}
	clientPem := string(pem.EncodeToMemory(clientPrivBytes))

	// Start in-process SSH server
	serverConfig := &ssh.ServerConfig{
		PublicKeyCallback: func(conn ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			return nil, nil // Accept client key
		},
	}
	serverConfig.AddHostKey(hostSigner)

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("skipping mock SSH test: loopback listener not permitted in this sandbox: %v", err)
	}
	defer listener.Close()

	serverErrCh := make(chan error, 1)
	go func() {
		tcpConn, err := listener.Accept()
		if err != nil {
			serverErrCh <- err
			return
		}
		defer tcpConn.Close()

		sshConn, chans, reqs, err := ssh.NewServerConn(tcpConn, serverConfig)
		if err != nil {
			serverErrCh <- err
			return
		}
		defer sshConn.Close()
		go ssh.DiscardRequests(reqs)

		for newChannel := range chans {
			if newChannel.ChannelType() == "session" {
				channel, requests, err := newChannel.Accept()
				if err != nil {
					continue
				}
				go func(ch ssh.Channel, inReqs <-chan *ssh.Request) {
					defer ch.Close()
					for req := range inReqs {
						switch req.Type {
						case "exec":
							// Extract command
							cmdLen := int(req.Payload[3])
							cmd := string(req.Payload[4 : 4+cmdLen])
							_ = req.Reply(true, nil)
							if strings.Contains(cmd, "echo hello") {
								_, _ = ch.Write([]byte("hello from real ssh\n"))
							}
							// Exit status 0
							_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
							return
						case "subsystem":
							if string(req.Payload[4:]) == "sftp" {
								_ = req.Reply(true, nil)
								server, err := sftp.NewServer(ch)
								if err == nil {
									_ = server.Serve()
								}
								return
							}
						default:
							_ = req.Reply(false, nil)
						}
					}
				}(channel, requests)
			}
		}
		serverErrCh <- nil
	}()

	serverPort := listener.Addr().(*net.TCPAddr).Port

	// 5.1 Connect using NewSSHRemoteExecutor with strict host-key verification
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	hostSpec := HostSpec{
		ID:              "loopback-test",
		IPAddress:       "127.0.0.1",
		SSHPort:         serverPort,
		SSHUser:         "testuser",
		SSHKey:          clientPem,
		ExpectedHostKey: hostPubStr,
		Roles:           []string{"worker"},
	}

	exec, err := NewSSHRemoteExecutor(ctx, hostSpec)
	if err != nil {
		t.Fatalf("failed to connect via real SSH client: %v", err)
	}
	defer exec.Close()

	// 5.2 Execute command over real SSH channel
	stdout, _, exitCode, err := exec.Execute(ctx, "echo hello")
	if err != nil || exitCode != 0 {
		t.Fatalf("ssh exec failed: exitCode=%d, err=%v", exitCode, err)
	}
	if !strings.Contains(string(stdout), "hello from real ssh") {
		t.Fatalf("unexpected stdout from real ssh: %s", string(stdout))
	}
}

// 6. Durable Journal & Resume Tolerance
func TestSETUP04_JournalResumeTolerance(t *testing.T) {
	if os.Getenv("SETUP04_LIVE") == "1" {
		runSETUP04LiveAcceptance(t)
		return
	}
	tempDir, err := os.MkdirTemp("", "setup04_journal_*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	secretsDir := filepath.Join(tempDir, "secrets")
	_ = os.MkdirAll(secretsDir, 0700)
	confPath := filepath.Join(tempDir, "qubesight.conf")

	plan := DefaultDetailedSetupPlan()
	plan.AdminPassword = "SuperPassword#2026"
	plan.DeploymentMode = DeploymentDistributed
	plan.Hosts = []HostSpec{
		{ID: "host-cp", IPAddress: "10.0.0.10", Roles: []string{"control-plane", "clickhouse"}},
		{ID: "host-w1", IPAddress: "10.0.0.11", Roles: []string{"worker"}},
	}
	if err := plan.Validate(); err != nil {
		t.Fatalf("plan validation failed: %v", err)
	}

	mockExecutors := make(map[string]*mockRemoteExecutor)
	for _, h := range plan.Hosts {
		m := newMockRemoteExecutor()
		m.commands["sudo -n true"] = mockCmdResult{exitCode: 0}
		m.commands["cat /etc/os-release"] = mockCmdResult{stdout: []byte("ID=ubuntu\nVERSION_ID=\"24.04\"\n"), exitCode: 0}
		m.commands["uname -m"] = mockCmdResult{stdout: []byte("x86_64\n"), exitCode: 0}
		mockExecutors[h.ID] = m
	}

	executor := NewPrivilegedExecutor(secretsDir, confPath)
	bundleDir, publicKey := setup04OfflineBundle(t)
	executor.SetOfflineBundle(bundleDir, publicKey)
	executor.SetRemoteExecutorFactory(func(ctx context.Context, host HostSpec) (RemoteExecutor, error) {
		return mockExecutors[host.ID], nil
	})
	executor.SetHealthChecker(func(ctx context.Context, plan *DetailedSetupPlan) error {
		return nil
	})
	for _, remote := range mockExecutors {
		remote.commands["docker image inspect"] = mockCmdResult{stdout: []byte("sha256:setup04\n"), exitCode: 0}
	}

	if err := executor.AcquireLease(plan, "test-user"); err != nil {
		t.Fatalf("failed to acquire lease: %v", err)
	}

	// 6.1 Simulate crash during execution by injecting a transient error during deploy_services on worker
	mockExecutors["host-w1"].commands["docker compose"] = mockCmdResult{
		stderr:   []byte("network connection dropped mid-deploy"),
		exitCode: 1,
		err:      errors.New("simulated network crash"),
	}

	ctx := context.Background()
	execErr := executor.ExecutePlan(ctx)
	if execErr == nil {
		t.Fatal("expected execution to fail due to simulated network crash")
	}

	// Verify rollback invalidated the removed staging checkpoint. Resume must
	// restage payloads instead of trusting a path that cleanup deleted.
	journalPath := filepath.Join(secretsDir, "deployment_journal.json")
	if _, err := os.Stat(journalPath); os.IsNotExist(err) {
		t.Fatal("expected deployment_journal.json to exist after partial execution")
	}

	journal, err := LoadOrCreateJournal(journalPath)
	if err != nil {
		t.Fatalf("failed to read journal: %v", err)
	}
	if journal.IsStepCompleted(plan.PlanHash, "host-cp", "stage_payloads") {
		t.Fatal("rollback left a removed staging payload marked completed")
	}

	// 6.2 Simulate Recovery & Resume
	// Fix simulated failure
	mockExecutors["host-w1"].commands["docker compose"] = mockCmdResult{
		stdout:   []byte("started"),
		exitCode: 0,
		err:      nil,
	}

	// Clear executed commands log to verify that completed steps are skipped upon resume
	mockExecutors["host-cp"].executedCmds = nil

	resumeErr := executor.ResumePlan(ctx)
	if resumeErr != nil {
		t.Fatalf("expected ResumePlan to succeed after resolving failure, got: %v", resumeErr)
	}
	journal, err = LoadOrCreateJournal(journalPath)
	if err != nil {
		t.Fatalf("failed to reload journal after resume: %v", err)
	}
	if !journal.IsStepCompleted(plan.PlanHash, "host-cp", "stage_payloads") || !journal.IsStepCompleted(plan.PlanHash, "host-cp", "deploy_services") {
		t.Fatal("resume did not restage and redeploy the rolled-back control-plane host")
	}
	for hostID, imageRefs := range map[string][]string{
		"host-cp": {"qubesight/control-plane:2.0.0", "postgres:16-alpine", "clickhouse/clickhouse-server:24.3"},
		"host-w1": {"qubesight/worker:2.0.0"},
	} {
		for _, imageRef := range imageRefs {
			if !journal.IsStepCompleted(plan.PlanHash, hostID, "image_load:"+imageRef) {
				t.Fatalf("offline image load checkpoint missing for %s on %s", imageRef, hostID)
			}
		}
	}

	// Check that wizard is locked and setup completed
	if !executor.IsLocked() {
		t.Fatal("expected setup wizard to be permanently locked after successful resume")
	}
	if _, err := os.Stat(filepath.Join(secretsDir, ".setup_locked")); os.IsNotExist(err) {
		t.Fatal(".setup_locked file must be written upon completion")
	}
}

// 7. Agentless Invariant & Credential Zeroization Tests
func TestSETUP04_AgentlessInvariantAndZeroization(t *testing.T) {
	ctx := context.Background()
	host := HostSpec{ID: "clean-host", IPAddress: "10.0.0.20", Roles: []string{"worker"}}

	// 7.1 Positive: clean host with no rogue agents
	mClean := newMockRemoteExecutor()
	mClean.commands["ps -ef"] = mockCmdResult{stdout: []byte("root 1 0 0 init\nroot 123 1 0 dockerd\n"), exitCode: 0}

	err := CleanupHostStaging(ctx, host, mClean, "/tmp/qubesight-staging-clean-host")
	if err != nil {
		t.Fatalf("expected clean host to pass agentless check, got: %v", err)
	}

	// 7.2 Negative: host contains lingering qubesight-agent
	mRogue := newMockRemoteExecutor()
	mRogue.commands["ps -ef"] = mockCmdResult{stdout: []byte("root 1 0 0 init\nroot 999 1 0 /usr/bin/qubesight-agent --bpf\n"), exitCode: 0}

	err = CleanupHostStaging(ctx, host, mRogue, "/tmp/qubesight-staging-clean-host")
	if !errors.Is(err, ErrAgentDetected) {
		t.Fatalf("expected ErrAgentDetected when permanent agent is present, got: %v", err)
	}

	// 7.3 Credential Zeroization: verify plaintext passwords and keys are erased from memory
	plan := DefaultDetailedSetupPlan()
	plan.AdminPassword = "SecretAdminPassword"
	plan.ClickHouse.Password = "SecretCHPassword"
	plan.Hosts = []HostSpec{
		{
			ID:           "h-1",
			SSHPassword:  "SSHPass123",
			SSHKey:       "PRIVATE KEY CONTENT",
			SudoPassword: "SudoSecret",
		},
	}

	plan.ZeroizeCredentials()

	if plan.AdminPassword != "" || plan.ClickHouse.Password != "" {
		t.Fatal("expected admin and clickhouse passwords to be zeroized")
	}
	if plan.Hosts[0].SSHPassword != "" || plan.Hosts[0].SSHKey != "" || plan.Hosts[0].SudoPassword != "" {
		t.Fatal("expected host SSH credentials and sudo passwords to be zeroized")
	}
}

// 8. SetupServer HTTP Endpoints Integration Test
func TestSETUP04_ServerEndpoints(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "setup04_srv_*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	secretsDir := filepath.Join(tempDir, "secrets")
	_ = os.MkdirAll(secretsDir, 0700)

	server, err := NewSetupServer("", "", secretsDir, nil)
	if err != nil {
		t.Fatalf("failed to create setup server: %v", err)
	}

	// Mock executor factory
	var probed *mockRemoteExecutor
	server.Executor.SetRemoteExecutorFactory(func(ctx context.Context, host HostSpec) (RemoteExecutor, error) {
		m := newMockRemoteExecutor()
		probed = m
		m.commands["sudo -n true"] = mockCmdResult{exitCode: 0}
		m.commands["cat /etc/os-release"] = mockCmdResult{stdout: []byte("ID=ubuntu\nVERSION_ID=\"24.04\"\n"), exitCode: 0}
		m.commands["uname -m"] = mockCmdResult{stdout: []byte("x86_64\n"), exitCode: 0}
		return m, nil
	})

	handler := server.Router()
	authCookie := issueSetupSession(t, server, handler)

	// 8.1 POST /api/hosts/probe without token -> 401 Unauthorized
	probeBody := []byte(`{"hosts": [{"id": "h1", "ip_address": "10.0.0.1", "roles": ["worker"]}]}`)
	reqNoAuth := httptest.NewRequest("POST", "/api/hosts/probe", bytes.NewReader(probeBody))
	recNoAuth := httptest.NewRecorder()
	handler.ServeHTTP(recNoAuth, reqNoAuth)
	if recNoAuth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 Unauthorized, got: %d", recNoAuth.Code)
	}

	// 8.2 POST /api/hosts/probe with valid token -> 200 OK with probe results
	reqAuth := httptest.NewRequest("POST", "/api/hosts/probe", bytes.NewReader(probeBody))
	reqAuth.AddCookie(authCookie)
	recAuth := httptest.NewRecorder()
	handler.ServeHTTP(recAuth, reqAuth)
	if recAuth.Code != http.StatusOK {
		t.Fatalf("expected 200 OK from /api/hosts/probe, got: %d (%s)", recAuth.Code, recAuth.Body.String())
	}

	var resp ProbeHostsResponse
	if err := json.Unmarshal(recAuth.Body.Bytes(), &resp); err != nil {
		t.Fatalf("failed to decode probe response: %v", err)
	}
	if !resp.Passed || len(resp.Results) != 1 || !resp.Results[0].Passed {
		t.Fatalf("expected host probe to pass, got response: %+v", resp)
	}
	if probed == nil {
		t.Fatal("host probe did not create a remote executor")
	}
	probed.mu.Lock()
	probeCommands := append([]string(nil), probed.executedCmds...)
	probed.mu.Unlock()
	for _, command := range probeCommands {
		if strings.Contains(command, "||") || strings.Contains(command, "grep") || strings.Contains(command, "echo '") {
			t.Fatalf("live /api/hosts/probe used an unbounded shell command: %q", command)
		}
	}

	// 8.3 Resume without a durable plan fails closed instead of acknowledging
	// an asynchronous operation that cannot run.
	reqResume := httptest.NewRequest("POST", "/api/plan/resume", nil)
	reqResume.AddCookie(authCookie)
	recResume := httptest.NewRecorder()
	handler.ServeHTTP(recResume, reqResume)
	if recResume.Code != http.StatusConflict || !strings.Contains(recResume.Body.String(), `"error":"resume_unavailable"`) {
		t.Fatalf("expected 409 resume_unavailable from /api/plan/resume, got: %d (%s)", recResume.Code, recResume.Body.String())
	}
}

func TestSETUP04_GeneratedStackReachesRemoteControlPlaneAndSharesGuardiumKey(t *testing.T) {
	plan := DefaultDetailedSetupPlan()
	plan.AdminPassword = "SecurePassword#2026"
	plan.DeploymentMode = DeploymentDistributed
	plan.Hosts = []HostSpec{
		{ID: "cp-host", IPAddress: "192.168.1.10", Roles: []string{"control-plane", "clickhouse"}},
		{ID: "ui-host", IPAddress: "192.168.1.13", Roles: []string{"ui"}},
		{ID: "worker-host", IPAddress: "192.168.1.12", Roles: []string{"worker"}},
	}
	if err := plan.Validate(); err != nil {
		t.Fatal(err)
	}
	plan.ClickHouse.Password = "bundled-admin-secret"
	plan.ClickHouse.RuntimePassword = "runtime-secret"
	secrets := HostDeploymentSecrets{Cluster: "cluster-secret-0123456789", MetadataAdmin: "meta-admin", MetadataRuntime: "meta-runtime", GuardiumKey: "guardium-key-0123456789abcdef"}

	uiCompose, uiEnv, err := GenerateHostComposeSpec(plan, plan.Hosts[1], secrets)
	if err != nil {
		t.Fatal(err)
	}
	// The UI routes /api requests to "control-plane:8080"; this must resolve to the control-plane on another host.
	if !strings.Contains(uiCompose, "extra_hosts:") || !strings.Contains(uiCompose, `- "control-plane:192.168.1.10"`) {
		t.Fatalf("uzak control-plane için UI extra_hosts bekleniyordu:\n%s", uiCompose)
	}
	if !strings.Contains(uiCompose, `HOSTNAME: "0.0.0.0"`) {
		t.Fatalf("UI 127.0.0.1 sağlık denetimi için tüm arayüzlerde dinlemeli:\n%s", uiCompose)
	}
	if strings.Contains(uiEnv, "GUARDIUM_SECRET_KEY") {
		t.Fatal("UI hostu şifreleme anahtarını almamalı")
	}

	cpCompose, cpEnv, err := GenerateHostComposeSpec(plan, plan.Hosts[0], secrets)
	if err != nil {
		t.Fatal(err)
	}
	workerCompose, workerEnv, err := GenerateHostComposeSpec(plan, plan.Hosts[2], secrets)
	if err != nil {
		t.Fatal(err)
	}
	for name, generated := range map[string]struct{ compose, env string }{"control-plane": {cpCompose, cpEnv}, "worker": {workerCompose, workerEnv}} {
		if !strings.Contains(generated.compose, `GUARDIUM_SECRET_KEY: "${GUARDIUM_SECRET_KEY}"`) || !strings.Contains(generated.env, "GUARDIUM_SECRET_KEY=guardium-key-0123456789abcdef") {
			t.Fatalf("%s aynı GUARDIUM_SECRET_KEY'i almalı:\n%s\n%s", name, generated.compose, generated.env)
		}
		if strings.Contains(generated.compose, "guardium-key-0123456789abcdef") {
			t.Fatalf("%s compose dosyası anahtarı doğrudan içermemeli", name)
		}
	}

	// UI on the same host as the CP: the name already resolves in the same compose network, so extra_hosts is not added.
	plan.Hosts = []HostSpec{
		{ID: "cp-host", IPAddress: "192.168.1.10", Roles: []string{"control-plane", "ui"}},
		{ID: "worker-host", IPAddress: "192.168.1.12", Roles: []string{"worker", "clickhouse"}},
	}
	sameHostCompose, _, err := GenerateHostComposeSpec(plan, plan.Hosts[0], secrets)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(sameHostCompose, "extra_hosts:") {
		t.Fatalf("aynı hostta extra_hosts gerekmez:\n%s", sameHostCompose)
	}

	// If no key is given, no variable is written (the old behavior is preserved).
	noKeyCompose, noKeyEnv, err := GenerateHostComposeSpec(plan, plan.Hosts[0], HostDeploymentSecrets{Cluster: "c", MetadataAdmin: "a", MetadataRuntime: "r"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(noKeyCompose, "GUARDIUM_SECRET_KEY") || strings.Contains(noKeyEnv, "GUARDIUM_SECRET_KEY") {
		t.Fatal("anahtar yokken GUARDIUM_SECRET_KEY yazılmamalı")
	}
}

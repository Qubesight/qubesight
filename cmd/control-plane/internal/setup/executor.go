// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// SetupOperation is the complete set of remote operations that the setup
// executor may request. Raw shell text is intentionally not part of this API.
type SetupOperation string

const (
	SetupOperationSudoCheck     SetupOperation = "sudo_check"
	SetupOperationOSRelease     SetupOperation = "os_release"
	SetupOperationArchitecture  SetupOperation = "architecture"
	SetupOperationDiskFree      SetupOperation = "disk_free"
	SetupOperationPortCheck     SetupOperation = "port_check"
	SetupOperationComposeUp     SetupOperation = "compose_up"
	SetupOperationComposeDown   SetupOperation = "compose_down"
	SetupOperationDockerLoad    SetupOperation = "docker_load"
	SetupOperationImageInspect  SetupOperation = "image_inspect"
	SetupOperationSecureInit    SetupOperation = "secure_init_permissions"
	SetupOperationClickHouseRun SetupOperation = "clickhouse_runtime_provision"
	SetupOperationRemoveStaging SetupOperation = "remove_staging"
	SetupOperationProcessList   SetupOperation = "process_list"
)

var (
	ErrUnknownSetupOperation  = errors.New("unknown setup operation")
	ErrSetupArgumentInjection = errors.New("setup operation argument rejected")
	ErrSetupOperationTimeout  = errors.New("setup operation timed out")
	ErrSetupOperationCanceled = errors.New("setup operation canceled")
)

const (
	defaultSetupOperationTimeout = 30 * time.Second
	maxSetupOperationOutput      = 64 * 1024
	setupExecutionPlanFileName   = ".setup_execution_plan.json"
)

// BoundedOperationResult contains sanitized, size-limited remote output.
// Callers never receive the raw output from a remote operation.
type BoundedOperationResult struct {
	Stdout   []byte
	Stderr   []byte
	ExitCode int
}

// BoundedOperationExecutor translates typed setup operations into fixed
// commands. It is the only command path used by PrivilegedExecutor.
type BoundedOperationExecutor struct {
	remote  RemoteExecutor
	timeout time.Duration
}

// NewBoundedOperationExecutor creates an allowlisted remote operation runner.
func NewBoundedOperationExecutor(remote RemoteExecutor, timeout time.Duration) *BoundedOperationExecutor {
	if timeout <= 0 {
		timeout = defaultSetupOperationTimeout
	}
	return &BoundedOperationExecutor{remote: remote, timeout: timeout}
}

// NewAllowlistedOperationExecutor is a descriptive alias for callers that
// want to make the allowlist boundary explicit.
func NewAllowlistedOperationExecutor(remote RemoteExecutor, timeout time.Duration) *BoundedOperationExecutor {
	return NewBoundedOperationExecutor(remote, timeout)
}

// Execute runs one known operation. A string containing a shell command is
// therefore an unknown operation and is rejected before any remote call.
func (e *BoundedOperationExecutor) Execute(ctx context.Context, operation SetupOperation, args ...string) (BoundedOperationResult, error) {
	command, err := buildSetupOperationCommand(operation, args...)
	if err != nil {
		return BoundedOperationResult{ExitCode: -1}, err
	}
	if e == nil || e.remote == nil {
		return BoundedOperationResult{ExitCode: -1}, errors.New("setup operation executor has no remote")
	}
	if err := ctx.Err(); err != nil {
		return BoundedOperationResult{ExitCode: -1}, setupOperationContextError(operation, err)
	}

	opCtx, cancel := context.WithTimeout(ctx, e.timeout)
	defer cancel()

	type rawResult struct {
		stdout   []byte
		stderr   []byte
		exitCode int
		err      error
	}
	resultCh := make(chan rawResult, 1)
	go func() {
		stdout, stderr, exitCode, runErr := e.remote.Execute(opCtx, command)
		resultCh <- rawResult{stdout: stdout, stderr: stderr, exitCode: exitCode, err: runErr}
	}()

	select {
	case result := <-resultCh:
		sanitized := BoundedOperationResult{
			Stdout:   sanitizeSetupOutput(result.stdout),
			Stderr:   sanitizeSetupOutput(result.stderr),
			ExitCode: result.exitCode,
		}
		if result.err != nil {
			if errors.Is(result.err, context.Canceled) || errors.Is(result.err, context.DeadlineExceeded) {
				return sanitized, setupOperationContextError(operation, result.err)
			}
			return sanitized, newRedactedSetupError(fmt.Sprintf("setup operation %s failed", operation), result.err)
		}
		return sanitized, nil
	case <-opCtx.Done():
		return BoundedOperationResult{ExitCode: -1}, setupOperationContextError(operation, opCtx.Err())
	}
}

func setupOperationContextError(operation SetupOperation, cause error) error {
	if errors.Is(cause, context.Canceled) {
		return newRedactedSetupError(
			fmt.Sprintf("setup operation %s canceled", operation),
			errors.Join(ErrSetupOperationCanceled, context.Canceled),
		)
	}
	return newRedactedSetupError(
		fmt.Sprintf("setup operation %s timed out", operation),
		errors.Join(ErrSetupOperationTimeout, context.DeadlineExceeded),
	)
}

func buildSetupOperationCommand(operation SetupOperation, args ...string) (string, error) {
	requireNoArgs := func() error {
		if len(args) != 0 {
			return fmt.Errorf("%w: operation does not accept arguments", ErrSetupArgumentInjection)
		}
		return nil
	}

	switch operation {
	case SetupOperationSudoCheck:
		if err := requireNoArgs(); err != nil {
			return "", err
		}
		return "sudo -n true", nil
	case SetupOperationOSRelease:
		if err := requireNoArgs(); err != nil {
			return "", err
		}
		return "cat /etc/os-release", nil
	case SetupOperationArchitecture:
		if err := requireNoArgs(); err != nil {
			return "", err
		}
		return "uname -m", nil
	case SetupOperationDiskFree:
		if err := requireNoArgs(); err != nil {
			return "", err
		}
		return "df -B1 /tmp", nil
	case SetupOperationProcessList:
		if err := requireNoArgs(); err != nil {
			return "", err
		}
		return "ps -ef", nil
	case SetupOperationPortCheck:
		if len(args) != 1 {
			return "", fmt.Errorf("%w: port check requires exactly one port", ErrSetupArgumentInjection)
		}
		port, err := parseSetupPort(args[0])
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("ss -tlnH sport = :%d", port), nil
	case SetupOperationComposeUp, SetupOperationComposeDown, SetupOperationRemoveStaging:
		if len(args) != 1 || !isSafeSetupStagingDir(args[0]) {
			return "", fmt.Errorf("%w: unsafe staging directory", ErrSetupArgumentInjection)
		}
		stagingDir := args[0]
		switch operation {
		case SetupOperationComposeUp:
			return fmt.Sprintf("sudo -n docker compose --env-file %s/.env -f %s/docker-compose.yml up -d --remove-orphans", stagingDir, stagingDir), nil
		case SetupOperationComposeDown:
			return fmt.Sprintf("sudo -n docker compose --env-file %s/.env -f %s/docker-compose.yml down --remove-orphans", stagingDir, stagingDir), nil
		default:
			return fmt.Sprintf("sudo -n rm -rf -- %s", stagingDir), nil
		}
	case SetupOperationDockerLoad:
		if len(args) != 2 || !isSafeSetupStagingDir(args[0]) || !safeSetupFilename(args[1], ".tar") {
			return "", fmt.Errorf("%w: unsafe image archive", ErrSetupArgumentInjection)
		}
		return fmt.Sprintf("sudo -n docker load --input %s/images/%s", args[0], args[1]), nil
	case SetupOperationImageInspect:
		if len(args) != 1 || !safeContainerImageReference(args[0]) {
			return "", fmt.Errorf("%w: unsafe image reference", ErrSetupArgumentInjection)
		}
		return fmt.Sprintf("sudo -n docker image inspect --format '{{.Id}}' %s", args[0]), nil
	case SetupOperationSecureInit:
		if len(args) != 2 || !isSafeSetupStagingDir(args[0]) {
			return "", fmt.Errorf("%w: unsafe init payload path", ErrSetupArgumentInjection)
		}
		switch args[1] {
		case "metadata":
			return fmt.Sprintf("sudo -n chown -R 70:70 %s/metadata_init && sudo -n chmod 0700 %s/metadata_init && sudo -n chmod 0600 %s/metadata_init/01_runtime_role.sql", args[0], args[0], args[0]), nil
		case "clickhouse":
			return fmt.Sprintf("sudo -n chown -R 101:101 %s/clickhouse_init && sudo -n chmod 0700 %s/clickhouse_init && sudo -n chmod 0600 %s/clickhouse_init/01_schema.sql %s/clickhouse_init/02_runtime_user.sql", args[0], args[0], args[0], args[0]), nil
		default:
			return "", fmt.Errorf("%w: unknown init payload role", ErrSetupArgumentInjection)
		}
	case SetupOperationClickHouseRun:
		if len(args) != 1 || !isSafeSetupStagingDir(args[0]) {
			return "", fmt.Errorf("%w: unsafe ClickHouse provisioning path", ErrSetupArgumentInjection)
		}
		// The official image exposes its temporary initialization server before
		// entrypoint has replaced PID 1 with the final clickhouse-server process.
		// Waiting for that replacement avoids an exit-137 race where entrypoint
		// stops the temporary server while this provisioning client is running.
		return fmt.Sprintf(`sudo -n docker compose --env-file %s/.env -f %s/docker-compose.yml exec -T clickhouse sh -ec 'for i in $(seq 1 60); do if grep -aq clickhouse-server /proc/1/cmdline && clickhouse-client --user "$CLICKHOUSE_USER" --password "$CLICKHOUSE_PASSWORD" --query "SELECT 1" >/dev/null 2>&1; then exec clickhouse-client --user "$CLICKHOUSE_USER" --password "$CLICKHOUSE_PASSWORD" --multiquery < /docker-entrypoint-initdb.d/02_runtime_user.sql; fi; sleep 2; done; exit 1'`, args[0], args[0]), nil
	default:
		// Do not echo the caller-provided operation. Although it is typed, the
		// boundary still accepts a string conversion and that string may contain
		// shell text or secrets.
		return "", ErrUnknownSetupOperation
	}
}

func safeSetupFilename(name, suffix string) bool {
	if name == "" || filepath.Base(name) != name || !strings.HasSuffix(name, suffix) {
		return false
	}
	for _, r := range name {
		if !(r == '-' || r == '_' || r == '.' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

func safeContainerImageReference(ref string) bool {
	if ref == "" || strings.Contains(ref, "..") {
		return false
	}
	for _, r := range ref {
		if !(r == '/' || r == ':' || r == '-' || r == '_' || r == '.' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

func parseSetupPort(raw string) (int, error) {
	if raw == "" || strings.TrimSpace(raw) != raw {
		return 0, fmt.Errorf("%w: invalid port", ErrSetupArgumentInjection)
	}
	port, err := strconv.Atoi(raw)
	if err != nil || port < 1 || port > 65535 {
		return 0, fmt.Errorf("%w: invalid port", ErrSetupArgumentInjection)
	}
	return port, nil
}

func isSafeSetupStagingDir(path string) bool {
	if !strings.HasPrefix(path, "/tmp/qubesight-staging-") || strings.Contains(path, "..") {
		return false
	}
	name := strings.TrimPrefix(path, "/tmp/qubesight-staging-")
	if name == "" {
		return false
	}
	for _, r := range name {
		if !(r == '-' || r == '_' || r == '.' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

func sanitizeSetupOutput(output []byte) []byte {
	sanitized := []byte(RedactSecrets(string(output)))
	if len(sanitized) <= maxSetupOperationOutput {
		return sanitized
	}
	marker := []byte("\n[REDACTED_OUTPUT_TRUNCATED]")
	truncated := make([]byte, 0, maxSetupOperationOutput)
	truncated = append(truncated, sanitized[:maxSetupOperationOutput-len(marker)]...)
	truncated = append(truncated, marker...)
	return truncated
}

type redactedSetupError struct {
	message string
	cause   error
}

func (e *redactedSetupError) Error() string { return e.message }
func (e *redactedSetupError) Unwrap() error { return e.cause }

func newRedactedSetupError(prefix string, err error) error {
	if err == nil {
		return errors.New(RedactSecrets(prefix))
	}
	return &redactedSetupError{
		message: RedactSecrets(fmt.Sprintf("%s: %v", prefix, err)),
		cause:   safeSetupErrorCause(err),
	}
}

// safeSetupErrorCause preserves only package/context sentinels for errors.Is.
// The remote error itself is intentionally never exposed through Unwrap: SSH
// and transport errors can contain command text, credentials, or host data.
func safeSetupErrorCause(err error) error {
	known := []error{
		ErrUnknownSetupOperation,
		ErrSetupArgumentInjection,
		ErrSetupOperationTimeout,
		ErrSetupOperationCanceled,
		context.Canceled,
		context.DeadlineExceeded,
	}
	causes := make([]error, 0, len(known))
	for _, sentinel := range known {
		if errors.Is(err, sentinel) {
			causes = append(causes, sentinel)
		}
	}
	return errors.Join(causes...)
}

// ExecutionStatus represents lifecycle state of setup plan application.
type ExecutionStatus string

const (
	StatusIdle      ExecutionStatus = "idle"
	StatusRunning   ExecutionStatus = "running"
	StatusCompleted ExecutionStatus = "completed"
	StatusFailed    ExecutionStatus = "failed"
	StatusLocked    ExecutionStatus = "locked"
)

// JournalEvent records a single execution step progress entry.
type JournalEvent struct {
	Timestamp       time.Time `json:"timestamp"`
	Step            string    `json:"step"`
	Status          string    `json:"status"` // "running", "done", "error"
	Message         string    `json:"message"`
	ProgressPercent int       `json:"progress_percent"`
}

// PrivilegedExecutor executes the strictly bounded setup operations.
type PrivilegedExecutor struct {
	mu            sync.RWMutex
	state         ExecutionStatus
	currentStep   string
	percent       int
	events        []JournalEvent
	secretsDir    string
	outputConfig  string
	plan          *DetailedSetupPlan
	leaseOwner    string
	journal       *DurableJournal
	execFactory   RemoteExecutorFactory
	healthChecker func(ctx context.Context, plan *DetailedSetupPlan) error
	stagingDirs   map[string]string
	restoreErr    error
	bundleDir     string
	trustedKey    ed25519.PublicKey

	// In a single-host install, whether the services are really installed on this machine (nil/disabled: only the configuration is prepared).
	localDeploy     *LocalDeployOptions
	consoleURL      string
	servicesStarted bool
	// rollingBack is true while a rollback is in progress; Resume is rejected during that time (to avoid a race with a concurrent compose up/down).
	rollingBack bool
}

// SetOfflineBundle binds the already downloaded air-gapped release bundle to
// the distributed executor. Image archives are verified before SFTP transfer.
func (e *PrivilegedExecutor) SetOfflineBundle(bundleDir string, trustedKey ed25519.PublicKey) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.bundleDir = filepath.Clean(bundleDir)
	e.trustedKey = append(ed25519.PublicKey(nil), trustedKey...)
}

// sqlStringLiteral returns a PostgreSQL string literal for generated offline
// scripts. Plans are validated before execution, but generated SQL must remain
// safe even if a caller reaches this package without the HTTP validation path.
func sqlStringLiteral(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "''") + "'"
}

// NewPrivilegedExecutor initializes the execution engine.
func NewPrivilegedExecutor(secretsDir, outputConfig string) *PrivilegedExecutor {
	if secretsDir == "" {
		secretsDir = "./secrets"
	}
	if outputConfig == "" {
		outputConfig = "./qubesight.conf"
	}
	journalPath := filepath.Join(secretsDir, "deployment_journal.json")
	journal, journalErr := LoadOrCreateJournal(journalPath)

	initialState := StatusIdle
	lockPath := filepath.Join(secretsDir, ".setup_locked")
	locked := false
	if _, err := os.Stat(lockPath); err == nil {
		initialState = StatusLocked
		locked = true
	}

	var restoredPlan *DetailedSetupPlan
	var restoreErr error
	if journalErr != nil {
		restoreErr = fmt.Errorf("failed to load deployment journal: %w", journalErr)
	} else if !locked {
		restoredPlan, restoreErr = loadPersistedSetupPlan(filepath.Join(secretsDir, setupExecutionPlanFileName))
		if restoreErr != nil && !errors.Is(restoreErr, os.ErrNotExist) {
			initialState = StatusFailed
		}
		if errors.Is(restoreErr, os.ErrNotExist) {
			restoreErr = nil
		}
		if restoredPlan != nil {
			initialState = StatusFailed
		}
	}

	consoleURL, servicesStarted := "", false
	if locked {
		// So that the UI address (qubesight.conf) is not lost even if the wizard is restarted after the install completes.
		if data, readErr := os.ReadFile(outputConfig); readErr == nil {
			values := ParseEnvFile(data)
			consoleURL = values["CONSOLE_URL"]
			servicesStarted = values["DEPLOY_MODE_RUNTIME"] == "local-compose"
		}
	}

	return &PrivilegedExecutor{
		consoleURL:      consoleURL,
		servicesStarted: servicesStarted,
		state:           initialState,
		secretsDir:      secretsDir,
		outputConfig:    outputConfig,
		events:          make([]JournalEvent, 0),
		journal:         journal,
		plan:            restoredPlan,
		restoreErr:      restoreErr,
		stagingDirs:     make(map[string]string),
		execFactory: func(ctx context.Context, host HostSpec) (RemoteExecutor, error) {
			return NewSSHRemoteExecutor(ctx, host)
		},
		healthChecker: func(ctx context.Context, plan *DetailedSetupPlan) error {
			if os.Getenv("ALLOW_TEST_OS") == "1" {
				return nil
			}
			return CheckInterServiceHealth(ctx, plan)
		},
	}
}

func loadPersistedSetupPlan(planPath string) (*DetailedSetupPlan, error) {
	if err := enforcePrivateFilePermissions(planPath); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(planPath)
	if err != nil {
		return nil, err
	}
	var plan DetailedSetupPlan
	if err := json.Unmarshal(data, &plan); err != nil {
		return nil, fmt.Errorf("invalid persisted setup plan: %w", err)
	}
	if plan.PlanHash == "" || plan.AdminPassword != "" || plan.AdminPasswordHash == "" {
		return nil, errors.New("persisted setup plan is incomplete or contains a plaintext administrator password")
	}
	return &plan, nil
}

func persistSetupPlan(planPath string, plan *DetailedSetupPlan) error {
	if plan == nil || plan.PlanHash == "" {
		return errors.New("validated setup plan is required")
	}
	copyPlan := plan.Clone()
	copyPlan.AdminPassword = ""
	data, err := json.Marshal(copyPlan)
	if err != nil {
		return err
	}
	tmpPath := fmt.Sprintf("%s.tmp.%d", planPath, time.Now().UnixNano())
	if err := os.WriteFile(tmpPath, append(data, '\n'), DefaultSecretFilePerm); err != nil {
		return err
	}
	if err := os.Chmod(tmpPath, DefaultSecretFilePerm); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, planPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return enforcePrivateFilePermissions(planPath)
}

// AcquireLeaseIfNeeded reports whether the caller acquired a new execution
// lease. Replaying an identical request is intentionally idempotent, but it
// must not start a second ExecutePlan goroutine for the same mutable plan.
func (e *PrivilegedExecutor) AcquireLeaseIfNeeded(plan *DetailedSetupPlan, ownerID string) (bool, error) {
	return e.acquireLease(plan, ownerID)
}

func (e *PrivilegedExecutor) acquireLease(plan *DetailedSetupPlan, ownerID string) (bool, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if plan == nil || plan.PlanHash == "" {
		return false, errors.New("validated setup plan is required")
	}
	if e.state == StatusLocked || fileExists(filepath.Join(e.secretsDir, ".setup_locked")) {
		e.state = StatusLocked
		return false, errors.New("setup wizard is locked; execution prohibited")
	}
	if e.restoreErr != nil {
		return false, e.restoreErr
	}
	if e.state == StatusRunning {
		if e.leaseOwner == ownerID && e.plan != nil && e.plan.PlanHash == plan.PlanHash {
			return false, nil // Idempotent: identical plan lease already held by same owner
		}
		return false, fmt.Errorf("an installation is already in progress (lease held by %s)", e.leaseOwner)
	}
	if e.state == StatusCompleted {
		if e.plan != nil && e.plan.PlanHash == plan.PlanHash {
			return false, nil // Idempotent: identical plan already completed
		}
		return false, errors.New("setup wizard is completed and locked; cannot apply different plan")
	}

	e.state = StatusRunning
	// Keep executor-owned credentials separate from the HTTP layer's plan
	// pointer. Finalization zeroizes this copy while status can safely snapshot
	// it under e.mu.
	e.plan = plan.Clone()
	if err := persistSetupPlan(filepath.Join(e.secretsDir, setupExecutionPlanFileName), e.plan); err != nil {
		e.plan = nil
		e.state = StatusFailed
		return false, fmt.Errorf("failed to persist resumable setup plan: %w", err)
	}
	e.leaseOwner = ownerID
	e.currentStep = "initializing"
	e.percent = 5
	e.appendEventLocked("bootstrap", "running", "Acquired setup execution lease. Starting bounded bootstrap sequence.", 5)
	return true, nil
}

// PrepareResume validates and acquires the restart execution lease without
// performing work. HTTP callers use it before acknowledging a resume request,
// then start ExecutePlan asynchronously.
func (e *PrivilegedExecutor) PrepareResume() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.state == StatusLocked || fileExists(filepath.Join(e.secretsDir, ".setup_locked")) {
		e.state = StatusLocked
		return errors.New("setup wizard is locked; execution prohibited")
	}
	if e.restoreErr != nil {
		return e.restoreErr
	}
	if e.plan == nil {
		return errors.New("no persisted setup plan is available to resume")
	}
	if e.state == StatusRunning {
		return errors.New("setup execution is already running")
	}
	if e.rollingBack {
		return errors.New("a rollback of the failed run is still in progress; retry in a few seconds")
	}
	e.state = StatusRunning
	e.currentStep = "resuming"
	e.appendEventLocked("resume", "running", "Resuming deployment execution from durable journal...", e.percent)
	return nil
}

// executionStep defines a single step that ExecutePlan runs.
type executionStep struct {
	name    string
	pct     int
	fn      func(ctx context.Context, p *DetailedSetupPlan) error
	message string
}

// singleHostDeploySteps are the steps that really install the services on this machine for a single-host + bundled ClickHouse plan.
func (e *PrivilegedExecutor) singleHostDeploySteps() []executionStep {
	return []executionStep{
		{name: "validate_environment", pct: 10, fn: e.stepValidateLocalEnvironment, message: "Environment preflight passed; Docker and Docker Compose v2 are available."},
		{name: "generate_secrets", pct: 20, fn: e.stepGenerateSecrets, message: "CSPRNG database credentials and admin password hash stored with 0600 permissions."},
		{name: "stage_stack", pct: 30, fn: e.stepStageStack, message: "Service stack and private environment (0600) written; credentials stay on this host."},
		{name: "load_images", pct: 45, fn: e.stepLoadLocalImages, message: "Service images verified and loaded."},
		{name: "deploy_stack", pct: 65, fn: e.stepDeployStack, message: "All services started with Docker Compose."},
		{name: "verify_health", pct: 90, fn: e.stepVerifyStack, message: "Every service is healthy; the API and the console answer."},
		{name: "ingest_vip", pct: 93, fn: e.stepIngestVIP, message: "Ingest virtual IP applied (if requested) and the log port answers through it."},
		{name: "install_profile", pct: 94, fn: e.stepInstallProfile, message: "Install settings recorded in PostgreSQL (part of the configuration backup)."},
		{name: "backup_destination", pct: 94, fn: e.stepBackupDestination, message: "Backup location saved (SFTP: the server key was confirmed and the password went to the control plane over standard input)."},
		{name: "emit_configuration", pct: 95, fn: e.stepEmitConfiguration, message: "Production configuration written with masked secrets."},
		{name: "finalize_and_lock", pct: 100, fn: e.stepFinalizeAndLock, message: "Setup completed: all services are running and the wizard is permanently locked."},
	}
}

// ExecutePlan runs the bounded steps asynchronously.
func (e *PrivilegedExecutor) ExecutePlan(ctx context.Context) error {
	e.mu.RLock()
	plan := e.plan
	state := e.state
	restoreErr := e.restoreErr
	e.mu.RUnlock()

	if restoreErr != nil {
		return restoreErr
	}
	if state == StatusLocked || fileExists(filepath.Join(e.secretsDir, ".setup_locked")) {
		return errors.New("setup wizard is locked; privileged executor disabled")
	}
	if state != StatusRunning {
		return errors.New("setup execution lease is not active")
	}
	if plan == nil {
		return errors.New("no plan loaded for execution")
	}

	type stepDef = executionStep

	var steps []stepDef

	if plan.DeploymentMode == DeploymentDistributed {
		steps = []stepDef{
			{
				name:    "validate_environment",
				pct:     15,
				fn:      e.stepValidateDistributedEnvironment,
				message: "Multi-host preflight checks (SSH key, non-interactive sudo, OS/arch, disk, ports) passed.",
			},
			{
				name:    "generate_secrets",
				pct:     30,
				fn:      e.stepGenerateSecrets,
				message: "CSPRNG database credentials and cluster secrets generated with 0600 permissions.",
			},
			{
				name:    "stage_distributed_payloads",
				pct:     50,
				fn:      e.stepStageDistributedPayloads,
				message: "Role-tailored Docker Compose and configuration files transferred securely over SFTP.",
			},
			{
				name:    "deploy_distributed_services",
				pct:     75,
				fn:      e.stepDeployDistributedServices,
				message: "Multi-host Docker services deployed and schemas provisioned without data loss.",
			},
			{
				name:    "verify_distributed_health",
				pct:     85,
				fn:      e.stepVerifyDistributedHealth,
				message: "Inter-service network reachability and health checks verified across all hosts.",
			},
			{
				name:    "emit_configuration",
				pct:     95,
				fn:      e.stepEmitConfiguration,
				message: "Production configuration written with masked secrets.",
			},
			{
				name:    "finalize_and_lock",
				pct:     100,
				fn:      e.stepFinalizeAndLock,
				message: "Setup completed successfully. Remote staging cleaned, agentless verified, wizard locked.",
			},
		}
	} else if e.localDeployApplies(plan) {
		steps = e.singleHostDeploySteps()
	} else {
		steps = []stepDef{
			{
				name:    "validate_environment",
				pct:     15,
				fn:      e.stepValidateEnvironment,
				message: "Environment preflight and port isolation verified.",
			},
			{
				name:    "generate_secrets",
				pct:     35,
				fn:      e.stepGenerateSecrets,
				message: "CSPRNG database credentials and admin password hash stored with 0600 permissions.",
			},
			{
				name:    "provision_metadata_db",
				pct:     60,
				fn:      e.stepProvisionMetadata,
				message: "Internal PostgreSQL metadata schema prepared; host port remains unexposed.",
			},
			{
				name:    "configure_clickhouse",
				pct:     80,
				fn:      e.stepConfigureClickHouse,
				message: "ClickHouse tenant namespace and audit storage schema initialized.",
			},
			{
				name:    "emit_configuration",
				pct:     95,
				fn:      e.stepEmitConfiguration,
				message: "Production configuration written with masked secrets.",
			},
			{
				name:    "finalize_and_lock",
				pct:     100,
				fn:      e.stepFinalizeAndLock,
				message: "Setup configuration prepared and wizard locked. No services were started by this run; start them with the generated configuration.",
			},
		}
	}

	for _, step := range steps {
		select {
		case <-ctx.Done():
			e.recordFailure(step.name, ctx.Err())
			return ctx.Err()
		default:
		}

		if step.name != "finalize_and_lock" && e.journal != nil && e.journal.IsStepCompleted(plan.PlanHash, "cluster", step.name) {
			e.updateStep(step.name, "done", fmt.Sprintf("Recovered completed step from durable journal: %s.", step.name), step.pct)
			continue
		}

		e.updateStep(step.name, "running", fmt.Sprintf("Executing step: %s...", step.name), step.pct)

		if err := step.fn(ctx, plan); err != nil {
			// The error is recorded FIRST: the rollback (compose down) can take seconds and the UI stops polling when it sees the "failed" state;
			// the real error message must be visible before the rollback finishes.
			e.recordFailure(step.name, err)
			_ = e.SafeRollback(ctx, plan, step.name)
			return err
		}
		if e.journal != nil {
			if err := e.journal.RecordStep(plan.PlanHash, "cluster", step.name, "completed", step.message); err != nil {
				e.recordFailure(step.name, err)
				return fmt.Errorf("failed to persist setup checkpoint %s: %w", step.name, err)
			}
		}

		e.updateStep(step.name, "done", step.message, step.pct)
	}

	e.mu.Lock()
	e.state = StatusLocked
	e.currentStep = "completed"
	e.percent = 100
	e.leaseOwner = ""
	e.mu.Unlock()

	return nil
}

func (e *PrivilegedExecutor) stepValidateEnvironment(ctx context.Context, p *DetailedSetupPlan) error {
	results := RunPreflightChecks(ctx, e.secretsDir)
	for _, r := range results {
		if !r.Passed {
			return fmt.Errorf("preflight check failed: %s - %s", r.Name, r.Description)
		}
	}
	return nil
}

func (e *PrivilegedExecutor) stepGenerateSecrets(ctx context.Context, p *DetailedSetupPlan) error {
	adminSecretPath := filepath.Join(e.secretsDir, "metadata_db_password")
	appSecretPath := filepath.Join(e.secretsDir, "metadata_db_app_password")
	clusterSecretPath := filepath.Join(e.secretsDir, "cluster_secret")
	clickHouseAdminSecretPath := filepath.Join(e.secretsDir, "clickhouse_admin_password")
	clickHouseRuntimeSecretPath := filepath.Join(e.secretsDir, "clickhouse_runtime_password")

	if _, _, err := EnsureSecretFile(adminSecretPath); err != nil {
		return fmt.Errorf("failed to generate metadata admin secret: %w", err)
	}
	if _, _, err := EnsureSecretFile(appSecretPath); err != nil {
		return fmt.Errorf("failed to generate metadata app secret: %w", err)
	}
	if _, _, err := EnsureSecretFile(clusterSecretPath); err != nil {
		return fmt.Errorf("failed to generate cluster secret: %w", err)
	}
	if p.ClickHouse.Mode == ClickHouseBundled {
		clickHouseAdminPassword, _, err := EnsureSecretFile(clickHouseAdminSecretPath)
		if err != nil {
			return fmt.Errorf("failed to generate ClickHouse admin secret: %w", err)
		}
		p.ClickHouse.Password = clickHouseAdminPassword
	}
	clickHouseRuntimePassword, _, err := EnsureSecretFile(clickHouseRuntimeSecretPath)
	if err != nil {
		return fmt.Errorf("failed to generate ClickHouse runtime secret: %w", err)
	}
	p.ClickHouse.RuntimePassword = clickHouseRuntimePassword

	// Store admin password hash in secrets directory
	adminHashPath := filepath.Join(e.secretsDir, "admin_password_hash")
	if err := os.WriteFile(adminHashPath, []byte(p.AdminPasswordHash), 0600); err != nil {
		return fmt.Errorf("failed to persist administrator password hash: %w", err)
	}

	return nil
}

func (e *PrivilegedExecutor) stepProvisionMetadata(ctx context.Context, p *DetailedSetupPlan) error {
	// Internal PostgreSQL bootstrap contract:
	// Host port 5432 is strictly private; schema initialization files written to volume
	metaDir := filepath.Join(e.secretsDir, "metadata_init")
	if err := os.MkdirAll(metaDir, 0700); err != nil {
		return fmt.Errorf("failed to create metadata init directory: %w", err)
	}

	// 1. Roles and Database
	initSQLPath := filepath.Join(metaDir, "01_init.sql")
	initSQL := fmt.Sprintf(`-- Automated Internal PostgreSQL Initialization
DO $$
BEGIN
   IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = '%s') THEN
      CREATE USER %s WITH PASSWORD '***';
   END IF;
END
$$;
CREATE DATABASE %s OWNER %s;
GRANT ALL PRIVILEGES ON DATABASE %s TO %s;
`, DefaultRuntimeUser, DefaultRuntimeUser, DefaultMetadataDB, DefaultRuntimeUser, DefaultMetadataDB, DefaultRuntimeUser)

	if err := os.WriteFile(initSQLPath, []byte(initSQL), 0600); err != nil {
		return err
	}

	// 2. Canonical Schema (schema_migrations, metadata_assets, checkpoints, quarantine, users)
	schemaSQLPath := filepath.Join(metaDir, "02_schema.sql")
	schemaSQL := `CREATE TABLE IF NOT EXISTS schema_migrations (
    version INT PRIMARY KEY,
    name VARCHAR(255) NOT NULL,
    applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS metadata_assets (
    id VARCHAR(64) PRIMARY KEY,
    name VARCHAR(255) NOT NULL,
    source_type VARCHAR(64) NOT NULL,
    source_id VARCHAR(128) NOT NULL,
    engine VARCHAR(64) NOT NULL,
    host VARCHAR(255) NOT NULL,
    port INT NOT NULL,
    db_name VARCHAR(255) NOT NULL,
    environment VARCHAR(64) NOT NULL DEFAULT 'production',
    tags JSONB NOT NULL DEFAULT '[]'::jsonb,
    status VARCHAR(64) NOT NULL DEFAULT 'active',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS metadata_checkpoints (
    source_id VARCHAR(128) NOT NULL,
    stream_or_topic VARCHAR(255) NOT NULL DEFAULT '',
    partition_or_shard VARCHAR(128) NOT NULL DEFAULT '',
    sequence_number VARCHAR(255) NOT NULL DEFAULT '',
    offset_pos BIGINT NOT NULL DEFAULT 0,
    consumer_id VARCHAR(128) NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (source_id, stream_or_topic, partition_or_shard)
);

CREATE TABLE IF NOT EXISTS users (
    id VARCHAR(64) PRIMARY KEY,
    username VARCHAR(128) UNIQUE NOT NULL,
    password_hash VARCHAR(255) NOT NULL,
    role VARCHAR(32) NOT NULL DEFAULT 'admin',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
`
	if err := os.WriteFile(schemaSQLPath, []byte(schemaSQL), 0600); err != nil {
		return err
	}

	// 3. Admin Seeding (Idempotent: ON CONFLICT DO NOTHING)
	seedSQLPath := filepath.Join(metaDir, "03_seed_admin.sql")
	seedSQL := fmt.Sprintf(`INSERT INTO users (id, username, password_hash, role, created_at)
VALUES ('admin-init', %s, %s, 'admin', NOW())
ON CONFLICT (username) DO NOTHING;
`, sqlStringLiteral(p.AdminUser), sqlStringLiteral(p.AdminPasswordHash))

	return os.WriteFile(seedSQLPath, []byte(seedSQL), 0600)
}

func (e *PrivilegedExecutor) stepConfigureClickHouse(ctx context.Context, p *DetailedSetupPlan) error {
	if p.ClickHouse.RuntimePassword == "" {
		password, err := ReadSecretFromFile(filepath.Join(e.secretsDir, "clickhouse_runtime_password"))
		if err != nil {
			return fmt.Errorf("failed to load ClickHouse runtime secret: %w", err)
		}
		p.ClickHouse.RuntimePassword = password
	}
	// Prepare ClickHouse tenant DDL scripts and standalone DBA bundle. Existing
	// mode also executes and verifies the append-only schema against the live
	// server; bundled mode leaves private init SQL for the new container.
	chDir := filepath.Join(e.secretsDir, "clickhouse_init")
	res, err := ProvisionClickHouse(ctx, p.ClickHouse, chDir)
	if err != nil {
		return fmt.Errorf("failed to provision clickhouse schema: %w", err)
	}

	// If offline bundle directory exists, also write DBA SQL script there
	offlineDir := "./deploy/offline"
	if fi, err := os.Stat(offlineDir); err == nil && fi.IsDir() {
		packageSQL, packageErr := GenerateDBASQLPackage(p.ClickHouse)
		if packageErr != nil {
			return packageErr
		}
		if err := writeProvisioningFile(filepath.Join(offlineDir, "clickhouse_ddl_v2.sql"), []byte(packageSQL), 0644); err != nil {
			return fmt.Errorf("failed to update offline ClickHouse DBA package: %w", err)
		}
	}

	_ = res
	return nil
}

func (e *PrivilegedExecutor) stepEmitConfiguration(ctx context.Context, p *DetailedSetupPlan) error {
	// Write production configuration file with masked credentials
	configContent := fmt.Sprintf(`# Qubesight Enterprise Production Configuration
# Generated by qubesight-setup on %s
DEPLOYMENT_MODE=%s
ADMIN_USER=%s
CLICKHOUSE_MODE=%s
CLICKHOUSE_ENDPOINT=%s
CLICKHOUSE_HTTP_PORT=%d
CLICKHOUSE_DATABASE=%s
CLICKHOUSE_ADDR=%s:%d
CLICKHOUSE_DB=%s
CLICKHOUSE_USER=%s
CLICKHOUSE_PASSWORD_FILE=%s
CLICKHOUSE_STORAGE_SIZE=%s
CLICKHOUSE_RETENTION_DAYS=%d
WORKER_SCRATCH_SIZE=%s
SETUP_COMPLETED=true
SETUP_LOCKED=true
PLAN_HASH=%s
`, time.Now().UTC().Format(time.RFC3339),
		p.DeploymentMode,
		p.AdminUser,
		p.ClickHouse.Mode,
		p.ClickHouse.Endpoint,
		p.ClickHouse.HTTPPort,
		p.ClickHouse.Database,
		p.ClickHouse.Endpoint,
		p.ClickHouse.NativePort,
		p.ClickHouse.Database,
		p.ClickHouse.RuntimeUsername,
		filepath.Join(e.secretsDir, "clickhouse_runtime_password"),
		p.Resources.ClickHouseStorageSize,
		p.Resources.ClickHouseRetentionDays,
		p.Resources.WorkerScratchSize,
		p.PlanHash,
	)
	if e.localDeployApplies(p) {
		stackDir, _ := e.localDeployOptions().absoluteStackDir()
		configContent += fmt.Sprintf("DEPLOY_MODE_RUNTIME=local-compose\nSTACK_DIR=%s\nCONSOLE_URL=%s\n", stackDir, e.ConsoleURL())
	}

	return os.WriteFile(e.outputConfig, []byte(configContent), 0600)
}

func (e *PrivilegedExecutor) stepValidateDistributedEnvironment(ctx context.Context, p *DetailedSetupPlan) error {
	// 1. Local environment preflight
	results := RunPreflightChecks(ctx, e.secretsDir)
	for _, r := range results {
		if !r.Passed {
			return fmt.Errorf("local preflight check failed: %s - %s", r.Name, r.Description)
		}
	}

	// 2. Remote preflight on each distributed host
	for _, h := range p.Hosts {
		if e.journal != nil && e.journal.IsStepCompleted(p.PlanHash, h.ID, "ssh_preflight") {
			continue
		}

		exec, err := e.execFactory(ctx, h)
		if err != nil {
			return fmt.Errorf("failed to establish SSH connection with host %s (%s): %w", h.ID, h.IPAddress, err)
		}

		res := runBoundedRemotePreflight(ctx, h, NewBoundedOperationExecutor(exec, 10*time.Second), p)
		_ = exec.Close()

		if !res.Passed {
			return fmt.Errorf("preflight failed for host %s: %s", h.ID, strings.Join(res.Errors, "; "))
		}

		if e.journal != nil {
			_ = e.journal.RecordStep(p.PlanHash, h.ID, "ssh_preflight", "completed", fmt.Sprintf("OS: %s, Arch: %s, FreeBytes: %d", res.OSRelease, res.Arch, res.FreeBytes))
		}
	}

	if warning := distributedWorkerPostgresWarning(p); warning != "" {
		e.mu.Lock()
		e.appendEventLocked("validate_environment", "warning", warning, e.percent)
		e.mu.Unlock()
	}

	if e.journal != nil {
		_ = e.journal.RecordStep(p.PlanHash, "cluster", "validate_environment", "completed", "All hosts verified")
	}
	return nil
}

// distributedWorkerPostgresWarning: the worker connects DIRECTLY to the metadata PostgreSQL for persistent scheduling/restore jobs
// (POSTGRES_METADATA_DSN is required; without it the worker stops at startup). In a multi-host plan PostgreSQL is only on the
// private network of the control-plane host and its host port is not published; a worker on another host cannot reach it. This known limitation does not block the install but
// is reported to the operator explicitly.
func distributedWorkerPostgresWarning(p *DetailedSetupPlan) string {
	if p == nil || p.DeploymentMode != DeploymentDistributed {
		return ""
	}
	var controlPlaneHost string
	for _, h := range p.Hosts {
		if hostHasRole(h, "control-plane") {
			controlPlaneHost = h.ID
			break
		}
	}
	var remoteWorkers []string
	for _, h := range p.Hosts {
		if hostHasRole(h, "worker") && h.ID != controlPlaneHost {
			remoteWorkers = append(remoteWorkers, h.ID)
		}
	}
	if len(remoteWorkers) == 0 {
		return ""
	}
	return fmt.Sprintf("WARNING: worker role is on a different host than the control plane (%s). The worker connects directly to the metadata PostgreSQL, which is private to the control-plane host, so it cannot start there until it is given a reachable POSTGRES_METADATA_DSN. Keep the worker on the control-plane host (or use the single-host install) until this is resolved.", strings.Join(remoteWorkers, ", "))
}

// runBoundedRemotePreflight performs the distributed executor's remote checks
// exclusively through typed allowlisted operations. The legacy diagnostic
// helper remains available to the setup server, but it is not on this apply
// path.
func runBoundedRemotePreflight(ctx context.Context, host HostSpec, ops *BoundedOperationExecutor, _ *DetailedSetupPlan) RemotePreflightResult {
	result := RemotePreflightResult{HostID: host.ID, Passed: true}

	sudo, sudoErr := ops.Execute(ctx, SetupOperationSudoCheck)
	if sudoErr != nil || sudo.ExitCode != 0 {
		result.Passed = false
		result.Errors = append(result.Errors, fmt.Sprintf("%v: host %s requires passwordless sudo", ErrSudoPrivilege, host.ID))
	} else {
		result.SudoEnabled = true
	}

	osResult, osErr := ops.Execute(ctx, SetupOperationOSRelease)
	osStr := strings.TrimSpace(string(osResult.Stdout))
	isUbuntu := strings.Contains(osStr, "ID=ubuntu")
	is2404 := strings.Contains(osStr, `VERSION_ID="24.04"`) || strings.Contains(osStr, "VERSION_ID=24.04")
	is2204 := strings.Contains(osStr, `VERSION_ID="22.04"`) || strings.Contains(osStr, "VERSION_ID=22.04")
	if os.Getenv("ALLOW_TEST_OS") == "1" {
		isUbuntu, is2404 = true, true
	}
	if osErr != nil || osResult.ExitCode != 0 || !isUbuntu || (!is2404 && !is2204) {
		result.Passed = false
		result.Errors = append(result.Errors, fmt.Sprintf("%v (target OS: %s)", ErrUnsupportedOS, osStr))
	} else if is2404 {
		result.OSRelease = "Ubuntu 24.04 LTS"
	} else {
		result.OSRelease = "Ubuntu 22.04 LTS"
	}

	archResult, archErr := ops.Execute(ctx, SetupOperationArchitecture)
	arch := strings.TrimSpace(string(archResult.Stdout))
	result.Arch = arch
	isAmd64 := arch == "x86_64" || arch == "amd64"
	if os.Getenv("ALLOW_TEST_OS") == "1" {
		isAmd64 = true
	}
	if archErr != nil || archResult.ExitCode != 0 || !isAmd64 {
		result.Passed = false
		result.Errors = append(result.Errors, fmt.Sprintf("%v (target arch: %s)", ErrUnsupportedArch, arch))
	}

	diskResult, diskErr := ops.Execute(ctx, SetupOperationDiskFree)
	if diskErr == nil && diskResult.ExitCode == 0 {
		lines := strings.Split(strings.TrimSpace(string(diskResult.Stdout)), "\n")
		if len(lines) >= 2 {
			fields := strings.Fields(lines[len(lines)-1])
			if len(fields) >= 4 {
				result.FreeBytes, _ = strconv.ParseUint(fields[3], 10, 64)
			}
		}
	}

	for _, role := range host.Roles {
		for _, port := range setupPortsForRole(role) {
			portResult, portErr := ops.Execute(ctx, SetupOperationPortCheck, strconv.Itoa(port))
			if (portErr != nil || portResult.ExitCode != 0 || strings.TrimSpace(string(portResult.Stdout)) != "") && os.Getenv("ALLOW_TEST_OS") != "1" {
				result.Passed = false
				result.Errors = append(result.Errors, fmt.Sprintf("%v: port %d is already in use on %s", ErrPortAlreadyBound, port, host.ID))
			}
		}
	}

	return result
}

func setupPortsForRole(role string) []int {
	switch role {
	case "control-plane":
		return []int{8080}
	case "clickhouse":
		return []int{8123, 9000}
	case "worker":
		return []int{8088}
	case "ui":
		return []int{3000}
	default:
		return nil
	}
}

func (e *PrivilegedExecutor) verifiedOfflineManifest() (*BundleManifest, error) {
	e.mu.RLock()
	bundleDir := e.bundleDir
	trustedKey := append(ed25519.PublicKey(nil), e.trustedKey...)
	e.mu.RUnlock()
	if bundleDir == "" || bundleDir == "." {
		return nil, nil
	}
	manifest, err := LoadManifest(filepath.Join(bundleDir, "manifest.json"))
	if err != nil {
		return nil, fmt.Errorf("load offline bundle manifest: %w", err)
	}
	// If trustedKey is empty, VerifySignature verifies with the embedded release keys (a key carried by the bundle itself is never used).
	if err := manifest.VerifySignature(trustedKey); err != nil {
		return nil, fmt.Errorf("offline bundle signature verification failed: %w", err)
	}
	checks, err := manifest.VerifyBundleFiles(bundleDir)
	if err != nil {
		return nil, fmt.Errorf("offline bundle integrity verification failed: %w", err)
	}
	for _, check := range checks {
		if !check.Passed {
			return nil, fmt.Errorf("offline bundle artifact %s failed integrity verification", check.Filename)
		}
	}
	return manifest, nil
}

func requiredImageRepositories(host HostSpec) map[string]bool {
	required := make(map[string]bool)
	for _, role := range host.Roles {
		switch role {
		case "control-plane":
			required["qubesight/control-plane"] = true
			required["postgres"] = true
		case "clickhouse":
			required["clickhouse/clickhouse-server"] = true
		case "worker":
			required["qubesight/worker"] = true
		case "ui":
			required["qubesight/ui"] = true
		}
	}
	return required
}

func selectHostImages(manifest *BundleManifest, host HostSpec) ([]ImageEntry, error) {
	wanted := requiredImageRepositories(host)
	selected := make([]ImageEntry, 0, len(wanted))
	for _, image := range manifest.Images {
		if wanted[image.Repository] {
			selected = append(selected, image)
			delete(wanted, image.Repository)
		}
	}
	if len(wanted) > 0 {
		missing := make([]string, 0, len(wanted))
		for repository := range wanted {
			missing = append(missing, repository)
		}
		sort.Strings(missing)
		return nil, fmt.Errorf("offline bundle is missing required images: %s", strings.Join(missing, ", "))
	}
	return selected, nil
}

func (e *PrivilegedExecutor) stageOfflineImages(ctx context.Context, exec RemoteExecutor, host HostSpec, stagingDir string) error {
	manifest, err := e.verifiedOfflineManifest()
	if err != nil || manifest == nil {
		return err
	}
	images, err := selectHostImages(manifest, host)
	if err != nil {
		return err
	}
	for _, image := range images {
		archivePath := filepath.Join(e.bundleDir, "images", image.Filename)
		archive, openErr := os.Open(archivePath)
		if openErr != nil {
			return openErr
		}
		uploadErr := exec.Upload(ctx, archive, filepath.Join(stagingDir, "images", image.Filename), 0600)
		closeErr := archive.Close()
		if uploadErr != nil {
			return uploadErr
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return nil
}

func (e *PrivilegedExecutor) loadOfflineImages(ctx context.Context, ops *BoundedOperationExecutor, host HostSpec, stagingDir, planHash string) error {
	manifest, err := e.verifiedOfflineManifest()
	if err != nil || manifest == nil {
		return err
	}
	images, err := selectHostImages(manifest, host)
	if err != nil {
		return err
	}
	for _, image := range images {
		imageRef := image.Repository + ":" + image.Tag
		if e.journal != nil && e.journal.IsStepCompleted(planHash, host.ID, "image_load:"+imageRef) {
			inspectResult, inspectErr := ops.Execute(ctx, SetupOperationImageInspect, imageRef)
			if inspectErr == nil && inspectResult.ExitCode == 0 && strings.TrimSpace(string(inspectResult.Stdout)) != "" {
				continue
			}
		}
		loadResult, loadErr := ops.Execute(ctx, SetupOperationDockerLoad, stagingDir, image.Filename)
		if loadErr != nil || loadResult.ExitCode != 0 {
			return newRedactedSetupError("offline image load failed", loadErr)
		}
		inspectResult, inspectErr := ops.Execute(ctx, SetupOperationImageInspect, imageRef)
		if inspectErr != nil || inspectResult.ExitCode != 0 || strings.TrimSpace(string(inspectResult.Stdout)) == "" {
			return newRedactedSetupError("loaded image verification failed", inspectErr)
		}
		if e.journal != nil {
			_ = e.journal.RecordStep(planHash, host.ID, "image_load:"+imageRef, "completed", "Verified offline image loaded")
		}
	}
	return nil
}

func (e *PrivilegedExecutor) stepStageDistributedPayloads(ctx context.Context, p *DetailedSetupPlan) error {
	metadataAdminPassword, err := ReadSecretFromFile(filepath.Join(e.secretsDir, "metadata_db_password"))
	if err != nil {
		return fmt.Errorf("failed to load metadata admin secret: %w", err)
	}
	metadataRuntimePassword, err := ReadSecretFromFile(filepath.Join(e.secretsDir, "metadata_db_app_password"))
	if err != nil {
		return fmt.Errorf("failed to load metadata runtime secret: %w", err)
	}
	clusterSecret, err := ReadSecretFromFile(filepath.Join(e.secretsDir, "cluster_secret"))
	if err != nil {
		return fmt.Errorf("failed to load cluster secret: %w", err)
	}
	// The control-plane and the worker must share the same GUARDIUM_SECRET_KEY; it does not change on re-run (EnsureSecretFile).
	guardiumKey, _, err := EnsureSecretFile(filepath.Join(e.secretsDir, "guardium_secret_key"))
	if err != nil {
		return fmt.Errorf("failed to prepare the Guardium encryption key: %w", err)
	}
	if p.ClickHouse.RuntimePassword == "" {
		p.ClickHouse.RuntimePassword, err = ReadSecretFromFile(filepath.Join(e.secretsDir, "clickhouse_runtime_password"))
		if err != nil {
			return fmt.Errorf("failed to load ClickHouse runtime secret: %w", err)
		}
	}
	if p.ClickHouse.Mode == ClickHouseBundled && p.ClickHouse.Password == "" {
		p.ClickHouse.Password, err = ReadSecretFromFile(filepath.Join(e.secretsDir, "clickhouse_admin_password"))
		if err != nil {
			return fmt.Errorf("failed to load ClickHouse admin secret: %w", err)
		}
	}

	for _, h := range p.Hosts {
		if e.journal != nil && e.journal.IsStepCompleted(p.PlanHash, h.ID, "stage_payloads") {
			continue
		}

		composeYAML, envContent, err := GenerateHostComposeSpec(p, h, HostDeploymentSecrets{
			Cluster: clusterSecret, MetadataAdmin: metadataAdminPassword, MetadataRuntime: metadataRuntimePassword, GuardiumKey: guardiumKey,
		})
		if err != nil {
			return fmt.Errorf("failed to generate compose configuration for host %s: %w", h.ID, err)
		}

		stagingDir := fmt.Sprintf("/tmp/qubesight-staging-%s", h.ID)
		exec, err := e.execFactory(ctx, h)
		if err != nil {
			return fmt.Errorf("failed to connect to host %s for staging: %w", h.ID, err)
		}
		bounded := NewBoundedOperationExecutor(exec, 30*time.Second)
		if result, cleanupErr := bounded.Execute(ctx, SetupOperationRemoveStaging, stagingDir); cleanupErr != nil || result.ExitCode != 0 {
			_ = exec.Close()
			return newRedactedSetupError("failed to reset remote staging directory", cleanupErr)
		}

		// Upload compose and env files
		if err := exec.Upload(ctx, strings.NewReader(composeYAML), filepath.Join(stagingDir, "docker-compose.yml"), 0600); err != nil {
			_ = exec.Close()
			return fmt.Errorf("failed to upload docker-compose.yml to %s: %w", h.ID, err)
		}
		if err := exec.Upload(ctx, strings.NewReader(envContent), filepath.Join(stagingDir, ".env"), 0600); err != nil {
			_ = exec.Close()
			return fmt.Errorf("failed to upload .env to %s: %w", h.ID, err)
		}
		if err := e.stageOfflineImages(ctx, exec, h, stagingDir); err != nil {
			_ = exec.Close()
			return fmt.Errorf("failed to stage offline images on %s: %w", h.ID, err)
		}

		// Role-specific init payloads
		hasControlPlane := false
		hasClickHouse := false
		for _, r := range h.Roles {
			if r == "control-plane" {
				hasControlPlane = true
			}
			if r == "clickhouse" {
				hasClickHouse = true
			}
		}

		if hasControlPlane {
			initDir := filepath.Join(stagingDir, "metadata_init")
			roleSQL := fmt.Sprintf(`DO $$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = %s) THEN
    CREATE ROLE %s LOGIN PASSWORD %s;
  ELSE
    ALTER ROLE %s WITH LOGIN PASSWORD %s;
  END IF;
END $$;
GRANT CONNECT ON DATABASE %s TO %s;
GRANT USAGE ON SCHEMA public TO %s;
ALTER DEFAULT PRIVILEGES FOR ROLE qubesight_admin IN SCHEMA public GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO %s;
ALTER DEFAULT PRIVILEGES FOR ROLE qubesight_admin IN SCHEMA public GRANT USAGE, SELECT, UPDATE ON SEQUENCES TO %s;
`, sqlStringLiteral(DefaultRuntimeUser), DefaultRuntimeUser, sqlStringLiteral(metadataRuntimePassword), DefaultRuntimeUser, sqlStringLiteral(metadataRuntimePassword), DefaultMetadataDB, DefaultRuntimeUser, DefaultRuntimeUser, DefaultRuntimeUser, DefaultRuntimeUser)

			if err := exec.Upload(ctx, strings.NewReader(roleSQL), filepath.Join(initDir, "01_runtime_role.sql"), 0600); err != nil {
				_ = exec.Close()
				return fmt.Errorf("failed to upload metadata role SQL to %s: %w", h.ID, err)
			}
			if result, err := bounded.Execute(ctx, SetupOperationSecureInit, stagingDir, "metadata"); err != nil || result.ExitCode != 0 {
				_ = exec.Close()
				return newRedactedSetupError("failed to secure metadata init payload", err)
			}
		}

		if hasClickHouse && p.ClickHouse.Mode == ClickHouseBundled {
			chDir := filepath.Join(stagingDir, "clickhouse_init")
			statements, err := GenerateClickHouseDDL(p.ClickHouse.Database, p.ClickHouse.ClusterName)
			if err != nil {
				_ = exec.Close()
				return err
			}
			chDDL := strings.Join(statements, "\n\n")
			chDDL += fmt.Sprintf("\n\nINSERT INTO %s.qubesight_schema_migrations (version, name) SELECT %d, 'setup03_initial' WHERE NOT EXISTS (SELECT 1 FROM %s.qubesight_schema_migrations FINAL WHERE version = %d);\n", p.ClickHouse.Database, CurrentClickHouseSchemaVersion, p.ClickHouse.Database, CurrentClickHouseSchemaVersion)
			if err := exec.Upload(ctx, strings.NewReader(chDDL), filepath.Join(chDir, "01_schema.sql"), 0600); err != nil {
				_ = exec.Close()
				return fmt.Errorf("failed to upload ClickHouse schema SQL to %s: %w", h.ID, err)
			}
			runtimeSQL := strings.Join(generateRuntimeUserDDL(p.ClickHouse), ";\n") + ";\n"
			if err := exec.Upload(ctx, strings.NewReader(runtimeSQL), filepath.Join(chDir, "02_runtime_user.sql"), 0600); err != nil {
				_ = exec.Close()
				return fmt.Errorf("failed to upload ClickHouse runtime SQL to %s: %w", h.ID, err)
			}
			if result, err := bounded.Execute(ctx, SetupOperationSecureInit, stagingDir, "clickhouse"); err != nil || result.ExitCode != 0 {
				_ = exec.Close()
				return newRedactedSetupError("failed to secure ClickHouse init payload", err)
			}
		}

		_ = exec.Close()

		e.mu.Lock()
		e.stagingDirs[h.ID] = stagingDir
		e.mu.Unlock()

		if e.journal != nil {
			_ = e.journal.RecordStep(p.PlanHash, h.ID, "stage_payloads", "completed", stagingDir)
		}
	}
	return nil
}

func (e *PrivilegedExecutor) stepDeployDistributedServices(ctx context.Context, p *DetailedSetupPlan) error {
	for _, h := range p.Hosts {
		if e.journal != nil && e.journal.IsStepCompleted(p.PlanHash, h.ID, "deploy_services") {
			continue
		}

		stagingDir := fmt.Sprintf("/tmp/qubesight-staging-%s", h.ID)
		exec, err := e.execFactory(ctx, h)
		if err != nil {
			return fmt.Errorf("failed to connect to host %s for service deployment: %w", h.ID, err)
		}

		bounded := NewBoundedOperationExecutor(exec, 2*time.Minute)
		if err := e.loadOfflineImages(ctx, bounded, h, stagingDir, p.PlanHash); err != nil {
			_ = exec.Close()
			return fmt.Errorf("failed to load offline images on %s: %w", h.ID, err)
		}
		deployResult, dErr := bounded.Execute(ctx, SetupOperationComposeUp, stagingDir)

		if dErr != nil || deployResult.ExitCode != 0 {
			_ = exec.Close()
			cause := dErr
			if stderr := strings.TrimSpace(string(deployResult.Stderr)); stderr != "" {
				cause = errors.Join(cause, errors.New(RedactSecrets(stderr)))
			}
			return newRedactedSetupError(fmt.Sprintf("failed to start services on host %s", h.ID), cause)
		}
		if p.ClickHouse.Mode == ClickHouseBundled && hostHasRole(h, "clickhouse") {
			provisionResult, provisionErr := bounded.Execute(ctx, SetupOperationClickHouseRun, stagingDir)
			if provisionErr != nil || provisionResult.ExitCode != 0 {
				cause := provisionErr
				if stderr := strings.TrimSpace(string(provisionResult.Stderr)); stderr != "" {
					cause = errors.Join(cause, errors.New(RedactSecrets(stderr)))
				}
				_ = exec.Close()
				return newRedactedSetupError(fmt.Sprintf("failed to provision ClickHouse runtime account on host %s", h.ID), cause)
			}
		}
		_ = exec.Close()

		if e.journal != nil {
			_ = e.journal.RecordStep(p.PlanHash, h.ID, "deploy_services", "completed", "Docker services initiated")
		}
	}
	return nil
}

func hostHasRole(host HostSpec, role string) bool {
	for _, candidate := range host.Roles {
		if candidate == role {
			return true
		}
	}
	return false
}

func (e *PrivilegedExecutor) stepVerifyDistributedHealth(ctx context.Context, p *DetailedSetupPlan) error {
	if e.journal != nil && e.journal.IsStepCompleted(p.PlanHash, "cluster", "verify_distributed_health") {
		return nil
	}

	checker := e.healthChecker
	if checker == nil {
		checker = CheckInterServiceHealth
	}

	if err := checker(ctx, p); err != nil {
		return fmt.Errorf("inter-service health check failed: %w", err)
	}

	if e.journal != nil {
		_ = e.journal.RecordStep(p.PlanHash, "cluster", "verify_distributed_health", "completed", "All distributed service endpoints verified")
	}
	return nil
}

func (e *PrivilegedExecutor) stepFinalizeAndLock(ctx context.Context, p *DetailedSetupPlan) error {
	// If distributed deployment, clean up staging directory and verify agentless invariant
	if p.DeploymentMode == DeploymentDistributed {
		for _, h := range p.Hosts {
			stagingDir := fmt.Sprintf("/tmp/qubesight-staging-%s", h.ID)
			exec, err := e.execFactory(ctx, h)
			if err != nil {
				return fmt.Errorf("failed to connect to host %s for final cleanup: %w", h.ID, err)
			}
			cleanupErr := e.cleanupStagingWithAllowlist(ctx, h, exec, stagingDir)
			_ = exec.Close()
			if cleanupErr != nil {
				return fmt.Errorf("final cleanup failed on host %s: %w", h.ID, cleanupErr)
			}
			if e.journal != nil {
				_ = e.journal.RecordStep(p.PlanHash, h.ID, "cleanup", "completed", "Staging cleaned, agentless verified")
			}
		}
	}

	// A completed setup no longer needs credential-bearing plan state in
	// memory or on disk.
	e.zeroizePlanCredentials()
	return e.persistPermanentLock(p.PlanHash)
}

func (e *PrivilegedExecutor) persistPermanentLock(planHash string) error {
	lockPath := filepath.Join(e.secretsDir, ".setup_locked")
	lockInfo := fmt.Sprintf("locked_at=%s\nplan_hash=%s\n", time.Now().UTC().Format(time.RFC3339), planHash)
	tmpPath := fmt.Sprintf("%s.tmp.%d", lockPath, time.Now().UnixNano())
	if err := os.WriteFile(tmpPath, []byte(lockInfo), DefaultSecretFilePerm); err != nil {
		return err
	}
	if err := os.Chmod(tmpPath, DefaultSecretFilePerm); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, lockPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := invalidateBootstrapToken(e.secretsDir, time.Now().UTC()); err != nil {
		return fmt.Errorf("failed to invalidate setup bootstrap token: %w", err)
	}
	_ = os.Remove(filepath.Join(e.secretsDir, setupExecutionPlanFileName))
	return nil
}

// PermanentLock disables the privileged setup executor and persists the lock
// across process restarts. It is used by both successful apply finalization and
// the explicit lock endpoint.
func (e *PrivilegedExecutor) PermanentLock() error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.state == StatusLocked && fileExists(filepath.Join(e.secretsDir, ".setup_locked")) {
		return nil
	}
	if e.state == StatusRunning {
		return errors.New("cannot lock setup while execution is running")
	}
	planHash := "manual-lock"
	if e.plan != nil && e.plan.PlanHash != "" {
		planHash = e.plan.PlanHash
	}
	if err := e.persistPermanentLock(planHash); err != nil {
		return err
	}
	if e.plan != nil {
		e.plan.ZeroizeCredentials()
	}
	e.state = StatusLocked
	e.currentStep = "completed"
	e.percent = 100
	e.leaseOwner = ""
	e.appendEventLocked("finalize_and_lock", "done", "Setup permanently locked; privileged executor disabled.", 100)
	return nil
}

func (e *PrivilegedExecutor) updateStep(step, status, message string, pct int) {
	e.mu.Lock()
	defer e.mu.Unlock()

	e.currentStep = step
	e.percent = pct
	e.appendEventLocked(step, status, message, pct)
}

func (e *PrivilegedExecutor) recordFailure(step string, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	e.state = StatusFailed
	e.percent = 0
	msg := RedactSecrets(fmt.Sprintf("Error in step %s: %v", step, err))
	e.appendEventLocked(step, "error", msg, 0)
}

// SafeRollback tears down unverified runtime resources and temporary staging directories.
// Invariant: Pre-existing database clusters, persistent customer data volumes, and external schemas
// are NEVER dropped or destroyed.
func (e *PrivilegedExecutor) SafeRollback(ctx context.Context, p *DetailedSetupPlan, failedStep string) error {
	rollbackCtx, cancelRollback := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancelRollback()
	_ = ctx // the triggering context may already be canceled; rollback owns its bounded context.
	e.mu.Lock()
	e.state = StatusFailed
	e.rollingBack = true
	e.appendEventLocked(failedStep, "rolling_back", fmt.Sprintf("Initiating safe rollback of owned resources after failure in %s...", failedStep), e.percent)
	e.mu.Unlock()

	var rollbackWarnings []string

	if p != nil && p.DeploymentMode == DeploymentDistributed {
		for _, h := range p.Hosts {
			stagingDir := fmt.Sprintf("/tmp/qubesight-staging-%s", h.ID)
			exec, err := e.execFactory(rollbackCtx, h)
			if err != nil {
				rollbackWarnings = append(rollbackWarnings, fmt.Sprintf("host %s rollback connect failed: %v", h.ID, err))
				continue
			}
			bounded := NewBoundedOperationExecutor(exec, 30*time.Second)
			// Stop newly created docker-compose services without deleting volumes (no -v flag!).
			_, stopErr := bounded.Execute(rollbackCtx, SetupOperationComposeDown, stagingDir)
			if stopErr != nil {
				rollbackWarnings = append(rollbackWarnings, fmt.Sprintf("host %s service stop failed: %v", h.ID, stopErr))
			}

			// Clean up staging directory and verify the agentless invariant.
			if cleanupErr := e.cleanupStagingWithAllowlist(rollbackCtx, h, exec, stagingDir); cleanupErr != nil {
				rollbackWarnings = append(rollbackWarnings, fmt.Sprintf("host %s staging cleanup failed: %v", h.ID, cleanupErr))
			}
			_ = exec.Close()

			if e.journal != nil {
				_ = e.journal.RecordStep(p.PlanHash, h.ID, "rollback", "completed", "Owned runtime resources rolled back; persistent customer data preserved")
				_ = e.journal.RecordStep(p.PlanHash, h.ID, "stage_payloads", "invalidated", "Rollback removed staging payloads")
				_ = e.journal.RecordStep(p.PlanHash, h.ID, "deploy_services", "invalidated", "Rollback stopped plan-owned services")
			}
		}
		if e.journal != nil {
			_ = e.journal.RecordStep(p.PlanHash, "cluster", "stage_distributed_payloads", "invalidated", "Rollback requires payload restaging")
			_ = e.journal.RecordStep(p.PlanHash, "cluster", "deploy_distributed_services", "invalidated", "Rollback requires service restart")
			_ = e.journal.RecordStep(p.PlanHash, "cluster", "verify_distributed_health", "invalidated", "Rollback invalidated health result")
		}
	} else {
		// Single host: stop services this run started (volumes are kept), then remove temporary staging.
		if e.localDeployApplies(p) {
			rollbackWarnings = append(rollbackWarnings, e.rollbackLocalDeploy(rollbackCtx, p)...)
		}
		stagingDir := filepath.Join(e.secretsDir, "staging")
		_ = os.RemoveAll(stagingDir)
	}

	e.mu.Lock()
	defer e.mu.Unlock()
	e.rollingBack = false
	e.appendEventLocked(failedStep, "rolled_back", "Safe rollback completed: temporary staging removed, unverified services stopped, customer data volumes preserved.", 0)

	if len(rollbackWarnings) > 0 {
		return fmt.Errorf("rollback completed with warnings: %s", strings.Join(rollbackWarnings, "; "))
	}
	return nil
}

func (e *PrivilegedExecutor) cleanupStagingWithAllowlist(ctx context.Context, host HostSpec, exec RemoteExecutor, stagingDir string) error {
	bounded := NewBoundedOperationExecutor(exec, 30*time.Second)
	if _, err := bounded.Execute(ctx, SetupOperationRemoveStaging, stagingDir); err != nil {
		return err
	}
	processes, err := bounded.Execute(ctx, SetupOperationProcessList)
	if err != nil {
		return err
	}
	processList := string(processes.Stdout)
	if strings.Contains(processList, "qubesight-agent") || strings.Contains(processList, "bpf_agent") {
		return fmt.Errorf("%w: rogue agent found running on %s", ErrAgentDetected, host.ID)
	}
	return nil
}

func (e *PrivilegedExecutor) appendEventLocked(step, status, message string, pct int) {
	e.events = append(e.events, JournalEvent{
		Timestamp:       time.Now().UTC(),
		Step:            step,
		Status:          status,
		Message:         RedactSecrets(message),
		ProgressPercent: pct,
	})
}

// GetProgress returns current execution snapshot and masked journal events.
func (e *PrivilegedExecutor) GetProgress() (ExecutionStatus, string, int, []JournalEvent) {
	status, step, percent, events, _ := e.Snapshot()
	return status, step, percent, events
}

// Snapshot returns a consistent progress, event, and redacted plan snapshot.
// The plan preview is built while holding e.mu so credential zeroization and
// status reads cannot race on the mutable plan fields.
func (e *PrivilegedExecutor) Snapshot() (ExecutionStatus, string, int, []JournalEvent, map[string]interface{}) {
	e.mu.RLock()
	defer e.mu.RUnlock()

	evCopy := make([]JournalEvent, len(e.events))
	copy(evCopy, e.events)
	var planPreview map[string]interface{}
	if e.plan != nil {
		planPreview = e.plan.SanitizedPreview()
	}

	return e.state, e.currentStep, e.percent, evCopy, planPreview
}

// zeroizePlanCredentials is kept small and lock-protected for race-tested
// finalization and status snapshot callers.
func (e *PrivilegedExecutor) zeroizePlanCredentials() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.plan != nil {
		e.plan.ZeroizeCredentials()
	}
}

// IsLocked checks if setup was completed and locked.
func (e *PrivilegedExecutor) IsLocked() bool {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.state == StatusLocked
}

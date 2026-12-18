// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"
)

// LocalDeployOptions configures the wizard to really install and start the services on this machine in a single-host install.
// If nil or Enabled=false, the wizard only prepares configuration/secrets (the old behavior); it does not start services.
type LocalDeployOptions struct {
	Enabled bool
	// StackDir is the directory holding docker-compose.yml, pipeline/ and the .env files (default: the parent of the secrets directory).
	StackDir string
	// ImageTag is the QUBESIGHT_VERSION value; if empty, the offline bundle's version, otherwise "latest".
	ImageTag string
	// PublicHost is the name/IP that remote log shippers reach; if empty, the local IP of the default route is detected.
	PublicHost string
	// Runner runs docker commands (fake in tests).
	Runner LocalCommandRunner
	// HTTPClient is for service health probes.
	HTTPClient *http.Client
	// HealthTimeout/PollInterval are the time to wait for the services to become healthy and the probe interval.
	HealthTimeout time.Duration
	PollInterval  time.Duration
	// InterfaceLookup/VIPDial/KeepalivedDir: for the log ingest virtual IP step (replaced in tests; if empty, this machine's interfaces,
	// a real TCP connection and /srv/qs-keepalived).
	InterfaceLookup interfaceLookup
	VIPDial         func(ctx context.Context, addr string) error
	KeepalivedDir   string
}

func (o *LocalDeployOptions) keepalivedDir() string {
	if o != nil && o.KeepalivedDir != "" {
		return o.KeepalivedDir
	}
	return keepalivedPassDir
}

// LocalCommandRunner runs commands on the host machine with an argument list (no shell).
type LocalCommandRunner interface {
	Run(ctx context.Context, dir, name string, args ...string) (stdout, stderr []byte, exitCode int, err error)
}

// LocalInputRunner is a runner that can also pass standard input: the Kafka authentication script and passwords go to the Redpanda container
// via standard input (so they are not visible with "ps" on the command line or with "docker inspect" in the container environment).
type LocalInputRunner interface {
	RunWithInput(ctx context.Context, dir string, stdin []byte, name string, args ...string) (stdout, stderr []byte, exitCode int, err error)
}

const maxLocalCommandOutput = 256 * 1024

type osCommandRunner struct{}

type cappedBuffer struct {
	buf       bytes.Buffer
	truncated bool
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if c.buf.Len() < maxLocalCommandOutput {
		room := maxLocalCommandOutput - c.buf.Len()
		if len(p) > room {
			c.buf.Write(p[:room])
			c.truncated = true
		} else {
			c.buf.Write(p)
		}
	} else {
		c.truncated = true
	}
	return len(p), nil // so the process does not block even if the output is truncated
}

func (c *cappedBuffer) Bytes() []byte {
	if c.truncated {
		return append(append([]byte(nil), c.buf.Bytes()...), []byte("\n[output truncated]")...)
	}
	return c.buf.Bytes()
}

func (r osCommandRunner) Run(ctx context.Context, dir, name string, args ...string) ([]byte, []byte, int, error) {
	return r.RunWithInput(ctx, dir, nil, name, args...)
}

// RunWithInput runs the command with the given standard input (so secrets are not written on the command line; see LocalInputRunner).
func (osCommandRunner) RunWithInput(ctx context.Context, dir string, stdin []byte, name string, args ...string) ([]byte, []byte, int, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr cappedBuffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return stdout.Bytes(), stderr.Bytes(), exitErr.ExitCode(), nil
	}
	if err != nil {
		return stdout.Bytes(), stderr.Bytes(), -1, err
	}
	return stdout.Bytes(), stderr.Bytes(), 0, nil
}

// localStackDirPattern ensures that the directory passed to compose commands is a safe absolute path.
var localStackDirPattern = regexp.MustCompile(`^/[A-Za-z0-9._/@+-]+$`)

func (o *LocalDeployOptions) runner() LocalCommandRunner {
	if o.Runner != nil {
		return o.Runner
	}
	return osCommandRunner{}
}

// httpClient is used for the readiness probes of the stack's own published ports on 127.0.0.1. The gateway serves HTTPS with a
// certificate that is usually self-signed, so the probe does not verify it: it only asks "does the listener answer", and it is
// never pointed at anything but the local machine.
func (o *LocalDeployOptions) httpClient() *http.Client {
	if o.HTTPClient != nil {
		return o.HTTPClient
	}
	return &http.Client{
		Timeout:   5 * time.Second,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}, DisableKeepAlives: true}, //nolint:gosec // loopback probe, see above
	}
}

// gatewayScheme is the protocol the gateway speaks on the published UI and API ports: https unless GATEWAY_TLS=off.
func gatewayScheme(values map[string]string) string {
	if strings.EqualFold(strings.TrimSpace(values["GATEWAY_TLS"]), "off") {
		return "http"
	}
	return "https"
}

func (o *LocalDeployOptions) healthTimeout() time.Duration {
	if o.HealthTimeout > 0 {
		return o.HealthTimeout
	}
	return 15 * time.Minute
}

func (o *LocalDeployOptions) pollInterval() time.Duration {
	if o.PollInterval > 0 {
		return o.PollInterval
	}
	return 3 * time.Second
}

// absoluteStackDir verifies that the stack directory is absolute and safe.
func (o *LocalDeployOptions) absoluteStackDir() (string, error) {
	dir := o.StackDir
	if dir == "" {
		return "", errors.New("stack directory is not configured")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	if !localStackDirPattern.MatchString(abs) || strings.Contains(abs, "..") {
		return "", fmt.Errorf("stack directory %q contains characters that are not allowed (use letters, digits and . _ - + @ /)", abs)
	}
	return abs, nil
}

func composeBaseArgs(stackDir string) []string {
	return []string{"compose", "--project-directory", stackDir, "--env-file", filepath.Join(stackDir, stackEnvFile), "-f", filepath.Join(stackDir, stackComposeFile)}
}

func (o *LocalDeployOptions) docker(ctx context.Context, stackDir string, args ...string) ([]byte, []byte, int, error) {
	return o.runner().Run(ctx, stackDir, "docker", args...)
}

func (o *LocalDeployOptions) compose(ctx context.Context, stackDir string, args ...string) ([]byte, []byte, int, error) {
	full := append(composeBaseArgs(stackDir), args...)
	return o.docker(ctx, stackDir, full...)
}

// tailLines returns the last n lines of the output (with secrets masked).
func tailLines(data []byte, n int) string {
	text := strings.TrimSpace(RedactSecrets(string(data)))
	if text == "" {
		return ""
	}
	lines := strings.Split(text, "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

func commandFailure(prefix string, stdout, stderr []byte, exitCode int, err error) error {
	detail := tailLines(append(append([]byte(nil), stderr...), stdout...), 30)
	if err != nil {
		return newRedactedSetupError(prefix, err)
	}
	if detail == "" {
		return newRedactedSetupError(prefix, fmt.Errorf("exit code %d", exitCode))
	}
	return newRedactedSetupError(prefix, fmt.Errorf("exit code %d: %s", exitCode, detail))
}

// ---------------------------------------------------------------- compose ps

type composePSEntry struct {
	Service  string `json:"Service"`
	State    string `json:"State"`
	Health   string `json:"Health"`
	ExitCode int    `json:"ExitCode"`
}

// parseComposePS parses the output of `docker compose ps --format json` (an array or one object per line, depending on the version).
func parseComposePS(data []byte) ([]composePSEntry, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, nil
	}
	if trimmed[0] == '[' {
		var list []composePSEntry
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return nil, err
		}
		return list, nil
	}
	var list []composePSEntry
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	for decoder.More() {
		var entry composePSEntry
		if err := decoder.Decode(&entry); err != nil {
			return nil, err
		}
		list = append(list, entry)
	}
	return list, nil
}

// evaluateStackState classifies the state of the expected services: those not ready (pending) and those that failed permanently (failed).
func evaluateStackState(expected []string, entries []composePSEntry) (pending, failed []string) {
	byService := make(map[string]composePSEntry, len(entries))
	for _, entry := range entries {
		if _, exists := byService[entry.Service]; !exists {
			byService[entry.Service] = entry
		}
	}
	for _, service := range expected {
		entry, ok := byService[service]
		if !ok {
			pending = append(pending, service+"=missing")
			continue
		}
		state := strings.ToLower(entry.State)
		health := strings.ToLower(entry.Health)
		if stackOneShotServices[service] {
			switch {
			case state == "exited" && entry.ExitCode == 0:
			case state == "exited" || state == "dead":
				failed = append(failed, fmt.Sprintf("%s=exited(%d)", service, entry.ExitCode))
			default:
				pending = append(pending, service+"="+state)
			}
			continue
		}
		switch {
		case state == "exited" || state == "dead":
			failed = append(failed, fmt.Sprintf("%s=%s(%d)", service, state, entry.ExitCode))
		case state == "running" && (health == "healthy" || health == ""):
		case state == "running":
			pending = append(pending, service+"="+health)
		default:
			pending = append(pending, service+"="+state)
		}
	}
	sort.Strings(pending)
	sort.Strings(failed)
	return pending, failed
}

// ---------------------------------------------------------------- steps

func (e *PrivilegedExecutor) localDeployOptions() *LocalDeployOptions {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if e.localDeploy == nil || !e.localDeploy.Enabled {
		return nil
	}
	return e.localDeploy
}

// SetLocalDeploy enables/configures actually installing the services on this machine in a single-host install.
func (e *PrivilegedExecutor) SetLocalDeploy(options *LocalDeployOptions) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if options == nil {
		e.localDeploy = nil
		return
	}
	clone := *options
	e.localDeploy = &clone
}

// ConsoleURL returns the UI address when the install completes (empty if not yet known).
func (e *PrivilegedExecutor) ConsoleURL() string {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.consoleURL
}

// ServicesStarted reports whether the last install actually started and verified the services.
func (e *PrivilegedExecutor) ServicesStarted() bool {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.servicesStarted
}

// ApplyTimeout is the upper time limit for ExecutePlan: it is longer because the service install includes image loading/building.
func (e *PrivilegedExecutor) ApplyTimeout() time.Duration {
	if options := e.localDeployOptions(); options != nil {
		return options.healthTimeout() + 30*time.Minute
	}
	return 10 * time.Minute
}

// localDeployApplies says whether a real local install is to be done for this plan: single host, bundled
// ClickHouse. In "existing ClickHouse" mode the schema is prepared by the DBA; the wizard does not start the services.
func (e *PrivilegedExecutor) localDeployApplies(p *DetailedSetupPlan) bool {
	return e.localDeployOptions() != nil && p != nil && p.DeploymentMode == DeploymentSingleHost && p.ClickHouse.Mode == ClickHouseBundled
}

func (e *PrivilegedExecutor) stepValidateLocalEnvironment(ctx context.Context, p *DetailedSetupPlan) error {
	if err := e.stepValidateEnvironment(ctx, p); err != nil {
		return err
	}
	options := e.localDeployOptions()
	stackDir, err := options.absoluteStackDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(stackDir, stackAssetDirPerm); err != nil {
		return fmt.Errorf("stack directory %s is not writable: %w", stackDir, err)
	}
	stdout, stderr, code, runErr := options.docker(ctx, stackDir, "version", "--format", "{{.Server.Version}}")
	if runErr != nil || code != 0 {
		return commandFailure("Docker is not available: install Docker Engine and make sure this user may run docker (docker group or root)", stdout, stderr, code, runErr)
	}
	stdout, stderr, code, runErr = options.docker(ctx, stackDir, "compose", "version", "--short")
	if runErr != nil || code != 0 {
		return commandFailure("Docker Compose v2 is not available ('docker compose version' must work)", stdout, stderr, code, runErr)
	}
	return nil
}

// stepStageStack: writes the stack files, makes the PostgreSQL password files readable by the container, and generates .env.
func (e *PrivilegedExecutor) stepStageStack(ctx context.Context, p *DetailedSetupPlan) error {
	options := e.localDeployOptions()
	stackDir, err := options.absoluteStackDir()
	if err != nil {
		return err
	}
	secretsDir, err := filepath.Abs(e.secretsDir)
	if err != nil {
		return err
	}
	if !localStackDirPattern.MatchString(secretsDir) {
		return fmt.Errorf("secrets directory %q contains characters that are not allowed in a compose path", secretsDir)
	}

	created, differing, err := StageStackFiles(stackDir)
	if err != nil {
		return fmt.Errorf("failed to stage stack files: %w", err)
	}
	e.mu.Lock()
	e.appendEventLocked("stage_stack", "running", fmt.Sprintf("Stack files ready in %s (%d created, %d existing files kept as-is).", stackDir, len(created), len(differing)), e.percent)
	e.mu.Unlock()

	// PostgreSQL password files: the postgres user in the container (uid 70) reads them in the init script. The directory stays 0700;
	// only these two files become 0644 (other local users cannot read them because they cannot enter the directory).
	if err := os.Chmod(secretsDir, DefaultSecretDirPerm); err != nil {
		return fmt.Errorf("failed to secure secrets directory: %w", err)
	}
	for _, name := range []string{"metadata_db_password", "metadata_db_app_password"} {
		if err := os.Chmod(filepath.Join(secretsDir, name), 0o644); err != nil {
			return fmt.Errorf("failed to prepare %s for the database container: %w", name, err)
		}
	}
	// HTTPS seed: the front door (unprivileged user) reads the secrets/tls/server.{crt,key} files from the read-only mount point (same rule as install.sh).
	// If the files are absent (the wizard ran over plain HTTP), the front door generates its own certificate.
	for _, name := range []string{"server.crt", "server.key"} {
		path := filepath.Join(secretsDir, "tls", name)
		if _, statErr := os.Stat(path); statErr == nil {
			if err := os.Chmod(path, 0o644); err != nil {
				return fmt.Errorf("failed to prepare tls/%s for the gateway: %w", name, err)
			}
		}
	}

	clusterSecret, err := ReadSecretFromFile(filepath.Join(secretsDir, "cluster_secret"))
	if err != nil {
		return fmt.Errorf("failed to load cluster secret: %w", err)
	}
	clickHousePassword := ""
	if pw, readErr := ReadSecretFromFile(filepath.Join(secretsDir, "clickhouse_admin_password")); readErr == nil {
		clickHousePassword = pw
	}

	envPath := filepath.Join(stackDir, stackEnvFile)
	existing := map[string]string{}
	if data, readErr := os.ReadFile(envPath); readErr == nil {
		existing = ParseEnvFile(data)
	} else if !errors.Is(readErr, os.ErrNotExist) {
		return fmt.Errorf("failed to read %s: %w", envPath, readErr)
	}

	tag := options.ImageTag
	if tag == "" {
		if manifest, manifestErr := e.verifiedOfflineManifest(); manifestErr == nil && manifest != nil && manifest.Release != "" {
			tag = manifest.Release
		}
	}
	host := options.PublicHost
	if host == "" {
		host = DetectPublicHost()
	}

	rendered, err := RenderStackEnv(StackEnvParams{
		Plan:               p,
		SecretsDir:         secretsDir,
		HostDir:            stackDirAbs(stackDir),
		ImageTag:           tag,
		PublicHost:         host,
		ClusterSecret:      clusterSecret,
		ClickHousePassword: clickHousePassword,
		Existing:           existing,
		HostCPUs:           runtime.NumCPU(),
		InterfaceLookup:    options.InterfaceLookup,
	})
	if err != nil {
		return fmt.Errorf("failed to render stack environment: %w", err)
	}
	if err := writeProvisioningFile(envPath, []byte(rendered), stackEnvFilePerm); err != nil {
		return fmt.Errorf("failed to write %s: %w", envPath, err)
	}

	values := ParseEnvFile([]byte(rendered))
	uiPort := values["UI_PORT"]
	if uiPort == "" {
		uiPort = "3000"
	}
	e.mu.Lock()
	e.consoleURL = fmt.Sprintf("%s://%s", gatewayScheme(values), net.JoinHostPort(values["QUBESIGHT_PUBLIC_HOST"], uiPort))
	e.mu.Unlock()
	return nil
}

// stepLoadLocalImages: if there is an offline bundle, loads all images in the manifest (after the signature and digests are verified);
// then reports which of the images the stack requires are missing.
func (e *PrivilegedExecutor) stepLoadLocalImages(ctx context.Context, p *DetailedSetupPlan) error {
	options := e.localDeployOptions()
	stackDir, err := options.absoluteStackDir()
	if err != nil {
		return err
	}
	manifest, err := e.verifiedOfflineManifest()
	if err != nil {
		return err
	}
	if manifest == nil {
		return nil // no offline bundle: images are present locally or are provided from the registry/source
	}
	for _, image := range manifest.Images {
		imageRef := image.Repository + ":" + image.Tag
		if !safeContainerImageReference(imageRef) || !safeSetupFilename(image.Filename, ".tar") {
			return fmt.Errorf("offline bundle lists an unsafe image entry %q", imageRef)
		}
		if e.journal != nil && e.journal.IsStepCompleted(p.PlanHash, "local", "image_load:"+imageRef) {
			if stdout, _, code, runErr := options.docker(ctx, stackDir, "image", "inspect", "--format", "{{.Id}}", imageRef); runErr == nil && code == 0 && strings.TrimSpace(string(stdout)) != "" {
				// a resumed install trusts the name only when the image under it still has the declared digest (an entry without a digest keeps the old rule)
				if image.Digest == "" || imageIDMatchesDigest(string(stdout), image.Digest) {
					continue
				}
			}
		}
		archive := filepath.Join(e.bundleDir, "images", image.Filename)
		if isFixtureImageArchive(archive) {
			return fmt.Errorf("offline bundle %s is a test fixture (its image archives are placeholders), not a deployable release; pass --bundle-dir with a real release bundle, or --bundle-dir \"\" to use images that are already available on this host", e.bundleDir)
		}
		stdout, stderr, code, runErr := options.docker(ctx, stackDir, "load", "--input", archive)
		if runErr != nil || code != 0 {
			return commandFailure("offline image load failed for "+imageRef, stdout, stderr, code, runErr)
		}
		stdout, stderr, code, runErr = options.docker(ctx, stackDir, "image", "inspect", "--format", "{{.Id}}", imageRef)
		if runErr != nil || code != 0 || strings.TrimSpace(string(stdout)) == "" {
			return commandFailure("loaded image verification failed for "+imageRef, stdout, stderr, code, runErr)
		}
		warning, idErr := e.verifyLoadedImageIdentity(ctx, options, stackDir, image, archive, string(stdout))
		if idErr != nil {
			return idErr
		}
		e.warnStep("load_images", warning)
		if e.journal != nil {
			note := "Verified offline image loaded"
			if warning != "" {
				note = "Offline image loaded; no digest in the bundle manifest to verify its identity"
			}
			_ = e.journal.RecordStep(p.PlanHash, "local", "image_load:"+imageRef, "completed", note)
		}
	}

	// Are any of the images the stack requires missing? (pulling/building is not possible in an offline install)
	stdout, stderr, code, runErr := options.compose(ctx, stackDir, "config", "--images")
	if runErr != nil || code != 0 {
		return commandFailure("could not list the stack images", stdout, stderr, code, runErr)
	}
	var missing []string
	for _, ref := range strings.Fields(string(stdout)) {
		if !safeContainerImageReference(ref) {
			continue
		}
		if _, _, inspectCode, inspectErr := options.docker(ctx, stackDir, "image", "inspect", "--format", "{{.Id}}", ref); inspectErr != nil || inspectCode != 0 {
			missing = append(missing, ref)
		}
	}
	// If a virtual IP is requested, the keepalived image is also needed (it runs outside compose; config --images does not list it).
	if p.IngestVIP != "" {
		if _, _, inspectCode, inspectErr := options.docker(ctx, stackDir, "image", "inspect", "--format", "{{.Id}}", keepalivedImage); inspectErr != nil || inspectCode != 0 {
			missing = append(missing, keepalivedImage)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		return fmt.Errorf("offline bundle is missing images required by the stack: %s (rebuild the bundle with every image the stack uses)", strings.Join(missing, ", "))
	}
	return nil
}

// fixtureImageMarker is the marker at the start of the fake image archives of the deploy/offline test bundle in the repository.
const fixtureImageMarker = "QUBESIGHT_OFFLINE_FIXTURE_IMAGE"

// isFixtureImageArchive says whether the archive is a test placeholder rather than a real image (before it goes to docker load).
func isFixtureImageArchive(path string) bool {
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	head := make([]byte, len(fixtureImageMarker))
	n, _ := io.ReadFull(file, head)
	return string(head[:n]) == fixtureImageMarker
}

func (e *PrivilegedExecutor) stepDeployStack(ctx context.Context, p *DetailedSetupPlan) error {
	options := e.localDeployOptions()
	stackDir, err := options.absoluteStackDir()
	if err != nil {
		return err
	}
	args := []string{"up", "-d", "--remove-orphans"}
	if manifest, manifestErr := e.verifiedOfflineManifest(); manifestErr == nil && manifest != nil {
		args = append(args, "--pull", "never") // air-gapped bundle: do not reach out to the registry
	}
	if err := e.enableKafkaAuth(ctx, options, stackDir, args); err != nil {
		return err
	}
	stdout, stderr, code, runErr := options.compose(ctx, stackDir, args...)
	if runErr != nil || code != 0 {
		return commandFailure("failed to start the services (docker compose up)", stdout, stderr, code, runErr)
	}
	return nil
}

// kafkaAuthScript is the authentication script that runs in the Redpanda container (the same file as install.sh).
const kafkaAuthScript = "pipeline/redpanda/kafka-auth.sh"

// enableKafkaAuth protects Kafka with SASL/SCRAM + ACLs BEFORE the clients (same order as install.sh's "Kafka authentication" step;
// docs/KAFKA_AUTH.md): only Redpanda is started, the script writes the users (qs-admin, qs-worker, qs-ingest, qs-filebeat), topics and ACLs and
// turns SASL on; then the rpk credentials file (secrets/kafka_rpk.env, 0600) and KAFKA_SASL_ENABLED=true in .env are written and Redpanda is recreated with that file.
// This is why the clients get their credentials on first start. The script is idempotent: it also runs on a reinstall.
func (e *PrivilegedExecutor) enableKafkaAuth(ctx context.Context, options *LocalDeployOptions, stackDir string, upArgs []string) error {
	envPath := filepath.Join(stackDir, stackEnvFile)
	data, err := os.ReadFile(envPath)
	if err != nil {
		return fmt.Errorf("failed to read %s: %w", envPath, err)
	}
	values := ParseEnvFile(data)
	passwords := map[string]string{}
	for _, key := range []string{"KAFKA_ADMIN_PASSWORD", "KAFKA_WORKER_PASSWORD", "KAFKA_INGEST_PASSWORD", "KAFKA_FILEBEAT_PASSWORD"} {
		v := strings.TrimSpace(values[key])
		if len(v) < 24 || !safeEnvValue(v) || strings.ContainsAny(v, "'\"$`\\ ") {
			return fmt.Errorf("%s is missing or unsafe in %s (the stack environment must be rendered first)", key, envPath)
		}
		passwords[key] = v
	}
	runner, ok := options.runner().(LocalInputRunner)
	if !ok {
		return errors.New("the command runner cannot pass standard input (needed to send Kafka credentials without exposing them on the command line)")
	}
	script, err := stackFS.ReadFile(path.Join(stackRoot, kafkaAuthScript))
	if err != nil {
		return err
	}

	stdout, stderr, code, runErr := options.compose(ctx, stackDir, append(append([]string(nil), upArgs...), "redpanda")...)
	if runErr != nil || code != 0 {
		return commandFailure("failed to start Redpanda (docker compose up redpanda)", stdout, stderr, code, runErr)
	}
	var input bytes.Buffer
	fmt.Fprintf(&input, "export RPK_USER=qs-admin RPK_SASL_MECHANISM=SCRAM-SHA-256\nexport RPK_PASS=%s\n", passwords["KAFKA_ADMIN_PASSWORD"])
	fmt.Fprintf(&input, "export QS_KAFKA_WORKER_PASSWORD=%s\nexport QS_KAFKA_INGEST_PASSWORD=%s\nexport QS_KAFKA_FILEBEAT_PASSWORD=%s\n",
		passwords["KAFKA_WORKER_PASSWORD"], passwords["KAFKA_INGEST_PASSWORD"], passwords["KAFKA_FILEBEAT_PASSWORD"])
	input.Write(script)
	execArgs := append(composeBaseArgs(stackDir), "exec", "-T", "redpanda", "bash", "-s")
	stdout, stderr, code, runErr = runner.RunWithInput(ctx, stackDir, input.Bytes(), "docker", execArgs...)
	if runErr != nil || code != 0 {
		for _, pw := range passwords { // the script does not write passwords; still, they must not leak into the error detail
			stdout, stderr = []byte(RedactSecret(string(stdout), pw)), []byte(RedactSecret(string(stderr), pw))
		}
		return commandFailure("Kafka authentication setup failed ("+kafkaAuthScript+")", stdout, stderr, code, runErr)
	}

	secretsDir := strings.TrimSpace(values["QUBESIGHT_SECRETS_DIR"])
	if secretsDir == "" {
		if secretsDir, err = filepath.Abs(e.secretsDir); err != nil {
			return err
		}
	}
	rpkEnv := "RPK_USER=qs-admin\nRPK_PASS=" + passwords["KAFKA_ADMIN_PASSWORD"] + "\nRPK_SASL_MECHANISM=SCRAM-SHA-256\n"
	if err := writeProvisioningFile(filepath.Join(secretsDir, "kafka_rpk.env"), []byte(rpkEnv), 0o600); err != nil {
		return fmt.Errorf("failed to write kafka_rpk.env: %w", err)
	}
	if values["KAFKA_SASL_ENABLED"] != "true" {
		if err := writeProvisioningFile(envPath, setEnvLine(data, "KAFKA_SASL_ENABLED", "true"), stackEnvFilePerm); err != nil {
			return fmt.Errorf("failed to update %s: %w", envPath, err)
		}
	}
	stdout, stderr, code, runErr = options.compose(ctx, stackDir, "up", "-d", "--no-deps", "--force-recreate", "redpanda")
	if runErr != nil || code != 0 {
		return commandFailure("failed to recreate Redpanda with its Kafka credentials", stdout, stderr, code, runErr)
	}
	e.mu.Lock()
	e.appendEventLocked("deploy_stack", "running", "Kafka SASL/SCRAM + ACL enabled (users qs-admin, qs-worker, qs-ingest, qs-filebeat).", e.percent)
	e.mu.Unlock()
	return nil
}

// setEnvLine replaces the KEY line in the .env content (appends it at the end if absent); does not touch other lines.
func setEnvLine(data []byte, key, value string) []byte {
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	done := false
	for i, line := range lines {
		if k, _, ok := strings.Cut(strings.TrimSpace(line), "="); ok && strings.TrimSpace(k) == key && !strings.HasPrefix(strings.TrimSpace(line), "#") {
			lines[i] = key + "=" + value
			done = true
		}
	}
	if !done {
		lines = append(lines, key+"="+value)
	}
	return []byte(strings.Join(lines, "\n") + "\n")
}

func envPort(values map[string]string, key, fallback string) string {
	if v := strings.TrimSpace(values[key]); v != "" {
		return v
	}
	return fallback
}

// stepVerifyStack: waits until all services are healthy, then verifies API readiness (/readyz) and the UI.
func (e *PrivilegedExecutor) stepVerifyStack(ctx context.Context, p *DetailedSetupPlan) error {
	options := e.localDeployOptions()
	stackDir, err := options.absoluteStackDir()
	if err != nil {
		return err
	}
	stdout, stderr, code, runErr := options.compose(ctx, stackDir, "config", "--services")
	if runErr != nil || code != 0 {
		return commandFailure("could not list the stack services", stdout, stderr, code, runErr)
	}
	expected := strings.Fields(string(stdout))
	if len(expected) == 0 {
		return errors.New("the stack defines no services")
	}
	sort.Strings(expected)

	deadline := time.Now().Add(options.healthTimeout())
	var pending []string
	for {
		psOut, psErr, psCode, psRunErr := options.compose(ctx, stackDir, "ps", "--all", "--format", "json")
		if psRunErr != nil || psCode != 0 {
			return commandFailure("could not read service status (docker compose ps)", psOut, psErr, psCode, psRunErr)
		}
		entries, parseErr := parseComposePS(psOut)
		if parseErr != nil {
			return fmt.Errorf("could not parse docker compose ps output: %w", parseErr)
		}
		var failed []string
		pending, failed = evaluateStackState(expected, entries)
		if len(failed) > 0 {
			return fmt.Errorf("services failed to start: %s%s", strings.Join(failed, ", "), e.serviceLogHint(ctx, options, stackDir, failed))
		}
		if len(pending) == 0 {
			break
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("services did not become healthy within %s: %s%s", options.healthTimeout(), strings.Join(pending, ", "), e.serviceLogHint(ctx, options, stackDir, pending))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(options.pollInterval()):
		}
	}

	values := map[string]string{}
	if data, readErr := os.ReadFile(filepath.Join(stackDir, stackEnvFile)); readErr == nil {
		values = ParseEnvFile(data)
	}
	client := options.httpClient()
	scheme := gatewayScheme(values)
	checks := []struct{ label, url string }{
		{"control-plane /readyz", fmt.Sprintf("%s://127.0.0.1:%s/readyz", scheme, envPort(values, "API_PORT", "8085"))},
		{"ui", fmt.Sprintf("%s://127.0.0.1:%s/", scheme, envPort(values, "UI_PORT", "3000"))},
	}
	for _, check := range checks {
		if err := requireHealthyHTTPEventually(ctx, client, check.label, check.url, ""); err != nil {
			return err
		}
	}
	e.mu.Lock()
	e.servicesStarted = true
	e.mu.Unlock()
	return nil
}

// serviceLogHint returns the last log lines of the problem services (with secrets masked) as extra information.
func (e *PrivilegedExecutor) serviceLogHint(ctx context.Context, options *LocalDeployOptions, stackDir string, problems []string) string {
	var hint strings.Builder
	shown := 0
	for _, problem := range problems {
		service, _, _ := strings.Cut(problem, "=")
		if service == "" || shown >= 3 {
			continue
		}
		stdout, stderr, _, _ := options.compose(ctx, stackDir, "logs", "--no-color", "--tail", "15", service)
		if tail := tailLines(append(append([]byte(nil), stdout...), stderr...), 15); tail != "" {
			hint.WriteString("\n--- " + service + " ---\n" + tail)
			shown++
		}
	}
	return hint.String()
}

// rollbackLocalDeploy stops the plan's services after a failed install; data volumes are kept (no -v).
func (e *PrivilegedExecutor) rollbackLocalDeploy(ctx context.Context, p *DetailedSetupPlan) []string {
	options := e.localDeployOptions()
	if options == nil || p == nil {
		return nil
	}
	stackDir, err := options.absoluteStackDir()
	if err != nil {
		return []string{err.Error()}
	}
	if _, statErr := os.Stat(filepath.Join(stackDir, stackEnvFile)); statErr != nil {
		return nil // if .env was never written, compose was never run
	}
	var warnings []string
	if stdout, stderr, code, runErr := options.compose(ctx, stackDir, "down", "--remove-orphans"); runErr != nil || code != 0 {
		warnings = append(warnings, commandFailure("service stop failed", stdout, stderr, code, runErr).Error())
	}
	if e.journal != nil {
		for _, step := range []string{"deploy_stack", "verify_health"} {
			_ = e.journal.RecordStep(p.PlanHash, "cluster", step, "invalidated", "Rollback stopped plan-owned services")
		}
	}
	e.mu.Lock()
	e.servicesStarted = false
	e.mu.Unlock()
	return warnings
}

// stackDirAbs returns the absolute form of the stack directory (the updater runs docker compose with this exact path).
func stackDirAbs(dir string) string {
	if abs, err := filepath.Abs(dir); err == nil {
		return abs
	}
	return dir
}

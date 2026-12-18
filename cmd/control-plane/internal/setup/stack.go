// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"bufio"
	"crypto/rand"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// stackFS carries the source files of the single-host (standalone) stack: docker-compose.yml, the .env template and the pipeline/
// configurations. The source of truth is the docker-compose.yml and pipeline/ directory at the repo root; `make sync-stack` refreshes
// this copy and TestStackAssetsMatchRepo fails if the copies diverge. This way the wizard and install.sh install the same stack.
//
//go:embed all:stack
var stackFS embed.FS

const (
	stackRoot         = "stack"
	stackComposeFile  = "docker-compose.yml"
	stackEnvTemplate  = ".env.example"
	stackEnvFile      = ".env"
	stackDefaultTag   = "latest"
	stackDefaultHost  = "localhost"
	stackEnvFilePerm  = 0o600
	stackAssetDirPerm = 0o755
)

// stackOneShotServices are one-shot startup jobs: they are expected to run and exit successfully (they count as healthy).
var stackOneShotServices = map[string]bool{"data-init": true, "minio-init": true}

// StackAssetPaths returns the sorted paths of the embedded stack files (relative to the stack/ root).
func StackAssetPaths() ([]string, error) {
	var paths []string
	err := fs.WalkDir(stackFS, stackRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			paths = append(paths, strings.TrimPrefix(p, stackRoot+"/"))
		}
		return nil
	})
	sort.Strings(paths)
	return paths, err
}

// StageStackFiles writes the embedded stack files under dir only if they are MISSING. No existing file is overwritten:
// pipeline/vector/vector.yaml and reports.json are state rewritten by the control-plane at runtime,
// and docker-compose.yml (when working from the source repo) is the repo's own copy. Files that were left untouched
// and differ from the embedded version are returned separately.
func StageStackFiles(dir string) (created, differing []string, err error) {
	if err := os.MkdirAll(dir, stackAssetDirPerm); err != nil {
		return nil, nil, fmt.Errorf("stack directory %s: %w", dir, err)
	}
	paths, err := StackAssetPaths()
	if err != nil {
		return nil, nil, err
	}
	for _, rel := range paths {
		if rel == stackEnvTemplate {
			continue // used to generate the template .env; not written to the working directory
		}
		data, readErr := stackFS.ReadFile(path.Join(stackRoot, rel))
		if readErr != nil {
			return created, differing, readErr
		}
		target := filepath.Join(dir, filepath.FromSlash(rel))
		if existing, statErr := os.ReadFile(target); statErr == nil {
			if string(existing) != string(data) {
				differing = append(differing, rel)
			}
			continue
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return created, differing, statErr
		}
		if err := os.MkdirAll(filepath.Dir(target), stackAssetDirPerm); err != nil {
			return created, differing, err
		}
		mode := os.FileMode(0o644)
		if strings.HasSuffix(rel, ".sh") {
			mode = 0o755
		}
		if err := writeProvisioningFile(target, data, mode); err != nil {
			return created, differing, fmt.Errorf("write %s: %w", target, err)
		}
		created = append(created, rel)
	}
	return created, differing, nil
}

// ParseEnvFile reads KEY=VALUE lines (comments and blank lines are skipped; quotes are not supported, a simple format compatible with the compose .env).
func ParseEnvFile(data []byte) map[string]string {
	values := make(map[string]string)
	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		values[strings.TrimSpace(key)] = strings.TrimSpace(value)
	}
	return values
}

// StackEnvParams, RenderStackEnv girdisidir.
type StackEnvParams struct {
	Plan *DetailedSetupPlan
	// SecretsDir must be an absolute path; compose mounts the PostgreSQL password files from here.
	SecretsDir string
	// HostDir is the absolute path of the stack (docker-compose.yml + .env) on the host machine. The update service runs compose through this path.
	HostDir string
	// ImageTag is the QUBESIGHT_VERSION value (the manifest version in the offline bundle; "latest" in a source build).
	ImageTag string
	// PublicHost is the name/IP that remote log shippers connect to (the Kafka advertised address).
	PublicHost string
	// ClusterSecret and ClickHousePassword come from the wizard's existing secret files, so they stay consistent with qubesight.conf.
	ClusterSecret      string
	ClickHousePassword string
	// Existing holds the current .env values: secret values and operator settings (port, profile, bind address) are PRESERVED.
	Existing map[string]string
	// HostCPUs is this machine's CPU count (0 = unknown, no limit). Docker refuses to create a container whose CPU limit exceeds the number of cores
	// on the machine ("range of CPUs is from 0.01 to N"); so that the installation does not fail to start only because of this, CPU limits coming from the plan are capped to this number.
	HostCPUs int
	// Random can be injected for tests (n bytes -> hex string).
	Random func(n int) (string, error)
	// InterfaceLookup finds the interface that carries the server address when the plan asks for a virtual IP (replaced in tests; empty means this machine).
	InterfaceLookup interfaceLookup
}

func randomHex(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := io.ReadFull(rand.Reader, buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// RenderStackEnv produces the working .env content from the embedded .env.example template.
//
// Rules: (1) keys that belong to the plan (admin, resource limits, version, password directory) are always written from the plan;
// (2) secret values are kept AS IS if they are already filled in the existing .env (the databases were initialized with these values; they cannot be rotated),
// otherwise they are generated; (3) all other keys keep their existing value, or take the template default if there is none.
func RenderStackEnv(p StackEnvParams) (string, error) {
	if p.Plan == nil {
		return "", errors.New("setup plan is required")
	}
	if p.Plan.AdminUser == "" || p.Plan.AdminPasswordHash == "" {
		return "", errors.New("administrator account is required to render the stack environment")
	}
	if !filepath.IsAbs(p.SecretsDir) {
		return "", fmt.Errorf("secrets directory must be an absolute path, got %q", p.SecretsDir)
	}
	random := p.Random
	if random == nil {
		random = randomHex
	}
	template, err := stackFS.ReadFile(path.Join(stackRoot, stackEnvTemplate))
	if err != nil {
		return "", err
	}
	existing := p.Existing
	if existing == nil {
		existing = map[string]string{}
	}

	tag := p.ImageTag
	if tag == "" {
		// In a source build the version is the template's QUBESIGHT_VERSION (MAJOR.MINOR.PATCH): Patch Management reads the installed version from it.
		tag = ParseEnvFile(template)["QUBESIGHT_VERSION"]
	}
	if tag == "" {
		tag = stackDefaultTag
	}
	host := p.PublicHost
	if host == "" {
		host = stackDefaultHost
	}
	if !safeEnvValue(host) || !safeEnvValue(tag) || !safeEnvValue(p.Plan.AdminUser) {
		return "", errors.New("unsafe character in host, image tag, or administrator name")
	}

	// 1. Plana ait anahtarlar.
	forced := map[string]string{
		"BOOTSTRAP_ADMIN_USER":              p.Plan.AdminUser,
		"BOOTSTRAP_ADMIN_PASSWORD_HASH_B64": base64.StdEncoding.EncodeToString([]byte(p.Plan.AdminPasswordHash)),
		// No plaintext password: only the bcrypt hash is provided; the control-plane prefers the hash.
		"BOOTSTRAP_ADMIN_PASSWORD": "",
		"QUBESIGHT_VERSION":        tag,
		"QUBESIGHT_SECRETS_DIR":    p.SecretsDir,
		"CONTROL_PLANE_CPUS":       capComposeCPU(composeCPU(p.Plan.Resources.ControlPlaneCPU, "1.0"), p.HostCPUs),
		"CONTROL_PLANE_MEMORY":     composeMemory(p.Plan.Resources.ControlPlaneMemory, "1536M"),
		"WORKER_CPUS":              capComposeCPU(composeCPU(p.Plan.Resources.WorkerCPU, "1.0"), p.HostCPUs),
		"WORKER_MEMORY":            composeMemory(p.Plan.Resources.WorkerMemory, "1G"),
	}
	// Expected load (the wizard's "expected TPS" question): Settings -> Benchmark reads it as a target. If not specified, the existing .env value is left untouched.
	if p.Plan.Capacity.ExpectedTPS > 0 {
		forced["EXPECTED_TPS"] = strconv.Itoa(p.Plan.Capacity.ExpectedTPS)
		forced["EXPECTED_INGEST_PATH"] = p.Plan.Capacity.IngestPath
		forced["EXPECTED_SQL_PROFILE"] = p.Plan.Capacity.SQLProfile
	}
	// The recommended ClickHouse/Vector limits are written only if the plan provided them (otherwise the stack default or the operator's value stays).
	for _, r := range []struct{ key, value string }{
		{"CLICKHOUSE_CPUS", capComposeCPU(composeCPU(p.Plan.Resources.ClickHouseCPU, ""), p.HostCPUs)},
		{"CLICKHOUSE_MEMORY", composeMemory(p.Plan.Resources.ClickHouseMemory, "")},
		{"VECTOR_CPUS", capComposeCPU(composeCPU(p.Plan.Resources.VectorCPU, ""), p.HostCPUs)},
		{"VECTOR_MEMORY", composeMemory(p.Plan.Resources.VectorMemory, "")},
	} {
		if r.value != "" {
			forced[r.key] = r.value
		}
	}
	// If the plan gave no ClickHouse cores and the .env is still at the template's value, the limit is written according to the machine (clickHouseHostCPU).
	if _, set := forced["CLICKHOUSE_CPUS"]; !set {
		cur := strings.TrimSpace(existing["CLICKHOUSE_CPUS"])
		if v := clickHouseHostCPU(p.HostCPUs); v != "" && (cur == "" || cur == ParseEnvFile(template)["CLICKHOUSE_CPUS"]) {
			forced["CLICKHOUSE_CPUS"] = v
		}
	}
	if p.HostDir != "" {
		if !filepath.IsAbs(p.HostDir) {
			return "", fmt.Errorf("stack directory must be an absolute path, got %q", p.HostDir)
		}
		forced["QUBESIGHT_HOST_DIR"] = p.HostDir
	}
	// The update service exists only if the updater profile is enabled; determine its address from the profile (empty = "not installed").
	profiles := strings.TrimSpace(existing["COMPOSE_PROFILES"])
	if _, set := existing["COMPOSE_PROFILES"]; !set {
		profiles = ParseEnvFile(template)["COMPOSE_PROFILES"]
	}
	forced["UPDATER_URL"] = ""
	for _, prof := range strings.Split(profiles, ",") {
		if strings.TrimSpace(prof) == "updater" {
			forced["UPDATER_URL"] = "http://updater:9090"
		}
	}

	// Log ingest virtual IP (same keys as install.sh --vip): if the plan wants it, the address, prefix and interface are written; if not, they are cleared.
	if p.Plan.IngestVIP != "" {
		vipHost := strings.TrimSpace(existing["QUBESIGHT_PUBLIC_HOST"])
		if vipHost == "" || vipHost == stackDefaultHost {
			vipHost = host
		}
		v, err := resolveIngestVIP(p.Plan.IngestVIP, vipHost, p.InterfaceLookup)
		if err != nil {
			return "", err
		}
		forced["QUBESIGHT_INGEST_VIP"] = v.Addr
		forced["QUBESIGHT_INGEST_VIP_PREFIX"] = strconv.Itoa(v.Prefix)
		forced["QUBESIGHT_INGEST_IFACE"] = v.Iface
	} else {
		forced["QUBESIGHT_INGEST_VIP"], forced["QUBESIGHT_INGEST_VIP_PREFIX"], forced["QUBESIGHT_INGEST_IFACE"] = "", "", ""
	}

	// 2. Secret values: an existing filled value is kept; otherwise the wizard file or a new random value is used.
	secrets := map[string]func() (string, error){
		"CLICKHOUSE_PASSWORD": func() (string, error) {
			if p.ClickHousePassword != "" {
				return p.ClickHousePassword, nil
			}
			return random(16)
		},
		"INTERNAL_API_TOKEN": func() (string, error) {
			if p.ClusterSecret != "" {
				return p.ClusterSecret, nil
			}
			return random(32)
		},
		// The update service (Docker socket) and the front gate use their own tokens; they are not shared with INTERNAL_API_TOKEN.
		"UPDATER_API_TOKEN":   func() (string, error) { return random(32) },
		"GATEWAY_ADMIN_TOKEN": func() (string, error) { return random(32) },
		// A separate token for GUI certificate management (control-plane -> front gate): the update service does not know it.
		"GATEWAY_TLS_TOKEN":   func() (string, error) { return random(32) },
		"GUARDIUM_SECRET_KEY": func() (string, error) { return random(32) },
		// The MinIO root identity is random (no longer the old fixed "qubesight"). On an installation that already has a password (and may have been
		// started with the compose default user name) the user name stays "qubesight": if the root identity changes, MinIO cannot read its configuration.
		"MINIO_ROOT_USER": func() (string, error) {
			if strings.TrimSpace(existing["MINIO_ROOT_PASSWORD"]) != "" {
				return "qubesight", nil
			}
			suffix, err := random(6)
			return "qsminio" + suffix, err
		},
		"MINIO_ROOT_PASSWORD":         func() (string, error) { return random(16) },
		"RESTORE_MYSQL_ROOT_PASSWORD": func() (string, error) { return random(16) },
		// Passwords of the Kafka (Redpanda) SASL/SCRAM users (48 hex characters; docs/KAFKA_AUTH.md). KAFKA_SASL_ENABLED is not written here:
		// the deploy step sets it to true after it has written the users/ACLs on the broker and enabled SASL (stepDeployStack -> enableKafkaAuth).
		"KAFKA_ADMIN_PASSWORD":    func() (string, error) { return random(24) },
		"KAFKA_WORKER_PASSWORD":   func() (string, error) { return random(24) },
		"KAFKA_INGEST_PASSWORD":   func() (string, error) { return random(24) },
		"KAFKA_FILEBEAT_PASSWORD": func() (string, error) { return random(24) },
	}
	resolvedSecrets := make(map[string]string, len(secrets))
	for key, generate := range secrets {
		if current := strings.TrimSpace(existing[key]); current != "" {
			resolvedSecrets[key] = current
			continue
		}
		value, genErr := generate()
		if genErr != nil {
			return "", fmt.Errorf("generate %s: %w", key, genErr)
		}
		resolvedSecrets[key] = value
	}

	// Hot/cold data (same keys as install.sh --hot-days/--cold-*). In local mode the MinIO profile is enabled, the access key is MinIO's
	// root identity, and MinIO is no longer counted as "optional" in the topology dashboard.
	coldEnv, err := coldTierEnv(p.Plan.ColdTier, resolvedSecrets["MINIO_ROOT_USER"], resolvedSecrets["MINIO_ROOT_PASSWORD"], existing)
	if err != nil {
		return "", err
	}
	for key, value := range coldEnv {
		forced[key] = value
	}
	// Backup location: if SFTP or "later" was chosen, the control-plane does not make the locked store the backup location on first start (same as install.sh).
	for key, value := range backupLocationEnv(p.Plan.Backup) {
		forced[key] = value
	}
	if p.Plan.ColdTier.Mode == ColdModeLocal {
		forced["COMPOSE_PROFILES"] = withProfile(profiles, "minio")
		optional, set := existing["TOPOLOGY_OPTIONAL_NODES"]
		if !set {
			optional = ParseEnvFile(template)["TOPOLOGY_OPTIONAL_NODES"]
		}
		forced["TOPOLOGY_OPTIONAL_NODES"] = withoutItem(optional, "minio-s3")
	}

	// 3. Operator settings: keep the existing value; on a new installation the public address comes from the wizard.
	// GATEWAY_TLS_HOSTS: the name the front gate's self-signed certificate will cover (the public address if empty); preserved if the operator wrote something else.
	defaultsOverride := map[string]string{"QUBESIGHT_PUBLIC_HOST": host, "GATEWAY_TLS_HOSTS": host}

	seen := make(map[string]bool)
	var out strings.Builder
	scanner := bufio.NewScanner(strings.NewReader(string(template)))
	for scanner.Scan() {
		line := scanner.Text()
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			out.WriteString(line + "\n")
			continue
		}
		key, templateValue, ok := strings.Cut(trimmed, "=")
		if !ok {
			out.WriteString(line + "\n")
			continue
		}
		key = strings.TrimSpace(key)
		seen[key] = true
		value := strings.TrimSpace(templateValue)
		switch {
		case hasKey(forced, key):
			value = forced[key]
		case hasKey(resolvedSecrets, key):
			value = resolvedSecrets[key]
		case strings.TrimSpace(existing[key]) != "" || (hasKey(existing, key) && !hasKey(defaultsOverride, key)):
			value = existing[key]
		case hasKey(defaultsOverride, key):
			value = defaultsOverride[key]
		}
		if !safeEnvValue(value) {
			return "", fmt.Errorf("unsafe value for %s", key)
		}
		out.WriteString(key + "=" + value + "\n")
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}

	// Operator keys that are not in the template but exist in the current .env (e.g. a custom setting) must not be lost.
	extra := make([]string, 0)
	for key := range existing {
		if !seen[key] {
			extra = append(extra, key)
		}
	}
	// Plan/secret keys that are not in the template (QUBESIGHT_SECRETS_DIR is commented out) are added.
	for key := range forced {
		if !seen[key] && !contains(extra, key) {
			extra = append(extra, key)
		}
	}
	for key := range resolvedSecrets {
		if !seen[key] && !contains(extra, key) {
			extra = append(extra, key)
		}
	}
	sort.Strings(extra)
	for _, key := range extra {
		value := existing[key]
		switch {
		case hasKey(forced, key):
			value = forced[key]
		case hasKey(resolvedSecrets, key):
			value = resolvedSecrets[key]
		}
		if !safeEnvValue(value) {
			return "", fmt.Errorf("unsafe value for %s", key)
		}
		out.WriteString(key + "=" + value + "\n")
	}
	return out.String(), nil
}

func hasKey(m map[string]string, key string) bool { _, ok := m[key]; return ok }

func contains(list []string, item string) bool {
	for _, v := range list {
		if v == item {
			return true
		}
	}
	return false
}

// safeEnvValue ensures that a compose .env value contains no character that would trigger a comment, a line break, quotes or $ interpolation.
func safeEnvValue(value string) bool {
	return !strings.ContainsAny(value, "\r\n\"'`$#\\") && !strings.ContainsAny(value, " \t")
}

// composeMemory converts a Kubernetes-style memory amount (2Gi) to the compose format (2G).
func composeMemory(quantity, fallback string) string {
	q := strings.TrimSpace(quantity)
	for _, unit := range []struct{ from, to string }{{"Ti", "T"}, {"Gi", "G"}, {"Mi", "M"}} {
		if strings.HasSuffix(q, unit.from) {
			if n := strings.TrimSuffix(q, unit.from); n != "" && strings.Trim(n, "0123456789") == "" {
				return n + unit.to
			}
		}
	}
	return fallback
}

// clickHouseHostCPU: ClickHouse's default core limit according to the machine. Two cores are left to the ingest pipeline (Vector, Redpanda, worker) and the control
// plane, and the rest belongs to ClickHouse (at least 2). Queries speed up with the core count: the fixed 2.0 in the template left
// ClickHouse on 2 cores on the 8-core lab server (question-answer took 44 s while the machine was 93% idle; 17 s with 6 cores). The limits are ceilings, not reserved cores.
// hostCPUs <= 0 (unknown): "".
func clickHouseHostCPU(hostCPUs int) string {
	if hostCPUs <= 0 {
		return ""
	}
	n := hostCPUs - 2
	if n < 2 {
		n = 2
	}
	if n > hostCPUs {
		n = hostCPUs
	}
	return strconv.Itoa(n) + ".0"
}

// capComposeCPU caps a compose CPU value (e.g. "6.0") to the number of cores on the machine; returns it as is if hostCPUs <= 0 or the value cannot be parsed.
func capComposeCPU(value string, hostCPUs int) string {
	if hostCPUs <= 0 || value == "" {
		return value
	}
	f, err := strconv.ParseFloat(value, 64)
	if err != nil || f <= float64(hostCPUs) {
		return value
	}
	return strconv.Itoa(hostCPUs) + ".0"
}

// composeCPU converts "500m" -> "0.5" and "2" -> "2.0".
func composeCPU(quantity, fallback string) string {
	q := strings.TrimSpace(quantity)
	if q == "" {
		return fallback
	}
	if strings.HasSuffix(q, "m") {
		n := strings.TrimSuffix(q, "m")
		if n == "" || strings.Trim(n, "0123456789") != "" {
			return fallback
		}
		milli := 0
		for _, r := range n {
			milli = milli*10 + int(r-'0')
		}
		if milli <= 0 {
			return fallback
		}
		return fmt.Sprintf("%d.%03d", milli/1000, milli%1000)
	}
	if strings.Trim(q, "0123456789") != "" {
		return fallback
	}
	return q + ".0"
}

// DetectPublicHost finds the local IPv4 address of the default route (sends no packets; a UDP "connection" only consults the routing
// table). Returns "localhost" if none is found.
func DetectPublicHost() string {
	conn, err := net.Dial("udp4", "198.51.100.1:9")
	if err != nil {
		return stackDefaultHost
	}
	defer conn.Close()
	if addr, ok := conn.LocalAddr().(*net.UDPAddr); ok && addr.IP != nil && !addr.IP.IsLoopback() && !addr.IP.IsUnspecified() {
		return addr.IP.String()
	}
	return stackDefaultHost
}

// StackAsset returns a single file (path relative to the stack/ root) from the embedded stack.
func StackAsset(rel string) ([]byte, error) {
	return stackFS.ReadFile(path.Join(stackRoot, rel))
}

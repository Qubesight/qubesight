// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/infraupg"
)

// repoRootFile reads a file relative to the repo root from the module directory (cmd/control-plane/internal/setup); skips if running outside the repo.
func repoRootFile(t *testing.T, rel string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "..", filepath.FromSlash(rel)))
	if err != nil {
		t.Skipf("depo kök dosyası okunamadı (%s): %v", rel, err)
	}
	return data
}

// The stack embedded in the wizard binary must be THE SAME as the stack install.sh installs: if the root docker-compose.yml, .env.example
// and pipeline/ change and `make sync-stack` was not run, this test fails.
func TestStackAssetsMatchRepo(t *testing.T) {
	paths, err := StackAssetPaths()
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) < 8 {
		t.Fatalf("gömülü yığın eksik görünüyor: %v", paths)
	}
	for _, rel := range paths {
		source := rel
		switch {
		case strings.HasPrefix(rel, "deploy/keepalived/"):
			// Log ingest virtual IP image (the wizard builds it when there is internet): source deploy/cluster/keepalived.
			source = "deploy/cluster/keepalived/" + strings.TrimPrefix(rel, "deploy/keepalived/")
		case strings.HasPrefix(rel, "deploy/minio/"):
			// Locked store (MinIO) image: source deploy/minio. (It used to be looked up under pipeline/; when the file was not found the test was skipped
			// entirely and the pipeline/ files were never compared.)
			source = rel
		case strings.HasPrefix(rel, "deploy/derived/"):
			// Derived vendor images (PostgreSQL, MySQL restore helper): source deploy/derived.
			source = rel
		case rel != "docker-compose.yml" && rel != ".env.example":
			source = filepath.ToSlash(filepath.Join("pipeline", strings.TrimPrefix(rel, "pipeline/")))
		}
		want := repoRootFile(t, source)
		got, readErr := stackFS.ReadFile("stack/" + rel)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if string(got) != string(want) {
			t.Fatalf("gömülü %s kök dosyadan farklı; `make sync-stack` çalıştırın", rel)
		}
	}
	// The reverse: none of the files under the root pipeline/ may be missing from the embedded copy.
	for _, rel := range []string{"pipeline/clickhouse/init.sql", "pipeline/clickhouse/storage.xml", "pipeline/clickhouse/storage.local.xml", "pipeline/clickhouse/memory.xml", "pipeline/clickhouse/qs-start.sh", "pipeline/clickhouse/system-logs.xml", "pipeline/clickhouse/users.xml", "pipeline/postgres/init-roles.sh", "pipeline/vector/vector.yaml"} {
		if _, readErr := stackFS.ReadFile("stack/" + rel); readErr != nil {
			t.Fatalf("gömülü yığında %s yok", rel)
		}
	}
}

// QUBESIGHT_VERSION in the template must equal the repo's VERSION file: when the version was bumped and the template forgotten, new installations
// came up with old images (lab, Oct 27: a 2.0.2 install started with 2.0.0 and pulled the cluster definition back to the old version). The embedded copy is kept
// identical to the root by TestStackAssetsMatchRepo; here both are tied to VERSION.
func TestEnvExampleVersionMatchesVERSION(t *testing.T) {
	want := strings.TrimSpace(string(repoRootFile(t, "VERSION")))
	if want == "" {
		t.Fatal("VERSION boş")
	}
	if got := ParseEnvFile(repoRootFile(t, ".env.example"))["QUBESIGHT_VERSION"]; got != want {
		t.Fatalf(".env.example QUBESIGHT_VERSION=%q, VERSION=%q: şablonu güncelleyip `make sync-stack` çalıştırın", got, want)
	}
	tmpl, err := stackFS.ReadFile("stack/.env.example")
	if err != nil {
		t.Fatal(err)
	}
	if got := ParseEnvFile(tmpl)["QUBESIGHT_VERSION"]; got != want {
		t.Fatalf("gömülü stack/.env.example QUBESIGHT_VERSION=%q, VERSION=%q: `make sync-stack` çalıştırın", got, want)
	}
}

// The Helm chart's appVersion and the default tag of the three product images (control-plane, worker, ui) must equal VERSION: the chart lived
// outside the root, somewhere the patch mechanism (VERSION -> images) does not see, and had stayed at "2.0.0" (2.0.140 work, item A3).
// When bumping the version run `scripts/release/sync-helm-version.sh`; the release script performs the same check (check-helm-version.sh).
func TestHelmChartVersionMatchesVERSION(t *testing.T) {
	want := strings.TrimSpace(string(repoRootFile(t, "VERSION")))
	if want == "" {
		t.Fatal("VERSION boş")
	}
	chart := string(repoRootFile(t, "deploy/helm/qubesight/Chart.yaml"))
	m := regexp.MustCompile(`(?m)^appVersion:\s*"?([^"\s]+)"?\s*$`).FindStringSubmatch(chart)
	if m == nil {
		t.Fatal("Chart.yaml içinde appVersion yok")
	}
	if m[1] != want {
		t.Fatalf("Chart.yaml appVersion=%q, VERSION=%q: `scripts/release/sync-helm-version.sh` çalıştırın", m[1], want)
	}
	values := string(repoRootFile(t, "deploy/helm/qubesight/values.yaml"))
	for _, repo := range []string{"qubesight/control-plane", "qubesight/worker", "qubesight/ui"} {
		re := regexp.MustCompile(`(?m)repository:\s*` + regexp.QuoteMeta(repo) + `\s*\n\s*tag:\s*"?([^"\s]+)"?`)
		tm := re.FindStringSubmatch(values)
		if tm == nil {
			t.Fatalf("values.yaml içinde %s imaj etiketi yok", repo)
		}
		if tm[1] != want {
			t.Fatalf("values.yaml %s tag=%q, VERSION=%q: `scripts/release/sync-helm-version.sh` çalıştırın", repo, tm[1], want)
		}
	}
}

func TestStageStackFiles_CreatesMissingAndNeverOverwrites(t *testing.T) {
	dir := t.TempDir()
	// The operator/application may have changed the Vector configuration that the control-plane rewrites at runtime.
	vector := filepath.Join(dir, "pipeline", "vector", "vector.yaml")
	if err := os.MkdirAll(filepath.Dir(vector), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(vector, []byte("# runtime generated\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	created, differing, err := StageStackFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(vector); string(got) != "# runtime generated\n" {
		t.Fatalf("var olan vector.yaml ezildi: %q", got)
	}
	if len(differing) != 1 || differing[0] != "pipeline/vector/vector.yaml" {
		t.Fatalf("farklı kalan dosya bildirilmeli: %v", differing)
	}
	for _, rel := range []string{"docker-compose.yml", "pipeline/clickhouse/init.sql", "pipeline/postgres/init-roles.sh"} {
		if !contains(created, rel) {
			t.Fatalf("%s oluşturulmalıydı: %v", rel, created)
		}
	}
	if contains(created, ".env.example") {
		t.Fatal("şablon çalışma dizinine yazılmamalı")
	}
	info, err := os.Stat(filepath.Join(dir, "pipeline", "postgres", "init-roles.sh"))
	if err != nil || info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("init-roles.sh çalıştırılabilir olmalı: %v %v", err, info)
	}

	// The second run writes nothing.
	created2, _, err := StageStackFiles(dir)
	if err != nil || len(created2) != 0 {
		t.Fatalf("ikinci çalıştırma dosya yazmamalı: %v %v", created2, err)
	}
}

func deterministicRandom() func(n int) (string, error) {
	counter := 0
	return func(n int) (string, error) {
		counter++
		return strings.Repeat(string(rune('a'+counter%20)), n*2), nil
	}
}

func envPlan(t *testing.T) *DetailedSetupPlan {
	t.Helper()
	plan := DefaultDetailedSetupPlan()
	plan.AdminUser = "qsadmin"
	plan.AdminPassword = "Render-Strong!2026"
	plan.Resources.ControlPlaneCPU = "500m"
	plan.Resources.ControlPlaneMemory = "2Gi"
	plan.Resources.WorkerCPU = "4"
	plan.Resources.WorkerMemory = "512Mi"
	if err := plan.Validate(); err != nil {
		t.Fatal(err)
	}
	return plan
}

func TestRenderStackEnv_PlanSecretsAndDefaults(t *testing.T) {
	plan := envPlan(t)
	rendered, err := RenderStackEnv(StackEnvParams{
		Plan: plan, SecretsDir: "/opt/qubesight/secrets", HostDir: "/opt/qubesight", ImageTag: "2.0.0", PublicHost: "10.1.2.3",
		ClusterSecret: "cluster-secret-value-0123456789abcdef", ClickHousePassword: "clickhouse-admin-value-0123456789",
		Random: deterministicRandom(),
	})
	if err != nil {
		t.Fatal(err)
	}
	env := ParseEnvFile([]byte(rendered))
	if env["BOOTSTRAP_ADMIN_USER"] != "qsadmin" {
		t.Fatalf("yönetici kullanıcı adı plandan gelmeli: %q", env["BOOTSTRAP_ADMIN_USER"])
	}
	hash, _ := base64.StdEncoding.DecodeString(env["BOOTSTRAP_ADMIN_PASSWORD_HASH_B64"])
	if string(hash) != plan.AdminPasswordHash {
		t.Fatal("bcrypt özeti plandakiyle aynı olmalı")
	}
	if env["BOOTSTRAP_ADMIN_PASSWORD"] != "" || strings.Contains(rendered, "Render-Strong!2026") {
		t.Fatal("düz parola yazılmamalı")
	}
	if env["INTERNAL_API_TOKEN"] != "cluster-secret-value-0123456789abcdef" || env["CLICKHOUSE_PASSWORD"] != "clickhouse-admin-value-0123456789" {
		t.Fatal("sihirbazın var olan gizli değerleri kullanılmalı")
	}
	// Updater and gateway admin tokens are their own secrets: the public gateway, the worker and the SNMP receiver hold
	// INTERNAL_API_TOKEN, and none of them may be able to drive the component that has the Docker socket.
	for _, key := range []string{"UPDATER_API_TOKEN", "GATEWAY_ADMIN_TOKEN"} {
		if len(env[key]) != 64 || env[key] == env["INTERNAL_API_TOKEN"] {
			t.Fatalf("%s must be generated (64 hex chars) and differ from INTERNAL_API_TOKEN: %q", key, env[key])
		}
	}
	if env["UPDATER_API_TOKEN"] == env["GATEWAY_ADMIN_TOKEN"] {
		t.Fatal("the updater and gateway tokens must be different secrets")
	}
	if len(env["GUARDIUM_SECRET_KEY"]) != 64 {
		t.Fatalf("üretilen anahtar uzunluğu: guardium=%d (beklenen 64)", len(env["GUARDIUM_SECRET_KEY"]))
	}
	want := map[string]string{
		"QUBESIGHT_VERSION": "2.0.0", "QUBESIGHT_PUBLIC_HOST": "10.1.2.3", "QUBESIGHT_SECRETS_DIR": "/opt/qubesight/secrets",
		"CONTROL_PLANE_CPUS": "0.500", "CONTROL_PLANE_MEMORY": "2G", "WORKER_CPUS": "4.0", "WORKER_MEMORY": "512M",
		// Cold store default (single host): local MinIO -> the minio profile is enabled, and MinIO is no longer "optional" in the topology.
		"COMPOSE_PROFILES": "restore,updater,minio", "TOPOLOGY_OPTIONAL_NODES": "", "BIND_ADMIN": "127.0.0.1", "UI_PORT": "3000", "ENVIRONMENT": "",
		"QUBESIGHT_COLD_MODE": "local", "QUBESIGHT_HOT_DAYS": "365", "QUBESIGHT_COLD_YEARS": "5", "QUBESIGHT_COLD_S3_ENDPOINT": "minio:9000",
		"QUBESIGHT_COLD_S3_SECURE": "false", "QUBESIGHT_COLD_S3_BUCKET": "qubesight-worm",
		"QUBESIGHT_HOST_DIR": "/opt/qubesight", "UPDATER_URL": "http://updater:9090",
		"CLICKHOUSE_STORAGE_CONFIG": "./pipeline/clickhouse/storage.local.xml",
	}
	for key, value := range want {
		if env[key] != value {
			t.Fatalf("%s = %q, beklenen %q", key, env[key], value)
		}
	}
	if !strings.Contains(rendered, "# --- Network ---") {
		t.Fatal("şablon yorumları korunmalı")
	}
}

// The in-app updater reads the installed release from .env, so a wizard install without an explicit tag must record the
// repository's semantic version (not "latest"), and the updater address must follow the updater profile.
func TestRenderStackEnv_VersionDefaultsToTemplateAndUpdaterFollowsProfile(t *testing.T) {
	plan := envPlan(t)
	rendered, err := RenderStackEnv(StackEnvParams{Plan: plan, SecretsDir: "/opt/qs/secrets", HostDir: "/opt/qs", Random: deterministicRandom()})
	if err != nil {
		t.Fatal(err)
	}
	env := ParseEnvFile([]byte(rendered))
	if v := env["QUBESIGHT_VERSION"]; v == "latest" || !regexp.MustCompile(`^\d+\.\d+\.\d+$`).MatchString(v) {
		t.Fatalf("QUBESIGHT_VERSION = %q, want the template's semantic version", v)
	}
	if env["UPDATER_URL"] != "http://updater:9090" {
		t.Fatalf("the default profile set includes the updater: %q", env["UPDATER_URL"])
	}
	// an operator who switched the updater off keeps it off: no updater address, and the UI reports "not installed"
	// (cold storage off here, so the profile list is the operator's alone)
	plan.ColdTier = ColdTierSpec{Mode: ColdModeOff, HotDays: 30, ColdYears: 5}
	off, err := RenderStackEnv(StackEnvParams{Plan: plan, SecretsDir: "/opt/qs/secrets", HostDir: "/opt/qs", Existing: map[string]string{"COMPOSE_PROFILES": "restore"}, Random: deterministicRandom()})
	if err != nil {
		t.Fatal(err)
	}
	offEnv := ParseEnvFile([]byte(off))
	if offEnv["UPDATER_URL"] != "" || offEnv["COMPOSE_PROFILES"] != "restore" {
		t.Fatalf("updater profile off: profiles=%q url=%q", offEnv["COMPOSE_PROFILES"], offEnv["UPDATER_URL"])
	}
	if _, err := RenderStackEnv(StackEnvParams{Plan: plan, SecretsDir: "/opt/qs/secrets", HostDir: "relative/dir", Random: deterministicRandom()}); err == nil {
		t.Fatal("a relative stack directory must be refused: the updater needs the exact host path")
	}
}

func TestRenderStackEnv_ReRunKeepsSecretsAndOperatorSettings(t *testing.T) {
	plan := envPlan(t)
	first, err := RenderStackEnv(StackEnvParams{Plan: plan, SecretsDir: "/opt/qs/secrets", Random: deterministicRandom()})
	if err != nil {
		t.Fatal(err)
	}
	existing := ParseEnvFile([]byte(first))
	existing["UI_PORT"] = "13000"     // operator change
	existing["COMPOSE_PROFILES"] = "" // the operator turned Restore off
	existing["ENVIRONMENT"] = "production"
	existing["MY_CUSTOM_SETTING"] = "keep-me"

	// Different random source + different plan sources: secret values and operator settings must still be preserved.
	// (Cold store off: local mode would add minio to the profile list; here the list the operator left empty is being tested.)
	plan.Resources.WorkerMemory = "8Gi"
	plan.ColdTier = ColdTierSpec{Mode: ColdModeOff, HotDays: 30, ColdYears: 5}
	second, err := RenderStackEnv(StackEnvParams{Plan: plan, SecretsDir: "/opt/qs/secrets", Existing: existing, PublicHost: "ignored-for-existing", Random: func(n int) (string, error) { return strings.Repeat("z", n*2), nil }})
	if err != nil {
		t.Fatal(err)
	}
	env := ParseEnvFile([]byte(second))
	for _, key := range []string{"CLICKHOUSE_PASSWORD", "INTERNAL_API_TOKEN", "UPDATER_API_TOKEN", "GATEWAY_ADMIN_TOKEN", "GUARDIUM_SECRET_KEY", "MINIO_ROOT_USER", "MINIO_ROOT_PASSWORD", "RESTORE_MYSQL_ROOT_PASSWORD"} {
		if env[key] != existing[key] {
			t.Fatalf("%s yeniden üretilen .env'de DEĞİŞMEMELİ (veritabanları bu değerle başlatıldı)", key)
		}
	}
	if env["UI_PORT"] != "13000" || env["COMPOSE_PROFILES"] != "" || env["ENVIRONMENT"] != "production" || env["MY_CUSTOM_SETTING"] != "keep-me" {
		t.Fatalf("operatör ayarları korunmalı: %v", env)
	}
	if env["WORKER_MEMORY"] != "8G" {
		t.Fatalf("plana ait kaynak sınırı güncellenmeli: %q", env["WORKER_MEMORY"])
	}
	if env["QUBESIGHT_PUBLIC_HOST"] != existing["QUBESIGHT_PUBLIC_HOST"] {
		t.Fatal("var olan genel adres korunmalı")
	}
}

func TestRenderStackEnv_RejectsUnsafeInput(t *testing.T) {
	plan := envPlan(t)
	cases := map[string]StackEnvParams{
		"relative secrets dir":  {Plan: plan, SecretsDir: "secrets"},
		"unsafe host":           {Plan: plan, SecretsDir: "/s", PublicHost: "evil host#"},
		"unsafe tag":            {Plan: plan, SecretsDir: "/s", ImageTag: "1.0\nINJECT=1"},
		"unsafe existing value": {Plan: plan, SecretsDir: "/s", Existing: map[string]string{"UI_PORT": "3000 # x"}},
		"no plan":               {SecretsDir: "/s"},
		"no admin hash":         {Plan: &DetailedSetupPlan{AdminUser: "x"}, SecretsDir: "/s"},
	}
	for name, params := range cases {
		if _, err := RenderStackEnv(params); err == nil {
			t.Fatalf("%s: hata bekleniyordu", name)
		}
	}
}

func TestComposeUnitConversion(t *testing.T) {
	for in, want := range map[string]string{"2Gi": "2G", "512Mi": "512M", "1Ti": "1T", "": "9G", "bad": "9G", "2": "9G", "Gi": "9G"} {
		if got := composeMemory(in, "9G"); got != want {
			t.Fatalf("composeMemory(%q) = %q, beklenen %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"1": "1.0", "4": "4.0", "500m": "0.500", "1500m": "1.500", "250m": "0.250", "": "7.0", "m": "7.0", "0m": "7.0", "x": "7.0"} {
		if got := composeCPU(in, "7.0"); got != want {
			t.Fatalf("composeCPU(%q) = %q, beklenen %q", in, got, want)
		}
	}
}

func TestParseComposePSAndEvaluate(t *testing.T) {
	ndjson := `{"Service":"clickhouse","State":"running","Health":"healthy","ExitCode":0}
{"Service":"data-init","State":"exited","Health":"","ExitCode":0}
{"Service":"worker","State":"running","Health":"starting","ExitCode":0}
{"Service":"ui","State":"exited","Health":"","ExitCode":137}`
	entries, err := parseComposePS([]byte(ndjson))
	if err != nil || len(entries) != 4 {
		t.Fatalf("NDJSON okunamadı: %v %v", entries, err)
	}
	array := `[{"Service":"clickhouse","State":"running","Health":"healthy","ExitCode":0}]`
	if arr, arrErr := parseComposePS([]byte(array)); arrErr != nil || len(arr) != 1 {
		t.Fatalf("dizi biçimi okunamadı: %v %v", arr, arrErr)
	}
	pending, failed := evaluateStackState([]string{"clickhouse", "data-init", "ui", "vector", "worker"}, entries)
	if strings.Join(pending, ",") != "vector=missing,worker=starting" {
		t.Fatalf("pending = %v", pending)
	}
	if strings.Join(failed, ",") != "ui=exited(137)" {
		t.Fatalf("failed = %v", failed)
	}
	// A one-shot job fails if it ends with a non-zero exit code.
	_, failedOneShot := evaluateStackState([]string{"data-init"}, []composePSEntry{{Service: "data-init", State: "exited", ExitCode: 1}})
	if len(failedOneShot) != 1 {
		t.Fatalf("hatalı çıkan tek seferlik iş başarısız sayılmalı: %v", failedOneShot)
	}
}

// The derived vendor images (2.0.141): the image names of the compose file are the ones the Update infrastructure steps move installations to (infraupg targets), and both
// are built FROM the digest of deploy/images.lock. A name that drifts would leave fresh installs and updated installs on different images.
func TestComposeNamesTheDerivedImagesOfTheUpdateSteps(t *testing.T) {
	compose := string(repoRootFile(t, "docker-compose.yml"))
	for svc, want := range map[string]string{"metadata-db": infraupg.MetadataDBTargetRef, "restore-mysql": infraupg.RestoreDBTargetRef, "clickhouse": infraupg.ClickHouseTargetRef} {
		m := regexp.MustCompile(`(?s)\n  ` + svc + `:\n(.*?)\n  [a-z]`).FindStringSubmatch(compose)
		if m == nil {
			t.Fatalf("%s is not in docker-compose.yml", svc)
		}
		if !strings.Contains(m[1], "\n    image: "+want+"\n") {
			t.Fatalf("%s: docker-compose.yml must name image %s", svc, want)
		}
		if !strings.Contains(m[1], "build:") || !strings.Contains(m[1], "@sha256:") {
			t.Fatalf("%s: the build section must name the locked base by digest", svc)
		}
	}
	// the one-shot init helper: the "helpers" step writes this reference into an existing install's compose file
	if !strings.Contains(compose, "\n    image: "+infraupg.InitHelperRef+"\n") {
		t.Fatalf("data-init in docker-compose.yml must use %s", infraupg.InitHelperRef)
	}
}

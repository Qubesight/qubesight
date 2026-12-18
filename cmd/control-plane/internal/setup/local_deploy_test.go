// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// ---------------------------------------------------------------- sahte docker

type fakeDocker struct {
	mu    sync.Mutex
	calls [][]string

	services     []string // `compose config --services`
	images       []string // `compose config --images`
	missingImage map[string]bool
	psRounds     [][]composePSEntry // each `ps` call returns the next one; the last one is returned continuously
	psCalls      int
	failOn       func(args []string) (stderr string, code int, fail bool)
	stdins       [][]byte // standard inputs received via RunWithInput (Kafka authentication script + passwords)
}

func (f *fakeDocker) RunWithInput(ctx context.Context, dir string, stdin []byte, name string, args ...string) ([]byte, []byte, int, error) {
	f.mu.Lock()
	f.stdins = append(f.stdins, append([]byte(nil), stdin...))
	f.mu.Unlock()
	return f.Run(ctx, dir, name, args...)
}

func newFakeDocker() *fakeDocker {
	all := []string{"clickhouse", "control-plane", "data-init", "metadata-db", "redpanda", "restore-mysql", "ui", "vector", "worker"}
	healthy := make([]composePSEntry, 0, len(all))
	for _, name := range all {
		switch name {
		case "data-init":
			healthy = append(healthy, composePSEntry{Service: name, State: "exited", ExitCode: 0})
		case "vector":
			healthy = append(healthy, composePSEntry{Service: name, State: "running"})
		default:
			healthy = append(healthy, composePSEntry{Service: name, State: "running", Health: "healthy"})
		}
	}
	return &fakeDocker{
		services:     all,
		images:       []string{"qubesight/control-plane:2.0.0", "qubesight/worker:2.0.0", "qubesight/ui:2.0.0", "clickhouse/clickhouse-server:24.3", "postgres:16-alpine"},
		missingImage: map[string]bool{},
		psRounds:     [][]composePSEntry{healthy},
	}
}

// composeSub returns the subcommand of a `docker compose --project-directory D --env-file E -f F <subcommand...>` call.
func composeSub(args []string) []string {
	if len(args) >= 7 && args[0] == "compose" && args[1] == "--project-directory" {
		return args[7:]
	}
	return nil
}

func (f *fakeDocker) calledWith(prefix ...string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, call := range f.calls {
		sub := composeSub(call)
		if len(prefix) == 0 {
			continue
		}
		candidate := call
		if sub != nil {
			candidate = append([]string{"compose"}, sub...)
		}
		if len(candidate) >= len(prefix) && strings.Join(candidate[:len(prefix)], " ") == strings.Join(prefix, " ") {
			return true
		}
	}
	return false
}

func (f *fakeDocker) callLine(prefix ...string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, call := range f.calls {
		sub := composeSub(call)
		candidate := call
		if sub != nil {
			candidate = append([]string{"compose"}, sub...)
		}
		if len(candidate) >= len(prefix) && strings.Join(candidate[:len(prefix)], " ") == strings.Join(prefix, " ") {
			return strings.Join(candidate, " ")
		}
	}
	return ""
}

// rawCallLine returns the FULL argument line of the first matching call (with the compose base arguments).
func (f *fakeDocker) rawCallLine(prefix ...string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, call := range f.calls {
		sub := composeSub(call)
		candidate := call
		if sub != nil {
			candidate = append([]string{"compose"}, sub...)
		}
		if len(candidate) >= len(prefix) && strings.Join(candidate[:len(prefix)], " ") == strings.Join(prefix, " ") {
			return strings.Join(call, " ")
		}
	}
	return ""
}

func (f *fakeDocker) Run(ctx context.Context, dir, name string, args ...string) ([]byte, []byte, int, error) {
	f.mu.Lock()
	f.calls = append(f.calls, append([]string{}, args...))
	f.mu.Unlock()
	if name != "docker" {
		return nil, []byte("only docker may be executed"), 127, nil
	}
	if f.failOn != nil {
		if stderr, code, fail := f.failOn(args); fail {
			return nil, []byte(stderr), code, nil
		}
	}
	switch {
	case len(args) >= 1 && args[0] == "version":
		return []byte("27.0.0\n"), nil, 0, nil
	case len(args) >= 2 && args[0] == "compose" && args[1] == "version":
		return []byte("2.27.1\n"), nil, 0, nil
	case len(args) >= 1 && args[0] == "load":
		return []byte("Loaded image\n"), nil, 0, nil
	case len(args) >= 2 && args[0] == "image" && args[1] == "inspect":
		ref := args[len(args)-1]
		if f.missingImage[ref] {
			return nil, []byte("Error: No such image: " + ref), 1, nil
		}
		return []byte("sha256:0123456789abcdef\n"), nil, 0, nil
	}
	sub := composeSub(args)
	if sub == nil {
		return nil, []byte("unexpected docker invocation"), 2, nil
	}
	switch sub[0] {
	case "config":
		if len(sub) >= 2 && sub[1] == "--services" {
			return []byte(strings.Join(f.services, "\n") + "\n"), nil, 0, nil
		}
		if len(sub) >= 2 && sub[1] == "--images" {
			return []byte(strings.Join(f.images, "\n") + "\n"), nil, 0, nil
		}
	case "up", "down":
		return []byte("ok\n"), nil, 0, nil
	case "exec":
		if strings.Join(sub, " ") == "exec -T redpanda bash -s" {
			return []byte("[kafka-auth] done\n"), nil, 0, nil
		}
	case "ps":
		f.mu.Lock()
		round := f.psCalls
		if round >= len(f.psRounds) {
			round = len(f.psRounds) - 1
		}
		f.psCalls++
		entries := f.psRounds[round]
		f.mu.Unlock()
		var out strings.Builder
		for _, entry := range entries {
			fmt.Fprintf(&out, `{"Service":%q,"State":%q,"Health":%q,"ExitCode":%d}`+"\n", entry.Service, entry.State, entry.Health, entry.ExitCode)
		}
		return []byte(out.String()), nil, 0, nil
	case "logs":
		return []byte("service log line 1\nservice log line 2\n"), nil, 0, nil
	}
	return nil, []byte("unhandled compose command: " + strings.Join(sub, " ")), 2, nil
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func okHTTPClient(seen *[]string, mu *sync.Mutex) *http.Client {
	return &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		*seen = append(*seen, r.URL.String())
		mu.Unlock()
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"status":"ready"}`)), Header: make(http.Header), Request: r}, nil
	})}
}

func deployExecutor(t *testing.T, docker *fakeDocker) (*PrivilegedExecutor, string, string, *[]string, *sync.Mutex) {
	t.Helper()
	t.Setenv("POSTGRES_PREFLIGHT_ADDR", "127.0.0.1:1") // so the pre-check is unaffected even if 5432 is open locally
	root := t.TempDir()
	secretsDir := filepath.Join(root, "secrets")
	stackDir := filepath.Join(root, "stack")
	if err := os.MkdirAll(secretsDir, DefaultSecretDirPerm); err != nil { // SetupServer also creates the secrets directory with 0700
		t.Fatal(err)
	}
	executor := NewPrivilegedExecutor(secretsDir, filepath.Join(secretsDir, "qubesight.conf"))
	var seen []string
	var mu sync.Mutex
	executor.SetLocalDeploy(&LocalDeployOptions{
		Enabled:       true,
		StackDir:      stackDir,
		PublicHost:    "10.20.30.40",
		Runner:        docker,
		HTTPClient:    okHTTPClient(&seen, &mu),
		HealthTimeout: 5 * time.Second,
		PollInterval:  5 * time.Millisecond,
	})
	return executor, secretsDir, stackDir, &seen, &mu
}

func runDeploy(t *testing.T, executor *PrivilegedExecutor) error {
	t.Helper()
	plan := setup02EPlan(t)
	if err := executor.AcquireLease(plan, "deploy-test"); err != nil {
		t.Fatalf("acquire lease: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return executor.ExecutePlan(ctx)
}

// ---------------------------------------------------------------- deploy flow

func TestSingleHostDeploy_StartsTheWholeStack(t *testing.T) {
	docker := newFakeDocker()
	executor, secretsDir, stackDir, seen, mu := deployExecutor(t, docker)

	if err := runDeploy(t, executor); err != nil {
		t.Fatalf("deploy failed: %v", err)
	}
	status, _, _, events := executor.GetProgress()
	if status != StatusLocked {
		t.Fatalf("beklenen durum locked, alınan %s", status)
	}
	if !executor.ServicesStarted() {
		t.Fatal("servisler başlatılıp doğrulandıktan sonra ServicesStarted true olmalı")
	}
	if got := executor.ConsoleURL(); got != "https://10.20.30.40:3000" {
		t.Fatalf("konsol adresi beklenenden farklı: %q", got)
	}

	// Compose was really run: docker/compose version, then up (no offline bundle -> no --pull), then status.
	if !docker.calledWith("version") || !docker.calledWith("compose", "version") {
		t.Fatal("Docker/Compose varlığı kontrol edilmedi")
	}
	upLine := docker.callLine("compose", "up")
	if upLine == "" || !strings.Contains(upLine, "-d --remove-orphans") {
		t.Fatalf("docker compose up -d --remove-orphans çağrılmadı: %q", upLine)
	}
	if strings.Contains(upLine, "--pull") || strings.Contains(upLine, "down") {
		t.Fatalf("çevrimdışı paket yokken --pull never eklenmemeli: %q", upLine)
	}
	rawUp := docker.rawCallLine("compose", "up")
	for _, want := range []string{"--project-directory " + stackDir, "--env-file " + filepath.Join(stackDir, ".env"), "-f " + filepath.Join(stackDir, "docker-compose.yml")} {
		if !strings.Contains(rawUp, want) {
			t.Fatalf("compose çağrısında %q yok: %s", want, rawUp)
		}
	}
	if docker.calledWith("compose", "down") {
		t.Fatal("başarılı kurulumda servisler durdurulmamalı")
	}

	// The API and UI were really probed (via 127.0.0.1, with the ports from .env).
	mu.Lock()
	joined := strings.Join(*seen, " ")
	mu.Unlock()
	if !strings.Contains(joined, "https://127.0.0.1:8085/readyz") || !strings.Contains(joined, "https://127.0.0.1:3000/") {
		t.Fatalf("API /readyz ve arayüz HTTPS ile yoklanmadı: %s", joined)
	}

	// Stack files and the private environment file.
	for _, rel := range []string{"docker-compose.yml", "pipeline/clickhouse/init.sql", "pipeline/clickhouse/storage.local.xml", "pipeline/postgres/init-roles.sh", "pipeline/vector/vector.yaml"} {
		if _, err := os.Stat(filepath.Join(stackDir, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("yığın dosyası eksik: %s: %v", rel, err)
		}
	}
	envInfo, err := os.Stat(filepath.Join(stackDir, ".env"))
	if err != nil {
		t.Fatal(err)
	}
	if envInfo.Mode().Perm() != 0o600 {
		t.Fatalf(".env izni %o, beklenen 600", envInfo.Mode().Perm())
	}
	envData, _ := os.ReadFile(filepath.Join(stackDir, ".env"))
	env := ParseEnvFile(envData)
	hash, err := base64.StdEncoding.DecodeString(env["BOOTSTRAP_ADMIN_PASSWORD_HASH_B64"])
	if err != nil || !strings.HasPrefix(string(hash), "$2") {
		t.Fatalf("yönetici parolası bcrypt özeti olarak yazılmalı: %v", err)
	}
	if env["BOOTSTRAP_ADMIN_PASSWORD"] != "" || strings.Contains(string(envData), "Setup02E-Strong!2026") {
		t.Fatal("düz yönetici parolası .env'e yazılmamalı")
	}
	for _, key := range []string{"CLICKHOUSE_PASSWORD", "INTERNAL_API_TOKEN", "GUARDIUM_SECRET_KEY", "RESTORE_MYSQL_ROOT_PASSWORD", "MINIO_ROOT_PASSWORD"} {
		if len(env[key]) < 16 {
			t.Fatalf("%s üretilmedi: %q", key, env[key])
		}
	}
	if env["QUBESIGHT_SECRETS_DIR"] != secretsDir {
		t.Fatalf("QUBESIGHT_SECRETS_DIR %q, beklenen %q", env["QUBESIGHT_SECRETS_DIR"], secretsDir)
	}
	if env["QUBESIGHT_PUBLIC_HOST"] != "10.20.30.40" {
		t.Fatalf("genel adres yazılmadı: %q", env["QUBESIGHT_PUBLIC_HOST"])
	}
	// HTTPS: the front door serves TLS by default; the certificate covers the public address, and the admin token is generated separately.
	if env["GATEWAY_TLS"] != "on" || env["GATEWAY_TLS_HOSTS"] != "10.20.30.40" {
		t.Fatalf("HTTPS ayarları yazılmadı: GATEWAY_TLS=%q GATEWAY_TLS_HOSTS=%q", env["GATEWAY_TLS"], env["GATEWAY_TLS_HOSTS"])
	}
	if len(env["GATEWAY_TLS_TOKEN"]) != 64 || env["GATEWAY_TLS_TOKEN"] == env["GATEWAY_ADMIN_TOKEN"] || env["GATEWAY_TLS_TOKEN"] == env["INTERNAL_API_TOKEN"] {
		t.Fatalf("GATEWAY_TLS_TOKEN kendi rastgele değeri olmalı: %q", env["GATEWAY_TLS_TOKEN"])
	}
	clusterSecret, _ := ReadSecretFromFile(filepath.Join(secretsDir, "cluster_secret"))
	if env["INTERNAL_API_TOKEN"] != clusterSecret {
		t.Fatal("servis belirteci sihirbazın küme gizli değeriyle aynı olmalı")
	}
	chPassword, _ := ReadSecretFromFile(filepath.Join(secretsDir, "clickhouse_admin_password"))
	if env["CLICKHOUSE_PASSWORD"] != chPassword {
		t.Fatal("ClickHouse parolası sihirbazın yönetici parola dosyasıyla aynı olmalı")
	}

	// The PostgreSQL password files are readable by the container's postgres user, and the directory stays closed.
	dirInfo, _ := os.Stat(secretsDir)
	if dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("gizli dizin izni %o, beklenen 700", dirInfo.Mode().Perm())
	}
	for _, name := range []string{"metadata_db_password", "metadata_db_app_password"} {
		info, statErr := os.Stat(filepath.Join(secretsDir, name))
		if statErr != nil || info.Mode().Perm() != 0o644 {
			t.Fatalf("%s okunabilir (0644) olmalı: %v %v", name, statErr, info)
		}
	}

	// The configuration file carries the console address; no event leaks a secret.
	conf, _ := os.ReadFile(filepath.Join(secretsDir, "qubesight.conf"))
	if !strings.Contains(string(conf), "CONSOLE_URL=https://10.20.30.40:3000") || !strings.Contains(string(conf), "DEPLOY_MODE_RUNTIME=local-compose") {
		t.Fatalf("qubesight.conf konsol adresini içermiyor:\n%s", conf)
	}
	for _, event := range events {
		for _, secret := range []string{env["CLICKHOUSE_PASSWORD"], env["INTERNAL_API_TOKEN"], env["GUARDIUM_SECRET_KEY"], env["MINIO_ROOT_PASSWORD"], string(hash)} {
			if secret != "" && strings.Contains(event.Message, secret) {
				t.Fatalf("olay günlüğü gizli değer içeriyor: %s", event.Message)
			}
		}
	}
	for _, step := range []string{"validate_environment", "stage_stack", "load_images", "deploy_stack", "verify_health", "finalize_and_lock"} {
		found := false
		for _, event := range events {
			if event.Step == step && event.Status == "done" {
				found = true
			}
		}
		if !found {
			t.Fatalf("adım tamamlanmadı: %s", step)
		}
	}
}

func TestSingleHostDeploy_WaitsForStartingServices(t *testing.T) {
	docker := newFakeDocker()
	healthy := docker.psRounds[0]
	starting := make([]composePSEntry, len(healthy))
	copy(starting, healthy)
	for i := range starting {
		if starting[i].Service == "worker" {
			starting[i] = composePSEntry{Service: "worker", State: "running", Health: "starting"}
		}
	}
	docker.psRounds = [][]composePSEntry{starting, starting, healthy}
	executor, _, _, _, _ := deployExecutor(t, docker)
	if err := runDeploy(t, executor); err != nil {
		t.Fatalf("başlangıçta 'starting' olan servis beklenmeliydi: %v", err)
	}
	if docker.psCalls < 3 {
		t.Fatalf("sağlık durumu en az 3 kez okunmalıydı, okunan: %d", docker.psCalls)
	}
}

func TestSingleHostDeploy_FailedServiceRollsBackAndNeverLocks(t *testing.T) {
	docker := newFakeDocker()
	broken := append([]composePSEntry(nil), docker.psRounds[0]...)
	for i := range broken {
		if broken[i].Service == "worker" {
			broken[i] = composePSEntry{Service: "worker", State: "exited", ExitCode: 1}
		}
	}
	docker.psRounds = [][]composePSEntry{broken}
	executor, secretsDir, _, _, _ := deployExecutor(t, docker)

	err := runDeploy(t, executor)
	if err == nil || !strings.Contains(err.Error(), "worker=exited(1)") {
		t.Fatalf("çöken servis bildirilmeli, alınan: %v", err)
	}
	if !strings.Contains(err.Error(), "service log line") {
		t.Fatalf("hata, sorunlu servisin son log satırlarını içermeli: %v", err)
	}
	status, _, _, _ := executor.GetProgress()
	if status != StatusFailed {
		t.Fatalf("durum failed olmalı, alınan %s", status)
	}
	if executor.ServicesStarted() {
		t.Fatal("başarısız kurulumda ServicesStarted true olmamalı")
	}
	if !docker.calledWith("compose", "down") {
		t.Fatal("başarısız kurulumda başlatılan servisler durdurulmalı (docker compose down)")
	}
	if line := docker.callLine("compose", "down"); strings.Contains(line, " -v") || strings.Contains(line, "--volumes") {
		t.Fatalf("geri alma veri hacimlerini silmemeli: %s", line)
	}
	if fileExists(filepath.Join(secretsDir, ".setup_locked")) {
		t.Fatal("başarısız kurulum sihirbazı kilitlememeli")
	}
}

func TestSingleHostDeploy_ComposeUpFailureIsRedacted(t *testing.T) {
	docker := newFakeDocker()
	docker.failOn = func(args []string) (string, int, bool) {
		if sub := composeSub(args); len(sub) > 0 && sub[0] == "up" {
			return "Bind for 0.0.0.0:3000 failed: port is already allocated\nCLICKHOUSE_PASSWORD=hunter2-should-not-leak", 1, true
		}
		return "", 0, false
	}
	executor, _, _, _, _ := deployExecutor(t, docker)
	err := runDeploy(t, executor)
	if err == nil || !strings.Contains(err.Error(), "port is already allocated") {
		t.Fatalf("compose hatası (port çakışması) kullanıcıya iletilmeli: %v", err)
	}
	if strings.Contains(err.Error(), "hunter2-should-not-leak") {
		t.Fatalf("hata gizli değer sızdırıyor: %v", err)
	}
	_, _, _, events := executor.GetProgress()
	for _, event := range events {
		if strings.Contains(event.Message, "hunter2-should-not-leak") {
			t.Fatalf("olay günlüğü gizli değer sızdırıyor: %s", event.Message)
		}
	}
}

func TestSingleHostDeploy_DockerMissingFailsBeforeAnyChange(t *testing.T) {
	docker := newFakeDocker()
	docker.failOn = func(args []string) (string, int, bool) {
		if len(args) > 0 && args[0] == "version" {
			return "Cannot connect to the Docker daemon", 1, true
		}
		return "", 0, false
	}
	executor, _, stackDir, _, _ := deployExecutor(t, docker)
	err := runDeploy(t, executor)
	if err == nil || !strings.Contains(err.Error(), "Docker is not available") {
		t.Fatalf("Docker yoksa açık hata beklenir: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(stackDir, ".env")); statErr == nil {
		t.Fatal("Docker yokken .env yazılmamalı")
	}
	if docker.calledWith("compose", "up") || docker.calledWith("compose", "down") {
		t.Fatal("Docker yokken compose çalıştırılmamalı")
	}
}

func TestLocalDeployApplies_OnlySingleHostWithBundledClickHouse(t *testing.T) {
	docker := newFakeDocker()
	executor, _, _, _, _ := deployExecutor(t, docker)

	bundled := DefaultDetailedSetupPlan()
	if !executor.localDeployApplies(bundled) {
		t.Fatal("tek host + paketlenmiş ClickHouse için yerel kurulum yapılmalı")
	}
	existing := DefaultDetailedSetupPlan()
	existing.ClickHouse.Mode = ClickHouseExisting
	if executor.localDeployApplies(existing) {
		t.Fatal("mevcut ClickHouse'ta şemayı DBA hazırlar; sihirbaz servisleri başlatmamalı")
	}
	distributed := DefaultDetailedSetupPlan()
	distributed.DeploymentMode = DeploymentDistributed
	if executor.localDeployApplies(distributed) {
		t.Fatal("çok host planı yerel kurulum yolunu kullanmamalı")
	}
	executor.SetLocalDeploy(&LocalDeployOptions{Enabled: false, StackDir: t.TempDir()})
	if executor.localDeployApplies(bundled) {
		t.Fatal("--no-deploy ile yerel kurulum yapılmamalı")
	}
	executor.SetLocalDeploy(nil)
	if executor.localDeployApplies(bundled) || executor.ApplyTimeout() != 10*time.Minute {
		t.Fatal("seçenek yokken eski davranış (yalnızca hazırlık, 10 dk) korunmalı")
	}
}

func TestSingleHostPrepareOnly_NeverTouchesDocker(t *testing.T) {
	docker := newFakeDocker()
	executor, _, stackDir, _, _ := deployExecutor(t, docker)
	executor.SetLocalDeploy(&LocalDeployOptions{Enabled: false, StackDir: stackDir, Runner: docker})
	t.Setenv("ALLOW_TEST_OS", "1")
	if err := runDeploy(t, executor); err != nil {
		t.Fatalf("hazırlık modu başarısız: %v", err)
	}
	if len(docker.calls) != 0 {
		t.Fatalf("hazırlık modunda docker çalıştırılmamalı: %v", docker.calls)
	}
	if executor.ServicesStarted() || executor.ConsoleURL() != "" {
		t.Fatal("hazırlık modu servis başlattığını iddia etmemeli")
	}
	if _, err := os.Stat(filepath.Join(stackDir, ".env")); err == nil {
		t.Fatal("hazırlık modu yığın .env dosyası yazmamalı")
	}
}

func TestSingleHostDeploy_OfflineBundleLoadsImagesAndNeverPulls(t *testing.T) {
	bundleDir, publicKey := setup04OfflineBundle(t)
	docker := newFakeDocker()
	docker.images = []string{"qubesight/control-plane:2.0.0", "postgres:16-alpine", "clickhouse/clickhouse-server:24.3", "qubesight/worker:2.0.0"}
	executor, _, _, _, _ := deployExecutor(t, docker)
	executor.SetOfflineBundle(bundleDir, publicKey)

	if err := runDeploy(t, executor); err != nil {
		t.Fatalf("çevrimdışı paketle kurulum başarısız: %v", err)
	}
	for _, archive := range []string{"control-plane.tar", "postgres.tar", "clickhouse.tar", "worker.tar"} {
		if !docker.calledWith("load", "--input", filepath.Join(bundleDir, "images", archive)) {
			t.Fatalf("imaj arşivi yüklenmedi: %s", archive)
		}
	}
	if line := docker.callLine("compose", "up"); !strings.Contains(line, "--pull never") {
		t.Fatalf("çevrimdışı pakette kayıt defterine çıkılmamalı (--pull never): %q", line)
	}
	envData, _ := os.ReadFile(filepath.Join(executor.localDeploy.StackDir, ".env"))
	if got := ParseEnvFile(envData)["QUBESIGHT_VERSION"]; got != "2.0.0" {
		t.Fatalf("imaj etiketi paket sürümünden gelmeli, alınan %q", got)
	}
}

func TestSingleHostDeploy_OfflineBundleMissingStackImagesFailsEarly(t *testing.T) {
	bundleDir, publicKey := setup04OfflineBundle(t)
	docker := newFakeDocker()
	docker.images = append(docker.images, "docker.redpanda.com/redpandadata/redpanda:v26.2.8", "timberio/vector:0.64.0-alpine")
	docker.missingImage["docker.redpanda.com/redpandadata/redpanda:v26.2.8"] = true
	docker.missingImage["timberio/vector:0.64.0-alpine"] = true
	executor, _, _, _, _ := deployExecutor(t, docker)
	executor.SetOfflineBundle(bundleDir, publicKey)

	err := runDeploy(t, executor)
	if err == nil || !strings.Contains(err.Error(), "missing images required by the stack") || !strings.Contains(err.Error(), "redpanda") || !strings.Contains(err.Error(), "vector") {
		t.Fatalf("eksik imajlar açıkça listelenmeli: %v", err)
	}
	if docker.calledWith("compose", "up") {
		t.Fatal("imaj eksikken servisler başlatılmamalı")
	}
}

func TestSingleHostDeploy_TamperedBundleImageIsRejectedBeforeLoading(t *testing.T) {
	bundleDir, publicKey := setup04OfflineBundle(t)
	if err := os.WriteFile(filepath.Join(bundleDir, "images", "worker.tar"), []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	docker := newFakeDocker()
	executor, _, _, _, _ := deployExecutor(t, docker)
	executor.SetOfflineBundle(bundleDir, publicKey)
	err := runDeploy(t, executor)
	if err == nil || !strings.Contains(err.Error(), "integrity") {
		t.Fatalf("bozulmuş imaj arşivi yüklenmeden reddedilmeli: %v", err)
	}
	if docker.calledWith("load") {
		t.Fatal("doğrulanmamış imaj yüklenmemeli")
	}
}

// markerBundle produces a validly signed bundle whose image archives carry the placeholder marker, as in the deploy/offline test bundle.
func markerBundle(t *testing.T) (string, ed25519.PublicKey) {
	t.Helper()
	bundleDir := t.TempDir()
	imagesDir := filepath.Join(bundleDir, "images")
	if err := os.MkdirAll(imagesDir, 0o700); err != nil {
		t.Fatal(err)
	}
	entries := []ImageEntry{{Repository: "qubesight/control-plane", Tag: "2.0.0", Filename: "control-plane.tar"}}
	for i := range entries {
		payload := []byte(fixtureImageMarker + ":" + entries[i].Repository + ":" + entries[i].Tag + "\n")
		if err := os.WriteFile(filepath.Join(imagesDir, entries[i].Filename), payload, 0o600); err != nil {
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
	if err := SignManifest(manifest, "marker-test", privateKey); err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundleDir, "manifest.json"), payload, 0o600); err != nil {
		t.Fatal(err)
	}
	return bundleDir, publicKey
}

func TestSingleHostDeploy_FixtureBundleIsRefusedWithGuidance(t *testing.T) {
	// The signed but fake test bundle in deploy/offline is the default bundle directory when the wizard is run from the repository:
	// it must not be sent to docker load, and the user must be told what to do.
	bundleDir, publicKey := markerBundle(t)
	docker := newFakeDocker()
	executor, _, _, _, _ := deployExecutor(t, docker)
	executor.SetOfflineBundle(bundleDir, publicKey)

	err := runDeploy(t, executor)
	if err == nil || !strings.Contains(err.Error(), "test fixture") || !strings.Contains(err.Error(), `--bundle-dir ""`) {
		t.Fatalf("sahte paket yönlendirmeli bir hatayla reddedilmeli: %v", err)
	}
	if docker.calledWith("load") || docker.calledWith("compose", "up") {
		t.Fatal("sahte paketle docker load/up çalıştırılmamalı")
	}
}

func TestIsFixtureImageArchive(t *testing.T) {
	dir := t.TempDir()
	fixture := filepath.Join(dir, "fixture.tar")
	real := filepath.Join(dir, "real.tar")
	if err := os.WriteFile(fixture, []byte(fixtureImageMarker+":qubesight/control-plane:2.0.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(real, append([]byte("manifest.json\x00\x00"), make([]byte, 600)...), 0o600); err != nil {
		t.Fatal(err)
	}
	if !isFixtureImageArchive(fixture) || isFixtureImageArchive(real) || isFixtureImageArchive(filepath.Join(dir, "missing.tar")) {
		t.Fatal("sahte imaj işareti yalnızca yer tutucu arşivlerde bulunmalı")
	}
	// The real test bundle in the repository (deploy/offline) carries this marker: if an install is attempted from the default bundle directory, an explicit error is returned.
	repoArchive := filepath.Join("..", "..", "..", "..", "deploy", "offline", "images", "control-plane-2.0.0.tar")
	if _, err := os.Stat(repoArchive); err == nil && !isFixtureImageArchive(repoArchive) {
		t.Fatal("deploy/offline test paketi sahte imaj işaretini taşımalı (aksi halde sihirbaz onu gerçek sanıp docker load'a gönderir)")
	}
}

func TestDistributedWorkerPostgresWarning(t *testing.T) {
	plan := DefaultDetailedSetupPlan()
	if got := distributedWorkerPostgresWarning(plan); got != "" {
		t.Fatalf("tek host planında uyarı olmamalı: %q", got)
	}
	plan.DeploymentMode = DeploymentDistributed
	plan.Hosts = []HostSpec{
		{ID: "cp", Roles: []string{"control-plane", "clickhouse"}},
		{ID: "wk", Roles: []string{"worker"}},
	}
	if got := distributedWorkerPostgresWarning(plan); !strings.Contains(got, "wk") || !strings.Contains(got, "POSTGRES_METADATA_DSN") {
		t.Fatalf("uzak worker için uyarı beklenir: %q", got)
	}
	plan.Hosts = []HostSpec{
		{ID: "cp", Roles: []string{"control-plane", "worker"}},
		{ID: "ui", Roles: []string{"ui", "clickhouse"}},
	}
	if got := distributedWorkerPostgresWarning(plan); got != "" {
		t.Fatalf("worker control-plane ile aynı hostta ise uyarı olmamalı: %q", got)
	}
}

func TestSingleHostDeploy_ErrorIsRecordedBeforeRollbackAndResumeWaitsForIt(t *testing.T) {
	docker := newFakeDocker()
	docker.failOn = func(args []string) (string, int, bool) {
		if sub := composeSub(args); len(sub) > 0 && sub[0] == "up" {
			return "Bind for 0.0.0.0:3000 failed: port is already allocated", 1, true
		}
		return "", 0, false
	}
	executor, _, _, _, _ := deployExecutor(t, docker)
	if err := runDeploy(t, executor); err == nil {
		t.Fatal("hata bekleniyordu")
	}
	_, _, _, events := executor.GetProgress()
	errorAt, rollbackAt := -1, -1
	for i, event := range events {
		if event.Status == "error" && errorAt < 0 {
			errorAt = i
		}
		if event.Status == "rolling_back" && rollbackAt < 0 {
			rollbackAt = i
		}
	}
	if errorAt < 0 || rollbackAt < 0 || errorAt > rollbackAt {
		t.Fatalf("gerçek hata mesajı geri almadan ÖNCE görünür olmalı (error=%d, rolling_back=%d)", errorAt, rollbackAt)
	}
	if !strings.Contains(events[errorAt].Message, "port is already allocated") {
		t.Fatalf("hata olayı Docker'ın mesajını taşımalı: %s", events[errorAt].Message)
	}

	// Resume is rejected while a rollback is in progress; it is accepted after it finishes.
	executor.mu.Lock()
	executor.rollingBack = true
	executor.mu.Unlock()
	if err := executor.PrepareResume(); err == nil || !strings.Contains(err.Error(), "rollback") {
		t.Fatalf("geri alma sürerken Resume reddedilmeli: %v", err)
	}
	executor.mu.Lock()
	executor.rollingBack = false
	executor.mu.Unlock()
	if err := executor.PrepareResume(); err != nil {
		t.Fatalf("geri alma bitince Resume kabul edilmeli: %v", err)
	}
}

func TestSingleHostDeploy_PlainHTTPWhenTLSIsOff(t *testing.T) {
	docker := newFakeDocker()
	executor, _, stackDir, seen, mu := deployExecutor(t, docker)
	// pre-prepared .env: the operator puts their own TLS terminator in front of the front door
	if err := os.MkdirAll(stackDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stackDir, ".env"), []byte("GATEWAY_TLS=off\nGATEWAY_TLS_HOSTS=keep.example\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runDeploy(t, executor); err != nil {
		t.Fatalf("deploy failed: %v", err)
	}
	if got := executor.ConsoleURL(); got != "http://10.20.30.40:3000" {
		t.Fatalf("GATEWAY_TLS=off iken konsol adresi düz HTTP olmalı: %q", got)
	}
	mu.Lock()
	joined := strings.Join(*seen, " ")
	mu.Unlock()
	if !strings.Contains(joined, "http://127.0.0.1:8085/readyz") || strings.Contains(joined, "https://") {
		t.Fatalf("GATEWAY_TLS=off iken yoklamalar düz HTTP olmalı: %s", joined)
	}
	envData, _ := os.ReadFile(filepath.Join(stackDir, ".env"))
	env := ParseEnvFile(envData)
	if env["GATEWAY_TLS"] != "off" || env["GATEWAY_TLS_HOSTS"] != "keep.example" {
		t.Fatalf("operatörün değerleri korunmalı: %q %q", env["GATEWAY_TLS"], env["GATEWAY_TLS_HOSTS"])
	}
}

func TestGatewaySchemeFollowsGatewayTLS(t *testing.T) {
	for value, want := range map[string]string{"": "https", "on": "https", "ON": "https", "off": "http", "OFF": "http", " off ": "http", "banana": "https"} {
		if got := gatewayScheme(map[string]string{"GATEWAY_TLS": value}); got != want {
			t.Errorf("GATEWAY_TLS=%q → %s, beklenen %s", value, got, want)
		}
	}
	if gatewayScheme(nil) != "https" {
		t.Error("ayar yoksa HTTPS")
	}
}

func TestSingleHostDeploy_MakesTheTLSSeedReadableForTheGateway(t *testing.T) {
	docker := newFakeDocker()
	executor, secretsDir, _, _, _ := deployExecutor(t, docker)
	// the wizard (or a customer) left a certificate pair for the gateway to import; a key with 0600 would not be readable by it
	tlsDir := filepath.Join(secretsDir, "tls")
	if err := os.MkdirAll(tlsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"server.crt", "server.key"} {
		if err := os.WriteFile(filepath.Join(tlsDir, name), []byte("seed"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := runDeploy(t, executor); err != nil {
		t.Fatalf("deploy failed: %v", err)
	}
	for _, name := range []string{"server.crt", "server.key"} {
		info, err := os.Stat(filepath.Join(tlsDir, name))
		if err != nil || info.Mode().Perm() != 0o644 {
			t.Fatalf("%s must be readable by the gateway (0644): %v %v", name, err, info)
		}
	}
	if info, _ := os.Stat(secretsDir); info.Mode().Perm() != 0o700 {
		t.Fatalf("the secrets directory stays closed: %o", info.Mode().Perm())
	}
}

// Kafka SASL/SCRAM + ACLs (docs/KAFKA_AUTH.md): before the clients only Redpanda starts, the script and passwords go via standard input (not on the command
// line), then the rpk credentials file (0600) and KAFKA_SASL_ENABLED=true are written, Redpanda is recreated with that file, and finally the whole stack.
func TestSingleHostDeploy_EnablesKafkaAuthBeforeClients(t *testing.T) {
	docker := newFakeDocker()
	executor, secretsDir, stackDir, _, _ := deployExecutor(t, docker)
	if err := runDeploy(t, executor); err != nil {
		t.Fatalf("deploy failed: %v", err)
	}
	envData, err := os.ReadFile(filepath.Join(stackDir, ".env"))
	if err != nil {
		t.Fatal(err)
	}
	values := ParseEnvFile(envData)
	if values["KAFKA_SASL_ENABLED"] != "true" {
		t.Fatalf("KAFKA_SASL_ENABLED=true yazılmalı: %q", values["KAFKA_SASL_ENABLED"])
	}
	keys := []string{"KAFKA_ADMIN_PASSWORD", "KAFKA_WORKER_PASSWORD", "KAFKA_INGEST_PASSWORD", "KAFKA_FILEBEAT_PASSWORD"}
	seen := map[string]bool{}
	for _, k := range keys {
		if len(values[k]) != 48 || seen[values[k]] {
			t.Fatalf("%s 48 karakterlik ayrı bir parola olmalı: %q", k, values[k])
		}
		seen[values[k]] = true
	}
	// Other calls that go via standard input (install settings: -set-install-profile) are not counted.
	var kafkaIns []string
	for _, s := range docker.stdins {
		if strings.HasPrefix(string(s), "export RPK_USER=") {
			kafkaIns = append(kafkaIns, string(s))
		}
	}
	if len(kafkaIns) != 1 {
		t.Fatalf("betik bir kez standart girdiyle çalıştırılmalı: %d", len(kafkaIns))
	}
	in := kafkaIns[0]
	script, _ := stackFS.ReadFile("stack/pipeline/redpanda/kafka-auth.sh")
	if !strings.HasPrefix(in, "export RPK_USER=qs-admin RPK_SASL_MECHANISM=SCRAM-SHA-256\nexport RPK_PASS="+values["KAFKA_ADMIN_PASSWORD"]+"\n") ||
		!strings.Contains(in, "export QS_KAFKA_WORKER_PASSWORD="+values["KAFKA_WORKER_PASSWORD"]+"\n") ||
		!strings.Contains(in, "export QS_KAFKA_INGEST_PASSWORD="+values["KAFKA_INGEST_PASSWORD"]+"\n") ||
		!strings.Contains(in, "export QS_KAFKA_FILEBEAT_PASSWORD="+values["KAFKA_FILEBEAT_PASSWORD"]+"\n") || !strings.HasSuffix(in, string(script)) {
		t.Fatalf("betik girdisi beklenenden farklı:\n%.400s", in)
	}
	docker.mu.Lock()
	var order []string
	for _, call := range docker.calls {
		line := strings.Join(call, " ")
		for _, k := range keys {
			if strings.Contains(line, values[k]) {
				t.Fatalf("%s docker komut satırına sızmamalı: %s", k, line)
			}
		}
		if sub := composeSub(call); len(sub) > 0 && (sub[0] == "up" || sub[0] == "exec") {
			order = append(order, strings.Join(sub, " "))
		}
	}
	docker.mu.Unlock()
	// After the health verification the install settings are written to PostgreSQL (-set-install-profile; same as install.sh).
	want := []string{"up -d --remove-orphans redpanda", "exec -T redpanda bash -s", "up -d --no-deps --force-recreate redpanda", "up -d --remove-orphans",
		"exec -T control-plane ./control-plane -set-install-profile"}
	if strings.Join(order, " | ") != strings.Join(want, " | ") {
		t.Fatalf("sıra: %q, beklenen %q", order, want)
	}
	rpk := filepath.Join(secretsDir, "kafka_rpk.env")
	data, err := os.ReadFile(rpk)
	if err != nil || string(data) != "RPK_USER=qs-admin\nRPK_PASS="+values["KAFKA_ADMIN_PASSWORD"]+"\nRPK_SASL_MECHANISM=SCRAM-SHA-256\n" {
		t.Fatalf("kafka_rpk.env: %v %q", err, data)
	}
	if info, _ := os.Stat(rpk); info.Mode().Perm() != 0o600 {
		t.Fatalf("kafka_rpk.env 0600 olmalı: %o", info.Mode().Perm())
	}
}

func TestSingleHostDeploy_KafkaAuthFailureStopsBeforeClients(t *testing.T) {
	docker := newFakeDocker()
	docker.failOn = func(args []string) (string, int, bool) {
		if sub := composeSub(args); len(sub) > 0 && sub[0] == "exec" {
			return "[kafka-auth] ERROR: Redpanda did not become healthy within 120 s", 1, true
		}
		return "", 0, false
	}
	executor, secretsDir, stackDir, _, _ := deployExecutor(t, docker)
	err := runDeploy(t, executor)
	if err == nil || !strings.Contains(err.Error(), "Kafka authentication setup failed") || !strings.Contains(err.Error(), "did not become healthy") {
		t.Fatalf("betik hatası bildirilmeli: %v", err)
	}
	if line := docker.callLine("compose", "up", "-d", "--remove-orphans"); line != "compose up -d --remove-orphans redpanda" {
		t.Fatalf("betik başarısızken bütün yığın başlatılmamalı: %q", line)
	}
	envData, _ := os.ReadFile(filepath.Join(stackDir, ".env"))
	if ParseEnvFile(envData)["KAFKA_SASL_ENABLED"] == "true" || fileExists(filepath.Join(secretsDir, "kafka_rpk.env")) {
		t.Fatal("başarısız kurulumda SASL açık sayılmamalı")
	}
}

func TestSetEnvLineReplacesOnlyTheKey(t *testing.T) {
	in := []byte("# KAFKA_SASL_ENABLED=yorum\nA=1\nKAFKA_SASL_ENABLED=\nB=2\n")
	if got := string(setEnvLine(in, "KAFKA_SASL_ENABLED", "true")); got != "# KAFKA_SASL_ENABLED=yorum\nA=1\nKAFKA_SASL_ENABLED=true\nB=2\n" {
		t.Fatalf("değiştirme: %q", got)
	}
	if got := string(setEnvLine([]byte("A=1\n"), "KAFKA_SASL_ENABLED", "true")); got != "A=1\nKAFKA_SASL_ENABLED=true\n" {
		t.Fatalf("ekleme: %q", got)
	}
}

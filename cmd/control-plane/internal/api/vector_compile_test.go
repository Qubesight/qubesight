// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/db"
)

// The parse_raw transform is compiled and run with Vector's real binary (the version in the product's docker-compose.yml). `vector validate` does NOT compile VRL (errors such as E651 appear only
// at run time), so validation is done with `vector test`. If docker or the image is missing the test is skipped (scripts/vector-test.sh runs the same tests by hand).

func vectorTestImage() string {
	if v := strings.TrimSpace(os.Getenv("QS_VECTOR_IMAGE")); v != "" {
		return v
	}
	return "timberio/vector:0.64.0-alpine"
}

// requireVectorDocker skips the test if docker or the Vector image is missing. At the release gate (QS_REQUIRE_VECTOR_TESTS=1) it FAILS instead of skipping:
// between 2.0.87 and 2.0.100 the policy injection tests were silently skipped because the image was not local and two tests whose expectations had gone stale went unnoticed.
func requireVectorDocker(t *testing.T) string {
	t.Helper()
	skip := t.Skipf
	if os.Getenv("QS_REQUIRE_VECTOR_TESTS") == "1" {
		skip = t.Fatalf
	}
	docker, err := exec.LookPath("docker")
	if err != nil {
		skip("docker yok: Vector birim testleri atlandı (scripts/vector-test.sh)")
	}
	if out, err := exec.Command(docker, "image", "inspect", vectorTestImage()).CombinedOutput(); err != nil {
		skip("Vector imajı yerelde yok (%s; docker pull %s): %s", vectorTestImage(), vectorTestImage(), strings.TrimSpace(string(out)))
	}
	return docker
}

func runVectorUnitTests(t *testing.T, docker, config, testFile string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "vector.yaml"), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	testsDir, err := filepath.Abs(filepath.Join("..", "..", "..", "..", "pipeline", "vector", "tests"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(testsDir, testFile)); err != nil {
		t.Skipf("%s okunamadı (depo dışından çalıştırılıyor): %v", testFile, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, docker, "run", "--rm", "-e", "VECTOR_DANGEROUSLY_ALLOW_ENV_VAR_INTERPOLATION=true", "-v", dir+":/w:ro", "-v", testsDir+":/t:ro", vectorTestImage(), "test", "/w/vector.yaml", "/t/"+testFile).CombinedOutput()
	if err != nil {
		t.Fatalf("vector test %s başarısız: %v\n%s", testFile, err, out)
	}
	if strings.Contains(string(out), "failed") {
		t.Fatalf("vector test %s başarısız testler içeriyor:\n%s", testFile, out)
	}
}

// Full unit test suite for pipeline/vector/vector.yaml (= the template without the rule loop).
func TestVectorParseRawUnitTests(t *testing.T) {
	docker := requireVectorDocker(t)
	cfg, err := renderVectorConfig(nil)
	if err != nil {
		t.Fatal(err)
	}
	runVectorUnitTests(t, docker, string(cfg), "parse_raw.yaml")
}

// Database audit formats of self-hosted servers (MariaDB/Percona/MySQL, HANA, Oracle, PostgreSQL syslog; ClickHouse/SQL Server/Oracle export JSON lines)
// stay unrecognised in Vector (is_parsed=false) and reach the worker raw (2.0.114 integration).
func TestVectorParseRawSelfManagedUnitTests(t *testing.T) {
	docker := requireVectorDocker(t)
	cfg, err := renderVectorConfig(nil)
	if err != nil {
		t.Fatal(err)
	}
	runVectorUnitTests(t, docker, string(cfg), "parse_raw_selfmanaged.yaml")
}

// The configuration generated with policies (parsing rule, ignore/system alert routing) compiles in the real Vector and LEEF parsing works.
func TestVectorRenderedConfigWithPoliciesCompilesAndParses(t *testing.T) {
	docker := requireVectorDocker(t)
	cfg, err := renderVectorConfig([]db.SystemPolicy{
		{Name: "noise", PolicyType: "IGNORE", RegexPattern: "healthcheck"},
		{Name: "exact-noise", PolicyType: "IGNORE", RegexPattern: "EXACT:ping"},
		// Rules containing "$" (a MongoDB command, an unanchored "$" anchor): if not escaped Vector does not load the configuration ("Missing environment variable")
		{Name: "mongo-heartbeat", PolicyType: "IGNORE", RegexPattern: "EXACT:admin.$cmd.hello({'hello':1})"},
		{Name: "dollar-regex", PolicyType: "IGNORE", RegexPattern: `\$db.*system\.users$`},
		{Name: "sys-alert", PolicyType: "SYSTEM_ALERT", RegexPattern: "panic"},
		{Name: "sys-info", PolicyType: "SYSTEM_INFO", RegexPattern: "startup"},
		{Name: "myrule", PolicyType: "PARSER_RULE", RegexPattern: `(?P<json_payload>\{.*\})`, FieldMappings: `{"user":"db_user"}`},
		{Name: "salary-delete", PolicyType: "DB_ALERT", RegexPattern: `{"affected_tables":["salary"]}`},
	})
	if err != nil {
		t.Fatal(err)
	}
	runVectorUnitTests(t, docker, string(cfg), "smoke.yaml")
}

// A key=value parsing rule (kv_payload + field mapping + delimiter options) compiles in the real Vector and the mapped keys are written to columns.
func TestVectorKeyValueParserRuleCompilesAndParses(t *testing.T) {
	docker := requireVectorDocker(t)
	cfg, err := renderVectorConfig([]db.SystemPolicy{kvRule()})
	if err != nil {
		t.Fatal(err)
	}
	runVectorUnitTests(t, docker, string(cfg), "parse_rule_kv.yaml")
}

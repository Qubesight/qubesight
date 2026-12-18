// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type call struct {
	env  []string
	name string
	args []string
}

type recRunner struct {
	calls []call
	out   map[string]string // key: first 2-3 args joined
	fail  map[string]error
}

func (r *recRunner) Run(ctx context.Context, env []string, stdin io.Reader, name string, args ...string) (string, string, error) {
	r.calls = append(r.calls, call{env, name, args})
	joined := strings.Join(args, " ")
	for k, err := range r.fail {
		if strings.Contains(joined, k) {
			return "", "boom", err
		}
	}
	for k, v := range r.out {
		if strings.Contains(joined, k) {
			return v, "", nil
		}
	}
	return "", "", nil
}

func (r *recRunner) last() call { return r.calls[len(r.calls)-1] }

func newCLI(r Runner) *CLI {
	return &CLI{R: r, Project: "qs", StackDir: "/srv/qubesight"}
}

func TestCLI_ScaleUpUsesNoRecreateNoPullAndImageEnv(t *testing.T) {
	r := &recRunner{}
	c := newCLI(r)
	if err := c.ScaleUp(context.Background(), "control-plane", 2, map[string]string{"CONTROL_PLANE_IMAGE": "qubesight/control-plane:2.1.0"}); err != nil {
		t.Fatal(err)
	}
	got := r.last()
	want := "compose --project-name qs --project-directory /srv/qubesight --env-file /srv/qubesight/.env up -d --no-deps --no-recreate --pull never --scale control-plane=2 control-plane"
	if got.name != "docker" || strings.Join(got.args, " ") != want {
		t.Fatalf("unexpected command:\n got: %s %s\nwant: docker %s", got.name, strings.Join(got.args, " "), want)
	}
	// the image override travels in the process environment (not the .env file); the project name rides along because the
	// compose file interpolates it and the updater does not inherit its own environment
	if len(got.env) != 2 || got.env[0] != "COMPOSE_PROJECT_NAME=qs" || got.env[1] != "CONTROL_PLANE_IMAGE=qubesight/control-plane:2.1.0" {
		t.Fatalf("image override must travel in the process environment, not the .env file: %v", got.env)
	}
}

func TestCLI_RecreateAndRunOnce(t *testing.T) {
	r := &recRunner{out: map[string]string{"run --rm": "{\"before\":1,\"after\":2}\n"}}
	c := newCLI(r)
	if err := c.Recreate(context.Background(), "snmp-trap", map[string]string{"SNMP_TRAP_IMAGE": "sha256:" + strings.Repeat("a", 64)}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(r.last().args, " "), "up -d --no-deps --force-recreate --pull never snmp-trap") {
		t.Fatalf("recreate argv: %v", r.last().args)
	}
	out, err := c.RunOnce(context.Background(), "control-plane", "qs-migrate-20261016-ab12", map[string]string{"CONTROL_PLANE_IMAGE": "qubesight/control-plane:2.1.0"}, "./control-plane", "-migrate-only")
	if err != nil || !strings.Contains(out, `"after":2`) {
		t.Fatalf("run once: %q %v", out, err)
	}
	args := strings.Join(r.last().args, " ")
	if !strings.HasSuffix(args, "run --rm --no-deps -T --name qs-migrate-20261016-ab12 control-plane ./control-plane -migrate-only") {
		t.Fatalf("one-off argv: %s", args)
	}
	// a failed one-off run must not leave its container behind
	r.fail = map[string]error{"run --rm": errors.New("exit 1")}
	if _, err := c.RunOnce(context.Background(), "control-plane", "qs-migrate-x1y2z3", nil, "./control-plane", "-migrate-only"); err == nil {
		t.Fatal("error expected")
	}
	if got := strings.Join(r.last().args, " "); got != "rm -f qs-migrate-x1y2z3" {
		t.Fatalf("leftover container cleanup: %s", got)
	}
}

func TestCLI_ReplicasParsesInspect(t *testing.T) {
	inspect := `[{"Id":"` + strings.Repeat("a", 64) + `","Name":"/qs-control-plane-2","Image":"sha256:` + strings.Repeat("b", 64) + `","Created":"2026-10-16T10:00:00.123456789Z",
	"Config":{"Image":"qubesight/control-plane:2.1.0","Labels":{"com.docker.compose.container-number":"2"}},"State":{"Status":"running","Health":{"Status":"healthy"}}},
	{"Id":"` + strings.Repeat("c", 64) + `","Name":"/qs-control-plane-1","Image":"sha256:` + strings.Repeat("d", 64) + `","Created":"2026-10-15T10:00:00Z",
	"Config":{"Image":"qubesight/control-plane:2.0.0","Labels":{"com.docker.compose.container-number":"1"}},"State":{"Status":"running"}}]`
	r := &recRunner{out: map[string]string{
		"ps -a -q": strings.Repeat("a", 12) + "\n" + strings.Repeat("c", 12) + "\n",
		"inspect":  inspect,
	}}
	reps, err := newCLI(r).Replicas(context.Background(), "control-plane")
	if err != nil || len(reps) != 2 {
		t.Fatalf("replicas: %v %v", reps, err)
	}
	if reps[0].Number != 1 || reps[0].Health != "" || !reps[0].Ready() || reps[1].Number != 2 || reps[1].Health != "healthy" || reps[1].Name != "qs-control-plane-2" {
		t.Fatalf("parsed replicas: %+v", reps)
	}
	ps := r.calls[0]
	if got := strings.Join(ps.args, " "); !strings.Contains(got, "label=com.docker.compose.project=qs") || !strings.Contains(got, "label=com.docker.compose.service=control-plane") {
		t.Fatalf("replicas must be selected by compose labels: %s", got)
	} else if !strings.Contains(got, "label=com.docker.compose.oneoff=False") {
		t.Fatalf("one-off containers (migration runner) must not count as replicas: %s", got)
	}
}

// A pulled image is named by its digest reference; the tag step must accept it as the source (and still nothing else).
func TestCLI_TagImageAcceptsTheDigestReferenceOfAPull(t *testing.T) {
	r := &recRunner{}
	c := newCLI(r)
	src := "timberio/vector@sha256:" + strings.Repeat("a", 64)
	if err := c.TagImage(context.Background(), src, "timberio/vector:0.64.0-alpine"); err != nil {
		t.Fatalf("digest source refused: %v", err)
	}
	if len(r.calls) != 1 {
		t.Fatalf("want one tag call, got %+v", r.calls)
	}
	if err := c.TagImage(context.Background(), "timberio/vector@sha256:short", "x:y"); err == nil {
		t.Fatal("a malformed digest reference was accepted")
	}
	if err := c.TagImage(context.Background(), src, src); err == nil {
		t.Fatal("a digest reference must not be accepted as the new name")
	}
}

func TestCLI_RejectsUnsafeArguments(t *testing.T) {
	r := &recRunner{}
	c := newCLI(r)
	ctx := context.Background()
	bad := []func() error{
		func() error { return c.ScaleUp(ctx, "control-plane; rm -rf /", 2, nil) },
		func() error { return c.ScaleUp(ctx, "ui", 99, nil) },
		func() error { return c.ScaleUp(ctx, "ui", 2, map[string]string{"lowercase": "x"}) },
		func() error { return c.ScaleUp(ctx, "ui", 2, map[string]string{"UI_IMAGE": "x\nY=1"}) },
		func() error { return c.Stop(ctx, "--all", time.Second) },
		func() error { return c.Remove(ctx, "$(id)") },
		func() error { _, err := c.Exec(ctx, "../etc", "ls"); return err },
		func() error { _, err := c.Exec(ctx, strings.Repeat("a", 12)); return err }, // no command
		func() error { _, _, err := c.InspectImage(ctx, "-f evil"); return err },
		func() error { return c.TagImage(ctx, "a b", "c") },
		func() error { return c.SelfUpdate(ctx, "evil;image", "r-20261016000000-abcd") },
		func() error { _, err := c.RunOnce(ctx, "ui", "Bad Name", nil, "x"); return err },
	}
	for i, f := range bad {
		if err := f(); err == nil {
			t.Errorf("case %d: unsafe input accepted", i)
		}
	}
	if len(r.calls) != 0 {
		t.Fatalf("no command may run for rejected input, ran %d: %+v", len(r.calls), r.calls)
	}
}

func TestCLI_PingMapsArchitecture(t *testing.T) {
	r := &recRunner{out: map[string]string{"version --format": "29.0.1\n", "compose version": "2.40.0\n", "info --format": "aarch64\n"}}
	info, err := newCLI(r).Ping(context.Background())
	if err != nil || info.Arch != "arm64" || info.DockerVersion != "29.0.1" || info.ComposeVersion != "2.40.0" {
		t.Fatalf("ping: %+v %v", info, err)
	}
}

func TestCLI_LoadImageStreamsFile(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "x.tar")
	_ = os.WriteFile(f, []byte("data"), 0o600)
	r := &recRunner{out: map[string]string{"load": "Loaded image: qubesight/ui:2.1.0\nLoaded image ID: sha256:abc\n"}}
	refs, err := newCLI(r).LoadImage(context.Background(), f)
	if err != nil || len(refs) != 2 || refs[0] != "qubesight/ui:2.1.0" {
		t.Fatalf("load: %v %v", refs, err)
	}
	if strings.Contains(strings.Join(r.last().args, " "), f) {
		t.Fatal("the archive must be streamed on stdin, not named on the command line")
	}
}

func TestRedact(t *testing.T) {
	in := "error: password=hunter2 Authorization: Bearer abc.def.ghi token: s3cr3t DSN=postgres://u:p@h/db api_key=XYZ"
	out := redact(in)
	for _, leak := range []string{"hunter2", "abc.def.ghi", "s3cr3t", "XYZ"} {
		if strings.Contains(out, leak) {
			t.Errorf("%q leaked through redaction: %s", leak, out)
		}
	}
	if !strings.Contains(out, "error:") {
		t.Fatal("non-secret text must survive")
	}
}

// The stack's own secret names and the formats container logs really use (env dumps, YAML, JSON, headers, DSNs).
func TestRedactCoversTheStacksOwnSecretFormats(t *testing.T) {
	cases := map[string]string{
		"INTERNAL_API_TOKEN=tok-9f8e7d6c5b4a":                         "tok-9f8e7d6c5b4a",
		"CLICKHOUSE_PASSWORD=ch-pw-123456":                            "ch-pw-123456",
		"GUARDIUM_SECRET_KEY=gk-abcdef012345":                         "gk-abcdef012345",
		"POSTGRES_PASSWORD: pg-yaml-pw-42":                            "pg-yaml-pw-42",
		`{"password":"json-pw-777","user":"admin"}`:                   "json-pw-777",
		`{"api_key": "sk-live-abcdef"}`:                               "sk-live-abcdef",
		"Cookie: qubesight_session=sess-abc123; csrf=csrf-def456":     "sess-abc123",
		"Set-Cookie: qubesight_session=sess-zzz999; Path=/; HttpOnly": "sess-zzz999",
		"POSTGRES_ADMIN_DSN=postgres://admin:pa@ss-w0rd@db:5432/meta": "pa@ss-w0rd",
		"connect to postgres://qs_app:s3cr3t-pw@metadata_db:5432/qs":  "s3cr3t-pw",
		`secret_key = "quoted value with spaces"`:                     "quoted value with spaces",
		"authorization: Basic dXNlcjpwYXNzd29yZA==":                   "dXNlcjpwYXNzd29yZA==",
		"AWS_SECRET_ACCESS_KEY=wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLE": "wJalrXUtnFEMI",
		"qubesight_session=sess-standalone-111 path=/":                "sess-standalone-111",
		"MINIO_ROOT_PASSWORD='single quoted pw'":                      "single quoted pw",
		"X-Internal-Token: itok-11223344556677 foo":                   "itok-11223344556677",
	}
	for in, leak := range cases {
		if out := redact(in); strings.Contains(out, leak) {
			t.Errorf("%q leaked through redaction of %q: %s", leak, in, out)
		}
	}
	// ordinary diagnostics stay readable
	for _, keep := range []string{
		"the new control-plane replica is unhealthy: dial tcp 172.18.0.5:8080: connection refused",
		"image sha256:0123456789abcdef is not loaded",
		"timed out after 2m0s waiting for worker to become healthy (0 of 1 new replicas healthy)",
	} {
		if out := redact(keep); out != keep {
			t.Errorf("redaction changed an ordinary message:\n in: %s\nout: %s", keep, out)
		}
	}
}

// docker compose lets the process environment override .env: the updater must not hand its own settings (tokens, TZ, ...)
// to the commands it runs, or a stale value would beat what an update wrote to .env.
func TestExecRunnerDoesNotInheritTheServiceEnvironment(t *testing.T) {
	t.Setenv("UPDATER_API_TOKEN", "must-not-leak")
	t.Setenv("INTERNAL_API_TOKEN", "must-not-leak-either")
	t.Setenv("TZ", "Pacific/Auckland")
	t.Setenv("COMPOSE_PROFILES", "stale")
	t.Setenv("DOCKER_HOST", "unix:///var/run/docker.sock")
	out, _, err := ExecRunner{}.Run(context.Background(), []string{"CONTROL_PLANE_IMAGE=sha256:abc"}, nil, "/usr/bin/env")
	if err != nil {
		t.Skipf("env is not available here: %v", err)
	}
	for _, leak := range []string{"UPDATER_API_TOKEN", "INTERNAL_API_TOKEN", "must-not-leak", "TZ=", "COMPOSE_PROFILES"} {
		if strings.Contains(out, leak) {
			t.Errorf("%q leaked into the docker/compose environment:\n%s", leak, out)
		}
	}
	for _, want := range []string{"PATH=", "DOCKER_HOST=unix:///var/run/docker.sock", "CONTROL_PLANE_IMAGE=sha256:abc"} {
		if !strings.Contains(out, want) {
			t.Errorf("%q must reach the child process:\n%s", want, out)
		}
	}
}

// On an SELinux-enforcing host (Rocky 9 + Podman, AWS 2.0.141 single-door test) a confined container cannot use the engine socket. The handover helper mounts the
// socket, so like the updater service (compose: security_opt label=disable) it must run unconfined, or the self-update would fail where the service was fixed.
func TestCLI_SelfUpdateHelperRunsUnconfinedForSELinux(t *testing.T) {
	r := &recRunner{}
	c := newCLI(r)
	if err := c.SelfUpdate(context.Background(), "qubesight/updater:2.0.141", "r-20261216000000-abcd"); err != nil {
		t.Fatal(err)
	}
	args := strings.Join(r.last().args, " ")
	if !strings.Contains(args, "--security-opt label=disable") {
		t.Fatalf("the handover helper mounts the engine socket and must run with --security-opt label=disable: %s", args)
	}
}

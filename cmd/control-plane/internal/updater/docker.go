// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/imageid"
	"github.com/qubesight/control-plane/internal/patch"
)

// Replica is one container of a compose service.
type Replica struct {
	ID      string
	Name    string // container name, resolvable on the compose network
	Service string
	Image   string // reference the container was created with
	ImageID string // content id ("sha256:...")
	State   string // running | exited | created | restarting | paused | dead
	Health  string // healthy | unhealthy | starting | "" (no healthcheck)
	Created time.Time
	Number  int
	// Restarts is how often the engine has restarted the container under its restart policy (0 for a container that was never restarted).
	Restarts int
}

// Running reports whether the container is up (healthy or without a healthcheck).
func (r Replica) Running() bool { return r.State == "running" }

// Ready reports whether the container is up and, when it has a healthcheck, healthy.
func (r Replica) Ready() bool { return r.Running() && (r.Health == "" || r.Health == "healthy") }

// Failed reports a replica that cannot become healthy: it exited, is crash-looping under its restart policy, or its
// health check has given up. A healthy container never reports "restarting", so this is a fail-fast signal.
func (r Replica) Failed() bool {
	return r.State == "exited" || r.State == "dead" || r.State == "restarting" || r.Health == "unhealthy"
}

// Info is what Ping learns about the Docker host.
type Info struct {
	DockerVersion  string
	ComposeVersion string
	Arch           string // amd64 | arm64
}

// DockerAPI is the narrow surface the engine uses. The CLI implementation shells out to docker/compose with fixed
// argv templates; tests substitute a simulator.
type DockerAPI interface {
	Ping(ctx context.Context) (Info, error)
	Services(ctx context.Context) ([]string, error)
	LoadImage(ctx context.Context, path string) ([]string, error)
	InspectImage(ctx context.Context, ref string) (id string, arch string, err error)
	// InspectHeld returns what the runtime reports for the image (ID, RepoDigests, RootFS.Layers): the facts the locked-image rule (imageid.Locked.Check) decides on. A Docker
	// host on the containerd image store reports the index or manifest digest as the ID, never the configuration digest.
	InspectHeld(ctx context.Context, ref string) (imageid.Held, error)
	// ImageLayers returns the diff ids of an image's layers (RootFS.Layers); ImageIDs the ids of the local images of a repository;
	// SaveImage writes an image to a docker-save archive. A delta patch uses them to take its unchanged layers from the local store.
	ImageLayers(ctx context.Context, ref string) ([]string, error)
	ImageIDs(ctx context.Context, repo string) ([]string, error)
	SaveImage(ctx context.Context, ref, path string) error
	// ImageTags lists the local image tags; RemoveImage removes one tag without force (an image a container uses stays).
	ImageTags(ctx context.Context) ([]patch.LocalImage, error)
	RemoveImage(ctx context.Context, ref string) error
	TagImage(ctx context.Context, src, dst string) error
	// PullImage pulls "repo@sha256:<digest>" (infrastructure image of the "Update infrastructure" action; never a floating tag).
	PullImage(ctx context.Context, ref string) error
	Replicas(ctx context.Context, service string) ([]Replica, error)
	// Container looks a container up by its fixed name (nil when there is none). It is how infrastructure that does not
	// belong to the compose project (a database or broker the operator already runs) is observed.
	Container(ctx context.Context, name string) (*Replica, error)
	// ScaleUp starts replicas of the service (existing ones are left untouched) up to the requested total, creating
	// the missing ones from the compose definition interpolated with env.
	ScaleUp(ctx context.Context, service string, total int, env map[string]string) error
	// Recreate replaces the service's containers in place.
	Recreate(ctx context.Context, service string, env map[string]string) error
	Stop(ctx context.Context, id string, grace time.Duration) error
	// Restart restarts a container in place (same container, same volumes). Used by the Vector watch only.
	Restart(ctx context.Context, id string, grace time.Duration) error
	// Remove deletes a container. Callers stop it first (gracefully); the CLI still passes -f as a safety net for a
	// container that is mid-restart.
	Remove(ctx context.Context, id string) error
	Exec(ctx context.Context, id string, argv ...string) (string, error)
	// ExecInput is Exec with standard input (a script that carries secrets: they are never on the command line).
	ExecInput(ctx context.Context, id, stdin string, argv ...string) (string, error)
	// RunImage runs a throwaway container of an image (no network unless asked, removed afterwards): used to check a configuration with the NEW image before
	// anything is replaced. Mounts are "hostPath:containerPath:ro" under the install directory only.
	RunImage(ctx context.Context, image string, o RunImageOptions) (string, error)
	CopyFrom(ctx context.Context, id, containerPath, hostPath string) error
	// RunOnce runs a one-off container of the service (compose run --rm --no-deps) and returns its stdout.
	RunOnce(ctx context.Context, service, name string, env map[string]string, argv ...string) (string, error)
	// SelfUpdate starts a detached helper container from the new updater image that replaces the updater service.
	SelfUpdate(ctx context.Context, image, runID string) error
	ConfigCheck(ctx context.Context, env map[string]string) error
	Logs(ctx context.Context, id string, tail int) (string, error)
	// InspectContainer reads what the local MinIO step needs of one container: the command, the mounts (host path of the data directory) and the published ports.
	InspectContainer(ctx context.Context, id string) (ContainerInfo, error)
	// BuildImage builds the image of a compose service from its build context (the install directory's deploy/ tree); env overrides .env (the tag it gets).
	BuildImage(ctx context.Context, service string, env map[string]string) error
}

// MountInfo is one mount of a container as the daemon reports it.
type MountInfo struct {
	Source      string // host path (bind mount) or volume path
	Destination string // path inside the container
	Type        string // bind | volume
}

// ContainerInfo is the subset of `docker inspect` the local MinIO step reads. Everything in it is a fact of the container as it runs, never derived from names.
type ContainerInfo struct {
	ID      string
	Name    string
	Image   string // reference the container was created with
	ImageID string
	State   string
	Cmd     []string
	Mounts  []MountInfo
	Ports   []string // container ports that are published on the host, "9000/tcp"
}

// RunImageOptions are the knobs of RunImage.
type RunImageOptions struct {
	Name    string
	Mounts  []string // "hostPath:containerPath:ro"; the host path must be under the install directory
	Env     map[string]string
	Network bool // default: --network none
	Argv    []string
}

// Runner executes an external command. Output is bounded so a chatty command cannot exhaust memory.
type Runner interface {
	Run(ctx context.Context, env []string, stdin io.Reader, name string, args ...string) (stdout, stderr string, err error)
}

// CmdError is a failed command with its (bounded, redacted) stderr.
type CmdError struct {
	Cmd    string
	Code   int
	Stderr string
	Err    error
}

func (e *CmdError) Error() string {
	msg := strings.TrimSpace(e.Stderr)
	if msg == "" && e.Err != nil {
		msg = e.Err.Error()
	}
	return fmt.Sprintf("%s: exit %d: %s", e.Cmd, e.Code, truncate(redact(msg), 600))
}

func (e *CmdError) Unwrap() error { return e.Err }

const maxCapture = 1 << 20

type boundedBuffer struct {
	buf bytes.Buffer
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if remain := maxCapture - b.buf.Len(); remain > 0 {
		if len(p) > remain {
			b.buf.Write(p[:remain])
		} else {
			b.buf.Write(p)
		}
	}
	return len(p), nil // never fail the child process because the capture is full
}

// ExecRunner runs real commands.
type ExecRunner struct{}

// inheritedEnv names what docker and docker compose may take over from the updater's own environment: how to find
// binaries and the daemon, and nothing else. Everything the stack is configured with comes from .env (passed with
// --env-file) or from the explicit per-call overrides. Compose gives the process environment precedence over .env, so
// inheriting the updater's variables (its tokens, TZ, ...) would let stale values silently override a changed .env for
// every replica the updater creates.
var inheritedEnv = map[string]bool{
	"PATH": true, "HOME": true, "USER": true, "LOGNAME": true, "TMPDIR": true, "LANG": true, "LC_ALL": true, "LC_CTYPE": true,
	"DOCKER_HOST": true, "DOCKER_CONFIG": true, "DOCKER_CONTEXT": true, "DOCKER_TLS_VERIFY": true, "DOCKER_CERT_PATH": true,
	"DOCKER_API_VERSION": true, "XDG_CONFIG_HOME": true, "XDG_RUNTIME_DIR": true, "SSL_CERT_FILE": true, "SSL_CERT_DIR": true,
}

// childEnv builds the environment of a docker/compose child process: the allowlisted part of base plus the overrides.
func childEnv(base, overrides []string) []string {
	out := make([]string, 0, len(base)+len(overrides))
	for _, kv := range base {
		if k, _, ok := strings.Cut(kv, "="); ok && inheritedEnv[k] {
			out = append(out, kv)
		}
	}
	return append(out, overrides...)
}

// Run implements Runner.
func (ExecRunner) Run(ctx context.Context, env []string, stdin io.Reader, name string, args ...string) (string, string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = childEnv(os.Environ(), env)
	cmd.Stdin = stdin
	var out, errb boundedBuffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	cmd.WaitDelay = 10 * time.Second
	err := cmd.Run()
	if err != nil {
		code := -1
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		}
		return out.buf.String(), errb.buf.String(), &CmdError{Cmd: name + " " + firstArgs(args), Code: code, Stderr: errb.buf.String(), Err: err}
	}
	return out.buf.String(), errb.buf.String(), nil
}

func firstArgs(args []string) string {
	n := 0
	for n < len(args) && n < 3 && !strings.HasPrefix(args[n], "-") {
		n++
	}
	return strings.Join(args[:n], " ")
}

// CLI is the DockerAPI implementation that drives the docker and docker compose binaries.
type CLI struct {
	R         Runner
	Project   string // compose project name
	StackDir  string // absolute project directory (same path on host and in the updater container)
	EnvFile   string // defaults to <StackDir>/.env
	DockerBin string // default "docker"
}

var (
	idRe      = regexp.MustCompile(`^[a-f0-9]{12,64}$`)
	serviceRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,40}$`)
	refRe     = regexp.MustCompile(`^(?:[a-z0-9][a-z0-9._/-]{0,100}:[A-Za-z0-9][A-Za-z0-9._-]{0,127}|sha256:[0-9a-f]{64})$`)
	envKeyRe  = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,60}$`)
)

func (c *CLI) bin() string {
	if c.DockerBin != "" {
		return c.DockerBin
	}
	return "docker"
}

func (c *CLI) compose(args ...string) []string {
	base := []string{"compose", "--project-name", c.Project, "--project-directory", c.StackDir}
	envFile := c.EnvFile
	if envFile == "" {
		envFile = c.StackDir + "/.env"
	}
	base = append(base, "--env-file", envFile)
	return append(base, args...)
}

func envList(env map[string]string) ([]string, error) {
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		if !envKeyRe.MatchString(k) {
			return nil, fmt.Errorf("invalid environment key %q", k)
		}
		v := env[k]
		if strings.ContainsAny(v, "\n\r\x00") {
			return nil, fmt.Errorf("invalid environment value for %s", k)
		}
		out = append(out, k+"="+v)
	}
	return out, nil
}

// composeEnv is the per-call environment of a compose command: the overrides plus the project name. The name is also
// passed with --project-name, but the compose file interpolates it too (container names), and the updater no longer
// inherits its own environment, so it must not depend on .env happening to define it.
func (c *CLI) composeEnv(env map[string]string) ([]string, error) {
	merged := make(map[string]string, len(env)+1)
	for k, v := range env {
		merged[k] = v
	}
	if _, ok := merged["COMPOSE_PROJECT_NAME"]; !ok && c.Project != "" {
		merged["COMPOSE_PROJECT_NAME"] = c.Project
	}
	return envList(merged)
}

func checkService(s string) error {
	if !serviceRe.MatchString(s) {
		return fmt.Errorf("invalid service name %q", s)
	}
	return nil
}

func checkID(id string) error {
	if !idRe.MatchString(id) {
		return fmt.Errorf("invalid container id %q", id)
	}
	return nil
}

// Ping implements DockerAPI.
func (c *CLI) Ping(ctx context.Context) (Info, error) {
	var info Info
	out, _, err := c.R.Run(ctx, nil, nil, c.bin(), "version", "--format", "{{.Server.Version}}")
	if err != nil {
		return info, fmt.Errorf("docker daemon is not reachable: %w", err)
	}
	info.DockerVersion = strings.TrimSpace(out)
	out, _, err = c.R.Run(ctx, nil, nil, c.bin(), "compose", "version", "--short")
	if err != nil {
		return info, fmt.Errorf("docker compose is not available: %w", err)
	}
	info.ComposeVersion = strings.TrimSpace(out)
	out, _, err = c.R.Run(ctx, nil, nil, c.bin(), "info", "--format", "{{.Architecture}}")
	if err == nil {
		switch a := strings.TrimSpace(out); a {
		case "x86_64", "amd64":
			info.Arch = "amd64"
		case "aarch64", "arm64":
			info.Arch = "arm64"
		default:
			info.Arch = a
		}
	}
	return info, nil
}

// Services implements DockerAPI: the services the compose project defines (with the active profiles).
func (c *CLI) Services(ctx context.Context) ([]string, error) {
	e, err := c.composeEnv(nil)
	if err != nil {
		return nil, err
	}
	out, _, err := c.R.Run(ctx, e, nil, c.bin(), c.compose("config", "--services")...)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			names = append(names, l)
		}
	}
	return names, nil
}

// LoadImage implements DockerAPI.
func (c *CLI) LoadImage(ctx context.Context, path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	out, _, err := c.R.Run(ctx, nil, f, c.bin(), "load")
	if err != nil {
		return nil, err
	}
	var refs []string
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "Loaded image: ") {
			refs = append(refs, strings.TrimPrefix(l, "Loaded image: "))
		} else if strings.HasPrefix(l, "Loaded image ID: ") {
			refs = append(refs, strings.TrimPrefix(l, "Loaded image ID: "))
		}
	}
	return refs, nil
}

// ImageLayers implements DockerAPI.
func (c *CLI) ImageLayers(ctx context.Context, ref string) ([]string, error) {
	if !refRe.MatchString(ref) {
		return nil, fmt.Errorf("invalid image reference %q", ref)
	}
	out, _, err := c.R.Run(ctx, nil, nil, c.bin(), "image", "inspect", "--format", "{{json .RootFS.Layers}}", ref)
	if err != nil {
		return nil, err
	}
	var layers []string
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &layers); err != nil {
		return nil, fmt.Errorf("unexpected image inspect output %q", truncate(out, 80))
	}
	return layers, nil
}

var repoRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._/-]{0,100}$`)

// ImageIDs implements DockerAPI.
func (c *CLI) ImageIDs(ctx context.Context, repo string) ([]string, error) {
	if !repoRe.MatchString(repo) {
		return nil, fmt.Errorf("invalid repository %q", repo)
	}
	out, _, err := c.R.Run(ctx, nil, nil, c.bin(), "image", "ls", "--no-trunc", "--format", "{{.ID}}", repo)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimSpace(l)
		if !strings.HasPrefix(l, "sha256:") && len(l) == 64 {
			l = "sha256:" + l
		}
		if refRe.MatchString(l) && strings.HasPrefix(l, "sha256:") {
			ids = append(ids, l)
		}
	}
	return ids, nil
}

// SaveImage implements DockerAPI.
func (c *CLI) SaveImage(ctx context.Context, ref, path string) error {
	if !refRe.MatchString(ref) {
		return fmt.Errorf("invalid image reference %q", ref)
	}
	_, _, err := c.R.Run(ctx, nil, nil, c.bin(), "save", "-o", path, ref)
	return err
}

// ImageTags implements DockerAPI.
func (c *CLI) ImageTags(ctx context.Context) ([]patch.LocalImage, error) {
	out, _, err := c.R.Run(ctx, nil, nil, c.bin(), "image", "ls", "--no-trunc", "--format", "{{.Repository}}:{{.Tag}}|{{.ID}}")
	if err != nil {
		return nil, err
	}
	var list []patch.LocalImage
	for _, l := range strings.Split(out, "\n") {
		ref, id, ok := strings.Cut(strings.TrimSpace(l), "|")
		if !ok || !refRe.MatchString(ref) {
			continue
		}
		if !strings.HasPrefix(id, "sha256:") {
			id = "sha256:" + id
		}
		list = append(list, patch.LocalImage{Ref: ref, ID: id})
	}
	return list, nil
}

// RemoveImage implements DockerAPI.
func (c *CLI) RemoveImage(ctx context.Context, ref string) error {
	if !refRe.MatchString(ref) || strings.HasPrefix(ref, "sha256:") {
		return fmt.Errorf("invalid image tag %q", ref)
	}
	_, _, err := c.R.Run(ctx, nil, nil, c.bin(), "image", "rm", ref)
	return err
}

// InspectImage implements DockerAPI.
func (c *CLI) InspectImage(ctx context.Context, ref string) (string, string, error) {
	if !refRe.MatchString(ref) {
		return "", "", fmt.Errorf("invalid image reference %q", ref)
	}
	out, _, err := c.R.Run(ctx, nil, nil, c.bin(), "image", "inspect", "--format", "{{.Id}}|{{.Architecture}}", ref)
	if err != nil {
		return "", "", err
	}
	parts := strings.SplitN(strings.TrimSpace(out), "|", 2)
	if len(parts) != 2 {
		return "", "", fmt.Errorf("unexpected image inspect output %q", truncate(out, 80))
	}
	arch := parts[1]
	if arch == "aarch64" {
		arch = "arm64"
	}
	return parts[0], arch, nil
}

// InspectHeld implements DockerAPI.
func (c *CLI) InspectHeld(ctx context.Context, ref string) (imageid.Held, error) {
	if !refRe.MatchString(ref) && !pullRefRe.MatchString(ref) {
		return imageid.Held{}, fmt.Errorf("invalid image reference %q", ref)
	}
	out, _, err := c.R.Run(ctx, nil, nil, c.bin(), "image", "inspect", "--format", imageid.InspectFormat, ref)
	if err != nil {
		return imageid.Held{}, err
	}
	return imageid.ParseInspect(out)
}

// TagImage implements DockerAPI.
func (c *CLI) TagImage(ctx context.Context, src, dst string) error {
	// src may also be the digest reference an image was pulled by (name@sha256:...): the pull source of the infrastructure images is named that way.
	if (!refRe.MatchString(src) && !pullRefRe.MatchString(src)) || !refRe.MatchString(dst) {
		return errors.New("invalid image reference")
	}
	_, _, err := c.R.Run(ctx, nil, nil, c.bin(), "tag", src, dst)
	return err
}

var pullRefRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._/-]{0,100}@sha256:[0-9a-f]{64}$`)

// PullImage implements DockerAPI. Only a reference pinned by digest is accepted.
func (c *CLI) PullImage(ctx context.Context, ref string) error {
	if !pullRefRe.MatchString(ref) {
		return fmt.Errorf("invalid pull reference %q (a repository pinned by sha256 digest is required)", ref)
	}
	_, _, err := c.R.Run(ctx, nil, nil, c.bin(), "pull", ref)
	return err
}

// inspectJSON is the subset of `docker inspect` we use.
type inspectJSON struct {
	ID      string `json:"Id"`
	Name    string `json:"Name"`
	Image   string `json:"Image"`
	Created string `json:"Created"`
	// RestartCount: docker and podman both report it at the top level of the inspect output
	RestartCount int `json:"RestartCount"`
	Config       struct {
		Image  string            `json:"Image"`
		Labels map[string]string `json:"Labels"`
	} `json:"Config"`
	State struct {
		Status string `json:"Status"`
		Health *struct {
			Status string `json:"Status"`
		} `json:"Health"`
	} `json:"State"`
}

// Replicas implements DockerAPI.
func (c *CLI) Replicas(ctx context.Context, service string) ([]Replica, error) {
	if err := checkService(service); err != nil {
		return nil, err
	}
	out, _, err := c.R.Run(ctx, nil, nil, c.bin(), "ps", "-a", "-q",
		"--filter", "label=com.docker.compose.project="+c.Project,
		"--filter", "label=com.docker.compose.service="+service,
		// one-off containers (the migration runner) carry the same labels but are not replicas
		"--filter", "label=com.docker.compose.oneoff=False")
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			if err := checkID(l); err != nil {
				return nil, err
			}
			ids = append(ids, l)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	out, _, err = c.R.Run(ctx, nil, nil, c.bin(), append([]string{"inspect"}, ids...)...)
	if err != nil {
		return nil, err
	}
	var raw []inspectJSON
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		return nil, fmt.Errorf("parse docker inspect: %w", err)
	}
	reps := make([]Replica, 0, len(raw))
	for _, r := range raw {
		reps = append(reps, replicaFrom(r, service))
	}
	sort.Slice(reps, func(i, j int) bool { return reps[i].Number < reps[j].Number })
	return reps, nil
}

func replicaFrom(r inspectJSON, service string) Replica {
	rep := Replica{ID: r.ID, Name: strings.TrimPrefix(r.Name, "/"), Service: service, Image: r.Config.Image, ImageID: r.Image, State: r.State.Status, Restarts: r.RestartCount}
	if r.State.Health != nil {
		rep.Health = r.State.Health.Status
	}
	rep.Created, _ = time.Parse(time.RFC3339Nano, r.Created)
	rep.Number, _ = strconv.Atoi(r.Config.Labels["com.docker.compose.container-number"])
	return rep
}

// Container implements DockerAPI.
func (c *CLI) Container(ctx context.Context, name string) (*Replica, error) {
	if !nameRe.MatchString(name) {
		return nil, fmt.Errorf("invalid container name %q", name)
	}
	out, _, err := c.R.Run(ctx, nil, nil, c.bin(), "inspect", "--type", "container", name)
	if err != nil {
		var ce *CmdError
		if errors.As(err, &ce) && strings.Contains(strings.ToLower(ce.Stderr), "no such") {
			return nil, nil // not there is an answer, not a failure: the caller reports the service as not healthy
		}
		return nil, err
	}
	var raw []inspectJSON
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		return nil, fmt.Errorf("parse docker inspect: %w", err)
	}
	if len(raw) == 0 {
		return nil, nil
	}
	rep := replicaFrom(raw[0], "")
	return &rep, nil
}

// ScaleUp implements DockerAPI.
func (c *CLI) ScaleUp(ctx context.Context, service string, total int, env map[string]string) error {
	if err := checkService(service); err != nil {
		return err
	}
	if total < 1 || total > 8 {
		return fmt.Errorf("invalid replica count %d", total)
	}
	e, err := c.composeEnv(env)
	if err != nil {
		return err
	}
	_, _, err = c.R.Run(ctx, e, nil, c.bin(), c.compose("up", "-d", "--no-deps", "--no-recreate", "--pull", "never", "--scale", fmt.Sprintf("%s=%d", service, total), service)...)
	return err
}

// Recreate implements DockerAPI.
func (c *CLI) Recreate(ctx context.Context, service string, env map[string]string) error {
	if err := checkService(service); err != nil {
		return err
	}
	e, err := c.composeEnv(env)
	if err != nil {
		return err
	}
	_, _, err = c.R.Run(ctx, e, nil, c.bin(), c.compose("up", "-d", "--no-deps", "--force-recreate", "--pull", "never", service)...)
	return err
}

// Stop implements DockerAPI.
func (c *CLI) Stop(ctx context.Context, id string, grace time.Duration) error {
	if err := checkID(id); err != nil {
		return err
	}
	secs := int(grace.Seconds())
	if secs < 1 {
		secs = 1
	}
	_, _, err := c.R.Run(ctx, nil, nil, c.bin(), "stop", "-t", strconv.Itoa(secs), id)
	return err
}

// Restart implements DockerAPI.
func (c *CLI) Restart(ctx context.Context, id string, grace time.Duration) error {
	if err := checkID(id); err != nil {
		return err
	}
	secs := int(grace.Seconds())
	if secs < 1 {
		secs = 1
	}
	_, _, err := c.R.Run(ctx, nil, nil, c.bin(), "restart", "-t", strconv.Itoa(secs), id)
	return err
}

// Remove implements DockerAPI.
func (c *CLI) Remove(ctx context.Context, id string) error {
	if err := checkID(id); err != nil {
		return err
	}
	_, _, err := c.R.Run(ctx, nil, nil, c.bin(), "rm", "-f", id)
	return err
}

// Exec implements DockerAPI. argv is passed as discrete arguments (never through a shell).
func (c *CLI) Exec(ctx context.Context, id string, argv ...string) (string, error) {
	if err := checkID(id); err != nil {
		return "", err
	}
	if len(argv) == 0 {
		return "", errors.New("exec needs a command")
	}
	out, _, err := c.R.Run(ctx, nil, nil, c.bin(), append([]string{"exec", id}, argv...)...)
	return out, err
}

// ExecInput implements DockerAPI.
func (c *CLI) ExecInput(ctx context.Context, id, stdin string, argv ...string) (string, error) {
	if err := checkID(id); err != nil {
		return "", err
	}
	if len(argv) == 0 {
		return "", errors.New("exec needs a command")
	}
	out, _, err := c.R.Run(ctx, nil, strings.NewReader(stdin), c.bin(), append([]string{"exec", "-i", id}, argv...)...)
	return out, err
}

// RunImage implements DockerAPI.
func (c *CLI) RunImage(ctx context.Context, image string, o RunImageOptions) (string, error) {
	if !refRe.MatchString(image) {
		return "", fmt.Errorf("invalid image reference %q", image)
	}
	if o.Name != "" && !nameRe.MatchString(o.Name) {
		return "", fmt.Errorf("invalid container name %q", o.Name)
	}
	args := []string{"run", "--rm"}
	if o.Name != "" {
		args = append(args, "--name", o.Name)
	}
	if !o.Network {
		args = append(args, "--network", "none")
	}
	for _, m := range o.Mounts {
		host, _, ok := strings.Cut(m, ":")
		if !ok || !strings.HasPrefix(host, strings.TrimRight(c.StackDir, "/")+"/") || strings.Contains(m, "..") {
			return "", fmt.Errorf("mount %q is not under the install directory", m)
		}
		args = append(args, "-v", m)
	}
	env, err := envList(o.Env)
	if err != nil {
		return "", err
	}
	for _, kv := range env {
		args = append(args, "-e", kv)
	}
	out, errOut, err := c.R.Run(ctx, nil, nil, c.bin(), append(append(args, image), o.Argv...)...)
	if err != nil && o.Name != "" {
		_, _, _ = c.R.Run(context.Background(), nil, nil, c.bin(), "rm", "-f", o.Name)
	}
	if err != nil && strings.TrimSpace(out) == "" {
		out = errOut
	}
	return out, err
}

// CopyFrom implements DockerAPI.
func (c *CLI) CopyFrom(ctx context.Context, id, containerPath, hostPath string) error {
	if err := checkID(id); err != nil {
		return err
	}
	_, _, err := c.R.Run(ctx, nil, nil, c.bin(), "cp", id+":"+containerPath, hostPath)
	return err
}

var nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{2,60}$`)

// RunOnce implements DockerAPI.
func (c *CLI) RunOnce(ctx context.Context, service, name string, env map[string]string, argv ...string) (string, error) {
	if err := checkService(service); err != nil {
		return "", err
	}
	if !nameRe.MatchString(name) {
		return "", fmt.Errorf("invalid container name %q", name)
	}
	e, err := c.composeEnv(env)
	if err != nil {
		return "", err
	}
	args := c.compose("run", "--rm", "--no-deps", "-T", "--name", name, service)
	out, _, err := c.R.Run(ctx, e, nil, c.bin(), append(args, argv...)...)
	if err != nil {
		// a timed-out or killed client can leave the one-off container behind
		_, _, _ = c.R.Run(context.Background(), nil, nil, c.bin(), "rm", "-f", name)
	}
	return out, err
}

// SelfUpdate implements DockerAPI: the helper runs the new updater image's "handover" command, which recreates the
// updater service from the (already committed) .env and exits.
func (c *CLI) SelfUpdate(ctx context.Context, image, runID string) error {
	if !refRe.MatchString(image) {
		return fmt.Errorf("invalid image reference %q", image)
	}
	name := "qs-updater-handover-" + strings.TrimPrefix(runID, "r-")
	if !nameRe.MatchString(name) {
		return fmt.Errorf("invalid run id %q", runID)
	}
	// --security-opt label=disable: on an SELinux-enforcing host (RHEL, Rocky, Oracle Linux + Podman) a confined helper could not use the engine socket, like the update
	// service itself (compose service updater: label=disable); without it the handover helper would fail exactly where the service was fixed.
	_, _, err := c.R.Run(ctx, nil, nil, c.bin(), "run", "-d", "--rm", "--name", name, "--security-opt", "label=disable",
		"-v", "/var/run/docker.sock:/var/run/docker.sock",
		"-v", c.StackDir+":"+c.StackDir, "-w", c.StackDir,
		"--entrypoint", "/usr/local/bin/qubesight-updater",
		image, "handover", "--project", c.Project, "--stack-dir", c.StackDir, "--service", "updater")
	return err
}

// ConfigCheck implements DockerAPI.
func (c *CLI) ConfigCheck(ctx context.Context, env map[string]string) error {
	e, err := c.composeEnv(env)
	if err != nil {
		return err
	}
	_, _, err = c.R.Run(ctx, e, nil, c.bin(), c.compose("config", "-q")...)
	return err
}

// containerInspectJSON is the subset of `docker inspect` (docker and podman) of InspectContainer.
type containerInspectJSON struct {
	ID     string `json:"Id"`
	Name   string `json:"Name"`
	Image  string `json:"Image"`
	Config struct {
		Image string   `json:"Image"`
		Cmd   []string `json:"Cmd"`
	} `json:"Config"`
	State struct {
		Status string `json:"Status"`
	} `json:"State"`
	Mounts []struct {
		Type        string `json:"Type"`
		Source      string `json:"Source"`
		Destination string `json:"Destination"`
	} `json:"Mounts"`
	HostConfig struct {
		PortBindings map[string][]struct {
			HostPort string `json:"HostPort"`
		} `json:"PortBindings"`
	} `json:"HostConfig"`
}

// InspectContainer implements DockerAPI.
func (c *CLI) InspectContainer(ctx context.Context, id string) (ContainerInfo, error) {
	if err := checkID(id); err != nil {
		return ContainerInfo{}, err
	}
	out, _, err := c.R.Run(ctx, nil, nil, c.bin(), "inspect", id)
	if err != nil {
		return ContainerInfo{}, err
	}
	var raw []containerInspectJSON
	if err := json.Unmarshal([]byte(out), &raw); err != nil || len(raw) != 1 {
		return ContainerInfo{}, fmt.Errorf("parse docker inspect: %v", err)
	}
	r := raw[0]
	info := ContainerInfo{ID: r.ID, Name: strings.TrimPrefix(r.Name, "/"), Image: r.Config.Image, ImageID: r.Image, State: r.State.Status, Cmd: r.Config.Cmd}
	for _, m := range r.Mounts {
		info.Mounts = append(info.Mounts, MountInfo{Source: m.Source, Destination: m.Destination, Type: m.Type})
	}
	for port, b := range r.HostConfig.PortBindings {
		if len(b) > 0 {
			info.Ports = append(info.Ports, port)
		}
	}
	sort.Strings(info.Ports)
	return info, nil
}

// BuildImage implements DockerAPI.
func (c *CLI) BuildImage(ctx context.Context, service string, env map[string]string) error {
	if err := checkService(service); err != nil {
		return err
	}
	e, err := c.composeEnv(env)
	if err != nil {
		return err
	}
	_, _, err = c.R.Run(ctx, e, nil, c.bin(), c.compose("build", service)...)
	return err
}

// Logs implements DockerAPI.
func (c *CLI) Logs(ctx context.Context, id string, tail int) (string, error) {
	if err := checkID(id); err != nil {
		return "", err
	}
	if tail < 1 || tail > 500 {
		tail = 30
	}
	out, errOut, err := c.R.Run(ctx, nil, nil, c.bin(), "logs", "--tail", strconv.Itoa(tail), id)
	if err != nil {
		return "", err
	}
	return out + errOut, nil
}

// ---- helpers shared by the engine ----

var (
	bearerRe = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]+`)
	// Whole-line credentials: cookie and authorization headers carry several values and spaces.
	headerRe = regexp.MustCompile(`(?im)\b((?:set-)?cookie|(?:proxy-)?authorization)(\s*:\s*)[^\r\n]*`)
	// NAME=value, NAME: value and JSON "name":"value" where the name contains a credential word anywhere
	// (INTERNAL_API_TOKEN, CLICKHOUSE_PASSWORD, GUARDIUM_SECRET_KEY, qubesight_session, "password", dsn).
	secretKVRe = regexp.MustCompile(`(?i)([A-Za-z0-9_.-]*(?:password|passwd|passphrase|pwd|secret|token|api[_-]?key|private[_-]?key|access[_-]?key|credentials?|session|csrf|dsn)[A-Za-z0-9_.-]*["']?\s*[=:]\s*)("[^"]*"|'[^']*'|[^\s,;]+)`)
	// scheme://user:password@host - the password may itself contain '@' (greedy up to the last one before the path).
	userinfoRe = regexp.MustCompile(`(://[^/\s:@]+:)[^/\s]*@`)
)

// redact blanks values that look like credentials in text that is about to be shown to an operator.
func redact(s string) string {
	s = headerRe.ReplaceAllString(s, "$1$2[redacted]")
	s = bearerRe.ReplaceAllString(s, "$1 [redacted]")
	s = secretKVRe.ReplaceAllString(s, "$1[redacted]")
	return userinfoRe.ReplaceAllString(s, "$1[redacted]@")
}

func truncate(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

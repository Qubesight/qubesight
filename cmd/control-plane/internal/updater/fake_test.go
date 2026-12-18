// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/gateway"
	"github.com/qubesight/control-plane/internal/gwstate"
	"github.com/qubesight/control-plane/internal/imageid"
	"github.com/qubesight/control-plane/internal/patch"
)

// ---- simulated Docker ----

type fc struct {
	id, name, service, imageRef, imageID, state, health string
	number                                              int
	created                                             time.Time
	polls                                               int
}

type loadSpec struct{ refs map[string]string } // ref -> image id

type fakeDocker struct {
	mu       sync.Mutex
	t        *testing.T
	cs       []*fc
	images   map[string]string // ref -> id
	known    map[string]bool   // every image id the daemon has ever had (images outlive their containers)
	imageVer map[string]string // id -> version the app reports
	loadMap  map[string]loadSpec
	services []string
	arch     string
	seq      int
	clock    time.Time
	calls    []string

	// failure / behaviour injection
	badImages      map[string]bool // image id -> containers on it become unhealthy
	crashImages    map[string]bool // image id -> containers on it crash-loop ("restarting")
	failMigrate    bool
	failConfig     bool
	migrateAfter   int
	holdNewHealthy map[string]bool // service -> new replicas stay "starting" (used to pause a run)
	onScale        func(service string)
	onSelfUpdate   func(image string)
	failRunOnce    string
	infraDown      map[string]bool
	onConfigCheck  func()
	onExec         func(argv []string)
	onInspect      func(ref string)
	loadChecks     int
	layers         map[string][]string // image id -> diff ids (delta patches)
	repoDigests    map[string][]string // ref -> RepoDigests the runtime reports (containerd image store tests)
	saveFiles      map[string]string   // image id -> docker-save archive SaveImage copies
	onLoad         func(path string)
	readyPolls     int // how many Replicas() calls a starting container needs before it reports healthy (default 2)
	// unsafeStops lists replicas that were stopped while serving although no other healthy replica of the service was
	// left: that is an outage, and neither the forward flow nor a rollback may cause one.
	unsafeStops []string
}

func newFakeDocker(t *testing.T) *fakeDocker {
	return &fakeDocker{
		t: t, images: map[string]string{}, known: map[string]bool{}, imageVer: map[string]string{}, loadMap: map[string]loadSpec{}, arch: "arm64",
		layers: map[string][]string{}, repoDigests: map[string][]string{}, saveFiles: map[string]string{},
		clock: time.Date(2026, 10, 16, 10, 0, 0, 0, time.UTC), badImages: map[string]bool{}, holdNewHealthy: map[string]bool{}, infraDown: map[string]bool{},
		services: []string{"clickhouse", "redpanda", "metadata-db", "control-plane", "worker", "ui", "snmp-trap", "gateway", "updater"},
	}
}

func fakeID(seed string) string {
	s := sha256.Sum256([]byte(seed))
	return "sha256:" + hex.EncodeToString(s[:])
}

func (f *fakeDocker) add(service, ref, id, version string, health string) *fc {
	f.seq++
	f.clock = f.clock.Add(time.Second)
	n := 1
	for _, c := range f.cs {
		if c.service == service && c.number >= n {
			n = c.number + 1
		}
	}
	f.known[id] = true
	c := &fc{id: fmt.Sprintf("%012x", f.seq*7919+1000003), name: fmt.Sprintf("qsprobe-%s-%d", service, n), service: service, imageRef: ref, imageID: id,
		state: "running", health: health, number: n, created: f.clock}
	f.cs = append(f.cs, c)
	if version != "" {
		f.imageVer[id] = version
	}
	return c
}

func (f *fakeDocker) note(format string, a ...any) {
	f.calls = append(f.calls, fmt.Sprintf(format, a...))
}

func (f *fakeDocker) running(service string) []*fc {
	var out []*fc
	for _, c := range f.cs {
		if c.service == service && c.state == "running" {
			out = append(out, c)
		}
	}
	return out
}

func (f *fakeDocker) Ping(ctx context.Context) (Info, error) {
	return Info{DockerVersion: "29.0", ComposeVersion: "2.40", Arch: f.arch}, nil
}

func (f *fakeDocker) Services(ctx context.Context) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.services...), nil
}

func (f *fakeDocker) LoadImage(ctx context.Context, path string) ([]string, error) {
	if f.onLoad != nil {
		f.onLoad(path)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	spec, ok := f.loadMap[filepath.Base(path)]
	if !ok {
		return nil, fmt.Errorf("unexpected image archive %s", path)
	}
	var refs []string
	for ref, id := range spec.refs {
		f.images[ref] = id
		f.known[id] = true
		refs = append(refs, ref)
	}
	f.note("load %s", filepath.Base(path))
	return refs, nil
}

func (f *fakeDocker) InspectImage(ctx context.Context, ref string) (string, string, error) {
	f.mu.Lock()
	hook := f.onInspect
	f.mu.Unlock()
	if hook != nil {
		hook(ref)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if strings.HasPrefix(ref, "sha256:") {
		for _, id := range f.images {
			if id == ref {
				return id, f.arch, nil
			}
		}
		if f.known[ref] {
			return ref, f.arch, nil
		}
		return "", "", fmt.Errorf("no such image %s", ref)
	}
	if id, ok := f.images[ref]; ok {
		return id, f.arch, nil
	}
	for _, c := range f.cs {
		if c.imageRef == ref {
			return c.imageID, f.arch, nil
		}
	}
	return "", "", fmt.Errorf("no such image %s", ref)
}

// InspectHeld: the ID and layers the simulator knows; RepoDigests come from f.repoDigests (ref -> list) when a test sets them.
func (f *fakeDocker) InspectHeld(ctx context.Context, ref string) (imageid.Held, error) {
	id, _, err := f.InspectImage(ctx, ref)
	if err != nil {
		return imageid.Held{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return imageid.Held{ID: id, RepoDigests: append([]string(nil), f.repoDigests[ref]...), Layers: append([]string(nil), f.layers[id]...)}, nil
}

func (f *fakeDocker) TagImage(ctx context.Context, src, dst string) error { return nil }
func (f *fakeDocker) PullImage(ctx context.Context, ref string) error     { return nil }

func (f *fakeDocker) ImageLayers(ctx context.Context, ref string) ([]string, error) {
	id, _, err := f.InspectImage(ctx, ref)
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.layers[id]...), nil
}

func (f *fakeDocker) ImageIDs(ctx context.Context, repo string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var ids []string
	for ref, id := range f.images {
		if strings.HasPrefix(ref, repo+":") {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids, nil
}

func (f *fakeDocker) ImageTags(ctx context.Context) ([]patch.LocalImage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []patch.LocalImage
	for ref, id := range f.images {
		out = append(out, patch.LocalImage{Ref: ref, ID: id})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Ref < out[j].Ref })
	return out, nil
}

func (f *fakeDocker) RemoveImage(ctx context.Context, ref string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	id, ok := f.images[ref]
	if !ok {
		return fmt.Errorf("no such image %s", ref)
	}
	for _, c := range f.cs {
		if c.imageID == id {
			return fmt.Errorf("image %s is in use by %s", ref, c.name)
		}
	}
	delete(f.images, ref)
	f.note("rmi %s", ref)
	return nil
}

func (f *fakeDocker) SaveImage(ctx context.Context, ref, path string) error {
	id, _, err := f.InspectImage(ctx, ref)
	if err != nil {
		return err
	}
	f.mu.Lock()
	src := f.saveFiles[id]
	f.note("save %s", short(id))
	f.mu.Unlock()
	if src == "" {
		return fmt.Errorf("no archive for %s", ref)
	}
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o600)
}

func (f *fakeDocker) Replicas(ctx context.Context, service string) ([]Replica, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Replica
	for _, c := range f.cs {
		if c.service != service {
			continue
		}
		if f.crashImages[c.imageID] && c.state == "running" {
			c.state, c.health = "restarting", ""
		}
		if c.health == "starting" && !f.holdNewHealthy[service] {
			c.polls++
			need := f.readyPolls
			if need == 0 {
				need = 2
			}
			if c.polls >= need {
				c.health = "healthy"
				if f.badImages[c.imageID] {
					c.health = "unhealthy"
				}
			}
		}
		out = append(out, Replica{ID: c.id, Name: c.name, Service: c.service, Image: c.imageRef, ImageID: c.imageID, State: c.state, Health: c.health, Created: c.created, Number: c.number})
	}
	if service == "redpanda" || service == "clickhouse" || service == "metadata-db" {
		if f.infraDown[service] {
			for i := range out {
				out[i].Health = "unhealthy"
			}
		}
	}
	return out, nil
}

func (f *fakeDocker) Container(ctx context.Context, name string) (*Replica, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.cs {
		if c.name != name {
			continue
		}
		rep := Replica{ID: c.id, Name: c.name, Service: c.service, Image: c.imageRef, ImageID: c.imageID, State: c.state, Health: c.health, Created: c.created, Number: c.number}
		if f.infraDown[name] {
			rep.Health = "unhealthy"
		}
		return &rep, nil
	}
	return nil, nil
}

func (f *fakeDocker) resolve(ref string) (string, error) {
	if strings.HasPrefix(ref, "sha256:") {
		return ref, nil
	}
	if id, ok := f.images[ref]; ok {
		return id, nil
	}
	return "", fmt.Errorf("pull access denied: image %s is not available locally", ref)
}

func (f *fakeDocker) ScaleUp(ctx context.Context, service string, total int, env map[string]string) error {
	f.mu.Lock()
	hook := f.onScale
	f.mu.Unlock()
	if hook != nil {
		hook(service)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	ref := env[imageVarOf(service)]
	id, err := f.resolve(ref)
	if err != nil {
		return err
	}
	alive := 0
	for _, c := range f.cs {
		if c.service == service && c.state != "exited" {
			alive++
		}
	}
	f.note("scale %s=%d image=%s", service, total, ref)
	for alive < total {
		h := "starting"
		if f.holdNewHealthy[service] {
			h = "starting"
		}
		f.add(service, ref, id, f.imageVer[id], h)
		alive++
	}
	return nil
}

func (f *fakeDocker) Recreate(ctx context.Context, service string, env map[string]string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	ref := env[imageVarOf(service)]
	id, err := f.resolve(ref)
	if err != nil {
		return err
	}
	f.note("recreate %s image=%s", service, ref)
	var keep []*fc
	for _, c := range f.cs {
		if c.service != service {
			keep = append(keep, c)
		}
	}
	f.cs = keep
	f.add(service, ref, id, f.imageVer[id], "starting")
	return nil
}

func (f *fakeDocker) find(id string) *fc {
	for _, c := range f.cs {
		if c.id == id {
			return c
		}
	}
	return nil
}

// otherHealthy reports whether another replica of c's service is running and healthy.
func (f *fakeDocker) otherHealthy(c *fc) bool {
	for _, o := range f.cs {
		if o != c && o.service == c.service && o.state == "running" && o.health == "healthy" {
			return true
		}
	}
	return false
}

func (f *fakeDocker) unsafeStopLog() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.unsafeStops...)
}

func (f *fakeDocker) Restart(ctx context.Context, id string, grace time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.note("restart %s grace=%s", id, grace)
	return nil
}

func (f *fakeDocker) Stop(ctx context.Context, id string, grace time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.find(id)
	if c == nil {
		return fmt.Errorf("no such container %s", id)
	}
	f.note("stop %s grace=%s", c.name, grace)
	if c.state == "running" && c.health == "healthy" && !f.otherHealthy(c) {
		f.unsafeStops = append(f.unsafeStops, c.name)
	}
	c.state, c.health = "exited", ""
	return nil
}

func (f *fakeDocker) Remove(ctx context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.find(id)
	if c == nil {
		return fmt.Errorf("no such container %s", id)
	}
	// like `docker rm` without -f: a running (or restarting) container cannot be removed, so the engine must stop it first
	if c.state == "running" || c.state == "restarting" || c.state == "paused" {
		return fmt.Errorf("cannot remove container %s: it is %s; stop it first", c.name, c.state)
	}
	f.note("rm %s", c.name)
	var keep []*fc
	for _, o := range f.cs {
		if o != c {
			keep = append(keep, o)
		}
	}
	f.cs = keep
	return nil
}

func (f *fakeDocker) Exec(ctx context.Context, id string, argv ...string) (string, error) {
	f.mu.Lock()
	hook := f.onExec
	f.mu.Unlock()
	if hook != nil {
		hook(argv)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.find(id)
	if c == nil {
		return "", fmt.Errorf("no such container %s", id)
	}
	switch argv[0] {
	case "curl", "wget":
		url := argv[len(argv)-1]
		switch {
		case strings.HasSuffix(url, "/readyz"):
			return "{\"status\":\"ready\"}", nil
		case strings.HasSuffix(url, "/healthz"), strings.HasSuffix(url, "/version.json"):
			return fmt.Sprintf(`{"status":"ok","version":%q}`, f.imageVer[c.imageID]), nil
		}
		return "<html>", nil
	case "pg_dump", "pg_restore", "rm":
		return "", nil
	case "rpk":
		members := len(f.running("worker"))
		return fmt.Sprintf("GROUP        g\nCOORDINATOR  0\nSTATE        Stable\nBALANCER     x\nMEMBERS      %d\nTOTAL-LAG    0\n", members), nil
	}
	return "", fmt.Errorf("unexpected exec %v", argv)
}

func (f *fakeDocker) CopyFrom(ctx context.Context, id, containerPath, hostPath string) error {
	return os.WriteFile(hostPath, []byte("PGDMP-fake"), 0o600)
}

func (f *fakeDocker) ExecInput(ctx context.Context, id, stdin string, argv ...string) (string, error) {
	return f.Exec(ctx, id, argv...)
}

func (f *fakeDocker) RunImage(ctx context.Context, image string, o RunImageOptions) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.note("run-image %s %s", image, strings.Join(o.Argv, " "))
	return "", nil
}

func (f *fakeDocker) RunOnce(ctx context.Context, service, name string, env map[string]string, argv ...string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.note("run-once %s %s image=%s", service, strings.Join(argv, " "), env[meta[service].Var])
	if f.failMigrate {
		return "", fmt.Errorf("migration 20 failed: syntax error at or near \"ALTR\"")
	}
	return fmt.Sprintf("2026/10/16 log line to stderr-like noise\n{\"before\":19,\"after\":%d,\"applied\":[20]}\n", f.migrateAfter), nil
}

func (f *fakeDocker) ConfigCheck(ctx context.Context, env map[string]string) error {
	f.mu.Lock()
	hook := f.onConfigCheck
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failConfig {
		return fmt.Errorf("services.worker.image invalid")
	}
	return nil
}

func (f *fakeDocker) InspectContainer(ctx context.Context, id string) (ContainerInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.find(id)
	if c == nil {
		return ContainerInfo{}, fmt.Errorf("no such container %s", id)
	}
	return ContainerInfo{ID: c.id, Name: c.name, Image: c.imageRef, ImageID: c.imageID, State: c.state}, nil
}

func (f *fakeDocker) BuildImage(ctx context.Context, service string, env map[string]string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.note("build %s", service)
	return nil
}

func (f *fakeDocker) Logs(ctx context.Context, id string, tail int) (string, error) {
	return "panic: the new build cannot reach its dependency\npassword=hunter2", nil
}

func (f *fakeDocker) SelfUpdate(ctx context.Context, image, runID string) error {
	f.mu.Lock()
	hook := f.onSelfUpdate
	f.note("self-update %s", image)
	f.mu.Unlock()
	if hook != nil {
		hook(image)
	}
	return nil
}

func (f *fakeDocker) callLog() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeDocker) indexOf(prefix string, after int) int {
	calls := f.callLog()
	for i := after; i < len(calls); i++ {
		if strings.HasPrefix(calls[i], prefix) {
			return i
		}
	}
	return -1
}

func (f *fakeDocker) imageOf(service string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.cs {
		if c.service == service && c.state == "running" {
			out = append(out, c.imageID)
		}
	}
	sort.Strings(out)
	return out
}

func (f *fakeDocker) count(service string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.cs {
		if c.service == service {
			n++
		}
	}
	return n
}

// ---- simulated gateway ----

type fakeGW struct {
	mu    sync.Mutex
	pins  map[string]gwstate.Upstream
	mode  string
	gen   int64
	calls []string
	// inflight on the fallback replica (to exercise the drain wait)
	fallbackInflight int64
	failSnapshot     bool
	clearFailures    int // the next N ClearPins calls fail
}

func newFakeGW() *fakeGW { return &fakeGW{pins: map[string]gwstate.Upstream{}, mode: gwstate.ModeDNS} }

func (g *fakeGW) SetPin(ctx context.Context, service string, u gwstate.Upstream) (int64, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pins[service] = u
	g.mode = gwstate.ModePinned
	g.gen++
	g.calls = append(g.calls, fmt.Sprintf("pin %s primary=%s fallback=%s", service, u.Primary, u.Fallback))
	return g.gen, nil
}

func (g *fakeGW) ClearPins(ctx context.Context) (int64, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.clearFailures > 0 {
		g.clearFailures--
		g.calls = append(g.calls, "clear-failed")
		return 0, fmt.Errorf("state file is not writable")
	}
	g.pins = map[string]gwstate.Upstream{}
	g.mode = gwstate.ModeDNS
	g.gen++
	g.calls = append(g.calls, "clear")
	return g.gen, nil
}

func (g *fakeGW) WaitApplied(ctx context.Context, gen int64, timeout time.Duration) error { return nil }

func (g *fakeGW) Snapshot(ctx context.Context) (gateway.Snapshot, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.failSnapshot {
		return gateway.Snapshot{}, fmt.Errorf("connection refused")
	}
	snap := gateway.Snapshot{Generation: g.gen, Mode: g.mode, Services: map[string]gateway.ServiceState{}}
	for _, name := range []string{gwstate.ServiceUI, gwstate.ServiceCP} {
		st := gateway.ServiceState{Primary: gateway.TargetState{URL: "http://" + name + ":1", Healthy: true}}
		if u, ok := g.pins[name]; ok {
			st.Primary.URL = u.Primary
			if u.Fallback != "" {
				st.Fallback = &gateway.TargetState{URL: u.Fallback, Healthy: true, InFlight: g.fallbackInflight}
			}
		}
		snap.Services[name] = st
	}
	return snap, nil
}

func (g *fakeGW) View() GatewayView {
	g.mu.Lock()
	defer g.mu.Unlock()
	return GatewayView{Mode: g.mode, Generation: g.gen}
}

func (g *fakeGW) callLog() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.calls...)
}

// ---- harness ----

type harness struct {
	t     *testing.T
	dir   string
	stack string
	store *Store
	d     *fakeDocker
	gw    *fakeGW
	eng   *Engine
	trust *patch.TrustStore
	priv  ed25519.PrivateKey
	ctx   context.Context
	stop  context.CancelFunc
	old   map[string]string // service -> original image id
}

const (
	oldVersion = "2.0.0"
	newVersion = "2.1.0"
)

func fastTimeouts() Timeouts {
	return Timeouts{Healthy: 3 * time.Second, Worker: 3 * time.Second, Drain: 200 * time.Millisecond, Poll: 2 * time.Millisecond, Settle: 5 * time.Millisecond, GatewayAck: 200 * time.Millisecond}
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{t: t, dir: t.TempDir(), d: newFakeDocker(t), gw: newFakeGW(), old: map[string]string{}}
	h.stack = filepath.Join(h.dir, "stack")
	if err := os.MkdirAll(h.stack, 0o755); err != nil {
		t.Fatal(err)
	}
	env := "# stack settings\nQUBESIGHT_VERSION=" + oldVersion + "\nCOMPOSE_PROFILES=restore\nINTERNAL_API_TOKEN=tok-secret\nUI_PORT=3000\n"
	if err := os.WriteFile(filepath.Join(h.stack, ".env"), []byte(env), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.stack, "docker-compose.yml"), []byte("name: qsprobe\nservices: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := OpenStore(filepath.Join(h.dir, "state"))
	if err != nil {
		t.Fatal(err)
	}
	h.store = st
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	h.priv = priv
	h.trust = patch.NewTrustStore(patch.TrustedKey{Name: "test", Key: pub})

	for _, s := range infraServices {
		h.d.add(s, "vendor/"+s+":1", fakeID("infra-"+s), "", "healthy")
	}
	for _, s := range []string{"control-plane", "worker", "ui", "snmp-trap"} {
		ref := "qubesight/" + s + ":" + oldVersion
		if s == "snmp-trap" {
			ref = "qubesight/worker:" + oldVersion
		}
		id := fakeID("old-" + s)
		if s == "snmp-trap" { // the trap receiver runs the worker image
			id = h.old["worker"]
		}
		h.d.add(s, ref, id, oldVersion, "healthy")
		h.d.images[ref] = id
		h.old[s] = id
	}
	h.d.add("gateway", "qubesight/gateway:"+oldVersion, fakeID("old-gateway"), oldVersion, "healthy")
	h.d.add("updater", "qubesight/updater:"+oldVersion, fakeID("old-updater"), oldVersion, "healthy")
	h.old["gateway"], h.old["updater"] = fakeID("old-gateway"), fakeID("old-updater")
	h.d.migrateAfter = 20

	h.ctx, h.stop = context.WithCancel(context.Background())
	t.Cleanup(h.stop)
	h.eng = h.newEngine(h.ctx)
	return h
}

func (h *harness) newEngine(ctx context.Context) *Engine {
	return NewEngine(ctx, Config{StackDir: h.stack, Project: "qsprobe", Timeouts: fastTimeouts(), MinFreeBytes: 1}, h.store, h.d, h.gw, h.trust)
}

type patchOpts struct {
	id          string
	version     string
	min         string
	services    []string // default: control-plane, worker, ui
	schema      int
	rollbackOK  *bool
	badVersion  map[string]string // service -> version the new image reports (to simulate a wrong build)
	idOverride  map[string]string // service -> image id the manifest claims
	loadedIDs   map[string]string // service -> id the fake daemon reports after load (to simulate tampering)
	sameAsOld   []string          // services whose image id equals the running one
	strategyFor map[string]string
	archive     map[string]string   // service -> real docker-save archive to ship (its id is read from it)
	baseLayers  map[string][]string // service -> diff ids the archive leaves out (delta patch)
}

// buildPatch assembles a signed package and teaches the fake daemon what loading each archive yields.
func (h *harness) buildPatch(o patchOpts) []byte {
	h.t.Helper()
	if o.id == "" {
		o.id = newVersion + "-1"
	}
	if o.version == "" {
		o.version = newVersion
	}
	if o.min == "" {
		o.min = oldVersion
	}
	if o.services == nil {
		o.services = []string{"control-plane", "worker", "ui"}
	}
	if o.schema == 0 && contains(o.services, "control-plane") {
		o.schema = 20
	}
	policy := patch.PolicyExpandOnly
	if o.schema == 0 {
		policy = patch.PolicyNone
	}
	rb := true
	if o.rollbackOK != nil {
		rb = *o.rollbackOK
	}
	srcDir := h.t.TempDir()
	m := patch.Manifest{ID: o.id, Version: o.version, Title: "Test patch " + o.version, MinInstalled: o.min, Architecture: "arm64", RollbackSafe: rb,
		Schema: patch.SchemaSpec{Target: o.schema, Policy: policy}}
	sources := map[string]string{}
	for _, svc := range o.services {
		strategy := patch.ServicePolicy[svc][0]
		if s, ok := o.strategyFor[svc]; ok {
			strategy = s
		}
		repo := patch.RepoFor(svc)
		ref := repo + ":" + o.version
		body := make([]byte, 4096)
		_, _ = rand.Read(body)
		id := "sha256:" + hex.EncodeToString(sum(body))
		if svc == "snmp-trap" { // same image as the worker
			for _, sp := range m.Services {
				if sp.Name == "worker" {
					id = sp.Image.ID
				}
			}
		}
		if contains(o.sameAsOld, svc) {
			id = h.old[svc]
		}
		if v, ok := o.idOverride[svc]; ok {
			id = v
		}
		file := "payload/images/" + svc + ".tar"
		if svc == "snmp-trap" { // shares the worker archive
			file = "payload/images/worker.tar"
		}
		path := filepath.Join(srcDir, filepath.Base(file))
		if a, ok := o.archive[svc]; ok {
			info, err := patch.InspectArchive(a, ref)
			if err != nil {
				h.t.Fatal(err)
			}
			id = info.ID
			b, _ := os.ReadFile(a)
			body = b
		}
		if v, ok := o.idOverride[svc]; ok && o.archive[svc] != "" {
			id = v // a manifest that signs another configuration than the archive carries
		}
		if svc != "snmp-trap" {
			if err := os.WriteFile(path, body, 0o600); err != nil {
				h.t.Fatal(err)
			}
			sources[file] = path
		} else if _, ok := sources[file]; !ok {
			h.t.Fatal("snmp-trap needs the worker image in the same patch")
		}
		m.Services = append(m.Services, patch.ServiceSpec{Name: svc, Strategy: strategy, Image: patch.ImageSpec{Ref: ref, ID: id, File: file, BaseLayers: o.baseLayers[svc]}})
		loaded := id
		if v, ok := o.loadedIDs[svc]; ok {
			loaded = v
		}
		spec := h.d.loadMap[filepath.Base(file)]
		if spec.refs == nil {
			spec.refs = map[string]string{}
		}
		spec.refs[ref] = loaded
		h.d.loadMap[filepath.Base(file)] = spec
		ver := o.version
		if v, ok := o.badVersion[svc]; ok {
			ver = v
		}
		h.d.imageVer[loaded] = ver
	}
	var buf strings.Builder
	w := &builderWriter{&buf}
	if _, err := patch.Build(w, patch.BuildInput{Manifest: m, Sources: sources}, h.priv); err != nil {
		h.t.Fatalf("build patch: %v", err)
	}
	return []byte(buf.String())
}

type builderWriter struct{ b *strings.Builder }

func (w *builderWriter) Write(p []byte) (int, error) { return w.b.Write(p) }

func sum(b []byte) []byte { s := sha256.Sum256(b); return s[:] }

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func (h *harness) stage(pkg []byte) *PatchRecord {
	h.t.Helper()
	rec, err := h.eng.Stage(h.ctx, strings.NewReader(string(pkg)), "test.qspatch", "tester", "")
	if err != nil {
		h.t.Fatalf("stage: %v", err)
	}
	return rec
}

// waitRun blocks until the run is terminal.
func (h *harness) waitRun(id string) *Run {
	h.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		r, err := h.eng.GetRun(id)
		if err == nil && r.Terminal() {
			return r
		}
		time.Sleep(5 * time.Millisecond)
	}
	r, _ := h.eng.GetRun(id)
	h.t.Fatalf("run %s did not finish; state=%+v", id, r)
	return nil
}

func (h *harness) envValue(key string) string {
	return ReadEnvValue(filepath.Join(h.stack, ".env"), key)
}

func (h *harness) envBytes() string {
	b, _ := os.ReadFile(filepath.Join(h.stack, ".env"))
	return string(b)
}

func (h *harness) events(runID string) []Event {
	evs, err := h.store.Events(runID, 0, 0)
	if err != nil {
		h.t.Fatal(err)
	}
	return evs
}

func atoi(s string) int { n, _ := strconv.Atoi(s); return n }

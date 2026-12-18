// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/infraupg"
	"github.com/qubesight/control-plane/internal/vectorcheck"
	"github.com/qubesight/control-plane/internal/vectorup"
)

// vectorDriver moves the Vector of this installation (docs/plans/VECTOR_UPGRADE.md). The decisions (plan, drain rule, verify) are internal/vectorup; this file
// is the single-server executor of vectorup.Executor over the Docker API of the update service and the compose file under the install directory.
type vectorDriver struct{ e *Engine }

func (d *vectorDriver) id() infraupg.ServiceID { return infraupg.SvcVector }

var vectorSteps = []InfraStep{
	{Key: "check", TR: "Compose tanımını oku ve planı doğrula", EN: "Read the compose definition and verify the plan", State: "pending"},
	{Key: "image", TR: "Yeni Vector imajını hazırla ve doğrula", EN: "Prepare and verify the new Vector image", State: "pending"},
	{Key: "validate", TR: "Yapılandırmayı yeni imajla doğrula (vector validate, geçici konteyner)", EN: "Validate the configuration with the new image (vector validate, throwaway container)", State: "pending"},
	{Key: "drain", TR: "Kafka çıkış tamponunun boşalmasını bekle", EN: "Wait for the Kafka output buffer to drain", State: "pending"},
	{Key: "swap", TR: "Yeni tanımı yaz ve Vector'ü yeniden oluştur", EN: "Write the new definition and recreate Vector", State: "pending"},
	{Key: "verify", TR: "Doğrula: sürüm, log portu, yapılandırma yüklü", EN: "Verify: version, intake port, configuration loaded", State: "pending"},
	{Key: "carry", TR: "Disk tamponunun yeni Vector'e geçtiğini doğrula (eski Vector'ün bıraktığı her olay bulunmalı)", EN: "Check that the new Vector took over the disk buffer (it must find every event the old one left)", State: "pending"},
}

func (d *vectorDriver) steps() []InfraStep { return append([]InfraStep(nil), vectorSteps...) }

// vecMetrics reads Vector's own metrics from inside its container (the endpoint listens on the container network only).
const vecMetricsScript = `wget -q -O - -T 5 ` + vectorcheck.MetricsURL + ` 2>/dev/null; echo; echo QSPORT; if grep -qi ':1414 .* 0A ' /proc/net/tcp /proc/net/tcp6 2>/dev/null; then echo open; fi`

func (e *Engine) vectorMetrics(ctx context.Context, id string) (metrics string, portOpen bool, err error) {
	out, err := e.Docker.Exec(ctx, id, "sh", "-c", vecMetricsScript)
	if err != nil {
		return "", false, err
	}
	m, port, _ := strings.Cut(out, "QSPORT")
	return m, strings.Contains(port, "open"), nil
}

type vecData struct {
	supply imgSupply
	ok     bool
}

func (d *vectorDriver) probe(ctx context.Context, req InfraRequest) (infraupg.State, any) {
	e := d.e
	st := infraupg.State{ID: infraupg.SvcVector, Present: true, Target: vectorup.Target().String()}
	reps, err := e.infraReplicas(ctx, "vector")
	if err != nil || len(reps) == 0 {
		st.Blocks = []infraupg.BlockView{blockOf(infraupg.VectorBlockText("", vectorup.BlockUnreachable, ""), "", vectorup.BlockUnreachable, "")}
		return st, nil
	}
	rep := reps[0]
	sup, serr := e.imgProbe(ctx, vectorup.TargetImage)
	st.Image = sup.Source
	// RunningImage: the container's own image reference decides together with the file (a file that names the target over a container that runs an older Vector is behind)
	f := vectorup.NodeFacts{Name: "this server", Reachable: true, ImagePresent: sup.Source == "present", ImageSource: sup.Source != "missing", ConfigOK: true, Fit: true, RunningImage: rep.Image}
	content, rerr := os.ReadFile(e.installPath(infraComposeFile))
	if rerr != nil {
		f.ComposeErr = rerr
	} else if f.Compose, f.ComposeErr = vectorup.InspectCompose(string(content)); f.ComposeErr == nil && f.ImagePresent {
		f.ConfigOK, f.ConfigOut = d.validate(ctx, string(content), vectorup.TargetImage)
	}
	var running vectorup.Version
	runningOK := false
	if rep.Running() {
		if m, _, err := e.vectorMetrics(ctx, rep.ID); err == nil {
			running, runningOK = vectorup.BuildVersion(m)
		}
	}
	if runningOK {
		st.Running, st.Known = running.String(), true
	} else if f.ComposeErr == nil && f.Compose.VersionOK {
		st.Running = f.Compose.Version.String() // the container does not answer: what the file names
	}
	plan := vectorup.PlanCluster([]vectorup.NodeFacts{f}, false, true)
	np := plan.Nodes[f.Name]
	st.Behind = np.Needed || (runningOK && running.Less(vectorup.Target()))
	if serr != nil {
		st.Blocks = append(st.Blocks, blockOf(infraupg.VectorBlockText("", vectorup.BlockNoImage, ""), "", vectorup.BlockNoImage, serr.Error()))
	}
	if st.Behind {
		for _, b := range plan.Blocks {
			if b.Code == vectorup.BlockNoImage && serr != nil {
				continue
			}
			st.Blocks = append(st.Blocks, blockOf(infraupg.VectorBlockText("", b.Code, b.Detail), "", b.Code, b.Detail))
		}
		if !rep.Running() {
			st.Blocks = append(st.Blocks, infraupg.BlockView{Code: "not_running",
				TR: "Vector konteyneri çalışmıyor; önce başlatın (docker compose up -d vector), sonra güncelleyin",
				EN: "The Vector container is not running; start it first (docker compose up -d vector), then update"})
		}
	}
	return st, vecData{supply: sup, ok: serr == nil}
}

func blockOf(t infraupg.Text, node, code, detail string) infraupg.BlockView {
	return infraupg.BlockView{Node: node, Code: code, Detail: detail, TR: t.TR, EN: t.EN}
}

// validate runs `vector validate --no-environment` of the given image over the configuration directory of this installation, with the environment the node's
// Vector gets (the compose list expanded against .env) plus the interpolation switch. The container has no network and mounts the directory read-only.
func (d *vectorDriver) validate(ctx context.Context, compose, image string) (bool, string) {
	e := d.e
	env, err := vectorup.ComposeEnv(compose, func(k string) (string, bool) {
		v := ReadEnvValue(e.Cfg.EnvFile, k)
		return v, v != ""
	})
	if err != nil {
		return false, err.Error()
	}
	out, err := e.Docker.RunImage(ctx, image, RunImageOptions{
		Name:   "qs-vector-validate",
		Mounts: []string{e.installPath("pipeline/vector") + ":/etc/vector:ro"},
		Env:    env,
		Argv:   []string{"validate", "--no-environment", vectorcheck.ConfigPath},
	})
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err().Error()
		}
		return false, strings.TrimSpace(truncate(redact(out+" "+err.Error()), 600))
	}
	return true, strings.TrimSpace(out)
}

// vecExec is vectorup.Executor for this server.
type vecExec struct {
	d       *vectorDriver
	sub     *InfraRun
	supply  imgSupply
	cur     string
	started time.Time
	outage  time.Duration
}

func (x *vecExec) Name() string { return "this server" }

func (x *vecExec) composePath() string { return x.d.e.installPath(infraComposeFile) }

func (x *vecExec) ReadCompose(ctx context.Context) (string, error) {
	b, err := os.ReadFile(x.composePath())
	return string(b), err
}

// RunningImage (vectorup.RunningImager): the image the Vector container was created from.
func (x *vecExec) RunningImage(ctx context.Context) (string, error) {
	r, err := x.container(ctx)
	if err != nil {
		return "", err
	}
	return r.Image, nil
}

// backupRunning keeps the way back: the compose file with the image the container RUNS when the file names another one (the file can already name the target while the
// container runs the old Vector; a plain copy would make the rollback recreate the new Vector).
func (x *vecExec) backupRunning(ctx context.Context) error {
	path := x.composePath()
	if r, err := x.container(ctx); err == nil && vectorup.ImageRepository(r.Image) == vectorup.Repository {
		if cur, rerr := os.ReadFile(path); rerr == nil {
			if prev, _, perr := infraupg.SetComposeServiceImage(string(cur), "vector", r.Image); perr == nil && prev != string(cur) {
				mode := os.FileMode(0o644)
				if st, serr := os.Stat(path); serr == nil {
					mode = st.Mode().Perm()
				}
				return os.WriteFile(path+".qs-prev", []byte(prev), mode)
			}
		}
	}
	return infraupg.BackupFiles([]string{path})
}

func (x *vecExec) WriteCompose(ctx context.Context, content string) error {
	if err := x.backupRunning(ctx); err != nil {
		return err
	}
	if err := atomicWritePreserving(x.composePath(), []byte(content), 0o644); err != nil {
		return err
	}
	// the project must still validate with the edited file, before anything is recreated
	if err := x.d.e.Docker.ConfigCheck(ctx, nil); err != nil {
		_ = infraupg.RestoreFiles([]string{x.composePath()})
		return fmt.Errorf("the edited compose file does not validate: %w", err)
	}
	return nil
}

func (x *vecExec) RestoreCompose(ctx context.Context) error {
	return infraupg.RestoreFiles([]string{x.composePath()})
}

func (x *vecExec) HasImage(ctx context.Context, ref string) (bool, error) {
	return x.d.e.lockedImageHeld(ctx, ref, x.supply.Identity, x.supply.TarLayers), nil
}

func (x *vecExec) DeliverImage(ctx context.Context, ref string) error {
	return x.d.e.imgDeliver(ctx, x.supply)
}

func (x *vecExec) ValidateConfig(ctx context.Context, image string) (bool, string, error) {
	c, err := x.ReadCompose(ctx)
	if err != nil {
		return false, "", err
	}
	ok, out := x.d.validate(ctx, c, image)
	return ok, out, nil
}

func (x *vecExec) container(ctx context.Context) (Replica, error) {
	reps, err := x.d.e.infraReplicas(ctx, "vector")
	if err != nil || len(reps) == 0 {
		return Replica{}, errors.New("the Vector container was not found")
	}
	return reps[0], nil
}

func (x *vecExec) BufferDepth(ctx context.Context) (vectorup.Depth, error) {
	r, err := x.container(ctx)
	if err != nil || !r.Running() {
		return vectorup.Depth{}, errors.New("the Vector container is not running")
	}
	m, _, err := x.d.e.vectorMetrics(ctx, r.ID)
	if err != nil {
		return vectorup.Depth{}, err
	}
	return vectorup.BufferDepth(m, vectorup.SinkComponent), nil
}

// KafkaReachable: the broker container of this installation is healthy (a broker outside the installation is judged by its container too).
func (x *vecExec) KafkaReachable(ctx context.Context) (bool, error) {
	reps, err := x.d.e.infraReplicas(ctx, "redpanda")
	if err != nil {
		return false, err
	}
	for _, r := range reps {
		if r.Ready() {
			return true, nil
		}
	}
	return false, nil
}

// vectorStopGrace is the time the old Vector gets to leave: the stop_grace_period of the compose service. The socket sources close a connection that is still open
// shutdown_timeout_secs (2) after the stop begins, so a sender that keeps one connection open no longer holds the stop for the whole period.
const vectorStopGrace = 30 * time.Second

// StopForSwap implements vectorup.BufferHandover: stop the old Vector on its own, then read the ledger of its disk buffer from the STOPPED container.
func (x *vecExec) StopForSwap(ctx context.Context) (vectorup.Ledger, error) {
	r, err := x.container(ctx)
	if err != nil {
		return vectorup.Ledger{}, err
	}
	x.started = time.Now()
	if err := x.d.e.Docker.Stop(ctx, r.ID, vectorStopGrace); err != nil {
		x.outage += time.Since(x.started)
		return vectorup.Ledger{}, err
	}
	return x.readLedger(ctx, r.ID), nil
}

// readLedger copies the 24-byte ledger of the Kafka output buffer out of the container (running or stopped). Anything that goes wrong is "not known".
func (x *vecExec) readLedger(ctx context.Context, id string) vectorup.Ledger {
	f, err := os.CreateTemp("", "qs-vector-ledger-*")
	if err != nil {
		return vectorup.Ledger{}
	}
	path := f.Name()
	_ = f.Close()
	defer os.Remove(path)
	if err := x.d.e.Docker.CopyFrom(ctx, id, vectorup.LedgerFile, path); err != nil {
		return vectorup.Ledger{}
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return vectorup.Ledger{}
	}
	return vectorup.ParseLedger(b)
}

// BufferFound implements vectorup.BufferHandover: what the new Vector says it found (its startup log) and the ledger as it has it now.
func (x *vecExec) BufferFound(ctx context.Context) (vectorup.Found, error) {
	r, err := x.container(ctx)
	if err != nil {
		return vectorup.Found{}, err
	}
	logs, err := x.d.e.Docker.Logs(ctx, r.ID, 500)
	if err != nil {
		return vectorup.Found{}, err
	}
	var f vectorup.Found
	f.Events, f.EventsKnown, f.Problems = vectorup.ParseBufferLog(logs)
	f.Ledger = x.readLedger(ctx, r.ID)
	return f, nil
}

func (x *vecExec) Recreate(ctx context.Context) error {
	if x.started.IsZero() {
		x.started = time.Now()
	}
	// docker compose recreate stops with the service's stop_grace_period (30 s), long enough for the disk buffer to be flushed
	err := x.d.e.Docker.Recreate(ctx, "vector", nil)
	if err != nil {
		x.outage += time.Since(x.started)
	}
	return err
}

func (x *vecExec) Health(ctx context.Context) (vectorup.Health, error) {
	var h vectorup.Health
	r, err := x.container(ctx)
	if err != nil || !r.Running() {
		return h, errors.New("the Vector container is not running")
	}
	m, port, err := x.d.e.vectorMetrics(ctx, r.ID)
	if err != nil {
		return h, err
	}
	h.Running, h.RunningOK = vectorup.BuildVersion(m)
	h.PortOpen = port
	cfg, _ := os.ReadFile(x.d.e.installPath("pipeline/vector/vector.yaml"))
	if want := vectorcheck.ConfigHash(string(cfg)); want == "" {
		h.ConfigLoaded = h.RunningOK // no digest line in the file: the process answering with its version is all that can be known
	} else if cur := vectorcheck.CurrentHash(m); cur != "" {
		h.ConfigLoaded = cur == want
	} else {
		h.ConfigLoaded = vectorcheck.LoadedHashes(m)[want]
	}
	if h.RunningOK && h.PortOpen && !x.started.IsZero() && x.outage == 0 {
		x.outage = time.Since(x.started)
	}
	return h, nil
}

func (x *vecExec) Fit(ctx context.Context) (bool, error) { return true, nil }

// Logf maps the runner's step lines to the checklist.
func (x *vecExec) Logf(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	_, step, ok := strings.Cut(msg, ": ")
	if !ok {
		return
	}
	key := map[string]string{
		"read compose": "check",
		"image":        "image",
		"validate configuration with the new image":           "validate",
		"drain the Kafka output buffer":                       "drain",
		"write compose and recreate":                          "swap",
		"verify":                                              "verify",
		"stop the old Vector and read its disk buffer":        "swap",
		"check that the new Vector took over the disk buffer": "carry",
		"rollback": "swap",
	}[step]
	if key == "" {
		return
	}
	e := x.d.e
	if x.cur != "" && x.cur != key {
		prev := "done"
		if step == "rollback" {
			prev = "failed" // the step that was running when the swap was judged bad (verify, or the disk buffer hand-over check)
		}
		e.infraStep(x.sub, x.cur, prev, "")
	}
	x.cur = key
	detail := ""
	if step == "rollback" {
		detail = "rolling back to the old definition"
	}
	e.infraStep(x.sub, key, "running", detail)
}

func (d *vectorDriver) run(ctx context.Context, sub *InfraRun, data any, req InfraRequest) (infraOutcome, error) {
	vd, _ := data.(vecData)
	if !vd.ok {
		return infraOutcome{}, &svcFail{Err: errors.New("image"), TR: "Vector imajı hazırlanamadı; hiçbir şey değiştirilmedi", EN: "The Vector image could not be prepared; nothing was changed"}
	}
	x := &vecExec{d: d, sub: sub, supply: vd.supply}
	res := d.e.vectorRunner.RunNode(ctx, x)
	oc := infraOutcome{Outage: x.outage}
	if x.cur != "" {
		d.e.infraStep(sub, x.cur, map[bool]string{true: "done", false: "failed"}[res.Outcome == vectorup.OutcomeUpgraded || res.Outcome == vectorup.OutcomeUnchanged], "")
	}
	if res.Outcome == vectorup.OutcomeUpgraded && x.cur == "carry" {
		d.e.infraStepText(sub, "carry", "done", infraupg.CarryText(res))
	}
	switch res.Outcome {
	case vectorup.OutcomeUpgraded, vectorup.OutcomeUnchanged:
		return oc, nil
	case vectorup.OutcomeRolledBack:
		return oc, &svcFail{RolledBack: true, Err: res.Err,
			TR: fmt.Sprintf("Yeni Vector sağlıklı çalışmadı; eski tanım geri kondu ve eski Vector çalışıyor. Disk tamponuna dokunulmadı. (%v)", res.Err),
			EN: fmt.Sprintf("The new Vector did not come up healthy; the old definition was put back and the old Vector runs again. The disk buffer was not touched. (%v)", res.Err)}
	case vectorup.OutcomeFailed:
		return oc, &svcFail{Err: res.Err,
			TR: fmt.Sprintf("Yeni Vector sağlıklı çalışmadı ve eski tanım da başlatılamadı: Vector'ü elle başlatın (docker compose up -d vector; eski tanım docker-compose.yml.qs-prev). Disk tamponu korunuyor. (%v)", res.Err),
			EN: fmt.Sprintf("The new Vector did not come up healthy and the old definition could not be started either: start Vector by hand (docker compose up -d vector; the old definition is docker-compose.yml.qs-prev). The disk buffer is kept. (%v)", res.Err)}
	}
	if res.Block != nil {
		t := infraupg.VectorBlockText("", res.Block.Code, res.Block.Detail)
		return oc, &svcFail{Err: errors.New(res.Block.Code), TR: t.TR + " Hiçbir şey değiştirilmedi.", EN: t.EN + " Nothing was changed."}
	}
	err := res.Err
	if err == nil {
		err = errors.New("refused")
	}
	return oc, &svcFail{Err: err, TR: fmt.Sprintf("Vector güncellemesi başlamadı: %v. Hiçbir şey değiştirilmedi.", err), EN: fmt.Sprintf("The Vector update did not start: %v. Nothing was changed.", err)}
}

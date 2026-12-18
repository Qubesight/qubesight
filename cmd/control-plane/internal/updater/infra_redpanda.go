// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/caughtup"
	"github.com/qubesight/control-plane/internal/infraupg"
	"github.com/qubesight/control-plane/internal/rpupgrade"
	"github.com/qubesight/control-plane/internal/vectorup"
)

// redpandaDriver replaces the Redpanda broker of this installation (docs/plans/REDPANDA_UPGRADE_2_0_141.md, mode "replace"): quiesce intake, prove the
// pipeline drained, rename the data directory (kept, never deleted), start the target version on an empty directory, re-create users, ACLs and topics with
// kafka-auth.sh and the captured topic shape, verify, resume. Until intake is resumed the old directory is renamed back and the old definition restored.
// The decisions are internal/rpupgrade (plan, rollback rule, drain proof); this file is the executor of one broker over the Docker API of the update service.
type redpandaDriver struct{ e *Engine }

func (d *redpandaDriver) id() infraupg.ServiceID { return infraupg.SvcRedpanda }

const (
	rpNode      = "this server"
	rpDataSub   = "redpanda_data"
	rpAdminUser = "qs-admin"
)

// rpResumeImage stands in for the old broker's image reference when an interrupted job is planned again (only its version line matters: it selects the replace path).
const rpResumeImage = "docker.redpanda.com/redpandadata/redpanda:v23.2.29"

var rpPassRe = regexp.MustCompile(`^[A-Za-z0-9_-]{24,}$`)

// the checklist: the plan's step kinds, in the order they run (shown before the run, each marked as it is reported)
var redpandaSteps = []InfraStep{
	{Key: "image", TR: "Yeni Redpanda imajını hazırla ve doğrula", EN: "Prepare and verify the new Redpanda image", State: "pending"},
	{Key: string(rpupgrade.KindCaptureShape), TR: "Eski kümenin konu şeklini (bölüm/kopya) kaydet", EN: "Record the topic shape (partitions/replicas) of the old broker", State: "pending"},
	{Key: string(rpupgrade.KindQuiesceInput), TR: "Log girişini durdur ve kapat (Vector durdurulur, aracının dış Kafka portu yalnız yerel adrese alınır, Filebeat'in yazmadığı doğrulanır; ACL'ye dokunulmaz)", EN: "Stop and close log intake (stop Vector, publish the broker's outside Kafka port on loopback only, check that nothing writes; no ACL is touched)", State: "pending"},
	{Key: string(rpupgrade.KindDrain), TR: "Boşalma kanıtı: işleyici her şeyi tüketti, uç ofsetler sabit", EN: "Drain proof: the worker consumed everything, the end offsets are stable", State: "pending"},
	{Key: string(rpupgrade.KindStopWorker), TR: "İşleyiciyi durdur", EN: "Stop the worker", State: "pending"},
	{Key: string(rpupgrade.KindStopBroker), TR: "Redpanda'yı durdur", EN: "Stop Redpanda", State: "pending"},
	{Key: string(rpupgrade.KindRetireVolume), TR: "Veri dizinini yeniden adlandır (silinmez, geri dönüş için saklanır)", EN: "Rename the data directory (kept for the way back, never deleted)", State: "pending"},
	{Key: string(rpupgrade.KindSetGen), TR: "Yeni imajı docker-compose.yml'ye yaz", EN: "Write the new image into docker-compose.yml", State: "pending"},
	{Key: string(rpupgrade.KindStartBroker), TR: "Yeni Redpanda'yı boş dizinde başlat (dış Kafka portu kapalı kalır)", EN: "Start the new Redpanda on an empty directory (the outside Kafka port stays closed)", State: "pending"},
	{Key: string(rpupgrade.KindWaitCluster), TR: "Küme sağlıklı olana dek bekle", EN: "Wait until the broker is healthy", State: "pending"},
	{Key: string(rpupgrade.KindBootstrap), TR: "Kullanıcıları, ACL'leri ve konuları yeniden oluştur (kafka-auth.sh)", EN: "Re-create users, ACLs and topics (kafka-auth.sh)", State: "pending"},
	{Key: string(rpupgrade.KindVerifyAuth), TR: "Kimlik doğrulamayı doğrula", EN: "Verify authentication", State: "pending"},
	{Key: string(rpupgrade.KindStartWorker), TR: "İşleyiciyi başlat", EN: "Start the worker", State: "pending"},
	{Key: string(rpupgrade.KindResumeInput), TR: "Log girişini yeniden aç (dış Kafka portu ayarlı adrese döner, Vector tamponu yeni aracıya boşalır)", EN: "Reopen log intake (the outside Kafka port returns to its configured address, the Vector buffer flushes to the new broker)", State: "pending"},
	{Key: string(rpupgrade.KindVerifyFlow), TR: "Akışı doğrula: grup kararlı, Vector tamponu boş", EN: "Verify the flow: group stable, Vector buffer empty", State: "pending"},
}

func (d *redpandaDriver) steps() []InfraStep { return append([]InfraStep(nil), redpandaSteps...) }

// ---- the saved run state (resume after the update service restarts) ----

type rpStore struct{ path string }

func (s rpStore) Load() (rpupgrade.State, bool, error) {
	b, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return rpupgrade.State{}, false, nil
	}
	if err != nil {
		return rpupgrade.State{}, false, err
	}
	var st rpupgrade.State
	if err := json.Unmarshal(b, &st); err != nil {
		return rpupgrade.State{}, false, err
	}
	return st, true, nil
}

func (s rpStore) Save(st rpupgrade.State) error { return writeJSON(s.path, &st, 0o600) }

func (e *Engine) rpStatePath() string { return filepath.Join(e.Store.Dir, "redpanda-upgrade.json") }

// ---- reading the broker ----

var rpkNoCreds = []string{"env", "-u", "RPK_USER", "-u", "RPK_PASS", "-u", "RPK_SASL_MECHANISM", "rpk"}

// rpk runs rpk in the broker container, first as the container's configured user (secrets/kafka_rpk.env, present while SASL is on), then without credentials
// (a broker that has no users yet, as right after its data directory was replaced). The first answer wins.
func (e *Engine) rpk(ctx context.Context, id string, args ...string) (string, error) {
	out, err := e.Docker.Exec(ctx, id, append([]string{"rpk"}, args...)...)
	if err == nil {
		return out, nil
	}
	if out2, err2 := e.Docker.Exec(ctx, id, append(append([]string(nil), rpkNoCreds...), args...)...); err2 == nil {
		return out2, nil
	}
	return out, err
}

func (e *Engine) rpkAnon(ctx context.Context, id string, args ...string) (string, error) {
	return e.Docker.Exec(ctx, id, append(append([]string(nil), rpkNoCreds...), args...)...)
}

func (e *Engine) brokerReplica(ctx context.Context) (Replica, bool) {
	reps, err := e.infraReplicas(ctx, "redpanda")
	if err != nil || len(reps) == 0 {
		return Replica{}, false
	}
	return reps[0], true
}

func (e *Engine) saslOn() bool { return ReadEnvValue(e.Cfg.EnvFile, "KAFKA_SASL_ENABLED") == "true" }

// rpDataDir is the broker data directory as the update service sees it (it mounts the install directory at the host path): QUBESIGHT_DATA_DIR from .env,
// default the install directory. ok is false when the directory is not under the install directory.
func (e *Engine) rpDataDir() (dir, detail string, ok bool) {
	base := ReadEnvValue(e.Cfg.EnvFile, "QUBESIGHT_DATA_DIR")
	if base == "" || base == "." {
		base = e.Cfg.StackDir
	} else if !filepath.IsAbs(base) {
		base = filepath.Join(e.Cfg.StackDir, base)
	}
	dir = filepath.Join(filepath.Clean(base), rpDataSub)
	rel, err := filepath.Rel(filepath.Clean(e.Cfg.StackDir), dir)
	if err != nil || strings.HasPrefix(rel, "..") {
		return dir, dir, false
	}
	return dir, dir, true
}

func rpTopicNames(infos []rpupgrade.TopicInfo) []string {
	var names []string
	have := map[string]bool{}
	for _, t := range infos {
		have[t.Name] = true
	}
	for _, n := range []string{"raw-db-logs", "filebeat-db-logs"} {
		if have[n] {
			names = append(names, n)
		}
	}
	return names
}

type rpData struct {
	supply imgSupply
	plan   rpupgrade.Plan
	broker Replica
	script string
}

func (d *redpandaDriver) probe(ctx context.Context, req InfraRequest) (infraupg.State, any) {
	e := d.e
	st := infraupg.State{ID: infraupg.SvcRedpanda, Present: true}
	if name := e.Cfg.ExternalInfra["redpanda"]; name != "" {
		st.Present = false
		return st, nil
	}
	rep, ok := e.brokerReplica(ctx)
	if !ok {
		st.Blocks = []infraupg.BlockView{blockOf(infraupg.RedpandaBlockText(rpNode, "not_running", ""), rpNode, "not_running", "")}
		return st, nil
	}
	sup, serr := e.imgProbe(ctx, infraupg.RedpandaTargetRef)
	st.Image = sup.Source
	runV, verr := rpupgrade.ImageVersion(rep.Image)
	if verr == nil {
		st.Running, st.Known = runV.String(), true
		st.Running = strings.TrimPrefix(st.Running, "v")
	}
	tv, _ := rpupgrade.ImageVersion(infraupg.RedpandaTargetRef)
	gen := 1
	if verr == nil && !less3(runV, tv) {
		gen = 2
	}
	n := rpupgrade.Node{Name: rpNode, BrokerID: 0, Reachable: true, Running: rep.Running(), Image: rep.Image, HasTargetImage: sup.Source != "missing", Gen: gen}
	f := rpupgrade.Facts{Nodes: []rpupgrade.Node{n}, Target: infraupg.RedpandaTargetRef, TargetGen: 2, ConfirmDowntime: true}
	if rep.Running() {
		if out, err := e.rpk(ctx, rep.ID, "cluster", "health"); err == nil {
			f.ClusterHealthy, _ = rpupgrade.ParseClusterHealthy(out)
		}
		if out, err := e.rpk(ctx, rep.ID, "group", "describe", e.Cfg.ConsumerGroup); err == nil {
			_, perr := rpupgrade.ParseGroupDescribe(out)
			f.GroupKnown = perr == nil
		}
	}
	// An interrupted job of this plan (steps saved by the runner) is continued from its saved step, whatever the broker looks like now: it may be stopped,
	// its directory renamed or its version already new. The plan is made from the facts the interrupted run started with.
	resuming := false
	if saved, ok, _ := (rpStore{e.rpStatePath()}).Load(); ok && !saved.RolledBack && saved.Fingerprint == rpupgrade.Fingerprint(infraupg.RedpandaTargetRef, []string{rpNode}) {
		resuming = true
		f.Nodes[0].Running, f.Nodes[0].Gen, f.Nodes[0].Image = true, 1, rpResumeImage
		f.ClusterHealthy, f.GroupKnown = true, true
	}
	plan := rpupgrade.PlanUpgrade(f)
	versionBehind := verr == nil && less3(runV, tv)
	st.Behind = !plan.Done && (versionBehind || resuming)
	if resuming && !versionBehind && st.Behind {
		// The broker already runs the target and the saved state of the run is still there: the run stopped after the point of no return (the flow check failed
		// after intake was reopened). Not behind: unfinished. A new start runs only what is left (2.0.141 AWS test).
		st.Behind, st.Unfinished = false, true
	}
	if !st.Behind && !st.Unfinished {
		return st, rpData{supply: sup, plan: plan, broker: rep}
	}
	if resuming {
		st.Notes = append(st.Notes, infraupg.Text{
			TR: "Yarım kalmış bir Redpanda işi var; kayıtlı adımından sürdürülür (tamamlanan adımlar yeniden çalıştırılmaz).",
			EN: "A Redpanda job was left unfinished; it continues from its saved step (finished steps are not run again)."})
		if e.rpDoorMarked() {
			st.Notes = append(st.Notes, infraupg.Text{
				TR: "Bu işin kapattığı dış Kafka portu şu an yalnız yerel adreste yayınlı (log girişi kapalı); iş sürdürüldüğünde ya da geri alındığında ayarlı adrese döner.",
				EN: "The outside Kafka port that this job closed is published on the local address only (log intake is closed); it returns to its configured address when the job continues or is rolled back."})
		}
		if door, vec := e.rpIntakeDown(ctx); door || vec {
			note, _ := rpIntakeText(door, vec)
			if e.rpAutoActive() {
				note.TR += " Güncelleme servisi işi kendiliğinden sürdürüyor; ilerlemeyi bu ekranda izleyin."
				note.EN += " The update service is continuing the job by itself; follow its progress on this screen."
			} else {
				note.TR += " " + rpWhatToDo.TR
				note.EN += " " + rpWhatToDo.EN
			}
			st.Alert = &note
		}
	}
	add := func(code, detail string) {
		st.Blocks = append(st.Blocks, blockOf(infraupg.RedpandaBlockText(rpNode, code, detail), rpNode, code, detail))
	}
	if serr != nil {
		add("no_image", serr.Error())
	}
	for _, b := range plan.Blocks {
		if b.Code == rpupgrade.BlockNoImage && serr != nil {
			continue
		}
		add(b.Code, b.Detail)
	}
	if plan.OK && plan.Mode != rpupgrade.ModeReplace {
		add("rolling_unproven", string(plan.Mode))
	}
	if dir, detail, ok := e.rpDataDir(); !ok {
		add("data_dir", detail)
	} else if !resuming && !dirExists(dir) {
		add("data_dir", dir+" (missing)")
	}
	if _, err := e.Docker.Replicas(ctx, "data-init"); err != nil { // the compose project must know data-init: it prepares the new directory
		add("data_dir", "data-init")
	}
	if wr, err := e.infraReplicas(ctx, "worker"); err != nil || len(wr) == 0 {
		add("worker_missing", "")
	}
	script := ""
	if e.saslOn() {
		for _, k := range []string{"KAFKA_ADMIN_PASSWORD", "KAFKA_WORKER_PASSWORD", "KAFKA_INGEST_PASSWORD", "KAFKA_FILEBEAT_PASSWORD"} {
			if !rpPassRe.MatchString(ReadEnvValue(e.Cfg.EnvFile, k)) {
				add("no_secrets", k)
				break
			}
		}
		script = req.ConfigFiles["kafka-auth.sh"]
		if script == "" {
			if b, err := os.ReadFile(e.installPath("pipeline/redpanda/kafka-auth.sh")); err == nil {
				script = string(b)
			}
		}
		if len(req.ConfigFiles) > 0 && !strings.Contains(script, "QS_KAFKA_TOPIC_SHAPE") {
			add("script_old", "")
		}
	}
	return st, rpData{supply: sup, plan: plan, broker: rep, script: script}
}

func less3(a, b rpupgrade.Version) bool {
	if a.Major != b.Major {
		return a.Major < b.Major
	}
	if a.Minor != b.Minor {
		return a.Minor < b.Minor
	}
	return a.Patch < b.Patch
}

func dirExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// ---- the executor ----

type rpExec struct {
	d      *redpandaDriver
	sub    *InfraRun
	data   rpData
	script string
}

func (x *rpExec) e() *Engine { return x.d.e }

func (x *rpExec) broker(ctx context.Context) (Replica, error) {
	r, ok := x.e().brokerReplica(ctx)
	if !ok {
		return Replica{}, errors.New("the Redpanda container was not found")
	}
	return r, nil
}

func (x *rpExec) SampleGroup(ctx context.Context) (rpupgrade.Group, error) {
	r, err := x.broker(ctx)
	if err != nil || !r.Running() {
		return rpupgrade.Group{}, errors.New("the broker is not running")
	}
	out, err := x.e().rpk(ctx, r.ID, "group", "describe", x.e().Cfg.ConsumerGroup)
	if err != nil {
		return rpupgrade.Group{}, err
	}
	return rpupgrade.ParseGroupDescribe(out)
}

// rpQuietFor is how long filebeat-db-logs must stay put before the drain (tests shorten it).
var rpQuietFor = 15 * time.Second

// filebeatEnds is the log end offset of every partition of filebeat-db-logs as the worker's group sees it (empty while nothing was ever written).
func (x *rpExec) filebeatEnds(ctx context.Context) (map[int]int64, error) {
	g, err := x.SampleGroup(ctx)
	if err != nil {
		return nil, err
	}
	m := map[int]int64{}
	for _, r := range g.Rows {
		if r.Topic == "filebeat-db-logs" {
			m[r.Partition] = r.LogEnd
		}
	}
	return m, nil
}

// requireQuiet fails while a sender still writes to filebeat-db-logs. After closeDoor it passes by construction for every sender on another machine; it is the
// proof of that and the last guard for a sender on this server (a loopback publication is still reachable from it). Taking the ACL away instead would make a
// Filebeat drop what it sends next.
func (x *rpExec) requireQuiet(ctx context.Context) error {
	before, err := x.filebeatEnds(ctx)
	if err != nil {
		return fmt.Errorf("the log end of filebeat-db-logs could not be read: %w", err)
	}
	if sleep := x.e().rpSleep; sleep != nil {
		if err := sleep(ctx, rpQuietFor); err != nil {
			return err
		}
	} else {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(rpQuietFor):
		}
	}
	after, err := x.filebeatEnds(ctx)
	if err != nil {
		return fmt.Errorf("the log end of filebeat-db-logs could not be read: %w", err)
	}
	var moved int64
	for p, end := range after {
		if end > before[p] {
			moved += end - before[p]
		}
	}
	if moved > 0 {
		return fmt.Errorf("Filebeat senders are still writing to Kafka (%d events were written to filebeat-db-logs within %s): the Kafka port was closed (published on 127.0.0.1 only), so what writes is a sender on this server itself or a port that could not be closed. Taking the permission away would lose events, so no ACL was touched. Stop that sender (events wait in its own files and are sent afterwards) and start the job again; the port is opened again and Vector started. No event was lost", moved, rpQuietFor.Round(time.Second))
	}
	return nil
}

// aclCmd: `rpk security acl` (24.1 and later) or `rpk acl` (23.x), whichever the container's rpk has.
func (x *rpExec) aclArgs(ctx context.Context, id string, args ...string) (string, error) {
	out, err := x.e().rpk(ctx, id, append([]string{"security", "acl"}, args...)...)
	if err != nil && strings.Contains(strings.ToLower(out+err.Error()), "unknown command") {
		return x.e().rpk(ctx, id, append([]string{"acl"}, args...)...)
	}
	return out, err
}

func (x *rpExec) Run(ctx context.Context, s rpupgrade.Step) (string, error) {
	e := x.e()
	x.mark(s, "running")
	note, err := x.run(ctx, e, s)
	if err != nil {
		x.mark(s, "failed")
		return note, err
	}
	x.mark(s, "done")
	return note, nil
}

var _ rpupgrade.StepObserver = (*rpExec)(nil)

// Observe: the drain proof runs inside the rpupgrade Runner (not through Run); this keeps its row of the step list in step.
func (x *rpExec) Observe(s rpupgrade.Step, state string) { x.mark(s, state) }

func (x *rpExec) mark(s rpupgrade.Step, state string) {
	key := string(s.Kind)
	switch s.Kind {
	case rpupgrade.KindUnretireVolume:
		key = string(rpupgrade.KindRetireVolume)
	case rpupgrade.KindRestoreInput:
		key = string(rpupgrade.KindResumeInput)
	}
	detail := ""
	if s.Back || s.Kind == rpupgrade.KindUnretireVolume || s.Kind == rpupgrade.KindRestoreInput {
		detail = "rolling back to the old broker"
		if s.Kind == rpupgrade.KindSetGen {
			key = string(rpupgrade.KindSetGen)
		}
	}
	x.e().infraStep(x.sub, key, state, detail)
}

func (x *rpExec) run(ctx context.Context, e *Engine, s rpupgrade.Step) (string, error) {
	switch s.Kind {
	case rpupgrade.KindDeliverImage:
		return "", e.imgDeliver(ctx, x.data.supply)

	case rpupgrade.KindCaptureShape:
		r, err := x.broker(ctx)
		if err != nil || !r.Running() {
			return "", errors.New("the broker is not running")
		}
		out, err := e.rpk(ctx, r.ID, "topic", "list")
		if err != nil {
			return "", fmt.Errorf("the topic list could not be read: %w", err)
		}
		infos, err := rpupgrade.ParseTopicList(out)
		if err != nil {
			return "", err
		}
		names := rpTopicNames(infos)
		if len(names) == 0 || names[0] != "raw-db-logs" {
			return "", errors.New("the topic raw-db-logs is not on the broker")
		}
		return rpupgrade.TopicShape(infos, names)

	case rpupgrade.KindQuiesceInput:
		r, err := x.broker(ctx)
		if err != nil || !r.Running() {
			return "", errors.New("the broker is not running")
		}
		// Vector first, and no ACL change: an external Filebeat drops the events an authorisation answer refuses (TOPIC_AUTHORIZATION_FAILED is a permanent
		// error in its Kafka output) and retries what a refused connection loses. So the broker's outside Kafka port is closed (published on loopback only,
		// infra_redpanda_door.go) and stays closed until the new broker is bootstrapped; the quiet gate then proves it (infra_redpanda_cluster_ee.go in package
		// api carries the measurements).
		if err := x.stopVector(ctx); err != nil {
			return "", err
		}
		if err := x.closeDoor(ctx); err != nil {
			return "", err
		}
		return "", x.requireQuiet(ctx)

	case rpupgrade.KindStopWorker:
		reps, err := e.infraReplicas(ctx, "worker")
		if err != nil {
			return "", err
		}
		for _, r := range reps {
			if r.Running() {
				if err := e.Docker.Stop(ctx, r.ID, 60*time.Second); err != nil {
					return "", fmt.Errorf("the worker could not be stopped: %w", err)
				}
			}
		}
		return "", nil

	case rpupgrade.KindStopBroker:
		r, ok := e.brokerReplica(ctx)
		if ok && r.Running() {
			if err := e.Docker.Stop(ctx, r.ID, 90*time.Second); err != nil {
				return "", fmt.Errorf("Redpanda could not be stopped: %w", err)
			}
		}
		return "", nil

	case rpupgrade.KindRetireVolume:
		return x.retire(ctx, e)
	case rpupgrade.KindUnretireVolume:
		return x.unretire(e)

	case rpupgrade.KindSetGen:
		return "", x.setImage(ctx, e, s.Back)

	case rpupgrade.KindStartBroker:
		if !s.Back {
			if _, err := e.Docker.RunOnce(ctx, "data-init", "qs-infra-data-init", nil); err != nil {
				return "", fmt.Errorf("the new data directory could not be prepared (data-init): %w", err)
			}
		}
		return "", x.startBroker(ctx, s.Back)

	case rpupgrade.KindWaitCluster:
		return "", x.waitBrokerHealthy(ctx)

	case rpupgrade.KindBootstrap:
		return "", x.bootstrap(ctx, e, s.Shape)

	case rpupgrade.KindVerifyAuth:
		return "", x.verifyAuth(ctx, e)

	case rpupgrade.KindStartWorker:
		reps, err := e.infraReplicas(ctx, "worker")
		if err != nil {
			return "", err
		}
		for _, r := range reps {
			if !r.Running() {
				if err := e.Docker.Restart(ctx, r.ID, 30*time.Second); err != nil {
					return "", fmt.Errorf("the worker could not be started: %w", err)
				}
			}
		}
		return "", nil

	case rpupgrade.KindResumeInput:
		// the new broker has its users, ACLs and topics: now it may take outside senders again (the point of no return), then Vector
		// From here on the new broker may take events from outside senders and Vector: a failure is not rolled back (rpupgrade.ErrCommitted), the job is run again.
		if err := x.openDoor(ctx); err != nil {
			return "", fmt.Errorf("%w: %v", rpupgrade.ErrCommitted, err)
		}
		if err := x.startVector(ctx); err != nil {
			return "", fmt.Errorf("%w: %v", rpupgrade.ErrCommitted, err)
		}
		return "", nil

	case rpupgrade.KindRestoreInput:
		// the producer's ACL was never changed; the old broker goes back on its configured address (when the way back did not already do it by recreating it)
		// and Vector starts
		if err := x.openDoor(ctx); err != nil {
			return "", err
		}
		return "", x.startVector(ctx)

	case rpupgrade.KindVerifyFlow:
		return "", x.verifyFlow(ctx, e)
	}
	return "", fmt.Errorf("step %s is not automated in this build", s.Kind)
}

func (x *rpExec) stopVector(ctx context.Context) error {
	e := x.e()
	reps, err := e.infraReplicas(ctx, "vector")
	if err != nil || len(reps) == 0 {
		return nil // no Vector of this installation: nothing to stop
	}
	for _, r := range reps {
		if r.Running() {
			if err := e.Docker.Stop(ctx, r.ID, 40*time.Second); err != nil {
				return fmt.Errorf("Vector could not be stopped: %w", err)
			}
		}
	}
	return nil
}

func (x *rpExec) startVector(ctx context.Context) error {
	e := x.e()
	reps, err := e.infraReplicas(ctx, "vector")
	if err != nil || len(reps) == 0 {
		return nil
	}
	for _, r := range reps {
		if !r.Running() {
			if err := e.Docker.Restart(ctx, r.ID, 30*time.Second); err != nil {
				return fmt.Errorf("Vector could not be started: %w", err)
			}
		}
	}
	return nil
}

// retire renames the data directory; unretire gives it back. The retired directory is never deleted by the update service.
func (x *rpExec) retire(ctx context.Context, e *Engine) (string, error) {
	dir, detail, ok := e.rpDataDir()
	if !ok {
		return "", fmt.Errorf("the data directory %s is outside the install directory", detail)
	}
	if olds, _ := filepath.Glob(dir + ".pre-141-*"); len(olds) > 0 && !dirExists(dir) {
		// already renamed by an earlier attempt of this step (which may have stopped before the new directory was prepared)
		if err := prepareNewDataDir(olds[0], dir); err != nil {
			return "", fmt.Errorf("the new data directory could not be prepared: %w", err)
		}
		return olds[0], nil
	}
	if !dirExists(dir) {
		return "", fmt.Errorf("the data directory %s does not exist", dir)
	}
	to := dir + ".pre-141-" + time.Now().UTC().Format("20060102150405")
	if err := os.Rename(dir, to); err != nil {
		return "", fmt.Errorf("the data directory could not be renamed: %w", err)
	}
	if err := prepareNewDataDir(to, dir); err != nil {
		return "", fmt.Errorf("the new data directory could not be prepared: %w", err)
	}
	return to, nil
}

// rpDirXattrs are the attributes the new data directory takes over from the retired one: the SELinux label. On a host with SELinux enforcing (Podman on Rocky/RHEL)
// a directory the container engine creates for the bind mount is root-owned with the label of its parent (usr_t); the data-init container is confined and cannot
// chown it, and the broker (uid 101) then cannot write ("mkdir failed: Permission denied", a restart loop: found on AWS, 2.0.141 single-door test). install.sh labels
// the directory once at install time; the replacement has to carry that label and owner over itself.
var rpDirXattrs = []string{"security.selinux"}

// prepareNewDataDir creates the replacement for the retired data directory with the owner, mode and SELinux label of the retired one.
func prepareNewDataDir(old, dir string) error {
	mode := os.FileMode(0o755)
	if fi, err := os.Stat(old); err == nil {
		mode = fi.Mode().Perm()
	}
	if err := os.Mkdir(dir, mode); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	if err := os.Chmod(dir, mode); err != nil {
		return err
	}
	if err := chownLike(old, dir); err != nil {
		return err
	}
	for _, name := range rpDirXattrs {
		if err := copyXattr(old, dir, name); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	return nil
}

func (x *rpExec) unretire(e *Engine) (string, error) {
	dir, _, ok := e.rpDataDir()
	if !ok {
		return "", errors.New("the data directory is outside the install directory")
	}
	olds, _ := filepath.Glob(dir + ".pre-141-*")
	if len(olds) == 0 {
		return "", nil // nothing was retired (or it is back already)
	}
	if dirExists(dir) { // the directory the new broker created: kept aside, not deleted
		if err := os.Rename(dir, dir+".failed-141-"+time.Now().UTC().Format("20060102150405")); err != nil {
			return "", fmt.Errorf("the new data directory could not be set aside: %w", err)
		}
	}
	if err := os.Rename(olds[len(olds)-1], dir); err != nil {
		return "", fmt.Errorf("the old data directory could not be renamed back: %w", err)
	}
	return dir, nil
}

// setImage writes the target image of the redpanda service into the compose file (back: the backup of the file as it was before this job).
func (x *rpExec) setImage(ctx context.Context, e *Engine, back bool) error {
	path := e.installPath(infraComposeFile)
	if back {
		if err := infraupg.RestoreFiles([]string{path}); err != nil {
			return err
		}
		return e.Docker.ConfigCheck(ctx, nil)
	}
	cur, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if img, err := infraupg.ComposeServiceImage(string(cur), "redpanda"); err == nil && img == infraupg.RedpandaTargetRef {
		return nil // written by an earlier attempt of this step; the backup keeps the file as it was before the job
	}
	if err := infraupg.BackupFiles([]string{path}); err != nil {
		return err
	}
	next, _, err := infraupg.SetComposeServiceImage(string(cur), "redpanda", infraupg.RedpandaTargetRef)
	if err != nil {
		return err
	}
	// the broker's memory limit moves with the image: 26.2 does not start under the 1G limit of an install made by 2.0.140 or earlier (restart loop)
	next, _ = infraupg.RaiseRedpandaMemoryLimit(next)
	if err := atomicWritePreserving(path, []byte(next), 0o644); err != nil {
		return err
	}
	if err := e.Docker.ConfigCheck(ctx, nil); err != nil {
		_ = infraupg.RestoreFiles([]string{path})
		return fmt.Errorf("the edited compose file does not validate: %w", err)
	}
	return nil
}

// clamp: a single server has one broker, so no topic can have more than one replica.
func clampShape(shape string) string {
	infos, err := rpupgrade.ParseShapeNote(shape)
	if err != nil {
		return shape
	}
	var parts []string
	for _, t := range infos {
		parts = append(parts, fmt.Sprintf("%s=%d:1", t.Name, t.Partitions))
	}
	return strings.Join(parts, " ")
}

func (x *rpExec) bootstrap(ctx context.Context, e *Engine, shape string) error {
	r, err := x.broker(ctx)
	if err != nil {
		return err
	}
	shape = clampShape(shape)
	if !e.saslOn() {
		infos, err := rpupgrade.ParseShapeNote(shape)
		if err != nil {
			return err
		}
		for _, t := range infos {
			out, err := e.rpkAnon(ctx, r.ID, "topic", "create", t.Name, "-p", fmt.Sprint(t.Partitions), "-r", "1")
			if err != nil && !strings.Contains(strings.ToUpper(out+err.Error()), "TOPIC_ALREADY_EXISTS") {
				return fmt.Errorf("the topic %s could not be created: %w (%s)", t.Name, err, truncate(redact(out), 200))
			}
		}
		return nil
	}
	if x.script == "" {
		return errors.New("the Kafka authentication script is not available")
	}
	pw := map[string]string{}
	for _, k := range []string{"KAFKA_ADMIN_PASSWORD", "KAFKA_WORKER_PASSWORD", "KAFKA_INGEST_PASSWORD", "KAFKA_FILEBEAT_PASSWORD"} {
		pw[k] = ReadEnvValue(e.Cfg.EnvFile, k)
		if !rpPassRe.MatchString(pw[k]) {
			return fmt.Errorf("%s is missing or unsafe in .env", k)
		}
	}
	// the passwords travel on standard input only: never on a command line or in the container's environment list
	var in strings.Builder
	fmt.Fprintf(&in, "export RPK_USER=%s RPK_SASL_MECHANISM=SCRAM-SHA-256\nexport RPK_PASS=%s\n", rpAdminUser, pw["KAFKA_ADMIN_PASSWORD"])
	fmt.Fprintf(&in, "export QS_KAFKA_WORKER_PASSWORD=%s\nexport QS_KAFKA_INGEST_PASSWORD=%s\nexport QS_KAFKA_FILEBEAT_PASSWORD=%s\n", pw["KAFKA_WORKER_PASSWORD"], pw["KAFKA_INGEST_PASSWORD"], pw["KAFKA_FILEBEAT_PASSWORD"])
	fmt.Fprintf(&in, "export QS_KAFKA_TOPIC_SHAPE=%q\n", shape)
	in.WriteString(x.script)
	out, err := e.Docker.ExecInput(ctx, r.ID, in.String(), "bash", "-s")
	if err != nil {
		red := out + " " + err.Error()
		for _, v := range pw {
			red = strings.ReplaceAll(red, v, "***")
		}
		return fmt.Errorf("kafka-auth.sh failed: %s", truncate(redact(red), 400))
	}
	return nil
}

func (x *rpExec) verifyAuth(ctx context.Context, e *Engine) error {
	r, err := x.broker(ctx)
	if err != nil {
		return err
	}
	if !e.saslOn() {
		out, err := e.rpkAnon(ctx, r.ID, "topic", "list")
		if err != nil || !strings.Contains(out, "raw-db-logs") {
			return errors.New("the topic raw-db-logs is not on the new broker")
		}
		return nil
	}
	out, err := e.Docker.Exec(ctx, r.ID, "rpk", "security", "user", "list")
	if err != nil {
		if out, err = e.Docker.Exec(ctx, r.ID, "rpk", "acl", "user", "list"); err != nil {
			return fmt.Errorf("the user list could not be read: %w", err)
		}
	}
	have := map[string]bool{}
	for _, u := range rpupgrade.ParseUserList(out) {
		have[u] = true
	}
	for _, u := range []string{"qs-admin", "qs-worker", "qs-ingest", "qs-filebeat"} {
		if !have[u] {
			return fmt.Errorf("the user %s was not created", u)
		}
	}
	acls, err := x.aclArgs(ctx, r.ID, "list")
	if err != nil || !strings.Contains(acls, "qs-filebeat") || !strings.Contains(acls, "raw-db-logs") {
		return errors.New("the ACLs of the service users were not created")
	}
	// the unauthenticated way in is refused (SASL is on)
	if _, err := e.Docker.Exec(ctx, r.ID, append(append([]string(nil), rpkNoCreds...), "cluster", "info", "-X", "brokers=localhost:9092")...); err == nil {
		return errors.New("the broker answers without credentials: SASL is not enforced")
	}
	return nil
}

// rpFlowPolicy and rpBufferPolicy: the caught-up rule of the last check (the same rule as the cluster executor: internal/caughtup). Tests shorten the span.
var (
	rpFlowPolicy   = rpupgrade.FlowPolicy
	rpBufferPolicy = vectorup.BufferPolicy
)

// verifyFlow: the worker group is stable and caught up, and the Vector buffer (when this installation has a Vector) has flushed into the new broker. "Caught up"
// is not "exactly zero" (a live system never shows it) and not a fixed number: it is the rate-relative rule of internal/caughtup.
func (x *rpExec) verifyFlow(ctx context.Context, e *Engine) error {
	group, buf := caughtup.NewWindow(8), caughtup.NewWindow(8)
	return infraWait(ctx, infraAnswerWait, func() (bool, string) {
		g, err := x.SampleGroup(ctx)
		if err != nil {
			return false, err.Error()
		}
		if g.Members < 1 || !strings.EqualFold(g.State, "Stable") {
			return false, fmt.Sprintf("the worker group is %s with %d members", g.State, g.Members)
		}
		now := time.Now()
		group.Add(rpupgrade.FlowReading(now, g))
		if v := group.Judge(rpFlowPolicy); !v.Caught {
			return false, "the worker: " + v.Why()
		}
		if reps, err := e.infraReplicas(ctx, "vector"); err == nil && len(reps) > 0 && reps[0].Running() {
			if m, _, err := e.vectorMetrics(ctx, reps[0].ID); err == nil {
				if d := vectorup.BufferDepth(m, vectorup.SinkComponent); d.Found {
					buf.Add(d.Reading(now))
					if v := buf.Judge(rpBufferPolicy); !v.Caught {
						return false, "the Vector buffer: " + v.Why()
					}
				}
			}
		}
		return true, ""
	})
}

// run is runJob with the sentence "the Kafka port is closed" added to every end text of a job that left intake down (2.0.141 AWS single-door test, O2).
func (d *redpandaDriver) run(ctx context.Context, sub *InfraRun, data any, req InfraRequest) (infraOutcome, error) {
	oc, err := d.runJob(ctx, sub, data, req)
	return oc, d.e.withIntakeNote(ctx, err)
}

func (d *redpandaDriver) runJob(ctx context.Context, sub *InfraRun, data any, req InfraRequest) (infraOutcome, error) {
	e := d.e
	rd, _ := data.(rpData)
	if !rd.plan.OK || len(rd.plan.Steps) == 0 {
		return infraOutcome{}, &svcFail{Err: errors.New("blocked"), TR: "Redpanda planı başlatılamıyor", EN: "The Redpanda plan cannot start"}
	}
	start := time.Now()
	x := &rpExec{d: d, sub: sub, data: rd, script: rd.script}
	e.infraStep(sub, "image", "running", "")
	if err := e.imgDeliver(ctx, rd.supply); err != nil {
		e.infraStep(sub, "image", "failed", "")
		return infraOutcome{}, &svcFail{Err: err, TR: fmt.Sprintf("Redpanda imajı hazırlanamadı; hiçbir şey değiştirilmedi. (%v)", err), EN: fmt.Sprintf("The Redpanda image could not be prepared; nothing was changed. (%v)", err)}
	}
	e.infraStep(sub, "image", "done", rd.supply.Source)
	if !req.auto { // an operator started (or restarted) this job: what a continuation after a crash needs is saved now; it is a new decision, so the automatic starts count from zero
		var confirm []string
		for _, c := range req.Confirm {
			if strings.HasPrefix(c, string(infraupg.SvcRedpanda)+":") {
				confirm = append(confirm, c)
			}
		}
		e.rpContinueSave(rpContinueRecord{RunID: sub.ID, Operator: req.Operator, StartedAt: time.Now().UTC().Format(time.RFC3339), Confirm: confirm, Script: rd.script})
	}
	plan := rd.plan
	// the image is on the server: the plan's deliver steps are done
	var steps []rpupgrade.Step
	for _, s := range plan.Steps {
		if s.Kind != rpupgrade.KindDeliverImage {
			steps = append(steps, s)
		}
	}
	plan.Steps = steps
	runner := &rpupgrade.Runner{Exec: x, Store: rpStore{e.rpStatePath()}, Poll: 11 * time.Second, DrainTimeout: e.rpDrainTimeout, Now: e.rpNow, Sleep: e.rpSleep,
		Audit: func(ev rpupgrade.Event) { log.Printf("[updater] redpanda %s %s %s", ev.Step, ev.Phase, ev.Detail) }}
	var err error
	if req.auto {
		err = runner.RunContinuing(ctx, infraupg.RedpandaTargetRef, plan, e.rpCommitRetryPolicy())
	} else {
		err = runner.Run(ctx, infraupg.RedpandaTargetRef, plan)
	}
	oc := infraOutcome{Outage: time.Since(start)}
	if err == nil {
		e.rpJobEnded() // finished: the next version starts with a clean slate
		return oc, nil
	}
	if ctx.Err() != nil {
		// the update service is being stopped: nothing is rolled back (a rollback with a cancelled context would only strand itself half done); the saved state stays and
		// the service continues the job when it starts again
		return oc, &svcFail{Err: err,
			TR: fmt.Sprintf("Güncelleme servisi durduruldu, iş yarım kaldı; servis yeniden başlayınca kayıtlı adımından kendiliğinden sürdürür. (%v)", err),
			EN: fmt.Sprintf("The update service was stopped while the job was running; it continues the job by itself from the saved step when it starts again. (%v)", err)}
	}
	if errors.Is(err, rpupgrade.ErrStateMismatch) {
		return oc, &svcFail{Err: err, TR: "Daha önce yarım kalmış başka bir Redpanda işi kayıtlı; durumu (güncelleme servisi veri dizinindeki redpanda-upgrade.json) inceleyin", EN: "A Redpanda job of another plan was left unfinished; check its state (redpanda-upgrade.json in the update service data directory)"}
	}
	if req.auto && errors.Is(err, rpupgrade.ErrCommitted) {
		// past the commit point the repeats did not work: no way back is allowed, the job is left to an operator with a text that says what is closed
		e.rpAutoGaveUp()
		tr, en := e.rpGaveUpText(ctx, e.rpCommitRetryPolicy().Max+1, err)
		return oc, &svcFail{Err: err, TR: tr, EN: en}
	}
	// failed: roll back while the old directory is kept and intake was not resumed on the new broker
	if rerr := runner.Rollback(ctx, infraupg.RedpandaTargetRef, plan); rerr == nil {
		e.rpJobEnded()
		return oc, &svcFail{RolledBack: true, Err: err,
			TR: fmt.Sprintf("Redpanda güncellemesi başarısız oldu; eski veri dizini ve eski tanım geri kondu, log girişi yeniden açıldı. Hiçbir olay kaybolmadı. (%v)", err),
			EN: fmt.Sprintf("The Redpanda update failed; the old data directory and the old definition were put back and intake is open again. No event was lost. (%v)", err)}
	} else {
		return oc, &svcFail{Err: errors.Join(err, rerr),
			TR: fmt.Sprintf("Redpanda güncellemesi durdu ve geri alınamadı (%v). Eski veri dizini kurulum dizininde 'redpanda_data.pre-141-…' adıyla duruyor, silinmedi. Sorunu giderip işi yeniden başlatın (kayıtlı adımdan sürer) ya da rehberdeki elle geri dönüşü izleyin.", rerr),
			EN: fmt.Sprintf("The Redpanda update stopped and could not be rolled back (%v). The old data directory is kept in the install directory as 'redpanda_data.pre-141-…', not deleted. Fix the cause and start the job again (it continues from the saved step) or follow the manual way back in the guide.", rerr)}
	}
}

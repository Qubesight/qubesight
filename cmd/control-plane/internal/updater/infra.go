// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/imageid"
	"github.com/qubesight/control-plane/internal/infraupg"
	"github.com/qubesight/control-plane/internal/restoremode"
)

// "Update infrastructure" for a single server (2.0.141, docs/plans/INFRA_UPGRADE_MECHANISM.md): moves the ClickHouse server of this installation (docker or
// podman, Community or Enterprise, with or without the cluster feature but not part of a cluster) to the line the release ships. It lives in the update
// service because that is the only component with the Docker socket and the install directory; it shares the decisions (infraupg: plan, gate, canary,
// version-window rule) with the cluster action. One run at a time, exclusive with patch runs (Store.LockRun).
//
// What it does, in order: check (read-only facts, the plan) -> image (present with the locked ID, or pulled by the locked digest, or loaded from an
// archive in <install dir>/infra-images/, verified against the lock) -> hold (events wait at the source: system_settings 'infra_maintenance') -> stop
// ClickHouse gracefully -> write the new compose line and settings (the old ones stay as *.qs-prev) -> recreate ClickHouse -> gate (answers, tables not
// read-only, canary round trip with the product's insert settings) -> release the hold. A failure before the new version started puts the old definition
// back and starts the old version; after it started there is no rollback and the run says what to do.

// Files of the installation the action touches (relative to the install directory).
const (
	infraComposeFile = "docker-compose.yml"
	infraConfigDir   = "pipeline/clickhouse"
	infraImagesDir   = "infra-images"
)

// infra waits (tests shorten them).
var (
	infraAnswerWait = 15 * time.Minute
	infraPoll       = 3 * time.Second
	infraSettle     = 8 * time.Second
	infraStopGrace  = 180 * time.Second
)

// InfraFacts are the facts only the control plane knows (PostgreSQL advisory locks of running jobs, the disaster restore state).
type InfraFacts struct {
	RunningJobs    []string `json:"running_jobs,omitempty"`
	RestoreRunning bool     `json:"restore_running,omitempty"`
	// MinioStore: where the cold store of this server is: "local" (the compose minio service), "other" (an external or separate store: the local MinIO step refuses), "" (unknown).
	MinioStore string `json:"minio_store,omitempty"`
}

// InfraRequest is the body of preview and start. Services: the services to move (empty = every service that is behind and can run); Confirm: the
// confirmations given, "<service>:<code>" (infraupg.ConfirmKey).
type InfraRequest struct {
	Services    []string          `json:"services,omitempty"`
	Confirm     []string          `json:"confirm"`
	Facts       InfraFacts        `json:"facts"`
	ConfigFiles map[string]string `json:"config_files,omitempty"` // files of this release from the control plane's embedded stack: users.xml, memory.xml (ClickHouse), docker-compose.yml (assistant block)
	PlanHash    string            `json:"plan_hash,omitempty"`
	Operator    string            `json:"operator,omitempty"`
	// OfferedImages: the own-built images (references) the update channel offers as signed archives right now; the control plane found them in the signed channel manifest. A step whose
	// image is neither present nor staged reports "channel" for such an image instead of "build"/"missing", and the control plane downloads the archive into infra-images/ before the
	// step starts (own_image_stage.go). Empty: the channel is not used.
	OfferedImages []string `json:"offered_images,omitempty"`
	// auto: the update service continues an interrupted job by itself (infra_redpanda_continue.go). Unexported: no request can set it.
	auto bool
}

// offers says whether the channel offers the signed archive of ref.
func (r InfraRequest) offers(ref string) bool {
	for _, o := range r.OfferedImages {
		if sameImageRef(o, ref) {
			return true
		}
	}
	return false
}

// confirmed returns the confirmations that belong to one service, without the prefix (what the pure ClickHouse plan reads).
func (r InfraRequest) confirmed(id infraupg.ServiceID) map[string]bool {
	m := map[string]bool{}
	for _, c := range r.Confirm {
		if rest, ok := strings.CutPrefix(c, string(id)+":"); ok {
			m[rest] = true
		}
	}
	return m
}

// InfraText is a message in both languages.
type InfraText struct {
	TR string `json:"tr"`
	EN string `json:"en"`
}

// InfraBlock is one reason the update cannot start.
type InfraBlock struct {
	Code     string `json:"code"`
	Detail   string `json:"detail,omitempty"`
	Reason   string `json:"reason"`
	ReasonEN string `json:"reason_en"`
}

// InfraNote is a fact of the plan that is not a refusal.
type InfraNote struct {
	Code string `json:"code"`
	TR   string `json:"tr"`
	EN   string `json:"en"`
}

// InfraView is the preview.
type InfraView struct {
	Mode      string       `json:"mode"` // "single"
	Available bool         `json:"available"`
	OK        bool         `json:"ok"`
	Service   string       `json:"service"`
	From      string       `json:"from,omitempty"`
	To        string       `json:"to"`
	GapMonths int          `json:"gap_months"`
	Strategy  string       `json:"strategy"` // all_stop | rolling (a single node always stops)
	Image     string       `json:"image"`    // present | tar | pull | channel | build | missing
	Confirm   []string     `json:"confirm"`
	Notes     []InfraNote  `json:"notes"`
	Blocks    []InfraBlock `json:"blocks,omitempty"`
	Backup    InfraText    `json:"backup"`
	Downtime  InfraText    `json:"downtime"`
	Hash      string       `json:"plan_hash,omitempty"`
	Run       *InfraRun    `json:"run,omitempty"`
}

// InfraStep is one entry of the run's checklist.
type InfraStep struct {
	Key      string `json:"key"`
	TR       string `json:"tr"`
	EN       string `json:"en"`
	State    string `json:"state"` // pending | running | done | failed | skipped
	Detail   string `json:"detail,omitempty"`
	DetailEN string `json:"detail_en,omitempty"`
	At       string `json:"at,omitempty"`
}

// InfraRun is the persisted record of the last (or the running) action.
type InfraRun struct {
	ID         string      `json:"id"`
	Service    string      `json:"service"`
	Operator   string      `json:"operator"`
	State      string      `json:"state"` // running | succeeded | failed | rolled_back | interrupted
	Error      string      `json:"error,omitempty"`
	ErrorEN    string      `json:"error_en,omitempty"`
	StartedAt  string      `json:"started_at"`
	FinishedAt string      `json:"finished_at,omitempty"`
	From       string      `json:"from,omitempty"`
	To         string      `json:"to"`
	OutageSec  int         `json:"outage_seconds,omitempty"`
	Steps      []InfraStep `json:"steps"`
	// Services: the suite run: one entry per service in run order, each with its own checklist. A service run is a *InfraRun of its own (parent set) whose
	// checklist is copied into its entry after every change.
	Services []InfraSvcRun `json:"services,omitempty"`
	parent   *InfraRun
	idx      int
}

// InfraSvcRun is one service of a suite run.
type InfraSvcRun struct {
	ID         string      `json:"id"`
	State      string      `json:"state"` // pending | running | succeeded | failed | rolled_back | skipped
	Error      string      `json:"error,omitempty"`
	ErrorEN    string      `json:"error_en,omitempty"`
	StartedAt  string      `json:"started_at,omitempty"`
	FinishedAt string      `json:"finished_at,omitempty"`
	OutageSec  int         `json:"outage_seconds,omitempty"`
	Steps      []InfraStep `json:"steps"`
}

// Terminal reports whether the run has finished.
func (r *InfraRun) Terminal() bool { return r.State != "running" }

var infraSteps = []InfraStep{
	{Key: "check", TR: "Sunucuyu denetle ve planı doğrula", EN: "Check the server and verify the plan", State: "pending"},
	{Key: "image", TR: "Yeni ClickHouse imajını hazırla ve doğrula", EN: "Prepare and verify the new ClickHouse image", State: "pending"},
	{Key: "hold", TR: "Log alımını beklet (olaylar kaynakta kalır)", EN: "Hold ingest (events stay at the source)", State: "pending"},
	{Key: "stop", TR: "ClickHouse'u düzgünce durdur", EN: "Stop ClickHouse gracefully", State: "pending"},
	{Key: "apply", TR: "Yeni tanımı yaz ve ClickHouse'u yeniden oluştur", EN: "Write the new definition and recreate ClickHouse", State: "pending"},
	{Key: "gate", TR: "Sağlık kapısı: yanıt, salt okunur tablo yok, yazma-okuma denemesi", EN: "Health gate: answers, no read-only table, write/read round trip", State: "pending"},
	{Key: "finish", TR: "Beklemeyi kaldır, sonucu kaydet", EN: "Release the hold and record the result", State: "pending"},
}

// ---- state of the engine ----

type infraState struct {
	mu  sync.Mutex
	cur *InfraRun
}

func (e *Engine) infraFile() string { return filepath.Join(e.Store.Dir, "infra-run.json") }

func (e *Engine) loadInfraRun() *InfraRun {
	e.infra.mu.Lock()
	defer e.infra.mu.Unlock()
	if e.infra.cur != nil {
		cp := *e.infra.cur
		cp.Steps = append([]InfraStep(nil), e.infra.cur.Steps...)
		return &cp
	}
	b, err := os.ReadFile(e.infraFile())
	if err != nil {
		return nil
	}
	var r InfraRun
	if json.Unmarshal(b, &r) != nil {
		return nil
	}
	return &r
}

// recoverInfra runs at start: a run that shows "running" belongs to an updater that was restarted; it is closed as interrupted with the instructions.
// The service that was running keeps its old definition in the *.qs-prev files; the run can be started again (a service that is already on the target is
// not behind any more and is not run again; Redpanda resumes from its own saved state).
func (e *Engine) recoverInfra() {
	if e.Store == nil {
		return
	}
	b, err := os.ReadFile(e.infraFile())
	if err != nil {
		return
	}
	var r InfraRun
	if json.Unmarshal(b, &r) != nil || r.State != "running" {
		return
	}
	r.State = "interrupted"
	r.FinishedAt = time.Now().UTC().Format(time.RFC3339)
	r.Error = "Güncelleme servisi iş sürerken yeniden başladı. Çalışmakta olan servisin durumunu denetleyin (docker compose ps). Eski tanım docker-compose.yml.qs-prev ve pipeline/clickhouse/*.qs-prev dosyalarındadır; servis çalışmıyorsa 'docker compose up -d <servis>' ile başlatın, ardından “Altyapıyı güncelle” ekranından işi yeniden başlatın (tamamlanan servisler yeniden çalıştırılmaz; Redpanda kayıtlı adımından sürer). Yerel MinIO değişimi yarım kaldıysa güncelleme servisi başlarken depoyu kayıt dosyasına göre yeniden açar; o kayıt kapanana dek başka bir altyapı işi başlatılamaz."
	r.ErrorEN = "The update service restarted while the job was running. Check the service that was running (docker compose ps). The old definition is in docker-compose.yml.qs-prev and pipeline/clickhouse/*.qs-prev; if the service is not running start it with 'docker compose up -d <service>', then start the job again from \"Update infrastructure\" (finished services are not run again; Redpanda resumes from its saved step). If a local MinIO swap was cut short, the update service starts the store again from its journal when it starts; no other infrastructure job can start until that journal is closed."
	if e.rpDoorMarked() { // observation O2: the interrupted run must say that senders meet a closed port
		note, _ := rpIntakeText(true, false)
		next := rpWhatToDo
		if e.rpAutoActive() {
			next = infraupg.Text{
				TR: "Güncelleme servisi yarım kalan Redpanda işini kendiliğinden sürdürüyor; ilerlemeyi bu ekranda izleyin.",
				EN: "The update service is continuing the interrupted Redpanda job by itself; follow its progress on this screen."}
		}
		r.Error = note.TR + " " + next.TR + " " + r.Error
		r.ErrorEN = note.EN + " " + next.EN + " " + r.ErrorEN
	}
	for i := range r.Steps {
		if r.Steps[i].State == "running" {
			r.Steps[i].State = "failed"
		}
	}
	for i := range r.Services {
		sv := &r.Services[i]
		switch sv.State {
		case "running":
			sv.State = "failed"
			sv.FinishedAt = r.FinishedAt
			if sv.ID == string(infraupg.SvcClickHouse) {
				// cut off while ClickHouse was moving: if the new version is the one that runs now, only its gate and the cleanup are left (the record is ignored while
				// the service is still behind)
				_ = e.setUnfinished(infraupg.SvcClickHouse, &infraMark{RunID: r.ID, At: r.FinishedAt, Step: "interrupted"})
			}
			for j := range sv.Steps {
				if sv.Steps[j].State == "running" {
					sv.Steps[j].State = "failed"
				}
			}
		case "pending":
			sv.State = "skipped"
		}
	}
	_ = writeJSON(e.infraFile(), &r, 0o600)
}

func (e *Engine) saveInfraRun(r *InfraRun) {
	e.infra.mu.Lock()
	e.infra.cur = r
	cp := cloneInfraRun(r)
	e.infra.mu.Unlock()
	_ = writeJSON(e.infraFile(), &cp, 0o600)
}

// cloneInfraRun copies a run including the step lists of every service: the copy is written to disk outside the lock while the run goes on changing the live steps.
// The caller holds e.infra.mu.
func cloneInfraRun(r *InfraRun) InfraRun {
	cp := *r
	cp.Steps = append([]InfraStep(nil), r.Steps...)
	cp.Services = append([]InfraSvcRun(nil), r.Services...)
	for i := range cp.Services {
		cp.Services[i].Steps = append([]InfraStep(nil), cp.Services[i].Steps...)
	}
	return cp
}

func (e *Engine) infraRunning() bool {
	e.infra.mu.Lock()
	defer e.infra.mu.Unlock()
	return e.infra.cur != nil && e.infra.cur.State == "running"
}

// ---- gathering the facts ----

type infraCtx struct {
	container Replica
	ref       string // the derived server image (infraupg.ClickHouseTargetRef): its identity is the signed record of the release, not a row of deploy/images.lock
	supply    ownSupply
	arch      string
	image     string // present | tar | missing (the derived image has no registry to pull from)
	opts      infraupg.CHOptions
	plan      infraupg.CHPlan
	facts     infraupg.CHNode
	extra     []InfraBlock
}

func (e *Engine) installPath(rel string) string {
	return filepath.Join(e.Cfg.StackDir, filepath.FromSlash(rel))
}

// chq runs one statement in the ClickHouse container. The statement is an argument (never part of a shell string).
func (e *Engine) chq(ctx context.Context, id, stmt string) (string, error) {
	return e.Docker.Exec(ctx, id, "sh", "-c", `clickhouse-client --password "$CLICKHOUSE_PASSWORD" -q "$1"`, "sh", stmt)
}

// registryProbeRef is what the "can this server reach a registry" question asks about when the caller has no image of its own to name (the MinIO build's base).
const registryProbeRef = "docker.io/library/alpine:3.25.0"

// registryAnswer is what the engine can say about "is the image at <ref> reachable at its registry".
type registryAnswer int

const (
	registryNo      registryAnswer = iota // the engine answered and could not resolve it (unreachable registry, unknown reference), or there is no engine to ask
	registryYes                           // the engine resolved the reference at the registry
	registryUnknown                       // the engine cannot be asked (Podman has no /distribution endpoint): a pull is the only test
)

// registryReachable asks the container ENGINE whether it can reach the registry that holds ref (Docker: GET /distribution/<ref>/json, the daemon resolves the
// reference at the registry and answers with its descriptor; nothing is pulled). It must be the engine: the updater runs on the internal network of the stack and has no
// route to the internet itself, so a request made from here ("registry-1.docker.io: bad address") said "unreachable" on every online server and every image source of the
// Update-infrastructure screen came out "missing" (2.0.141 test on AWS). A pull is also done by the engine, so this is the route that matters.
//
// Podman's compatibility API does not implement /distribution (2.0.141 AWS test, defect D5: every pull source came out "missing" on Podman although the host was online). The
// engine then cannot be asked: the answer is registryUnknown and the source is taken as a pull that is attempted when the step runs (imgDeliver; a failed pull stops the step
// before any container is touched and says so). Only "the engine answered no" or "no engine" is a no.
func registryReachable(ctx context.Context, ref string) bool {
	return registryProbe(ctx, ref) != registryNo
}

var registryProbe = daemonRegistryProbe

func daemonRegistryProbe(ctx context.Context, ref string) registryAnswer {
	if ref == "" || !refPathRe.MatchString(ref) {
		return registryNo
	}
	sock := "/var/run/docker.sock"
	if h := os.Getenv("DOCKER_HOST"); strings.HasPrefix(h, "unix://") {
		sock = strings.TrimPrefix(h, "unix://")
	}
	if _, err := os.Stat(sock); err != nil {
		return registryNo
	}
	c, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cl := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}}
	defer cl.CloseIdleConnections()
	get := func(path string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(c, http.MethodGet, "http://docker"+path, nil)
		if err != nil {
			return nil, err
		}
		return cl.Do(req)
	}
	resp, err := get("/distribution/" + ref + "/json")
	if err != nil {
		return registryNo
	}
	resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		return registryYes
	}
	// not 200: a refusal of the registry, or an engine without the endpoint. Only the second is "cannot be asked".
	if engineIsPodman(resp.Header.Get("Server"), get) {
		return registryUnknown
	}
	return registryNo
}

// engineIsPodman: the engine behind the socket is Podman (its compatibility API answers "Server: Libpod/<version>" and reports a "Podman Engine" component in /version).
func engineIsPodman(server string, get func(path string) (*http.Response, error)) bool {
	if strings.Contains(strings.ToLower(server), "libpod") || strings.Contains(strings.ToLower(server), "podman") {
		return true
	}
	resp, err := get("/version")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if strings.Contains(strings.ToLower(resp.Header.Get("Server")), "libpod") {
		return true
	}
	var v struct {
		Platform   struct{ Name string }
		Components []struct{ Name string }
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&v) != nil {
		return false
	}
	if strings.Contains(strings.ToLower(v.Platform.Name), "podman") {
		return true
	}
	for _, c := range v.Components {
		if strings.Contains(strings.ToLower(c.Name), "podman") {
			return true
		}
	}
	return false
}

// infraArchiveFiles lists the archives of <install dir>/infra-images/: the .tar files make-infra-images.sh writes and the .tar.gz files of the offline package's images/ folder
// (docker load reads both). At most infraArchiveMax files are looked at.
const infraArchiveMax = 32

func (e *Engine) infraArchiveFiles() []string {
	var files []string
	for _, pat := range []string{"*.tar", "*.tar.gz"} {
		m, _ := filepath.Glob(filepath.Join(e.installPath(infraImagesDir), pat))
		files = append(files, m...)
	}
	sort.Strings(files)
	if len(files) > infraArchiveMax {
		files = files[:infraArchiveMax]
	}
	return files
}

// refPathRe: what may follow /distribution/ (a name with a tag or a digest; nothing that could leave the path)
var refPathRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._/:@-]{0,254}$`)

// infraArchive finds the image archive in <install dir>/infra-images/ whose image ID equals the locked ID (an archive that does not match is ignored) and returns
// it with its layer list (rootfs.diff_ids, "" when the archive does not state it).
func (e *Engine) infraArchive(lockedID string) (file, layers string) {
	files := e.infraArchiveFiles()
	for _, f := range files {
		if id, err := infraupg.ReadTarImageID(f); err == nil && infraupg.SameImageID(id, lockedID) {
			return f, archiveLayers(f)
		}
	}
	return "", ""
}

// archiveLayers reads the layer list of the single image of an archive ("" when it cannot be read: then no layer comparison is possible).
func archiveLayers(file string) string {
	facts, err := imageid.ReadFile(file)
	if err != nil {
		return ""
	}
	img, err := facts.Sole()
	if err != nil {
		return ""
	}
	return imageid.JoinLayers(img.Layers)
}

// lockedImageHeld: the image the runtime holds under name is the locked image (lk: configuration digest, index/manifest digest and layer list of deploy/images.lock).
// The ID is the configuration digest (classic Docker store, Podman), or the locked digests and layer list are what the runtime reports (Docker on the containerd image
// store reports the index or manifest digest as the ID). An image that arrived through an archive that was verified against the lock by its ID is also held when its layer
// list equals the archive's (the copy through save/load does not keep the digests). An unreadable image is never accepted.
func (e *Engine) lockedImageHeld(ctx context.Context, name string, lk imageid.Locked, archiveLayers string) bool {
	id, _, err := e.Docker.InspectImage(ctx, name)
	if err != nil || imageid.NormID(id) == "" {
		return false
	}
	if imageid.NormID(id) == imageid.NormID(lk.ConfigID) {
		return true
	}
	held, herr := e.Docker.InspectHeld(ctx, name)
	if herr == nil && lk.Is(held) {
		return true
	}
	layers := imageid.JoinLayers(held.Layers)
	if herr != nil || layers == "" {
		return false
	}
	if want := imageid.JoinLayers(lk.Layers); want != "" {
		return archiveLayers != "" && layers == want && layers == archiveLayers
	}
	return archiveLayers != "" && imageid.SameImage(lk.ConfigID, archiveLayers, id, layers)
}

func (e *Engine) infraGather(ctx context.Context, req InfraRequest) (InfraView, *infraCtx, error) {
	view := InfraView{Mode: "single", Service: "clickhouse", To: infraupg.ClickHouseTargetVersion().String(), Confirm: []string{}, Notes: []InfraNote{}, Image: "missing"}
	ic := &infraCtx{ref: infraupg.ClickHouseTargetRef, opts: infraupg.CHOptions{Confirmed: map[string]bool{}}}
	ic.opts.Confirmed = req.confirmed(infraupg.SvcClickHouse)
	view.Backup = InfraText{
		TR: "Güncellemeden önce yedek alın (Ayarlar > Yedekleme: \"Şimdi yedekle\") ve ClickHouse veri hacminin ikinci bir kopyasını güvenli bir yerde tutun; yeni sürüm veriyi açtıktan sonra eski sürüme dönülemez (yalnızca imaj değişiyorsa, sürüm aynı kalır ve eski imaj geri konabilir).",
		EN: "Take a backup before the update (Settings > Backup: \"Back up now\") and keep a second copy of the ClickHouse data volume somewhere safe; once the new version has opened the data there is no way back to the old one (when only the image changes the version stays the same and the old image can be put back)."}
	view.Downtime = InfraText{
		TR: "ClickHouse durdurulur ve yeni sürümle açılır; bu sürede log veritabanı ve panolar yanıt vermez. Süre veri hacmine bağlıdır (genellikle birkaç dakika; çok sayıda veri parçası olan sistemlerde daha uzun). Log alımı bekletilir: olaylar kaynakta kalır ve kaybolmaz.",
		EN: "ClickHouse is stopped and started on the new version; the log database and the dashboards do not answer meanwhile. The time depends on the data volume (usually a few minutes, longer with many data parts). Ingest is held: events wait at the source and are not lost."}
	if name := e.Cfg.ExternalInfra["clickhouse"]; name != "" {
		view.Blocks = append(view.Blocks, InfraBlock{Code: "external", Reason: "ClickHouse bu kurulumun dışında çalışıyor (" + name + "); QubeSight onu güncellemez. Sunucusunu kendi yönteminizle yükseltin.",
			ReasonEN: "ClickHouse runs outside this installation (" + name + "); QubeSight does not update it. Upgrade that server with your own procedure."})
		return view, ic, nil
	}
	reps, err := e.infraReplicas(ctx, "clickhouse")
	if err != nil || len(reps) == 0 {
		view.Blocks = append(view.Blocks, InfraBlock{Code: "no_container", Reason: "ClickHouse konteyneri bulunamadı", ReasonEN: "the ClickHouse container was not found"})
		return view, ic, nil
	}
	ic.container = reps[0]
	f := infraupg.CHNode{Name: "this server", Gen: infraupg.CHGenOld, Reachable: true, RunningJobs: req.Facts.RunningJobs, RestoreRunning: req.Facts.RestoreRunning}
	// The node is current when its container runs the derived image under its name. The rule is the one of the PostgreSQL, helper and MinIO steps (docs/plans/INFRA_UPGRADE_MECHANISM.md
	// 3.1): "behind" is decided by the NAME of the image the container runs; the signed identity is verified only for an image this step delivers. An installation built from
	// source (`./install.sh --build`) builds the image under the same name, so it is current and is not asked to load an archive it can never match.
	f.ImageCurrent = sameImageRef(ic.container.Image, ic.ref)
	if ic.container.Running() {
		if out, perr := e.chq(ctx, ic.container.ID, infraupg.CHProbeSQL); perr == nil {
			if p, err := infraupg.ParseCHProbe(out); err == nil {
				f.Server, f.Version, f.ReadonlyTables, f.QueueSize, f.QueueStuck = true, p.Version, p.ReadonlyTables, p.QueueSize, p.QueueStuck
			}
		}
		if f.Server {
			if df, err := e.Docker.Exec(ctx, ic.container.ID, "df", "-Pk", "/var/lib/clickhouse"); err == nil {
				f.DiskTotalBytes, f.DiskFreeBytes, _ = infraupg.ParseDF(df)
			}
		}
	}
	if b, err := os.ReadFile("/proc/cpuinfo"); err == nil {
		f.AVX2, f.AVX2Known = infraupg.HasAVX2(string(b))
	}
	// the compose file must carry a literal image line for the service
	if cb, err := os.ReadFile(e.installPath(infraComposeFile)); err != nil {
		f.OtherDiff = []string{"compose"}
	} else if _, err := infraupg.ComposeServiceImage(string(cb), "clickhouse"); err != nil {
		f.OtherDiff = []string{"compose"}
	}
	// The image: the derived image is on this server under its signed identity, or an archive of <install dir>/infra-images/ holds exactly that image. There is no registry to pull
	// it from. A node that already runs it needs no image at all.
	ic.arch = e.hostArch(ctx)
	switch {
	case f.ImageCurrent:
		ic.image = "present"
	default:
		ic.supply = e.ownProbeFor(ctx, req, ic.ref)
		switch ic.supply.Source {
		case "present", "tar", "channel":
			ic.image = ic.supply.Source
		case "norecord":
			ic.image = "missing"
			view.Blocks = append(view.Blocks, blockToInfra(infraupg.Block{Code: infraupg.CHBlockNoRecord}))
		default:
			ic.image = "missing"
		}
	}
	f.ImagePresent = ic.image != "missing"
	view.Image = ic.image
	ic.facts = f
	ic.plan = infraupg.PlanClickHouse([]infraupg.CHNode{f}, ic.opts)
	p := ic.plan
	view.OK, view.GapMonths, view.Strategy = p.OK && len(view.Blocks) == 0, p.GapMonths, string(p.Plan.Mode)
	view.Available = len(p.Plan.Order) > 0
	if p.From != (infraupg.Version{}) {
		view.From = p.From.String()
	}
	if p.Confirm != nil {
		view.Confirm = p.Confirm
	}
	for _, code := range p.Notes {
		t := infraupg.NoteText(code, p)
		view.Notes = append(view.Notes, InfraNote{Code: code, TR: t.TR, EN: t.EN})
	}
	for _, b := range p.Blocks {
		// no_image of a node that has no signed record is said once, by the more precise no_record
		if b.Code == infraupg.CHBlockNoImage && ic.supply.Source == "norecord" {
			continue
		}
		view.Blocks = append(view.Blocks, blockToInfra(b))
	}
	if len(view.Blocks) > 0 {
		view.OK = false
	}
	view.Hash = infraHash(f, p, ic.image, view.Blocks)
	return view, ic, nil
}

func blockToInfra(b infraupg.Block) InfraBlock {
	t := infraupg.BlockText(b, true)
	return InfraBlock{Code: b.Code, Detail: b.Detail, Reason: t.TR, ReasonEN: t.EN}
}

// infraHash covers the stable facts (the queue size moves by the second and is checked again at the start).
func infraHash(f infraupg.CHNode, p infraupg.CHPlan, image string, blocks []InfraBlock) string {
	sum := sha256.New()
	fmt.Fprintf(sum, "%s|%v|%s|%v|%s|%s|%v\n", f.Name, f.Server, f.Version.String(), f.ImagePresent, image, p.Plan.Mode, f.ImageCurrent)
	var codes []string
	for _, b := range blocks {
		if b.Code != infraupg.CHBlockQueueBig {
			codes = append(codes, b.Code)
		}
	}
	sort.Strings(codes)
	fmt.Fprintf(sum, "order=%d|adopt=%d|blocks=%s\n", len(p.Plan.Order), len(p.Adopt), strings.Join(codes, ","))
	return hex.EncodeToString(sum.Sum(nil))[:16]
}

// Errors of the infrastructure action (mapped to HTTP statuses by the server).
var (
	ErrInfraService  = errors.New("unknown or unsupported infrastructure service")
	ErrInfraRefused  = errors.New("the update was refused")
	ErrInfraChanged  = errors.New("the state changed after the preview")
	ErrInfraNoConfig = errors.New("the settings files of this release are missing")
)

// InfraRefusal carries the blocks of a refused start.
type InfraRefusal struct{ Blocks []InfraBlock }

func (r *InfraRefusal) Error() string { return ErrInfraRefused.Error() }
func (r *InfraRefusal) Unwrap() error { return ErrInfraRefused }

// ---- the run ----

// setStep updates (or appends) one entry of a checklist and persists the run: a service run (parent set) copies its checklist into the suite record.
func (e *Engine) setStep(r *InfraRun, key, state string, tr, en string, text bool, title infraupg.Text) {
	e.infra.mu.Lock()
	found := false
	for i := range r.Steps {
		if r.Steps[i].Key == key {
			found = true
			r.Steps[i].State, r.Steps[i].At = state, time.Now().UTC().Format(time.RFC3339)
			if text || tr != "" {
				r.Steps[i].Detail, r.Steps[i].DetailEN = tr, en
			}
		}
	}
	if !found {
		r.Steps = append(r.Steps, InfraStep{Key: key, TR: title.TR, EN: title.EN, State: state, At: time.Now().UTC().Format(time.RFC3339), Detail: tr, DetailEN: en})
	}
	root, snap := r, (*InfraRun)(nil)
	if r.parent != nil {
		root = r.parent
		root.Services[r.idx].Steps = append([]InfraStep(nil), r.Steps...)
	}
	cp := cloneInfraRun(root)
	snap = &cp
	e.infra.mu.Unlock()
	_ = writeJSON(e.infraFile(), snap, 0o600)
}

func (e *Engine) infraStep(r *InfraRun, key, state, detail string) {
	e.setStep(r, key, state, detail, detail, detail != "", infraupg.Text{TR: key, EN: key})
}

func (e *Engine) infraStepText(r *InfraRun, key, state string, t infraupg.Text) {
	e.setStep(r, key, state, t.TR, t.EN, true, infraupg.Text{TR: key, EN: key})
}

type infraHooks struct {
	e      *Engine
	ic     *infraCtx
	run    *InfraRun
	req    InfraRequest
	holdAt time.Time
	hold   bool
}

// logAudit only writes the line to the log (it is not a self-audit record; the name keeps the audit-action collector of the api tests away from its arguments).
func (e *Engine) logAudit(action, outcome, operator, id string) {
	log.Printf("[updater] %s %s by %s (%s)", action, outcome, operator, id)
}

// ---- hooks ----

func (h *infraHooks) Prepare(ctx context.Context, p infraupg.Plan) error {
	e, ic := h.e, h.ic
	// 1) the image: present under its signed identity, or loaded from an archive of infra-images/ that the signed record verifies; never pulled, never accepted by name alone
	e.infraStep(h.run, "image", "running", "")
	if !ic.facts.ImageCurrent {
		if err := e.ownDeliver(ctx, ic.supply); err != nil {
			return err
		}
	}
	e.infraStep(h.run, "image", "done", ic.image)
	// 2) hold ingest
	e.infraStep(h.run, "hold", "running", "")
	if err := e.setMaintenance(ctx, true, h.run.Operator); err != nil {
		return fmt.Errorf("ingest could not be held (events must wait at the source while ClickHouse is down): %w", err)
	}
	h.hold, h.holdAt = true, time.Now()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(infraSettle):
	}
	e.infraStepText(h.run, "hold", "done", infraupg.Text{TR: "log alımı bekletiliyor; olaylar kaynakta kalır", EN: "ingest is held; events stay at the source"})
	return nil
}

func (h *infraHooks) renew(ctx context.Context) {
	if h.hold && time.Since(h.holdAt) > 30*time.Second {
		if err := h.e.setMaintenance(ctx, true, h.run.Operator); err == nil {
			h.holdAt = time.Now()
		}
	}
}

func (h *infraHooks) Quiesce(ctx context.Context, node string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	for {
		out, err := h.e.chq(ctx, h.ic.container.ID, infraupg.CHProbeSQL)
		if err == nil {
			if p, perr := infraupg.ParseCHProbe(out); perr == nil && p.QueueSize <= 10 {
				mut, _ := h.e.chq(ctx, h.ic.container.ID, "SELECT count() FROM system.mutations WHERE NOT is_done FORMAT TSV")
				if m := strings.TrimSpace(mut); m == "" || m == "0" {
					return nil
				}
			}
		}
		h.renew(ctx)
		select {
		case <-ctx.Done():
			return errors.New("the replication queue or running mutations did not settle in time")
		case <-time.After(infraPoll):
		}
	}
}

func (h *infraHooks) Stop(ctx context.Context, node string) error {
	e := h.e
	h.e.infraStep(h.run, "stop", "running", "")
	_, _ = e.chq(ctx, h.ic.container.ID, "SYSTEM FLUSH LOGS")
	if err := e.Docker.Stop(ctx, h.ic.container.ID, infraStopGrace); err != nil {
		return fmt.Errorf("ClickHouse could not be stopped: %w", err)
	}
	e.infraStep(h.run, "stop", "done", "")
	return nil
}

func (h *infraHooks) paths() []string {
	return []string{h.e.installPath(infraComposeFile), h.e.installPath(infraConfigDir + "/users.xml"), h.e.installPath(infraConfigDir + "/memory.xml")}
}

func (h *infraHooks) Apply(ctx context.Context, node string) (infraupg.Opened, error) {
	e := h.e
	e.infraStep(h.run, "apply", "running", "")
	if err := infraupg.BackupFiles(h.paths()); err != nil {
		return infraupg.NotOpened, err
	}
	composePath := e.installPath(infraComposeFile)
	cur, err := os.ReadFile(composePath)
	if err != nil {
		return infraupg.NotOpened, err
	}
	next, _, err := infraupg.SetComposeServiceImage(string(cur), "clickhouse", h.ic.ref)
	if err != nil {
		return infraupg.NotOpened, err
	}
	if err := atomicWritePreserving(composePath, []byte(next), 0o644); err != nil {
		return infraupg.NotOpened, err
	}
	for _, n := range []string{"users.xml", "memory.xml"} {
		if err := atomicWritePreserving(e.installPath(infraConfigDir+"/"+n), []byte(h.req.ConfigFiles[n]), 0o644); err != nil {
			return infraupg.NotOpened, err
		}
	}
	// the compose project must still validate with the edited file, before anything is recreated
	if err := e.Docker.ConfigCheck(ctx, nil); err != nil {
		return infraupg.NotOpened, fmt.Errorf("the edited compose file does not validate: %w", err)
	}
	if err := e.Docker.Recreate(ctx, "clickhouse", nil); err != nil {
		if h.everStarted(ctx) {
			return infraupg.MaybeOpened, fmt.Errorf("ClickHouse could not be recreated: %w", err)
		}
		return infraupg.NotOpened, fmt.Errorf("ClickHouse could not be recreated: %w", err)
	}
	return infraupg.MaybeOpened, nil
}

// everStarted: the (re)created container left the "created" state, so the new version may have opened the data directory.
func (h *infraHooks) everStarted(ctx context.Context) bool {
	reps, err := h.e.infraReplicas(ctx, "clickhouse")
	if err != nil || len(reps) == 0 {
		return false
	}
	return reps[0].State != "created"
}

func (h *infraHooks) Gate(ctx context.Context, node string) error {
	e := h.e
	e.infraStep(h.run, "gate", "running", "")
	var g infraupg.CHGate
	var id string
	err := infraWait(ctx, infraAnswerWait, func() (bool, string) {
		h.renew(ctx)
		reps, err := e.infraReplicas(ctx, "clickhouse")
		if err != nil || len(reps) == 0 || !reps[0].Running() {
			return false, "the ClickHouse container is not running"
		}
		id = reps[0].ID
		out, err := e.chq(ctx, id, infraupg.CHProbeSQL)
		if err != nil {
			return false, err.Error()
		}
		p, err := infraupg.ParseCHProbe(out)
		if err != nil {
			return false, err.Error()
		}
		g = infraupg.CHGate{Answers: true, Version: p.Version, ReadonlyTables: p.ReadonlyTables, QueueSize: p.QueueSize, QueueStuck: p.QueueStuck, CanaryOK: true}
		ok, why := infraupg.CHGateVerdict(g, h.ic.opts)
		return ok, why
	})
	if err != nil {
		return fmt.Errorf("ClickHouse did not pass the health gate: %w", err)
	}
	c, err := infraupg.NewCHCanary(infraupg.RandomHex(6))
	if err != nil {
		return err
	}
	defer func() { _, _ = e.chq(context.WithoutCancel(ctx), id, c.Cleanup()) }()
	var last string
	for _, st := range c.Statements() {
		if last, err = e.chq(ctx, id, st); err != nil {
			g.CanaryErr = err.Error()
			break
		}
	}
	g.CanaryOK = err == nil && infraupg.ParseCanary(last)
	if err == nil && !g.CanaryOK {
		g.CanaryErr = "read back " + strings.TrimSpace(last) + " rows, expected " + fmt.Sprint(infraupg.CanaryRows)
	}
	if ok, why := infraupg.CHGateVerdict(g, h.ic.opts); !ok {
		return errors.New(why)
	}
	e.infraStep(h.run, "gate", "done", g.Version.String())
	return nil
}

func infraWait(ctx context.Context, timeout time.Duration, f func() (bool, string)) error {
	deadline := time.Now().Add(timeout)
	last := ""
	for {
		ok, why := f()
		if ok {
			return nil
		}
		last = why
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out after %s: %s", timeout, last)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(infraPoll):
		}
	}
}

func (h *infraHooks) Commit(ctx context.Context, node string) error { return nil }

func (h *infraHooks) Rollback(ctx context.Context, node string, kind infraupg.RollbackKind) error {
	e := h.e
	e.infraStep(h.run, "apply", "running", "rolling back to the old definition")
	if err := infraupg.RestoreFiles(h.paths()); err != nil {
		return err
	}
	if kind == infraupg.RestoreOnly {
		return nil
	}
	if err := e.Docker.Recreate(ctx, "clickhouse", nil); err != nil {
		return fmt.Errorf("the old ClickHouse could not be started: %w", err)
	}
	return infraWait(ctx, infraAnswerWait, func() (bool, string) {
		reps, err := e.infraReplicas(ctx, "clickhouse")
		if err != nil || len(reps) == 0 || !reps[0].Running() {
			return false, "the old ClickHouse is not running"
		}
		out, err := e.chq(ctx, reps[0].ID, "SELECT 1 FORMAT TSV")
		return err == nil && strings.TrimSpace(out) == "1", "the old ClickHouse does not answer yet"
	})
}

func (h *infraHooks) Finish(ctx context.Context, ok bool) error {
	h.e.infraStep(h.run, "finish", "running", "")
	if h.hold {
		if err := h.e.setMaintenance(ctx, false, h.run.Operator); err != nil {
			return err
		}
		h.hold = false
	}
	return nil
}

// setMaintenance writes or clears the ingest hold in PostgreSQL through the metadata-db container (the update service has no database client of its
// own). The statement is one argument of psql, never a shell string.
func (e *Engine) setMaintenance(ctx context.Context, on bool, by string) error {
	reps, err := e.infraReplicas(ctx, "metadata-db")
	if err != nil || len(reps) == 0 || !reps[0].Running() {
		return errors.New("the PostgreSQL container is not running")
	}
	var sql string
	if on {
		m := restoremode.Maintenance{Active: true, Service: "clickhouse", By: by, Since: time.Now().UTC(), Until: time.Now().UTC().Add(restoremode.DefaultMaintenanceLease)}
		b, _ := json.Marshal(m)
		sql = "INSERT INTO system_settings (key, value, updated_at) VALUES ('" + restoremode.MaintenanceKey + "', '" + strings.ReplaceAll(string(b), "'", "''") + "'::jsonb, NOW()) " +
			"ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()"
	} else {
		sql = "DELETE FROM system_settings WHERE key = '" + restoremode.MaintenanceKey + "'"
	}
	_, err = e.Docker.Exec(ctx, reps[0].ID, "psql", "-U", e.Cfg.PGUser, "-d", e.Cfg.PGDatabase, "-v", "ON_ERROR_STOP=1", "-q", "-c", sql)
	return err
}

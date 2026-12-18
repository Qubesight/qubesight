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
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/infraupg"
)

// MinIO on a single server: the local "minio" compose profile (docs/plans/INFRA_UPGRADE_MECHANISM.md 5.8.1).
//
// Who does what. The gate that proves the store did not lose or change a single object version (inventory of every version with its retention and legal
// hold, the lock configuration, the content digests of a sample, a refused delete, ClickHouse writing and reading) needs the store's S3 credentials, which only the
// control plane has; the host (compose file, .env, the container, the data directory) is reachable only from here, and this service never calls the control plane.
// The step is therefore a HAND-OFF inside the suite run: this driver prepares everything on the host and waits; the control plane (which polls GET
// /v1/infra/minio/run while a run is active) holds the cold-store writers, takes the inventory before and calls POST .../swap; this service then stops the store,
// copies .minio.sys, writes the new definition and starts the new image; the control plane runs the gate and calls .../finish (committed) or .../rollback.
// The suite keeps the run lock, the run record, the order and the confirmations; the journal below keeps the host's state across a power loss.
//
// The journal (<state dir>/infra-minio-run.json) is written BEFORE every phase, fsynced. infraupg.MinioRecovery says what a start of this service does for each
// phase; a cut between "stopping" and "starting" leaves the store DOWN until it runs (a container stopped with `docker stop` is not revived by its restart policy).

const (
	minioService     = "minio"
	minioJournalName = "infra-minio-run.json"
	// minioStaleAfter: a journal that has sat in "swapped" for this long without a verdict from the control plane no longer blocks other infrastructure runs.
	minioStaleAfter = 12 * time.Hour
)

// timings (tests shorten them)
var (
	infraMinioHealthWait = 3 * time.Minute
	infraMinioStopGrace  = 60 * time.Second
	minioHandoffWait     = 30 * time.Minute // how long the prepared step waits for the control plane (the hold waits up to 10 minutes for a running round, then the inventory)
	minioVerdictLease    = 20 * time.Minute // the store runs the new version and the control plane has not been heard from for this long
	minioPoll            = time.Second
)

// ErrMinioState: the call does not fit the state of the swap (409 to the control plane).
var ErrMinioState = errors.New("the MinIO swap is not in a state that accepts this call")

// minioState is the in-memory side of the swap: the checklist of the driver that is waiting, the files it prepared, and the contact with the control plane.
type minioState struct {
	mu      sync.Mutex
	sub     *InfraRun
	prep    *minioPrep
	busy    bool
	contact time.Time
	outage  time.Duration
	final   *minioFinal
}

// minioPrep is what the driver prepared for the swap.
type minioPrep struct {
	compose, env string // the new files
	snapParent   string
}

type minioFinal struct {
	Outcome string
	TR, EN  string
}

var minioSteps = []InfraStep{
	{Key: "check", TR: "Depoyu, compose tanımını ve veri dizinini denetle", EN: "Check the store, the compose definition and the data directory", State: "pending"},
	{Key: "image", TR: "Yeni MinIO imajını hazırla", EN: "Prepare the new MinIO image", State: "pending"},
	{Key: "prepare", TR: "Yeni tanımı doğrula (henüz hiçbir şey değişmez)", EN: "Validate the new definition (nothing is changed yet)", State: "pending"},
	{Key: "hold", TR: "Soğuk katman yazarlarını beklet, önceki envanteri al (denetim düzlemi)", EN: "Hold the cold-store writers and take the inventory before (control plane)", State: "pending"},
	{Key: "stop", TR: "Depoyu düzgünce durdur", EN: "Stop the store gracefully", State: "pending"},
	{Key: "snapshot", TR: ".minio.sys kopyasını al", EN: "Copy .minio.sys", State: "pending"},
	{Key: "define", TR: "Yeni tanımı yaz (.env imajı, Console bayrakları kapalı)", EN: "Write the new definition (image in .env, Console flags off)", State: "pending"},
	{Key: "start", TR: "Yeni imajı başlat ve sağlıklı olmasını bekle", EN: "Start the new image and wait until it is healthy", State: "pending"},
	{Key: "gate", TR: "Kapı: envanter, kilit ayarı ve örnek içerik birebir aynı (denetim düzlemi)", EN: "Gate: inventory, lock configuration and sample contents identical (control plane)", State: "pending"},
	{Key: "commit", TR: "Kilit sınaması (silme reddedilmeli) ve ClickHouse yazma-okuma sınaması", EN: "Lock probe (a delete must be refused) and the ClickHouse write/read probe", State: "pending"},
	{Key: "vaultcheck", TR: "Kasa denetimi iste", EN: "Request the vault check", State: "pending"},
	{Key: "finish", TR: "Sonucu kaydet, bekletmeyi kaldır", EN: "Record the result, release the hold", State: "pending"},
}

// minioDriver brings the local MinIO of this server to the target build.
type minioDriver struct{ e *Engine }

func (d *minioDriver) id() infraupg.ServiceID { return infraupg.SvcMinIO }
func (d *minioDriver) steps() []InfraStep     { return append([]InfraStep(nil), minioSteps...) }

// minioData is what a probe learned that the run needs.
type minioData struct {
	info    ContainerInfo
	dataDir string
	image   string // present | tar | build | missing
	tarPath string
	render  infraupg.MinioRender
	env     string
}

func (e *Engine) minioJournalPath() string { return filepath.Join(e.Store.Dir, minioJournalName) }

func (e *Engine) loadMinioJournal() (infraupg.MinioJournal, bool) {
	b, err := os.ReadFile(e.minioJournalPath())
	if err != nil {
		return infraupg.MinioJournal{}, false
	}
	var j infraupg.MinioJournal
	if json.Unmarshal(b, &j) != nil {
		return infraupg.MinioJournal{}, false
	}
	return j, true
}

func (e *Engine) saveMinioJournal(j *infraupg.MinioJournal) error {
	j.UpdatedAt = time.Now().UTC()
	return writeJSON(e.minioJournalPath(), j, 0o600)
}

// minioSetPhase journals the phase BEFORE the work of that phase starts (and with it the texts a recovery would show).
func (e *Engine) minioSetPhase(j *infraupg.MinioJournal, p infraupg.MinioPhase, tr, en string) error {
	e.minio.mu.Lock()
	defer e.minio.mu.Unlock()
	if p == infraupg.MinioSwapped || !p.Open() {
		e.minio.busy = false // the host work is over: the control plane's next call (finish, rollback) is accepted at once
	}
	j.Phase = p
	if tr != "" || en != "" {
		j.Detail, j.DetailEN = tr, en
	}
	return e.saveMinioJournal(j)
}

// minioJournalBlock is the refusal that another infrastructure run gets while a MinIO swap is unfinished (a stale "swapped" record does not block).
func (e *Engine) minioJournalBlock() *InfraBlock {
	j, ok := e.loadMinioJournal()
	if !ok || !j.Phase.Open() {
		return nil
	}
	if j.Phase == infraupg.MinioSwapped && time.Since(j.UpdatedAt) > minioStaleAfter {
		return nil
	}
	e.minio.mu.Lock()
	own := e.minio.prep != nil
	e.minio.mu.Unlock()
	if own {
		return nil
	}
	t := infraupg.MinioLocalBlockText("minio_journal_open", string(j.Phase))
	return &InfraBlock{Code: "minio_journal_open", Detail: string(j.Phase), Reason: t.TR, ReasonEN: t.EN}
}

func minioBlock(code, detail string) infraupg.BlockView {
	t := infraupg.MinioLocalBlockText(code, detail)
	return blockOf(t, "", code, detail)
}

func sameImageRef(a, b string) bool {
	return strings.TrimPrefix(strings.TrimSpace(a), "docker.io/") == strings.TrimPrefix(strings.TrimSpace(b), "docker.io/")
}

func (e *Engine) minioContainerfile() string {
	return e.installPath("deploy/minio/Containerfile")
}

// minioArchive finds an image archive in <install dir>/infra-images/ that carries the target name and has a line in SHA256SUMS (the product's own MinIO has
// no row in images.lock, so the name and the checksum are what identify it; the checksum itself is verified when the archive is loaded).
func (e *Engine) minioArchive() string {
	dir := e.installPath(infraImagesDir)
	sums, _ := os.ReadFile(filepath.Join(dir, "SHA256SUMS"))
	files := e.infraArchiveFiles()
	for _, f := range files {
		tags, err := infraupg.ReadTarRepoTags(f)
		if err != nil {
			continue
		}
		for _, t := range tags {
			if sameImageRef(t, infraupg.MinIOTargetRef) {
				if _, ok := infraupg.SHA256SumOf(string(sums), filepath.Base(f)); ok && e.archiveIsSigned(f) {
					return f
				}
			}
		}
	}
	return ""
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// probe is read-only: whether the local store exists, what it runs, whether it is behind, and what refuses the step. A server without the "minio" profile has no
// such container: the service is not present and the screen shows no step.
func (d *minioDriver) probe(ctx context.Context, req InfraRequest) (infraupg.State, any) {
	e := d.e
	st := infraupg.State{ID: infraupg.SvcMinIO, Target: infraupg.MinIOTargetLabel}
	reps, err := e.Docker.Replicas(ctx, minioService)
	if err != nil || len(reps) == 0 {
		return st, nil
	}
	rep := reps[0]
	st.Present, st.Known, st.Running = true, true, infraupg.MinioLabel(rep.Image)
	compose, cerr := os.ReadFile(e.installPath(infraComposeFile))
	block, berr := infraupg.ServiceBlockText(string(compose), minioService)
	consoleOn := cerr == nil && berr == nil && infraupg.MinioConsoleOn(block)
	st.Behind = !sameImageRef(rep.Image, infraupg.MinIOTargetRef) || consoleOn
	if !st.Behind {
		return st, nil
	}
	data := &minioData{}
	add := func(code, detail string) { st.Blocks = append(st.Blocks, minioBlock(code, detail)) }
	if !rep.Running() {
		add("minio_not_running", "")
	}
	if !infraupg.MinioImageKnown(rep.Image) {
		add("minio_unknown_format", rep.Image)
	}
	if b := e.minioJournalBlock(); b != nil {
		add(b.Code, b.Detail)
	}
	for _, j := range req.Facts.RunningJobs {
		if j != "cold-tier" { // a cold-tier round is waited for by the control plane's hold
			add("minio_busy", strings.Join(req.Facts.RunningJobs, ", "))
			break
		}
	}
	if req.Facts.RestoreRunning {
		add("minio_restore", "")
	}
	if req.Facts.MinioStore == "other" {
		add("minio_cold_other", "")
	}
	// .env: only the product's own builds are replaced
	envText := ""
	if b, err := os.ReadFile(e.Cfg.EnvFile); err == nil {
		envText = string(b)
	}
	data.env = envText
	for _, k := range []string{"MINIO_IMAGE", "MINIO_MC_IMAGE"} {
		if v, _ := infraupg.EnvValue(envText, k); !infraupg.MinioImageKnown(v) {
			add("minio_env_image", v)
			break
		}
	}
	// the compose definition: a shape this update knows (needs the release's file, which only preview and start carry)
	if rel := req.ConfigFiles[infraComposeFile]; rel != "" {
		switch r, err := infraupg.RenderLocalMinioCompose(string(compose), rel); {
		case errors.Is(err, infraupg.ErrMinioNoReleaseBlock):
			add("minio_no_release", "")
		case err != nil:
			add("minio_customised", "")
		default:
			data.render = r
		}
	}
	// the data directory: read from the container's mounts, never derived from a name
	if info, ierr := e.Docker.InspectContainer(ctx, rep.ID); ierr != nil {
		add("minio_data_path", ierr.Error())
	} else {
		data.info = info
		data.dataDir = minioDataDir(info)
		if why := e.minioDataDirProblem(data.dataDir); why != "" {
			add("minio_data_path", why)
		}
	}
	// the image
	// With a signed record (own_images.go) the image must BE the signed one: an image of that name that is not (a stale or foreign build) does not count as present, and an
	// archive counts only when it carries the signed image. Without a record the old rules apply (a name, and the checksum of the archive).
	signed, haveSigned := e.ownImage(infraupg.MinIOTargetRef)
	switch {
	case func() bool {
		id, _, err := e.Docker.InspectImage(ctx, infraupg.MinIOTargetRef)
		return err == nil && id != "" && (!haveSigned || e.heldAsSigned(ctx, infraupg.MinIOTargetRef, signed))
	}():
		data.image = "present"
	case e.minioArchive() != "":
		data.image, data.tarPath = "tar", e.minioArchive()
	case req.offers(infraupg.MinIOTargetRef):
		// the signed archive is on the update channel: the control plane downloads it into infra-images/ when the update starts; the step then finds it there as "tar"
		data.image, st.ImageRef = "channel", infraupg.MinIOTargetRef
	default:
		if _, err := os.Stat(e.minioContainerfile()); err == nil && registryReachable(ctx, registryProbeRef) {
			data.image = "build"
		} else {
			data.image = "missing"
		}
	}
	st.Image = data.image
	if data.image == "missing" {
		add("minio_no_image", "")
	}
	if data.image == "build" {
		st.Notes = append(st.Notes, minioBuiltLocallyText())
	}
	if data.image == "channel" {
		st.Notes = append(st.Notes, infraupg.Text{
			TR: "İmzalı MinIO imajı arşivi, güncelleme başlarken güncelleme kanalından indirilir (sunucunuzun kanala çıkışı gerekir); hiçbir şey yüklenmeden önce kanal bildirgesindeki SHA-256 ile ve sürümün imzalı kaydındaki imaj kimliği ve katmanlarıyla doğrulanır. Doğrulanamazsa adım hiçbir şeye dokunmadan durur",
			EN: "The signed MinIO image archive is downloaded from the update channel when the update starts (this server needs outbound access to the channel); before anything is loaded it is checked against the SHA-256 of the channel manifest and against the image ID and layers of the signed record of the release. If it cannot be verified the step stops without touching anything"})
	}
	st.Notes = []infraupg.Text{{
		TR: "Depo 1-3 dakika yanıt vermez; soğuk katman turu ve depoya yazan işler bu sürede bekletilir. Web konsolu (9001 portu) kapanır: yeni tanım konsolsuzdur. Eski .minio.sys kopyası veri dizininin yanında saklanır ve elle silinene dek kalır.",
		EN: "The store does not answer for 1-3 minutes; the cold-tier round and the jobs that write to the store are held meanwhile. The web Console (port 9001) closes: the new definition has none. The copy of the old .minio.sys is kept beside the data directory until you remove it by hand."}}
	return st, data
}

func minioDataDir(info ContainerInfo) string {
	for _, m := range info.Mounts {
		if m.Destination == "/data" {
			return m.Source
		}
	}
	return ""
}

// minioDataDirProblem says why the data directory cannot be used ("" = fine): it must be an absolute path the update service sees, with a .minio.sys inside.
func (e *Engine) minioDataDirProblem(dir string) string {
	switch {
	case dir == "":
		return "no /data mount"
	case !filepath.IsAbs(dir) || strings.Contains(dir, ".."):
		return dir + " is not a plain absolute path"
	}
	if fi, err := os.Stat(filepath.Join(dir, ".minio.sys")); err != nil || !fi.IsDir() {
		return dir + "/.minio.sys is not visible to the update service"
	}
	return ""
}

func (e *Engine) minioPaths() []string {
	return []string{e.installPath(infraComposeFile), e.Cfg.EnvFile}
}

// run prepares the swap and hands it to the control plane (see the top of this file).
func (d *minioDriver) run(ctx context.Context, sub *InfraRun, _ any, req InfraRequest) (infraOutcome, error) {
	e := d.e
	fail := func(step string, err error, tr, en string) (infraOutcome, error) {
		e.infraStep(sub, step, "failed", "")
		return infraOutcome{}, &svcFail{Err: err, TR: tr, EN: en}
	}
	// 1) check again under the run lock
	e.infraStep(sub, "check", "running", "")
	st, dat := d.probe(ctx, req)
	md, _ := dat.(*minioData)
	if !st.Present || md == nil {
		return fail("check", errors.New("no local MinIO"), "Yerel MinIO konteyneri bulunamadı; hiçbir şey değiştirilmedi", "The local MinIO container was not found; nothing was changed")
	}
	if len(st.Blocks) > 0 {
		b := st.Blocks[0]
		return fail("check", errors.New(b.Code), b.TR+"; hiçbir şey değiştirilmedi", b.EN+"; nothing was changed")
	}
	if md.render.Compose == "" {
		return fail("check", errors.New("no rendering"), "Bu sürümün MinIO tanımı alınamadı; hiçbir şey değiştirilmedi", "This release's MinIO definition is not available; nothing was changed")
	}
	// the parent of the data directory must take the copy
	parent := filepath.Dir(md.dataDir)
	if probe, err := os.MkdirTemp(parent, ".qs-write-probe-"); err != nil {
		return fail("check", err, "Veri dizininin yanına kopya yazılamıyor ("+parent+"); hiçbir şey değiştirilmedi", "A copy cannot be written beside the data directory ("+parent+"); nothing was changed")
	} else {
		_ = os.Remove(probe)
	}
	e.infraStep(sub, "check", "done", "")
	// 2) the image
	e.infraStep(sub, "image", "running", md.image)
	switch md.image {
	case "present":
	case "tar":
		sums, _ := os.ReadFile(filepath.Join(filepath.Dir(md.tarPath), "SHA256SUMS"))
		want, ok := infraupg.SHA256SumOf(string(sums), filepath.Base(md.tarPath))
		got, err := fileSHA256(md.tarPath)
		if !ok || err != nil || got != want {
			return fail("image", fmt.Errorf("archive checksum mismatch"), "İmaj arşivinin SHA-256 özeti SHA256SUMS ile uyuşmuyor; hiçbir şey değiştirilmedi", "The SHA-256 of the image archive does not match SHA256SUMS; nothing was changed")
		}
		if _, err := e.Docker.LoadImage(ctx, md.tarPath); err != nil {
			return fail("image", err, "İmaj arşivi yüklenemedi; hiçbir şey değiştirilmedi", "The image archive could not be loaded; nothing was changed")
		}
	case "channel":
		// the control plane downloads the archive before it starts the step; reaching here means it did not (the call was made without the download)
		return fail("image", errors.New("not staged"), "İmzalı imaj arşivi güncelleme kanalından indirilmemiş; hiçbir şey değiştirilmedi. Önizlemeyi yenileyip yeniden başlatın", "The signed image archive was not downloaded from the update channel; nothing was changed. Refresh the preview and start again")
	case "build":
		// The last resort, and it is said plainly: the build is not bit-reproducible, so this image has no signed identity (the recipe is part of the signed release and its inputs
		// are pinned, nothing more).
		e.infraStepText(sub, "image", "running", minioBuiltLocallyText())
		if err := e.Docker.BuildImage(ctx, minioService, map[string]string{"MINIO_IMAGE": infraupg.MinIOTargetRef}); err != nil {
			return fail("image", err, "MinIO imajı derlenemedi (Docker Hub ve GitHub erişimi gerekir); hiçbir şey değiştirilmedi", "The MinIO image could not be built (Docker Hub and GitHub access are needed); nothing was changed")
		}
	default:
		return fail("image", errors.New("missing"), infraupg.MinioLocalBlockText("minio_no_image", "").TR, infraupg.MinioLocalBlockText("minio_no_image", "").EN)
	}
	newID, _, err := e.Docker.InspectImage(ctx, infraupg.MinIOTargetRef)
	if err != nil || newID == "" {
		return fail("image", err, "Yeni imaj hazırlandıktan sonra bulunamadı; hiçbir şey değiştirilmedi", "The new image was not found after it was prepared; nothing was changed")
	}
	// An image that was present or loaded from an archive must be the signed one (a build on this host cannot be: the build is not bit-reproducible, its integrity rests on the
	// recipe in the signed release and its pinned inputs).
	if si, ok := e.ownImage(infraupg.MinIOTargetRef); ok && md.image != "build" && !e.heldAsSigned(ctx, infraupg.MinIOTargetRef, si) {
		return fail("image", errors.New("not the signed image"), "Hazırlanan MinIO imajı sürümün imzalı kaydındaki imaj değil; hiçbir şey değiştirilmedi", "The prepared MinIO image is not the image in the release's signed record; nothing was changed")
	}
	e.infraStep(sub, "image", "done", md.image)
	// 3) validate the new definition against the project, then put the old one back: until the swap the host keeps its old files
	e.infraStep(sub, "prepare", "running", "")
	paths := e.minioPaths()
	if err := infraupg.BackupFiles(paths); err != nil {
		return fail("prepare", err, "Dosyalar yedeklenemedi; hiçbir şey değiştirilmedi", "The files could not be backed up; nothing was changed")
	}
	nextEnv, _ := infraupg.SetEnvKeys(md.env, map[string]string{"MINIO_IMAGE": infraupg.MinIOTargetRef, "MINIO_MC_IMAGE": infraupg.MinIOTargetRef}, false)
	if err := e.minioWriteFiles(md.render.Compose, nextEnv); err != nil {
		_ = infraupg.RestoreFiles(paths)
		return fail("prepare", err, "Yeni tanım yazılamadı; eski dosyalar geri kondu", "The new definition could not be written; the old files were put back")
	}
	cerr := e.Docker.ConfigCheck(ctx, nil)
	if rerr := infraupg.RestoreFiles(paths); rerr != nil {
		return fail("prepare", rerr, "Eski dosyalar geri konamadı; elle denetleyin (docker-compose.yml.qs-prev, .env.qs-prev)", "The old files could not be put back; check by hand (docker-compose.yml.qs-prev, .env.qs-prev)")
	}
	if cerr != nil {
		return fail("prepare", cerr, fmt.Sprintf("Yeni compose tanımı doğrulanamadı; hiçbir şey değiştirilmedi (%v)", cerr), fmt.Sprintf("The new compose definition does not validate; nothing was changed (%v)", cerr))
	}
	e.infraStep(sub, "prepare", "done", "")
	// 4) the journal opens; the control plane takes over
	j := &infraupg.MinioJournal{RunID: sub.ID, Phase: infraupg.MinioWaiting, Operator: sub.Operator, StartedAt: time.Now().UTC(), DataDir: md.dataDir,
		OldImageID: md.info.ImageID, OldImageRef: md.info.Image, NewImage: infraupg.MinIOTargetRef, NewImageID: newID, Container: md.info.Name}
	// the in-memory side first: the moment the journal says "waiting", a swap call of the control plane must find the prepared files
	e.minio.mu.Lock()
	e.minio.sub, e.minio.prep, e.minio.final, e.minio.contact, e.minio.outage = sub, &minioPrep{compose: md.render.Compose, env: nextEnv, snapParent: parent}, nil, time.Now(), 0
	e.minio.mu.Unlock()
	clear := func() {
		e.minio.mu.Lock()
		e.minio.sub, e.minio.prep, e.minio.final = nil, nil, nil
		e.minio.mu.Unlock()
	}
	if err := e.saveMinioJournal(j); err != nil {
		clear()
		return fail("prepare", err, "Kayıt dosyası yazılamadı; hiçbir şey değiştirilmedi", "The journal could not be written; nothing was changed")
	}
	defer clear()
	e.infraStepText(sub, "hold", "running", infraupg.Text{TR: "denetim düzleminin soğuk katman yazarlarını bekletmesi ve önceki envanteri alması bekleniyor", EN: "waiting for the control plane to hold the cold-store writers and take the inventory before"})
	return d.await(ctx, sub, j)
}

// await waits for the control plane to drive the swap and gives the outcome of the step.
func (d *minioDriver) await(ctx context.Context, sub *InfraRun, j *infraupg.MinioJournal) (infraOutcome, error) {
	e := d.e
	deadline := time.Now().Add(minioHandoffWait)
	nothing := func(tr, en string) (infraOutcome, error) {
		return infraOutcome{}, &svcFail{Err: errors.New(en), TR: tr, EN: en}
	}
	// until the control plane calls swap
	for {
		cur, _ := e.loadMinioJournal()
		if cur.Phase != infraupg.MinioWaiting {
			break
		}
		if ctx.Err() != nil || time.Now().After(deadline) {
			e.minio.mu.Lock()
			again, _ := e.loadMinioJournal()
			if again.Phase == infraupg.MinioWaiting { // the swap did not start meanwhile
				again.Phase, again.Outcome = infraupg.MinioAborted, "nothing_changed"
				again.Detail, again.DetailEN = "Denetim düzlemi adıma devam etmedi; hiçbir şey değiştirilmedi.", "The control plane did not continue the step; nothing was changed."
				_ = e.saveMinioJournal(&again)
				e.minio.mu.Unlock()
				e.infraStep(sub, "hold", "failed", "")
				return nothing(again.Detail, again.DetailEN)
			}
			e.minio.mu.Unlock()
			break
		}
		sleepCtx(ctx, minioPoll)
	}
	// until a terminal word
	for {
		cur, _ := e.loadMinioJournal()
		e.minio.mu.Lock()
		fin, contact, outage := e.minio.final, e.minio.contact, e.minio.outage
		e.minio.mu.Unlock()
		oc := infraOutcome{Outage: outage}
		switch {
		case cur.Phase == infraupg.MinioDone && cur.Outcome == "committed":
			return oc, nil
		case cur.Phase == infraupg.MinioDone:
			return oc, &svcFail{Err: errors.New(cur.DetailEN), TR: cur.Detail, EN: cur.DetailEN}
		case cur.Phase == infraupg.MinioRolledBack:
			return oc, &svcFail{RolledBack: true, Err: errors.New(cur.DetailEN), TR: cur.Detail, EN: cur.DetailEN}
		case cur.Phase == infraupg.MinioAborted:
			return oc, &svcFail{Err: errors.New(cur.DetailEN), TR: cur.Detail, EN: cur.DetailEN}
		case fin != nil: // the control plane ended the step with the journal still open (a rollback that failed: the record stays for the recovery)
			return oc, &svcFail{Err: errors.New(fin.EN), TR: fin.TR, EN: fin.EN}
		case cur.Phase == infraupg.MinioSwapped && time.Since(contact) > minioVerdictLease:
			return oc, &svcFail{Err: errors.New("no verdict"),
				TR: "Depo yeni sürümde çalışıyor ama denetim düzlemi kapı sonucunu bildirmedi; kapı kanıtlanamadı. Kasa denetimini çalıştırın (control-plane -cold-vault-check --text); kayıt açık kaldı, denetim düzlemi sürdürür.",
				EN: "The store runs the new version but the control plane did not report the gate result; the gate could not be proven. Run the vault check (control-plane -cold-vault-check --text); the record stays open and the control plane resumes it."}
		case ctx.Err() != nil:
			return oc, &svcFail{Err: ctx.Err(), TR: "Güncelleme servisi durduruldu; MinIO kaydı açık kaldı, yeniden başlayınca kurtarma çalışır", EN: "The update service was stopped; the MinIO record stays open and the recovery runs at the next start"}
		}
		sleepCtx(ctx, minioPoll)
	}
}

func sleepCtx(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

func (e *Engine) minioWriteFiles(compose, env string) error {
	if err := atomicWritePreserving(e.installPath(infraComposeFile), []byte(compose), 0o644); err != nil {
		return err
	}
	return atomicWritePreserving(e.Cfg.EnvFile, []byte(env), 0o600)
}

// ---- host phases ----

func (e *Engine) minioContainer(ctx context.Context) (Replica, bool) {
	reps, err := e.Docker.Replicas(ctx, minioService)
	if err != nil || len(reps) == 0 {
		return Replica{}, false
	}
	return reps[0], true
}

func (e *Engine) minioWaitHealthy(ctx context.Context) error {
	return infraWait(ctx, infraMinioHealthWait, func() (bool, string) {
		r, ok := e.minioContainer(ctx)
		if !ok {
			return false, "the MinIO container does not exist"
		}
		if r.Failed() {
			return false, "the MinIO container is " + r.State + " " + r.Health
		}
		return r.Ready(), "the MinIO container is not healthy yet"
	})
}

// minioOldRef is the reference the old image is started from: the tag the container was created with while that tag still names the old image, otherwise the image ID.
func (e *Engine) minioOldRef(ctx context.Context, j *infraupg.MinioJournal) string {
	if j.OldImageRef != "" && !strings.HasPrefix(j.OldImageRef, "sha256:") {
		if id, _, err := e.Docker.InspectImage(ctx, j.OldImageRef); err == nil && infraupg.SameImageID(id, j.OldImageID) {
			return j.OldImageRef
		}
	}
	return j.OldImageID
}

func (e *Engine) copyTree(ctx context.Context, src, dst string) error {
	if e.minioCopy != nil {
		return e.minioCopy(ctx, src, dst)
	}
	out, err := exec.CommandContext(ctx, "cp", "-a", "--", src, dst).CombinedOutput()
	if err != nil {
		return fmt.Errorf("cp -a %s %s: %v %s", src, dst, err, strings.TrimSpace(string(out)))
	}
	return nil
}

var snapStampRe = regexp.MustCompile(`^[0-9]{8}T[0-9]{6}Z$`)

// minioSnapshotOK: the saved copy is where this update put it: beside the data directory, named after it, with the timestamp of the swap. Nothing the journal
// says is trusted beyond that (the journal is a file on the host; a removal or a copy never follows a path that does not have this shape).
func minioSnapshotOK(j *infraupg.MinioJournal) bool {
	if j.DataDir == "" || j.Snapshot == "" || !filepath.IsAbs(j.DataDir) || filepath.Clean(j.DataDir) != j.DataDir {
		return false
	}
	prefix := j.DataDir + ".minio-sys-before-"
	return strings.HasPrefix(j.Snapshot, prefix) && snapStampRe.MatchString(strings.TrimPrefix(j.Snapshot, prefix))
}

// minioStartOld starts the store on the old image with the files as they are (or as they were put back).
func (e *Engine) minioStartOld(ctx context.Context, j *infraupg.MinioJournal) error {
	if err := e.Docker.Recreate(ctx, minioService, map[string]string{"MINIO_IMAGE": e.minioOldRef(ctx, j)}); err != nil {
		return fmt.Errorf("the old MinIO could not be started: %w", err)
	}
	return e.minioWaitHealthy(ctx)
}

// minioStartNew starts the store on the new image with the files as they are.
func (e *Engine) minioStartNew(ctx context.Context, j *infraupg.MinioJournal) error {
	if err := e.Docker.Recreate(ctx, minioService, map[string]string{"MINIO_IMAGE": j.NewImage}); err != nil {
		return fmt.Errorf("the new MinIO could not be started: %w", err)
	}
	return e.minioWaitHealthy(ctx)
}

// minioRollback is the way back: stop the new store, put the saved .minio.sys back (the one the new process wrote is kept beside it, never deleted), put the old
// files back and start the old image. Every command can be repeated; the saved copy is never touched. It does not claim success unless the old image is healthy.
func (e *Engine) minioRollback(ctx context.Context, j *infraupg.MinioJournal) error {
	if err := e.minioSetPhase(j, infraupg.MinioRollingBack, "Eski sürüme dönülüyor.", "Going back to the old version."); err != nil {
		return err
	}
	if r, ok := e.minioContainer(ctx); ok && r.Running() {
		if err := e.Docker.Stop(ctx, r.ID, 30*time.Second); err != nil {
			return fmt.Errorf("the new MinIO could not be stopped: %w", err)
		}
	}
	live := filepath.Join(j.DataDir, ".minio.sys")
	if fi, err := os.Stat(j.Snapshot); err != nil || !fi.IsDir() || !minioSnapshotOK(j) {
		return fmt.Errorf("the saved copy %q is missing or not usable: the store cannot be rolled back exactly", j.Snapshot)
	}
	aside := j.DataDir + ".minio-sys-after-" + sanitizeRunID(j.RunID)
	if _, err := os.Stat(aside); err == nil {
		// a repeated rollback: the live directory is the partial copy of the first attempt
		if err := os.RemoveAll(live); err != nil {
			return err
		}
	} else if _, err := os.Stat(live); err == nil {
		if err := os.Rename(live, aside); err != nil {
			return fmt.Errorf("the new .minio.sys could not be moved aside: %w", err)
		}
	}
	if err := e.copyTree(ctx, j.Snapshot, live); err != nil {
		return fmt.Errorf("the saved .minio.sys could not be put back: %w", err)
	}
	if err := infraupg.RestoreFiles(e.minioPaths()); err != nil {
		return fmt.Errorf("the old files could not be put back: %w", err)
	}
	if err := e.minioStartOld(ctx, j); err != nil {
		return err
	}
	j.Outcome = "rolled_back"
	return e.minioSetPhase(j, infraupg.MinioRolledBack, "Depo eski sürümde çalışıyor; kaydedilen .minio.sys geri kondu (yeni sürümün yazdığı dizin "+aside+" olarak saklandı).",
		"The store runs the old version; the saved .minio.sys was put back (the directory the new version wrote is kept as "+aside+").")
}

func sanitizeRunID(id string) string {
	return regexp.MustCompile(`[^A-Za-z0-9._-]`).ReplaceAllString(id, "_")
}

// minioApply performs the action of the recovery table for the journal's phase and moves the journal to the phase that follows.
func (e *Engine) minioApply(ctx context.Context, j *infraupg.MinioJournal, d infraupg.MinioDecision) error {
	closeAs := func(outcome string) error {
		j.Outcome = outcome
		return e.minioSetPhase(j, d.Next, d.TR, d.EN)
	}
	switch d.Action {
	case infraupg.MinioActNone:
		if d.Next != j.Phase {
			return closeAs("nothing_changed")
		}
		return nil
	case infraupg.MinioActStartOld:
		if err := e.minioStartOld(ctx, j); err != nil {
			return err
		}
		return closeAs("nothing_changed")
	case infraupg.MinioActStartOldDropSnapshot:
		if minioSnapshotOK(j) {
			_ = os.RemoveAll(j.Snapshot)
		}
		if err := e.minioStartOld(ctx, j); err != nil {
			return err
		}
		return closeAs("nothing_changed")
	case infraupg.MinioActRestoreOld:
		if err := infraupg.RestoreFiles(e.minioPaths()); err != nil {
			return err
		}
		if err := e.minioStartOld(ctx, j); err != nil {
			return err
		}
		return closeAs("nothing_changed")
	case infraupg.MinioActStartNew:
		if err := e.minioStartNew(ctx, j); err != nil {
			return err
		}
		return e.minioSetPhase(j, d.Next, d.TR, d.EN)
	case infraupg.MinioActKeepNew:
		if r, ok := e.minioContainer(ctx); !ok || !r.Running() {
			if err := e.minioStartNew(ctx, j); err != nil {
				return err
			}
		}
		return e.minioSetPhase(j, d.Next, d.TR, d.EN)
	case infraupg.MinioActRepeatRollback:
		return e.minioRollback(ctx, j)
	}
	return nil
}

// recoverMinio runs at start of the update service: the decision table of infraupg.MinioRecovery for the phase the journal names. It waits for the daemon
// (after a power loss it may come up after this service) and takes the run lock, so that no infrastructure run starts in the middle of it.
func (e *Engine) recoverMinio(ctx context.Context) {
	if e.Store == nil {
		return
	}
	j, ok := e.loadMinioJournal()
	if !ok || !j.Phase.Open() {
		return
	}
	d := infraupg.MinioRecovery(j.Phase)
	log.Printf("[updater] MinIO swap journal found in phase %q: %s", j.Phase, d.Action)
	var lock *RunLock
	for i := 0; i < 60; i++ {
		l, err := e.Store.LockRun()
		if err == nil {
			lock = l
			break
		}
		if ctx.Err() != nil {
			return
		}
		sleepCtx(ctx, 5*time.Second)
	}
	if lock == nil {
		log.Printf("[updater] MinIO swap recovery: the run lock stayed busy; it is retried at the next start")
		return
	}
	defer lock.Unlock()
	var err error
	for i := 0; i < 24; i++ { // the daemon may not be up yet after a reboot
		if _, err = e.Docker.Ping(ctx); err == nil {
			break
		}
		sleepCtx(ctx, 5*time.Second)
	}
	if err != nil {
		log.Printf("[updater] MinIO swap recovery: the container daemon does not answer: %v", err)
		return
	}
	j, _ = e.loadMinioJournal() // the journal may have moved while the lock was awaited
	if !j.Phase.Open() {
		return
	}
	if err := e.minioApply(ctx, &j, infraupg.MinioRecovery(j.Phase)); err != nil {
		log.Printf("[updater] MinIO swap recovery failed in phase %q: %v", j.Phase, err)
		_ = e.minioSetPhase(&j, j.Phase, "Kurtarma tamamlanamadı: "+err.Error(), "The recovery did not complete: "+err.Error())
		return
	}
	log.Printf("[updater] MinIO swap recovery done: phase %q", j.Phase)
}

// ---- the calls of the control plane ----

// MinioRunView is what GET /v1/infra/minio/run answers: what the control plane needs to know to take its part.
type MinioRunView struct {
	// Active: a swap is unfinished (the journal is open, or a driver is waiting).
	Active bool `json:"active"`
	// Waiting: the driver has prepared everything and waits for the control plane (hold, inventory, then POST swap).
	Waiting bool `json:"waiting"`
	// Busy: a swap or a rollback is executing on the host right now.
	Busy         bool                   `json:"busy"`
	SuiteRunning bool                   `json:"suite_running"`
	Journal      *infraupg.MinioJournal `json:"journal,omitempty"`
}

// MinioRun reports the state of the swap (read-only; counts as contact from the control plane).
func (e *Engine) MinioRun() MinioRunView {
	v := MinioRunView{SuiteRunning: e.infraRunning()}
	e.minio.mu.Lock()
	v.Busy = e.minio.busy
	own := e.minio.prep != nil
	e.minio.contact = time.Now()
	e.minio.mu.Unlock()
	if j, ok := e.loadMinioJournal(); ok {
		v.Journal = &j
		v.Active = j.Phase.Open()
		v.Waiting = j.Phase == infraupg.MinioWaiting && own
	}
	return v
}

func (e *Engine) minioCall(runID string, allowed ...infraupg.MinioPhase) (*infraupg.MinioJournal, error) {
	j, ok := e.loadMinioJournal()
	if !ok || j.RunID != runID || e.minio.busy {
		return nil, ErrMinioState
	}
	for _, p := range allowed {
		if j.Phase == p {
			return &j, nil
		}
	}
	return nil, ErrMinioState
}

// MinioSwap starts the host phases (the control plane holds the writers and has the inventory). It answers at once; the control plane watches GET run.
func (e *Engine) MinioSwap(runID string) error {
	e.minio.mu.Lock()
	j, err := e.minioCall(runID, infraupg.MinioWaiting)
	if err != nil || e.minio.prep == nil {
		e.minio.mu.Unlock()
		return ErrMinioState
	}
	prep := e.minio.prep
	e.minio.busy, e.minio.contact = true, time.Now()
	e.minio.mu.Unlock()
	go func() {
		defer func() { e.minio.mu.Lock(); e.minio.busy = false; e.minio.mu.Unlock() }()
		e.minioSwapWork(e.rootCtx, j, prep)
	}()
	return nil
}

// MinioRollback takes the way back (the control plane's gate failed, or it could not prove the gate and decided so).
func (e *Engine) MinioRollback(runID string) error {
	e.minio.mu.Lock()
	j, err := e.minioCall(runID, infraupg.MinioSwapped, infraupg.MinioRollingBack)
	if err != nil {
		e.minio.mu.Unlock()
		return err
	}
	e.minio.busy, e.minio.contact = true, time.Now()
	e.minio.mu.Unlock()
	go func() {
		defer func() { e.minio.mu.Lock(); e.minio.busy = false; e.minio.mu.Unlock() }()
		if err := e.minioRollback(e.rootCtx, j); err != nil {
			log.Printf("[updater] MinIO rollback failed: %v", err)
			_ = e.minioSetPhase(j, infraupg.MinioRollingBack, "Geri dönüş tamamlanamadı: "+err.Error(), "The rollback did not complete: "+err.Error())
		}
	}()
	return nil
}

// MinioProgress shows a step of the control plane's part on the checklist of the run.
func (e *Engine) MinioProgress(runID, key, state, tr, en string) error {
	e.minio.mu.Lock()
	sub := e.minio.sub
	e.minio.contact = time.Now()
	e.minio.mu.Unlock()
	j, ok := e.loadMinioJournal()
	if sub == nil || !ok || j.RunID != runID {
		return ErrMinioState
	}
	switch state {
	case "running", "done", "failed", "skipped":
	default:
		return ErrMinioState
	}
	known := false
	for _, s := range minioSteps {
		known = known || s.Key == key
	}
	if !known {
		return ErrMinioState
	}
	e.setStep(sub, key, state, tr, en, true, infraupg.Text{TR: key, EN: key})
	return nil
}

// MinioFinish is the control plane's last word. committed: the gate passed, the probes passed, the check was requested (phase swapped -> done). rolled_back: the
// journal must already say so. unverified / failed: the step ends as a failure; from "swapped" the journal is closed (the store runs the new version), from any
// other open phase it stays open for the recovery.
func (e *Engine) MinioFinish(runID, outcome, tr, en string) error {
	e.minio.mu.Lock()
	defer e.minio.mu.Unlock()
	j, ok := e.loadMinioJournal()
	if !ok || j.RunID != runID || e.minio.busy {
		return ErrMinioState
	}
	switch outcome {
	case "committed", "unverified", "failed":
		if j.Phase == infraupg.MinioSwapped {
			j.Phase, j.Outcome, j.Detail, j.DetailEN = infraupg.MinioDone, outcome, tr, en
			return e.saveMinioJournal(&j)
		}
		if j.Phase == infraupg.MinioWaiting && outcome == "failed" {
			// the control plane could not take its part (hold, inventory): nothing was touched, the step ends and the journal closes
			j.Phase, j.Outcome, j.Detail, j.DetailEN = infraupg.MinioAborted, "nothing_changed", tr, en
			return e.saveMinioJournal(&j)
		}
		if outcome == "committed" || !j.Phase.Open() {
			return ErrMinioState
		}
		e.minio.final = &minioFinal{Outcome: outcome, TR: tr, EN: en}
		return nil
	case "rolled_back":
		if j.Phase != infraupg.MinioRolledBack {
			return ErrMinioState
		}
		j.Detail, j.DetailEN = tr, en
		return e.saveMinioJournal(&j)
	}
	return ErrMinioState
}

// minioSwapWork is the host half of the swap: stop, copy .minio.sys, define, start, wait. A failure up to the definition puts the host back as it was (the new
// image cannot have opened the data directory); from the start on the way back is the rollback with the saved copy.
func (e *Engine) minioSwapWork(ctx context.Context, j *infraupg.MinioJournal, prep *minioPrep) {
	began := time.Now()
	e.minioStep("stop", "running", "", "")
	giveUp := func(step string, err error, act infraupg.MinioAction, next infraupg.MinioPhase, tr, en string) {
		e.minioStep(step, "failed", err.Error(), err.Error())
		d := infraupg.MinioDecision{Action: act, Next: next, TR: tr + " (" + err.Error() + ")", EN: en + " (" + err.Error() + ")"}
		if aerr := e.minioApply(ctx, j, d); aerr != nil {
			log.Printf("[updater] MinIO swap: the way back after a failure in %s failed: %v", step, aerr)
			_ = e.minioSetPhase(j, j.Phase, "Değişim "+step+" adımında başarısız oldu ve geri dönüş tamamlanamadı: "+aerr.Error()+"; depo durdurulmuş olabilir, güncelleme servisi yeniden başlayınca kurtarma çalışır",
				"The swap failed in "+step+" and the way back did not complete: "+aerr.Error()+"; the store may be stopped, the recovery runs when the update service starts again")
		}
	}
	// stop
	if err := e.minioSetPhase(j, infraupg.MinioStopping, "", ""); err != nil {
		e.minioStep("stop", "failed", err.Error(), err.Error())
		return
	}
	r, ok := e.minioContainer(ctx)
	if !ok {
		giveUp("stop", errors.New("the MinIO container does not exist"), infraupg.MinioActStartOld, infraupg.MinioAborted, "Depo konteyneri yok; hiçbir şey değiştirilmedi", "The store container does not exist; nothing was changed")
		return
	}
	if err := e.Docker.Stop(ctx, r.ID, infraMinioStopGrace); err != nil {
		giveUp("stop", err, infraupg.MinioActStartOld, infraupg.MinioAborted, "Depo durdurulamadı; hiçbir şey değiştirilmedi, depo eski sürümle yeniden başlatıldı", "The store could not be stopped; nothing was changed, the store was started again on the old version")
		return
	}
	e.minioStep("stop", "done", "", "")
	// snapshot
	j.Snapshot = j.DataDir + ".minio-sys-before-" + time.Now().UTC().Format("20060102T150405Z")
	e.minioStep("snapshot", "running", j.Snapshot, j.Snapshot)
	if err := e.minioSetPhase(j, infraupg.MinioSnapshotting, "", ""); err != nil {
		e.minioStep("snapshot", "failed", err.Error(), err.Error())
		return
	}
	if err := e.copyTree(ctx, filepath.Join(j.DataDir, ".minio.sys"), j.Snapshot); err != nil {
		giveUp("snapshot", err, infraupg.MinioActStartOldDropSnapshot, infraupg.MinioAborted, ".minio.sys kopyalanamadı; hiçbir şey değiştirilmedi, depo eski sürümle yeniden başlatıldı", ".minio.sys could not be copied; nothing was changed, the store was started again on the old version")
		return
	}
	if err := e.minioSetPhase(j, infraupg.MinioSnapshotted, "", ""); err != nil {
		e.minioStep("snapshot", "failed", err.Error(), err.Error())
		return
	}
	e.minioStep("snapshot", "done", j.Snapshot, j.Snapshot)
	// define
	e.minioStep("define", "running", "", "")
	if err := e.minioSetPhase(j, infraupg.MinioDefined, "", ""); err != nil {
		e.minioStep("define", "failed", err.Error(), err.Error())
		return
	}
	derr := e.minioWriteFiles(prep.compose, prep.env)
	if derr == nil {
		derr = e.Docker.ConfigCheck(ctx, nil)
	}
	if derr != nil {
		giveUp("define", derr, infraupg.MinioActRestoreOld, infraupg.MinioAborted, "Yeni tanım yazılamadı ya da doğrulanamadı; eski dosyalar geri kondu, depo eski sürümle yeniden başlatıldı", "The new definition could not be written or validated; the old files were put back and the store was started again on the old version")
		return
	}
	e.minioStep("define", "done", "", "")
	// start
	e.minioStep("start", "running", "", "")
	if err := e.minioSetPhase(j, infraupg.MinioStarting, "", ""); err != nil {
		e.minioStep("start", "failed", err.Error(), err.Error())
		return
	}
	serr := e.Docker.Recreate(ctx, minioService, map[string]string{"MINIO_IMAGE": j.NewImage})
	if serr == nil {
		serr = e.minioWaitHealthy(ctx)
	}
	if serr != nil {
		// the new image may have opened the data directory: the way back is the exact one, with the saved copy
		e.minioStep("start", "failed", serr.Error(), serr.Error())
		if rerr := e.minioRollback(ctx, j); rerr != nil {
			log.Printf("[updater] MinIO swap: the rollback after a failed start failed: %v", rerr)
			_ = e.minioSetPhase(j, infraupg.MinioRollingBack, "Yeni sürüm başlamadı ("+serr.Error()+") ve geri dönüş tamamlanamadı: "+rerr.Error(),
				"The new version did not start ("+serr.Error()+") and the rollback did not complete: "+rerr.Error())
		}
		return
	}
	e.minio.mu.Lock()
	e.minio.outage = time.Since(began)
	e.minio.mu.Unlock()
	_ = e.minioSetPhase(j, infraupg.MinioSwapped, "Depo yeni sürümde çalışıyor; kapı sonucu bekleniyor.", "The store runs the new version; the gate result is awaited.")
	e.minioStep("start", "done", infraupg.MinIOTargetLabel, infraupg.MinIOTargetLabel)
}

func (e *Engine) minioStep(key, state, tr, en string) {
	e.minio.mu.Lock()
	sub := e.minio.sub
	e.minio.mu.Unlock()
	if sub != nil {
		e.setStep(sub, key, state, tr, en, tr != "" || en != "", infraupg.Text{TR: key, EN: key})
	}
}

// minioBuiltLocallyText is what the screen and the step say when the image is built on this server: no signed archive was found (the update channel did not supply it and no offline
// package archive is staged).
func minioBuiltLocallyText() infraupg.Text {
	h := infraupg.StageHint(infraupg.MinIOTargetRef)
	return infraupg.Text{
		TR: "UYARI: imzalı imaj arşivi bulunamadı (ne güncelleme kanalından indirilebildi ne de kurulum dizininde var); MinIO imajı bu sunucuda deploy/minio/Containerfile'dan DERLENİR. Derleme her seferinde aynı baytları vermez: bu imajın imzalı bir kimliği yoktur (tarif imzalı sürümün parçasıdır ve girdileri sabitlenmiştir, ancak sonuç sürümün kaydındaki imaj değildir). İmzalı imaj için: " + h.TR,
		EN: "WARNING: no signed image archive was found (the update channel could not supply it and none is staged in the install directory); the MinIO image is BUILT on this server from deploy/minio/Containerfile. A build does not give the same bytes every time: this image has no signed identity (the recipe is part of the signed release and its inputs are pinned, but the result is not the image of the release's record). For the signed image: " + h.EN,
	}
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package infraupg

import (
	"archive/tar"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"strings"
	"time"
)

// MinIO on a single server (the local "minio" compose profile): the pure part of the update step (docs/plans/INFRA_UPGRADE_MECHANISM.md, 5.8.1).
// What lives here runs on the Mac and is unit tested: which compose definition is recognised and how it becomes the definition a fresh 2.0.141 install
// carries, the edit of .env, the texts of the refusals, and the decision table for a run that was cut short (power loss, restart of the update service).

// ---- the compose definition ----

// legacyMinioBlock and legacyMinioInitBlock are the two service blocks of docker-compose.yml as 2.0.138 - 2.0.140 installed them (verified with git: the
// blocks of v2.0.138, v2.0.139 and v2.0.140 are identical apart from the image tag), normalised by normMinioBlock (comments, blank lines and the
// -qs<N> suffix of the image line are not part of the shape). Everything an administrator could have edited by hand makes the block differ and the step
// refuse ("customised"): it never overwrites a definition it does not know.
const legacyMinioBlock = `  minio:
    profiles: ["minio"]
    restart: unless-stopped
    image: ${MINIO_IMAGE:-qubesight/minio:RELEASE.2025-10-15T17-29-55Z-qsN}
    build:
      context: ./deploy/minio
      dockerfile: Containerfile
    container_name: ${COMPOSE_PROJECT_NAME:-qubesight}_minio
    logging: *default-logging
    command: server /data --console-address ":9001"
    environment:
      MINIO_ROOT_USER: "${MINIO_ROOT_USER:-qubesight}"
      MINIO_ROOT_PASSWORD: "${MINIO_ROOT_PASSWORD:?run ./install.sh first, it creates .env and secrets/}"
    ports:
      - "${BIND_ADMIN:-127.0.0.1}:${MINIO_S3_PORT:-9000}:9000" # S3 API
      - "${BIND_ADMIN:-127.0.0.1}:${MINIO_CONSOLE_PORT:-9001}:9001" # Web UI
    volumes:
      - ${QUBESIGHT_DATA_DIR:-.}/minio_data:/data
    healthcheck:
      test: ["CMD", "curl", "-fsS", "http://127.0.0.1:9000/minio/health/live"]
      interval: 5s
      timeout: 3s
      retries: 20
      start_period: 5s
    deploy:
      resources:
        limits:
          cpus: "0.5"
          memory: 512M`

const legacyMinioInitBlock = `  minio-init:
    profiles: ["minio"]
    image: ${MINIO_MC_IMAGE:-qubesight/minio:RELEASE.2025-10-15T17-29-55Z-qsN}
    depends_on:
      minio:
        condition: service_healthy
    environment:
      MINIO_ROOT_USER: "${MINIO_ROOT_USER:-qubesight}"
      MINIO_ROOT_PASSWORD: "${MINIO_ROOT_PASSWORD:?run ./install.sh first, it creates .env and secrets/}"
    entrypoint: >
      sh -c "
      until mc alias set qube http://minio:9000 \"$$MINIO_ROOT_USER\" \"$$MINIO_ROOT_PASSWORD\"; do echo 'waiting for minio...'; sleep 2; done;
      mc mb --ignore-existing qube/qubesight-logs;
      echo 'MinIO bucket qubesight-logs ready';
      "
    restart: "no"`

var qsSuffixRe = regexp.MustCompile(`-qs[0-9]+`)

// normMinioBlock reduces a service block to its shape: no comment lines, no blank lines, no trailing blanks, the qs build number of an image line replaced.
func normMinioBlock(block string) string {
	var out []string
	for _, l := range strings.Split(block, "\n") {
		l = strings.TrimRight(l, " \t\r")
		if t := strings.TrimSpace(l); t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		if strings.Contains(l, "image:") {
			l = qsSuffixRe.ReplaceAllString(l, "-qsN")
		}
		out = append(out, l)
	}
	return strings.Join(out, "\n")
}

// MinioShape says which definition of the local MinIO service an installed compose file carries.
type MinioShape string

const (
	// MinioShapeLegacy: the 2.0.138 - 2.0.140 definition (Console on port 9001, `--console-address`).
	MinioShapeLegacy MinioShape = "legacy"
	// MinioShapeCurrent: the definition of this release (no Console, MINIO_BROWSER=off).
	MinioShapeCurrent MinioShape = "current"
)

// Errors of the rendering.
var (
	// ErrMinioCustomised: the installed minio / minio-init definition is neither the 2.0.140 nor this release's; nothing is written.
	ErrMinioCustomised = errors.New("the minio definition in docker-compose.yml is not one this update knows")
	// ErrMinioNoReleaseBlock: the release compose file handed over has no usable minio definition (no Console flag, MINIO_BROWSER=off required).
	ErrMinioNoReleaseBlock = errors.New("this release's minio definition is not available")
)

// MinioRender is the result of RenderLocalMinioCompose.
type MinioRender struct {
	Compose string     // the file to write (equal to the input when nothing changes)
	Shape   MinioShape // what the installed file carried
	Changed bool
}

// RenderLocalMinioCompose turns an installed compose file into the one a fresh install of this release carries, for the two services of the local store
// (minio and minio-init) only: their blocks are replaced by the blocks of the release compose file, every other line stays byte-identical. The installed
// blocks must be a shape this update knows (2.0.140's, or this release's already), otherwise ErrMinioCustomised.
func RenderLocalMinioCompose(installed, release string) (MinioRender, error) {
	rel, relInit, err := releaseMinioBlocks(release)
	if err != nil {
		return MinioRender{}, err
	}
	cur, err := ServiceBlockText(installed, "minio")
	if err != nil {
		return MinioRender{}, ErrMinioCustomised
	}
	curInit, err := ServiceBlockText(installed, "minio-init")
	if err != nil {
		return MinioRender{}, ErrMinioCustomised
	}
	nc, ni := normMinioBlock(cur), normMinioBlock(curInit)
	switch {
	case nc == normMinioBlock(rel) && ni == normMinioBlock(relInit):
		return MinioRender{Compose: installed, Shape: MinioShapeCurrent}, nil
	case nc == legacyMinioBlock && ni == legacyMinioInitBlock:
		next, err := ReplaceServiceBlock(installed, "minio", release)
		if err != nil {
			return MinioRender{}, err
		}
		if next, err = ReplaceServiceBlock(next, "minio-init", release); err != nil {
			return MinioRender{}, err
		}
		return MinioRender{Compose: next, Shape: MinioShapeLegacy, Changed: next != installed}, nil
	}
	return MinioRender{}, ErrMinioCustomised
}

// releaseMinioBlocks reads and checks the release's two blocks.
func releaseMinioBlocks(release string) (minio, init string, err error) {
	minio, e1 := ServiceBlockText(release, "minio")
	init, e2 := ServiceBlockText(release, "minio-init")
	if e1 != nil || e2 != nil || strings.Contains(minio, "console-address") || strings.Contains(minio, ":9001") || !strings.Contains(minio, `MINIO_BROWSER: "off"`) ||
		!strings.Contains(minio, MinIOTargetRepo+":") || !strings.Contains(init, MinIOTargetRepo+":") {
		return "", "", ErrMinioNoReleaseBlock
	}
	return minio, init, nil
}

// MinioConsoleOn reports whether a service block still publishes the web Console (the flag or the port line).
func MinioConsoleOn(block string) bool {
	return strings.Contains(block, "console-address") || strings.Contains(block, ":9001")
}

// ---- .env ----

// MinioTargetRepo is the repository of the product's own MinIO image.
const MinIOTargetRepo = "qubesight/minio"

var minioImageRe = regexp.MustCompile(`^qubesight/minio:RELEASE\.2025-10-15T17-29-55Z-qs([0-9]+)$`)

// MinioImageKnown reports whether a MINIO_IMAGE / MINIO_MC_IMAGE value of .env is one the update may replace: unset, or one of the product's own builds of
// the 2025-10-15 release (-qs1 .. -qs4: the same data format). Anything else (the product's 2024 build, a user supplied image) is refused: the step cannot
// know what it carries and install.sh leaves it alone as well.
func MinioImageKnown(v string) bool {
	// Podman reports the fully qualified name of a container ("docker.io/qubesight/minio:..."): the same image (MinioLabel and the compare of the update service
	// drop the prefix as well; found on AWS, Rocky 9 + Podman: the MinIO row was "not runnable: minio_unknown_format")
	v = strings.TrimPrefix(strings.TrimSpace(v), "docker.io/")
	return v == "" || minioImageRe.MatchString(v)
}

// EnvValue returns the value of a key of .env text (the last occurrence wins, like docker compose; quotes are removed) and whether it is set.
func EnvValue(env, key string) (string, bool) {
	val, ok := "", false
	for _, l := range strings.Split(env, "\n") {
		if rest, found := strings.CutPrefix(strings.TrimRight(l, "\r"), key+"="); found {
			val, ok = strings.Trim(strings.TrimSpace(rest), `"'`), true
		}
	}
	return val, ok
}

// SetEnvKeys sets keys in .env text and changes nothing else: order, comments, blank lines and the other keys stay byte-identical. A key that is present
// has every occurrence rewritten to KEY=value (install.sh writes the same form); a key that is absent is left absent unless add is set (the compose default
// applies then). It returns the new text and the keys it changed.
func SetEnvKeys(env string, kv map[string]string, add bool) (string, []string) {
	lines := strings.Split(env, "\n")
	changed := map[string]bool{}
	seen := map[string]bool{}
	for i, l := range lines {
		for k, v := range kv {
			if strings.HasPrefix(strings.TrimRight(l, "\r"), k+"=") {
				seen[k] = true
				want := k + "=" + v
				if strings.TrimRight(l, "\r") != want {
					lines[i] = want
					changed[k] = true
				}
			}
		}
	}
	out := strings.Join(lines, "\n")
	if add {
		for k, v := range kv {
			if !seen[k] {
				if out != "" && !strings.HasSuffix(out, "\n") {
					out += "\n"
				}
				out += k + "=" + v + "\n"
				changed[k] = true
			}
		}
	}
	var keys []string
	for k := range changed {
		keys = append(keys, k)
	}
	sortStrings(keys)
	return out, keys
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// MinioLabel turns an image reference of the product's MinIO into the label the screen shows ("RELEASE.2025-10-15 qs1"); another reference is shown as is.
func MinioLabel(ref string) string {
	ref = strings.TrimPrefix(strings.TrimSpace(ref), "docker.io/")
	if m := minioImageRe.FindStringSubmatch(ref); m != nil {
		return "RELEASE.2025-10-15 qs" + m[1]
	}
	return ref
}

// ---- the journal and the recovery table ----

// MinioPhase is the point a local MinIO swap has reached. The update service writes the journal BEFORE it enters a phase, so after any cut the journal names
// the last phase that may have started.
type MinioPhase string

const (
	MinioWaiting      MinioPhase = "waiting"      // prepared, waiting for the control plane (writers held, inventory taken); nothing on the host was changed
	MinioStopping     MinioPhase = "stopping"     // the store is being stopped
	MinioSnapshotting MinioPhase = "snapshotting" // .minio.sys is being copied (a partial copy may exist)
	MinioSnapshotted  MinioPhase = "snapshotted"  // the copy is complete
	MinioDefined      MinioPhase = "defined"      // the new definition is being written (each file is replaced atomically: old or new)
	MinioStarting     MinioPhase = "starting"     // the new image is being started: it may have opened the data directory
	MinioSwapped      MinioPhase = "swapped"      // the new image runs and is healthy; the control plane decides: gate, then commit or rollback
	MinioRollingBack  MinioPhase = "rolling_back" // the way back is being taken (every command of it can be repeated)
	MinioDone         MinioPhase = "done"         // terminal: committed on the new image
	MinioRolledBack   MinioPhase = "rolled_back"  // terminal: back on the old image
	MinioAborted      MinioPhase = "aborted"      // terminal: nothing was changed
)

// Open reports whether a journal in this phase still needs somebody (the run, the control plane, or the recovery at start).
func (p MinioPhase) Open() bool {
	switch p {
	case "", MinioDone, MinioRolledBack, MinioAborted:
		return false
	}
	return true
}

// MinioJournal is the persisted record of the swap (file infra-minio-run.json of the update service, mode 0600).
type MinioJournal struct {
	RunID       string     `json:"run_id"`
	Phase       MinioPhase `json:"phase"`
	Operator    string     `json:"operator,omitempty"`
	StartedAt   time.Time  `json:"started_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
	DataDir     string     `json:"data_dir"`           // the host path of the container's /data (read from the container's mounts, never derived from a name)
	Snapshot    string     `json:"snapshot,omitempty"` // the .minio.sys copy
	OldImageID  string     `json:"old_image_id"`       // the old image, addressed by ID for the way back (a tag may point elsewhere)
	OldImageRef string     `json:"old_image_ref"`      // the reference the old container was created with
	NewImage    string     `json:"new_image"`          // the target reference
	NewImageID  string     `json:"new_image_id,omitempty"`
	Container   string     `json:"container,omitempty"` // the store's container name (informational)
	Outcome     string     `json:"outcome,omitempty"`   // terminal phases: committed | rolled_back | unverified | failed | nothing_changed
	Detail      string     `json:"detail,omitempty"`
	DetailEN    string     `json:"detail_en,omitempty"`
}

// MinioAction is what the recovery does for a phase.
type MinioAction string

const (
	// MinioActNone: nothing to do (a terminal phase).
	MinioActNone MinioAction = "none"
	// MinioActStartOld: nothing on the host changed; the store may be stopped: start it with the old, unchanged files.
	MinioActStartOld MinioAction = "start_old"
	// MinioActStartOldDropSnapshot: as above, and the (possibly partial) copy is removed: it is trusted only once `snapshotted` is journalled.
	MinioActStartOldDropSnapshot MinioAction = "start_old_drop_snapshot"
	// MinioActRestoreOld: the files may be new or old: put both back from the *.qs-prev copies, start the old image (the new one cannot have opened the data).
	MinioActRestoreOld MinioAction = "restore_old"
	// MinioActStartNew: the new image may have opened the data: there is no automatic way back (it would lose what the new process wrote); start it.
	MinioActStartNew MinioAction = "start_new"
	// MinioActKeepNew: the new image runs; make sure it is up and leave the decision to the control plane.
	MinioActKeepNew MinioAction = "keep_new"
	// MinioActRepeatRollback: take the way back again (all its commands are idempotent; the copy is never deleted before the commit).
	MinioActRepeatRollback MinioAction = "repeat_rollback"
)

// MinioDecision is the recovery for one phase.
type MinioDecision struct {
	Action MinioAction
	// Next is the phase the journal gets when the action succeeded (the same phase when the control plane still has to decide).
	Next MinioPhase
	TR   string
	EN   string
}

// MinioRecovery is the decision table of the update service at start (docs/plans/INFRA_UPGRADE_MECHANISM.md 5.8.1, section F). On Docker a container
// that was stopped with `docker stop` stays stopped across a reboot (a restart policy does not revive it), so a cut between stopping and starting leaves
// the store DOWN until this runs.
func MinioRecovery(p MinioPhase) MinioDecision {
	switch p {
	case MinioWaiting:
		return MinioDecision{MinioActNone, MinioAborted, "Güncelleme servisi yeniden başladı; MinIO'ya dokunulmamıştı.", "The update service restarted; the store had not been touched."}
	case MinioStopping:
		return MinioDecision{MinioActStartOld, MinioAborted, "Kesinti depo durdurulurken oldu; dosyalar değişmemişti. Depo eski sürümle yeniden başlatıldı.", "The cut came while the store was being stopped; the files were unchanged. The store was started again on the old version."}
	case MinioSnapshotting, MinioSnapshotted:
		return MinioDecision{MinioActStartOldDropSnapshot, MinioAborted, "Kesinti .minio.sys kopyalanırken oldu; dosyalar değişmemişti. Depo eski sürümle yeniden başlatıldı, yarım kopya silindi.", "The cut came while .minio.sys was being copied; the files were unchanged. The store was started again on the old version and the partial copy was removed."}
	case MinioDefined:
		return MinioDecision{MinioActRestoreOld, MinioAborted, "Kesinti yeni tanım yazılırken oldu; yeni sürüm veri dizinini henüz açmamıştı. Eski dosyalar geri kondu ve depo eski sürümle başlatıldı.", "The cut came while the new definition was being written; the new version had not opened the data directory. The old files were put back and the store was started on the old version."}
	case MinioStarting:
		return MinioDecision{MinioActStartNew, MinioSwapped, "Kesinti yeni sürüm başlatılırken oldu; yeni sürüm veri dizinini açmış olabilir, otomatik geri dönüş yok. Depo yeni sürümle başlatıldı; kapıyı denetim düzlemi yeniden çalıştırır.", "The cut came while the new version was being started; it may have opened the data directory, so there is no automatic way back. The store was started on the new version; the control plane runs the gate again."}
	case MinioSwapped:
		return MinioDecision{MinioActKeepNew, MinioSwapped, "Depo yeni sürümde çalışıyor; kapı sonucu bekleniyor.", "The store runs the new version; the gate result is awaited."}
	case MinioRollingBack:
		return MinioDecision{MinioActRepeatRollback, MinioRolledBack, "Kesinti geri dönüş sırasında oldu; geri dönüş yinelendi.", "The cut came during the rollback; the rollback was repeated."}
	}
	return MinioDecision{Action: MinioActNone, Next: p}
}

// ---- texts ----

// MinioLocalBlockText is the refusal text of the local-store step (codes of the update service and of the control plane).
func MinioLocalBlockText(code, detail string) Text {
	switch code {
	case "minio_not_running":
		return Text{TR: "MinIO konteyneri çalışmıyor; yükseltme çalışan depoyla karşılaştırma yapar. Önce eski sürümle ayağa kaldırın (docker compose up -d minio)", EN: "The MinIO container is not running; the upgrade compares against the running store. Bring it up on the old version first (docker compose up -d minio)"}
	case "minio_customised":
		return Text{TR: "docker-compose.yml'deki minio tanımı bu güncellemenin bildiği biçimde değil (elle değiştirilmiş); dosyanıza dokunulmadı. Elle yol: kurulum paketinin install.sh'ını yeniden çalıştırın, ardından control-plane -cold-vault-check --text", EN: "The minio definition in docker-compose.yml is not a shape this update knows (edited by hand); your file was not touched. By hand: re-run install.sh of the package, then control-plane -cold-vault-check --text"}
	case "minio_env_image":
		return Text{TR: ".env'deki MinIO imajı (" + detail + ") ürünün kendi yapısı değil; ne taşıdığı bilinemez, dokunulmadı", EN: "The MinIO image in .env (" + detail + ") is not one of the product's own builds; what it carries cannot be known, so it was not touched"}
	case "minio_data_path":
		return Text{TR: "MinIO veri dizini güncelleme servisince görülemiyor ya da beklenen düzende değil (" + detail + "): .minio.sys kopyası alınamayacağından adım hiçbir şeye dokunmaz. Veri dizinini kurulum dizininin altına alın ya da elle yolu izleyin", EN: "The MinIO data directory is not visible to the update service or not in the expected layout (" + detail + "): the .minio.sys copy could not be taken, so the step touches nothing. Put the data directory under the install directory or follow the manual path"}
	case "minio_no_image":
		h := StageHint(MinIOTargetRef)
		return Text{TR: "Yeni MinIO imajı (" + MinIOTargetRef + ") bu sunucuda yok. MinIO'nun hiçbir kayıt defterinde yayımlı imajı yoktur: kaynakları sürümün imzalı arşividir (güncelleme kanalından indirilir; kanal kapalıysa ya da erişilemiyorsa çevrimdışı paketten yüklenir). " + h.TR + "; imajın kimliği imzalı kayıtla doğrulanır. Son çare: sunucu Docker Hub ve GitHub'a erişebiliyorsa güncelleme yeniden başlatıldığında imaj deploy/minio/Containerfile'dan derlenir (imzalı kimliği olmayan yerel derleme; ekran bunu açıkça söyler)", EN: "The new MinIO image (" + MinIOTargetRef + ") is not on this server. No registry publishes a MinIO image of ours: its sources are the signed archive of the release (downloaded from the update channel; loaded from the offline package when the channel is switched off or cannot be reached). " + h.EN + "; the image's ID is verified against the signed record. Last resort: when the server can reach Docker Hub and GitHub, starting the update again builds the image from deploy/minio/Containerfile (a local build without a signed identity; the screen says so)"}
	case "minio_cold_other":
		return Text{TR: "Bu MinIO soğuk katmanın kilitli deposu değil (soğuk katman yerel MinIO'yu göstermiyor); kapı yanlış depoyu sınardı. Elle yol: install.sh'ı yeniden çalıştırın", EN: "This MinIO is not the locked store of the cold tier (the cold tier does not point at the local MinIO); the gate would test the wrong store. By hand: re-run install.sh"}
	case "minio_restore":
		return Text{TR: "Bir Guardium geri yüklemesi sürüyor: kilitli depo yükseltmesi sonra yapılır", EN: "A Guardium restore is running: the locked-store upgrade is done afterwards"}
	case "minio_busy":
		return Text{TR: "Depoya yazabilen bir iş sürüyor (" + detail + "): bitmesini bekleyin", EN: "A job that can write to the store is running (" + detail + "): wait until it finishes"}
	case "minio_journal_open":
		return Text{TR: "Yarım kalmış bir MinIO değişimi var (" + detail + "): önce o tamamlanmalı; denetim düzlemi kaydı sürdürür, birkaç dakika sonra yeniden bakın", EN: "An unfinished MinIO swap exists (" + detail + "): it must be completed first; the control plane resumes the record, look again in a few minutes"}
	case "minio_external":
		return Text{TR: "MinIO bu kurulumun dışında çalışıyor (" + detail + "); QubeSight onu güncellemez", EN: "MinIO runs outside this installation (" + detail + "); QubeSight does not update it"}
	case "minio_no_release":
		return Text{TR: "Bu sürümün MinIO tanımı (sürümün docker-compose.yml dosyası) alınamadı; önce uygulamayı 2.0.141'e güncelleyin", EN: "This release's MinIO definition (the release's docker-compose.yml) is not available; update the application to 2.0.141 first"}
	case "minio_unknown_format":
		return Text{TR: "MinIO veri dizini bu yapının biçiminde değil (.minio.sys yok ya da imaj 2025-10-15 sürümünden eski): adım hiçbir şeye dokunmaz. Elle yol: install.sh'ı yeniden çalıştırın", EN: "The MinIO data directory is not in this build's format (.minio.sys is missing or the image is older than 2025-10-15): the step touches nothing. By hand: re-run install.sh"}
	}
	return Text{TR: "MinIO: " + code + " " + detail, EN: "MinIO: " + code + " " + detail}
}

// ReadTarRepoTags returns the names (RepoTags) a `docker save` archive carries, read from its manifest.json without loading it. The product's own MinIO
// has no row in images.lock, so an archive is matched by the name it carries (and its SHA-256 against SHA256SUMS, checked by the update service).
func ReadTarRepoTags(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	r, err := maybeGunzip(f)
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil, errors.New("not an image archive (no manifest.json)")
		}
		if err != nil {
			return nil, err
		}
		if strings.TrimPrefix(h.Name, "./") != "manifest.json" {
			continue
		}
		b, err := io.ReadAll(io.LimitReader(tr, 4<<20))
		if err != nil {
			return nil, err
		}
		var m []struct {
			RepoTags []string `json:"RepoTags"`
		}
		if err := json.Unmarshal(b, &m); err != nil || len(m) != 1 {
			return nil, errors.New("the archive must hold exactly one image")
		}
		return m[0].RepoTags, nil
	}
}

// SHA256SumOf finds the checksum of a file name in the text of a SHA256SUMS file ("<hex>  <name>" lines, as sha256sum writes them).
func SHA256SumOf(sums, name string) (string, bool) {
	for _, l := range strings.Split(sums, "\n") {
		f := strings.Fields(l)
		if len(f) == 2 && len(f[0]) == 64 && strings.TrimPrefix(f[1], "*") == name {
			return strings.ToLower(f[0]), true
		}
	}
	return "", false
}

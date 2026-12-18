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
)

// helpersDriver moves the two helper images of a single server: the alpine image of the one-shot service data-init and the Guardium-restore database (service restore-mysql, compose
// profile "restore"). Both are stateless: the host's docker-compose.yml names them, a signed patch never rewrites that file (ServicePolicy lists only the product's own services), so an
// installation that was patched from 2.0.140 keeps the old references until this step edits those two image lines (the same edit-and-keep-.qs-prev method as the other single-server
// steps). The restore database holds a scratch copy that every restore rebuilds from the archive; the step is refused while it has an active job.
type helpersDriver struct{ e *Engine }

func (d *helpersDriver) id() infraupg.ServiceID { return infraupg.SvcHelpers }

var helpersSteps = []InfraStep{
	{Key: "check", TR: "Compose tanımını ve geri yükleme veritabanının durumunu oku", EN: "Read the compose definition and the state of the restore database", State: "pending"},
	{Key: "image", TR: "Yeni yardımcı imajlarını hazırla ve doğrula", EN: "Prepare and verify the new helper images", State: "pending"},
	{Key: "write", TR: "Yeni imaj satırlarını yaz (yalnız image satırları) ve projeyi doğrula", EN: "Write the new image lines (the image lines only) and validate the project", State: "pending"},
	{Key: "recreate", TR: "Geri yükleme veritabanını yeniden oluştur (varsa)", EN: "Recreate the restore database (if present)", State: "pending"},
	{Key: "verify", TR: "Doğrula: geri yükleme veritabanı yanıt veriyor", EN: "Verify: the restore database answers", State: "pending"},
}

func (d *helpersDriver) steps() []InfraStep { return append([]InfraStep(nil), helpersSteps...) }

var infraHelpersWait = 2 * time.Minute

type helpersData struct {
	initBehind, restoreBehind bool
	initSupply                imgSupply
	restoreSupply             ownSupply
}

func (d *helpersDriver) probe(ctx context.Context, req InfraRequest) (infraupg.State, any) {
	e := d.e
	st := infraupg.State{ID: infraupg.SvcHelpers, Present: true, Target: infraupg.HelpersTargetLabel}
	content, err := os.ReadFile(e.installPath(infraComposeFile))
	if err != nil {
		st.Present = false
		return st, nil
	}
	text := string(content)
	var hd helpersData
	var running []string
	line := func(service, target string) (cur string, present, literal bool) {
		if _, serr := infraupg.ServiceBlockText(text, service); serr != nil {
			return "", false, false
		}
		_, old, serr := infraupg.SetComposeServiceImage(text, service, target)
		return old, true, serr == nil
	}
	initCur, initPresent, initLit := line("data-init", infraupg.InitHelperRef)
	resCur, resPresent, resLit := line("restore-mysql", infraupg.RestoreDBTargetRef)
	if !initPresent && !resPresent {
		st.Present = false
		return st, nil
	}
	if initPresent {
		running = append(running, shortImage(initCur))
		hd.initBehind = initLit && !sameImageRef(initCur, infraupg.InitHelperRef)
	}
	if resPresent {
		running = append(running, shortImage(resCur))
		hd.restoreBehind = resLit && !sameImageRef(resCur, infraupg.RestoreDBTargetRef)
		// The compose file is text: it can name the derived helper while the container still runs the vendor MySQL (the release compose was copied over it). The container the
		// restore database runs in decides together with the file. (data-init is a one-shot container whose stopped copy is not recreated by an unchanged file: not judged here.)
		if reps, rerr := e.Docker.Replicas(ctx, "restore-mysql"); rerr == nil && len(reps) > 0 && reps[0].Image != "" && resLit {
			if !sameImageRef(reps[0].Image, infraupg.RestoreDBTargetRef) {
				hd.restoreBehind = true
				running[len(running)-1] = shortImage(reps[0].Image)
			}
		}
	}
	st.Running, st.Known = strings.Join(running, ", "), true
	st.Behind = hd.initBehind || hd.restoreBehind
	if !st.Behind {
		return st, hd
	}
	if (initPresent && !initLit) || (resPresent && !resLit) {
		name := "data-init"
		if resPresent && !resLit {
			name = "restore-mysql"
		}
		st.Blocks = append(st.Blocks, blockOf(infraupg.HelpersBlockText("compose_not_ours", name), "", "compose_not_ours", name))
	}
	if hd.initBehind {
		var serr error
		if hd.initSupply, serr = e.imgProbe(ctx, infraupg.InitHelperRef); serr != nil || hd.initSupply.Source == "missing" {
			st.Blocks = append(st.Blocks, blockOf(infraupg.HelpersBlockText("no_image", infraupg.InitHelperRef), "", "no_image", infraupg.InitHelperRef))
		}
		st.Image = hd.initSupply.Source
	}
	if hd.restoreBehind {
		hd.restoreSupply = e.ownProbeFor(ctx, req, infraupg.RestoreDBTargetRef)
		// The row names the image that needs a delivery of its own: the restore helper's archive (staged, or still to be downloaded from the update channel) outranks the
		// alpine pull of the init helper. Downloading it at the start moves the row from "channel" to "tar", which the plan hash treats as one plan; if the row fell back to
		// the init helper's "pull" instead, the start would answer "the state changed after the preview" for a plan the administrator confirmed.
		switch hd.restoreSupply.Source {
		case "channel":
			st.Image, st.ImageRef = "channel", infraupg.RestoreDBTargetRef
		case "tar":
			st.Image = "tar"
		}
		st.Blocks = append(st.Blocks, ownBlock(hd.restoreSupply, func(c, dt string) infraupg.Text { return infraupg.HelpersBlockText(c, dt) }, infraupg.RestoreDBTargetRef)...)
	}
	st.Notes = []infraupg.Text{{
		TR: "Yalnız compose dosyasındaki iki image satırı değişir (eskisi .qs-prev olarak kalır); geri yükleme veritabanı varsa yeniden oluşturulur. Hiçbir veri hacmine ve diğer servislere dokunulmaz.",
		EN: "Only two image lines of the compose file change (the old file stays as .qs-prev); the restore database, if present, is recreated. No data volume and no other service is touched.",
	}}
	return st, hd
}

// restoreBusy: the restore database has a non-idle session of a client (a restore is replaying an archive). An unreadable answer counts as busy: the step is refused rather than guessed.
func (e *Engine) restoreBusy(ctx context.Context, id string) bool {
	out, err := e.Docker.Exec(ctx, id, "sh", "-c",
		`mysql -uroot -p"$MYSQL_ROOT_PASSWORD" -N -B -e "SELECT COUNT(*) FROM information_schema.processlist WHERE command <> 'Sleep' AND user NOT IN ('system user','event_scheduler') AND id <> CONNECTION_ID()" 2>/dev/null`)
	if err != nil {
		return true
	}
	return strings.TrimSpace(out) != "0"
}

func (d *helpersDriver) run(ctx context.Context, sub *InfraRun, data any, req InfraRequest) (infraOutcome, error) {
	e := d.e
	hd, _ := data.(helpersData)
	path := e.installPath(infraComposeFile)
	fail := func(step string, err error, rolled bool, tr, en string) (infraOutcome, error) {
		e.infraStep(sub, step, "failed", "")
		return infraOutcome{}, &svcFail{RolledBack: rolled, Err: err, TR: tr, EN: en}
	}
	e.infraStep(sub, "check", "running", "")
	cur, err := os.ReadFile(path)
	if err != nil {
		return fail("check", err, false, "docker-compose.yml okunamadı; hiçbir şey değiştirilmedi", "docker-compose.yml could not be read; nothing was changed")
	}
	next := string(cur)
	if hd.initBehind {
		if next, _, err = infraupg.SetComposeServiceImage(next, "data-init", infraupg.InitHelperRef); err != nil {
			return fail("check", err, false, "data-init tanımı güncellenemedi; hiçbir şey değiştirilmedi", "The data-init definition cannot be updated; nothing was changed")
		}
	}
	var resRep *Replica
	if hd.restoreBehind {
		if next, _, err = infraupg.SetComposeServiceImage(next, "restore-mysql", infraupg.RestoreDBTargetRef); err != nil {
			return fail("check", err, false, "restore-mysql tanımı güncellenemedi; hiçbir şey değiştirilmedi", "The restore-mysql definition cannot be updated; nothing was changed")
		}
		if reps, rerr := e.Docker.Replicas(ctx, "restore-mysql"); rerr == nil && len(reps) > 0 {
			resRep = &reps[0]
			if resRep.Running() && e.restoreBusy(ctx, resRep.ID) {
				t := infraupg.HelpersBlockText("restore_running", "")
				return fail("check", errors.New("restore running"), false, t.TR+"; hiçbir şey değiştirilmedi", t.EN+"; nothing was changed")
			}
		}
	}
	e.infraStep(sub, "check", "done", "")
	e.infraStep(sub, "image", "running", "")
	if hd.initBehind {
		if err := e.imgDeliver(ctx, hd.initSupply); err != nil {
			return fail("image", err, false, fmt.Sprintf("alpine yardımcı imajı hazırlanamadı (%v); hiçbir şey değiştirilmedi", err), fmt.Sprintf("The alpine helper image could not be prepared (%v); nothing was changed", err))
		}
	}
	if hd.restoreBehind {
		if err := e.ownDeliver(ctx, hd.restoreSupply); err != nil {
			return fail("image", err, false, fmt.Sprintf("restore-db imajı hazırlanamadı (%v); hiçbir şey değiştirilmedi", err), fmt.Sprintf("The restore-db image could not be prepared (%v); nothing was changed", err))
		}
	}
	e.infraStep(sub, "image", "done", "")
	e.infraStep(sub, "write", "running", "")
	if err := infraupg.BackupFiles([]string{path}); err != nil {
		return fail("write", err, false, "docker-compose.yml yedeklenemedi; hiçbir şey değiştirilmedi", "docker-compose.yml could not be backed up; nothing was changed")
	}
	if err := atomicWritePreserving(path, []byte(next), 0o644); err != nil {
		return fail("write", err, false, "docker-compose.yml yazılamadı; hiçbir şey değiştirilmedi", "docker-compose.yml could not be written; nothing was changed")
	}
	if err := e.Docker.ConfigCheck(ctx, nil); err != nil {
		_ = infraupg.RestoreFiles([]string{path})
		return fail("write", err, true, fmt.Sprintf("Düzenlenen compose dosyası doğrulanamadı (%v); eski dosya geri kondu", err), fmt.Sprintf("The edited compose file does not validate (%v); the old file was put back", err))
	}
	e.infraStep(sub, "write", "done", "")
	start := time.Now()
	if hd.restoreBehind && resRep != nil {
		e.infraStep(sub, "recreate", "running", "")
		if err := e.Docker.Recreate(ctx, "restore-mysql", nil); err != nil {
			_ = infraupg.RestoreFiles([]string{path})
			_ = e.Docker.Recreate(context.WithoutCancel(ctx), "restore-mysql", nil)
			return fail("recreate", err, true, fmt.Sprintf("Geri yükleme veritabanı yeniden oluşturulamadı (%v); eski tanım geri kondu", err), fmt.Sprintf("The restore database could not be recreated (%v); the old definition was put back", err))
		}
		e.infraStep(sub, "recreate", "done", "")
		e.infraStep(sub, "verify", "running", "")
		err := infraWait(ctx, infraHelpersWait, func() (bool, string) {
			reps, rerr := e.Docker.Replicas(ctx, "restore-mysql")
			if rerr != nil || len(reps) == 0 || !reps[0].Ready() {
				return false, "the restore database is not healthy yet"
			}
			return true, ""
		})
		if err != nil {
			_ = infraupg.RestoreFiles([]string{path})
			_ = e.Docker.Recreate(context.WithoutCancel(ctx), "restore-mysql", nil)
			e.infraStep(sub, "verify", "failed", "")
			return infraOutcome{}, &svcFail{RolledBack: true, Err: err,
				TR: fmt.Sprintf("Yeni geri yükleme veritabanı sağlıklı gelmedi (%v); eski tanım geri kondu", err),
				EN: fmt.Sprintf("The new restore database did not come up healthy (%v); the old definition was put back", err)}
		}
		e.infraStep(sub, "verify", "done", "")
	} else {
		e.infraStep(sub, "recreate", "done", "not present")
		e.infraStep(sub, "verify", "done", "")
	}
	return infraOutcome{Outage: time.Since(start)}, nil
}

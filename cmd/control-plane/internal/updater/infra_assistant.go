// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/infraupg"
)

// assistantDriver brings the assistant service (the local language model server) to the start script of this release ("wrapper 4": model.gguf handling and
// watching of .model-generation, wrapper 3 added the context size and the memory limit; wrapper 4 adds the death record and the automatic step-down of the context after two kills). The start script lives in the assistant block of docker-compose.yml on the host and a patch replaces images only, so an
// install made with 2.0.140 keeps the old one. The driver does what `./install.sh --update-assistant` does: it replaces that one block with the release's,
// validates the project, recreates only the assistant service and waits for the new script's state line. No data path runs through the assistant.
type assistantDriver struct{ e *Engine }

func (d *assistantDriver) id() infraupg.ServiceID { return infraupg.SvcAssistant }

const (
	assistantStateFile = "/var/lib/qubesight/models/.assistant-node"
	assistantWrapper   = 4
)

var infraAssistantWait = 2 * time.Minute

var assistantSteps = []InfraStep{
	{Key: "check", TR: "Compose tanımını ve yeni başlatma betiğini denetle", EN: "Check the compose definition and the new start script", State: "pending"},
	{Key: "write", TR: "Yeni asistan tanımını yaz (yalnız assistant bloğu) ve projeyi doğrula", EN: "Write the new assistant definition (the assistant block only) and validate the project", State: "pending"},
	{Key: "recreate", TR: "Yalnız asistan servisini yeniden oluştur", EN: "Recreate the assistant service only", State: "pending"},
	{Key: "verify", TR: "Yeni betiğin durum satırını doğrula (wrapper=4)", EN: "Verify the new script's state line (wrapper=4)", State: "pending"},
}

func (d *assistantDriver) steps() []InfraStep { return append([]InfraStep(nil), assistantSteps...) }

var wrapperRe = regexp.MustCompile(`\bwrapper=(\d+)\b`)

// wrapperOf reads the generation from the state file the start script writes (an old script writes the file without the field).
func wrapperOf(state string) int {
	if m := wrapperRe.FindStringSubmatch(state); m != nil {
		n := 0
		fmt.Sscanf(m[1], "%d", &n)
		return n
	}
	return 1
}

type asstData struct{ release string }

func (d *assistantDriver) probe(ctx context.Context, req InfraRequest) (infraupg.State, any) {
	e := d.e
	st := infraupg.State{ID: infraupg.SvcAssistant, Present: true, Target: "wrapper 4"}
	reps, err := e.Docker.Replicas(ctx, "assistant")
	if err != nil || len(reps) == 0 {
		st.Present = false // the assistant is not turned on in this installation
		return st, nil
	}
	rep := reps[0]
	compose, cerr := os.ReadFile(e.installPath(infraComposeFile))
	block, berr := infraupg.ServiceBlockText(string(compose), "assistant")
	fileNew := cerr == nil && berr == nil && strings.Contains(block, "wrapper=4")
	run := 0
	if rep.Running() {
		if out, err := e.Docker.Exec(ctx, rep.ID, "cat", assistantStateFile); err == nil && strings.TrimSpace(out) != "" {
			run = wrapperOf(out)
		}
	}
	if run > 0 {
		st.Known, st.Running = true, fmt.Sprintf("wrapper %d", run)
	} else if fileNew {
		st.Running = "wrapper 4 (file)"
	}
	st.Behind = (run > 0 && run < assistantWrapper) || (run == 0 && cerr == nil && berr == nil && !fileNew)
	if !st.Behind {
		return st, nil
	}
	st.Notes = []infraupg.Text{{
		TR: "Yalnız asistan servisi yeniden oluşturulur (yaklaşık bir dakika; veri, ayarlar ve diğer konteynerler değişmez, model aynen yanıt vermeyi sürdürür). docker-compose.yml'deki assistant bloğu bu sürümün bloğuyla değiştirilir; bu blokta elle yaptığınız değişiklikler korunmaz (önceki dosya docker-compose.yml.qs-prev olarak saklanır).",
		EN: "Only the assistant service is recreated (about a minute; data, settings and the other containers do not change, the model keeps answering). The assistant block of docker-compose.yml is replaced by this release's block; edits you made inside that block are not kept (the previous file is kept as docker-compose.yml.qs-prev)."}}
	add := func(code, detail string) {
		t := infraupg.AssistantBlockText(code, detail)
		st.Blocks = append(st.Blocks, blockOf(t, "", code, detail))
	}
	data := asstData{}
	if cerr != nil || berr != nil {
		add("block_not_ours", "docker-compose.yml")
		return st, data
	}
	if !fileNew && !strings.Contains(block, "llama-server") {
		add("block_not_ours", "llama-server")
	}
	if !fileNew && len(req.ConfigFiles) > 0 {
		if rel, err := infraupg.ServiceBlockText(req.ConfigFiles[infraComposeFile], "assistant"); err != nil || !strings.Contains(rel, "wrapper=4") || !strings.Contains(rel, "llama-server") {
			add("no_release_block", "")
		} else {
			data.release = req.ConfigFiles[infraComposeFile]
		}
	}
	return st, data
}

func (d *assistantDriver) run(ctx context.Context, sub *InfraRun, data any, req InfraRequest) (infraOutcome, error) {
	e := d.e
	ad, _ := data.(asstData)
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
	block, berr := infraupg.ServiceBlockText(string(cur), "assistant")
	if berr != nil {
		return fail("check", berr, false, "assistant tanımı docker-compose.yml'de bulunamadı; hiçbir şey değiştirilmedi", "The assistant definition was not found in docker-compose.yml; nothing was changed")
	}
	next := string(cur)
	changed := false
	if !strings.Contains(block, "wrapper=4") {
		if ad.release == "" {
			return fail("check", errors.New("no release block"), false, "Bu sürümün asistan tanımı alınamadı; hiçbir şey değiştirilmedi", "This release's assistant definition is not available; nothing was changed")
		}
		if next, err = infraupg.ReplaceServiceBlock(string(cur), "assistant", ad.release); err != nil {
			return fail("check", err, false, "Yeni asistan tanımı yerleştirilemedi; hiçbir şey değiştirilmedi", "The new assistant definition could not be placed; nothing was changed")
		}
		changed = true
	}
	e.infraStep(sub, "check", "done", "")
	e.infraStep(sub, "write", "running", "")
	if changed {
		if err := infraupg.BackupFiles([]string{path}); err != nil {
			return fail("write", err, false, "docker-compose.yml yedeklenemedi; hiçbir şey değiştirilmedi", "docker-compose.yml could not be backed up; nothing was changed")
		}
		if err := atomicWritePreserving(path, []byte(next), 0o644); err != nil {
			return fail("write", err, false, "docker-compose.yml yazılamadı; hiçbir şey değiştirilmedi", "docker-compose.yml could not be written; nothing was changed")
		}
		if err := e.Docker.ConfigCheck(ctx, nil); err != nil {
			_ = infraupg.RestoreFiles([]string{path})
			return fail("write", err, true, fmt.Sprintf("Düzenlenen compose dosyası doğrulanamadı; eski dosya geri kondu, hiçbir şey değiştirilmedi. (%v)", err),
				fmt.Sprintf("The edited compose file does not validate; the old file was put back and nothing was changed. (%v)", err))
		}
	}
	e.infraStep(sub, "write", "done", "")
	e.infraStep(sub, "recreate", "running", "")
	start := time.Now()
	if err := e.Docker.Recreate(ctx, "assistant", nil); err != nil {
		if changed {
			_ = infraupg.RestoreFiles([]string{path})
			_ = e.Docker.Recreate(ctx, "assistant", nil)
		}
		return fail("recreate", err, changed, fmt.Sprintf("Asistan yeniden oluşturulamadı (%v); eski tanım geri kondu", err), fmt.Sprintf("The assistant could not be recreated (%v); the old definition was put back", err))
	}
	e.infraStep(sub, "recreate", "done", "")
	e.infraStep(sub, "verify", "running", "")
	err = infraWait(ctx, infraAssistantWait, func() (bool, string) {
		reps, err := e.Docker.Replicas(ctx, "assistant")
		if err != nil || len(reps) == 0 || !reps[0].Running() {
			return false, "the assistant container is not running"
		}
		out, err := e.Docker.Exec(ctx, reps[0].ID, "cat", assistantStateFile)
		if err != nil {
			return false, err.Error()
		}
		return wrapperOf(out) >= assistantWrapper, "the state line does not carry wrapper=4 yet"
	})
	oc := infraOutcome{Outage: time.Since(start)}
	if err != nil {
		if changed {
			_ = infraupg.RestoreFiles([]string{path})
			_ = e.Docker.Recreate(context.WithoutCancel(ctx), "assistant", nil)
		}
		e.infraStep(sub, "verify", "failed", "")
		return oc, &svcFail{RolledBack: changed, Err: err,
			TR: fmt.Sprintf("Yeni asistan betiğinin durum satırı görünmedi (%v); eski tanım geri kondu. Bakın: docker compose logs --tail=80 assistant", err),
			EN: fmt.Sprintf("The new assistant script's state line did not appear (%v); the old definition was put back. See: docker compose logs --tail=80 assistant", err)}
	}
	e.infraStep(sub, "verify", "done", "")
	return oc, nil
}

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
	"slices"
	"sync/atomic"
	"time"

	"github.com/qubesight/control-plane/internal/infraupg"
	"github.com/qubesight/control-plane/internal/rpupgrade"
)

// The unattended continuation of an interrupted Redpanda job (2.0.141 AWS single-door test, runs 4a/4b, observation O2). A crash of the update service, a host
// reboot or an engine restart in the middle of the job left the outside Kafka port closed to every sender until somebody started the job again by hand; only the
// updater log said so. Intake must not depend on somebody looking: when the update service starts and finds an unfinished Redpanda job whose intake is down (the door
// record, or Vector stopped), it continues that job itself, from the saved step, with the confirmation the interrupted run was started with.
//
//   - Before the commit point (the new broker has not been opened to senders) a failing continuation is rolled back like any failed job: the old broker on its
//     original bind, Vector running.
//   - Past it (resume-input failed) going back would lose events, so the step is repeated with backoff, a bounded number of times (rpupgrade.RunContinuing), and then
//     the job stops in a state whose text says plainly that the port is closed, that intake is stopped, and what to do.
//   - The number of automatic starts of one job is bounded too (a service that crashes at the same step every time must not loop): after rpAutoMaxStarts the job is left
//     to an operator and says so.
//   - Never two at once: the continuation holds the run lock like every infrastructure run, and while it is pending or running a start from the screen is refused with a
//     text of its own (ErrInfraAutoContinue).

const rpAutoMaxStarts = 3

// Timing of the unattended continuation (tests shorten it).
var (
	rpAutoLockPoll  = 5 * time.Second // the run lock may be held by a patch run that is finishing
	rpAutoLockTries = 60
	rpAutoPingPoll  = 5 * time.Second // the container engine may still be starting after a reboot
	rpAutoPingTries = 120
)

// ErrInfraAutoContinue: a start from the screen while the update service continues the interrupted job by itself.
var ErrInfraAutoContinue = errors.New("the update service is continuing the interrupted Redpanda job by itself")

// rpContinueRecord is written when a Redpanda job starts (infra_redpanda.go) and removed when the job ends (finished or rolled back). It carries what the
// continuation needs and the saved state does not: the confirmation the operator gave, the authentication script of the release the job was started with.
type rpContinueRecord struct {
	RunID     string   `json:"run_id"`
	Operator  string   `json:"operator,omitempty"`
	StartedAt string   `json:"started_at"`
	Confirm   []string `json:"confirm"`
	Script    string   `json:"script,omitempty"`
	// AutoStarts: how many times the update service has continued this job by itself. GaveUp: the last automatic continuation stopped past the commit point or ran
	// out of starts; only an operator continues it from now on (a manual start writes a new record).
	AutoStarts int  `json:"auto_starts,omitempty"`
	GaveUp     bool `json:"gave_up,omitempty"`
}

func (e *Engine) rpContinuePath() string { return filepath.Join(e.Store.Dir, "redpanda-continue.json") }

func (e *Engine) rpContinueLoad() (rpContinueRecord, bool) {
	var rec rpContinueRecord
	if e.Store == nil {
		return rec, false
	}
	b, err := os.ReadFile(e.rpContinuePath())
	if err != nil {
		return rec, false
	}
	if json.Unmarshal(b, &rec) != nil {
		return rpContinueRecord{}, false
	}
	return rec, true
}

func (e *Engine) rpContinueSave(rec rpContinueRecord) {
	if e.Store == nil {
		return
	}
	if err := writeJSON(e.rpContinuePath(), &rec, 0o600); err != nil {
		log.Printf("[updater] redpanda continuation: the record could not be written: %v", err)
	}
}

// rpJobEnded: the job finished or was rolled back: its saved state and its continuation record go.
func (e *Engine) rpJobEnded() {
	_ = os.Remove(e.rpStatePath())
	if err := os.Remove(e.rpContinuePath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("[updater] redpanda continuation: the record could not be removed: %v", err)
	}
}

// rpCommitRetryPolicy is the bound of the repeats past the commit point (tests set e.rpCommitRetry).
func (e *Engine) rpCommitRetryPolicy() rpupgrade.CommitRetry {
	if e.rpCommitRetry.Max > 0 || e.rpCommitRetry.Backoff != nil {
		return e.rpCommitRetry
	}
	return rpupgrade.DefaultCommitRetry
}

// ---- what the operator is told: the port is closed ----

// rpIntakeText says that log intake is down and why: the outside Kafka port is closed to senders (the door record), or only Vector is stopped.
func rpIntakeText(doorClosed, vectorDown bool) (infraupg.Text, bool) {
	switch {
	case doorClosed:
		return infraupg.Text{
			TR: "KAFKA PORTU GÖNDERENLERE KAPALI VE LOG GİRİŞİ DURDU: aracının dış Kafka portu yalnız 127.0.0.1'de yayınlı. Gönderenler olayları kendi tarafında tutar ve port açılınca gönderir; bu iş bitene dek port kendiliğinden açılmaz.",
			EN: "THE KAFKA PORT IS CLOSED TO SENDERS AND LOG INTAKE IS STOPPED: the broker's outside Kafka port is published on 127.0.0.1 only. Senders keep their events and send them when the port opens; it does not open by itself until this job ends."}, true
	case vectorDown:
		return infraupg.Text{
			TR: "VECTOR ÜZERİNDEN LOG GİRİŞİ DURDU: Vector çalışmıyor (Kafka portunun kendisi açık). Olaylar gönderenlerde bekler ve Vector başlayınca gönderilir.",
			EN: "LOG INTAKE THROUGH VECTOR IS STOPPED: Vector is not running (the Kafka port itself is open). Events wait at their senders and are sent after Vector starts."}, true
	}
	return infraupg.Text{}, false
}

// rpWhatToDo is the instruction that follows it.
var rpWhatToDo = infraupg.Text{
	TR: "Açmak için Ayarlar > Yama Yönetimi > “Altyapıyı güncelle” ekranından Redpanda işini yeniden başlatın: kayıtlı adımından sürer, portu açar ve Vector'ü başlatır.",
	EN: "To open it, start the Redpanda job again from \"Update infrastructure\" (Settings > Patch Management): it continues from its saved step, opens the port and starts Vector."}

// rpIntakeDown reads the facts: the door record, and a Vector of this installation that is not running while an unfinished Redpanda job exists.
func (e *Engine) rpIntakeDown(ctx context.Context) (doorClosed, vectorDown bool) {
	doorClosed = e.rpDoorMarked()
	if reps, err := e.infraReplicas(ctx, "vector"); err == nil && len(reps) > 0 {
		vectorDown = true
		for _, r := range reps {
			vectorDown = vectorDown && !r.Running()
		}
	}
	return
}

// withIntakeNote adds the sentence "the port is closed" (and what to do) to the end text of a job that failed, whatever the cause (observation O2). A job that left
// intake open adds nothing.
func (e *Engine) withIntakeNote(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer cancel()
	door, vec := e.rpIntakeDown(c)
	note, ok := rpIntakeText(door, vec)
	if !ok {
		return err
	}
	var f *svcFail
	if errors.As(err, &f) {
		if f.RolledBack { // the way back opened everything
			return err
		}
		cp := *f
		cp.TR, cp.EN = f.TR+" "+note.TR+" "+rpWhatToDo.TR, f.EN+" "+note.EN+" "+rpWhatToDo.EN
		return &cp
	}
	return &svcFail{Err: err, TR: err.Error() + " " + note.TR + " " + rpWhatToDo.TR, EN: err.Error() + " " + note.EN + " " + rpWhatToDo.EN}
}

// ---- the continuation ----

type rpAutoState struct{ active atomic.Bool }

// rpAutoEligible: an unfinished job of this plan is saved and the update service may continue it by itself.
func (e *Engine) rpAutoEligible() bool {
	if e.Store == nil || e.Cfg.ExternalInfra["redpanda"] != "" {
		return false
	}
	st, ok, _ := (rpStore{e.rpStatePath()}).Load()
	if !ok || st.RolledBack || st.Fingerprint != rpupgrade.Fingerprint(infraupg.RedpandaTargetRef, []string{rpNode}) {
		return false
	}
	if rec, have := e.rpContinueLoad(); have && (rec.GaveUp || rec.AutoStarts >= rpAutoMaxStarts) {
		return false
	}
	return true
}

// rpAutoInit runs in the constructor, before anything else can start a job: it marks the continuation as pending so that a start from the screen is refused from the
// first moment on.
func (e *Engine) rpAutoInit() {
	if e.rpAutoEligible() {
		e.rpAuto.active.Store(true)
	}
}

func (e *Engine) rpAutoActive() bool { return e.rpAuto.active.Load() }

// rpAutoContinue is the goroutine of the start: take the run lock, wait for the engine, look at intake, and continue the job as a run of its own.
func (e *Engine) rpAutoContinue(ctx context.Context) {
	launched := false
	defer func() {
		if !launched {
			e.rpAuto.active.Store(false)
		}
	}()
	var lock *RunLock
	for i := 0; i < rpAutoLockTries; i++ {
		l, err := e.Store.LockRun()
		if err == nil {
			lock = l
			break
		}
		if ctx.Err() != nil {
			return
		}
		sleepCtx(ctx, rpAutoLockPoll)
	}
	if lock == nil {
		log.Printf("[updater] redpanda continuation: the run lock stayed busy; it is tried again at the next start")
		return
	}
	defer func() {
		if !launched {
			lock.Unlock()
		}
	}()
	pinged := false
	for i := 0; i < rpAutoPingTries; i++ {
		if _, err := e.Docker.Ping(ctx); err == nil {
			pinged = true
			break
		}
		if ctx.Err() != nil {
			return
		}
		sleepCtx(ctx, rpAutoPingPoll)
	}
	if !pinged {
		log.Printf("[updater] redpanda continuation: the container engine did not answer; it is tried again at the next start")
		return
	}
	if !e.rpAutoEligible() { // closed by somebody while the lock was awaited
		return
	}
	door, vec := e.rpIntakeDown(ctx)
	if !door && !vec {
		log.Printf("[updater] redpanda continuation: an unfinished Redpanda job is saved but intake is not down (the port is open, Vector runs); it waits for its operator")
		return
	}
	rec, have := e.rpContinueLoad()
	rec.AutoStarts++
	if !have {
		rec.StartedAt = time.Now().UTC().Format(time.RFC3339)
	}
	e.rpContinueSave(rec)
	log.Printf("[updater] redpanda continuation: the update service continues the interrupted Redpanda job by itself (start %d of %d; the Kafka port is closed: %v, Vector stopped: %v)", rec.AutoStarts, rpAutoMaxStarts, door, vec)

	req := InfraRequest{Services: []string{string(infraupg.SvcRedpanda)}, Operator: "automatic", auto: true}
	if rec.Script != "" {
		req.ConfigFiles = map[string]string{"kafka-auth.sh": rec.Script}
	}
	ov, data := e.probeAll(ctx, req)
	e.suite.mu.Lock() // the screen and the standing notice read this overview while the run goes on: it carries the "port is closed" alert
	e.suite.ov, e.suite.at = &ov, time.Now()
	e.suite.mu.Unlock()
	row, found := infraupg.Row{}, false
	for _, r := range ov.Rows {
		if r.ID == infraupg.SvcRedpanda {
			row, found = r, true
		}
	}
	if have && found {
		for _, c := range row.Confirm {
			if !slices.Contains(rec.Confirm, c) { // the job now needs a confirmation the interrupted run was not given: an operator decides
				e.rpAutoStop(rec, door, vec, InfraText{
					TR: "Kayıtlı onay bu işin bugünkü onaylarını karşılamıyor (" + c + ").",
					EN: "The saved confirmation does not cover what this job needs now (" + c + ")."})
				return
			}
		}
	}
	req.Confirm = row.Confirm
	order, blocks := selection(ov, req)
	if len(order) != 1 || len(blocks) > 0 {
		var why InfraText
		for _, b := range blocks {
			why.TR, why.EN = why.TR+" "+b.Reason, why.EN+" "+b.ReasonEN
		}
		if len(blocks) == 0 {
			why = InfraText{TR: "iş şu an sürdürülebilir görünmüyor.", EN: "the job does not look continuable right now."}
		}
		e.rpAutoStop(rec, door, vec, why)
		return
	}
	e.startRun(lock, order, data, req, e.rpAutoDone)
	launched = true
}

func (e *Engine) rpAutoDone() { e.rpAuto.active.Store(false) }

// rpAutoStop: the continuation cannot be started. The job is left to an operator and the screen says so, with the port closed and what to do.
func (e *Engine) rpAutoStop(rec rpContinueRecord, door, vec bool, why InfraText) {
	rec.GaveUp = true
	e.rpContinueSave(rec)
	note, _ := rpIntakeText(door, vec)
	tr := "Güncelleme servisi yarım kalan Redpanda işini kendiliğinden sürdüremedi: " + why.TR + " " + note.TR + " " + rpWhatToDo.TR
	en := "The update service could not continue the interrupted Redpanda job by itself: " + why.EN + " " + note.EN + " " + rpWhatToDo.EN
	now := time.Now().UTC().Format(time.RFC3339)
	run := &InfraRun{ID: "i-" + time.Now().UTC().Format("20060102150405"), Service: "suite", Operator: "automatic", State: "failed", Error: tr, ErrorEN: en, StartedAt: now, FinishedAt: now,
		Services: []InfraSvcRun{{ID: string(infraupg.SvcRedpanda), State: "failed", Error: tr, ErrorEN: en, StartedAt: now, FinishedAt: now, Steps: (&redpandaDriver{e}).steps()}}}
	e.saveInfraRun(run)
	e.infraInvalidate()
	log.Printf("[updater] redpanda continuation: not started: %s", why.EN)
}

// rpAutoGaveUp is called by the driver when a continuation ended past the commit point: only an operator continues it from here.
func (e *Engine) rpAutoGaveUp() {
	if rec, ok := e.rpContinueLoad(); ok {
		rec.GaveUp = true
		e.rpContinueSave(rec)
	}
}

// rpGaveUpText is the end text of an automatic continuation that stopped past the commit point.
func (e *Engine) rpGaveUpText(ctx context.Context, tries int, cause error) (tr, en string) {
	c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer cancel()
	door, vec := e.rpIntakeDown(c)
	note, ok := rpIntakeText(door, vec)
	if !ok {
		note = infraupg.Text{TR: "Log girişi açık görünüyor.", EN: "Log intake looks open."}
	}
	tr = fmt.Sprintf("Güncelleme servisi yarım kalan Redpanda işini kendiliğinden sürdürdü ama girişi yeniden açan adım %d denemede tamamlanamadı. Yeni aracı olayları kabul etmiş olabilir; geri dönüş yok, eski veri dizini silinmedi. %s %s Son hata: %v", tries, note.TR, rpWhatToDo.TR, cause)
	en = fmt.Sprintf("The update service continued the interrupted Redpanda job by itself, but the step that reopens intake did not succeed in %d tries. The new broker may already have accepted events, so there is no way back; the old data directory is kept. %s %s Last error: %v", tries, note.EN, rpWhatToDo.EN, cause)
	return
}

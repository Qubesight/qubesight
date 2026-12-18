// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/coldtier"
	"github.com/qubesight/control-plane/internal/infraupg"
	"github.com/qubesight/control-plane/internal/restoremode"
)

// The local MinIO of a single server in the "Update infrastructure" suite (docs/plans/INFRA_UPGRADE_MECHANISM.md 5.8.1): the control plane's half.
//
// The update service owns the run (lock, record, order, confirmations) and the host (compose file, .env, the container, the data directory, the copy of
// .minio.sys). It cannot do the gate: that needs the S3 credentials of the store, which only this process has. So the step is a hand-off: the update service
// prepares and waits (its journal says "waiting"); this job
//
//	1. writes the DURABLE hold of the cold-store writers (restoremode.ColdHold, lease, renewed every minute) - before anything else, because the session lock
//	   of step 2 dies with its PostgreSQL connection while the update service goes on;
//	2. takes the cluster lock (waits for a running cold-tier round, up to ten minutes), takes the inventory before (every version, lock mode and date, legal
//	   hold, lock configuration, versioning), a sample of keys and their content digests, and keeps them in a file on the durable state volume;
//	3. tells the update service to swap (stop, copy .minio.sys, write the new definition, start) and watches it;
//	4. runs the gate against the new store; a failing gate calls the rollback of the update service (it puts the old image, the old files and the saved
//	   .minio.sys back) and compares the inventory again;
//	5. after the gate: the lock probe and the ClickHouse write/read probe; then the vault-check request, then the hold goes, then the verdict.
//
// ClickHouse's own writes. With a tiered S3 disk in ClickHouse's storage policy (storage.xml, installed when the cold tier is "add"ed to ClickHouse) ClickHouse
// writes to this store by itself, through no process of ours: moves and merges of cold parts. This job does not stop that: ClickHouse keeps no durable state
// about it to forget (a stopped move is only retried later), inserts land on the hot disk, so the outage costs reads of data that already moved to the store
// (answered with an error and retried by the client, not lost). The price is that the inventory after can hold versions the inventory before did not: with such a
// disk the gate runs with allowNew - EVERY version that existed before must still be identical (ID, ETag, size, lock mode and date, legal hold, the same lock
// configuration and versioning), only additional versions (ClickHouse's own new objects) are admitted. Without such a disk the gate is strict: any extra
// version is a difference. The disk is looked up in system.disks; a ClickHouse that cannot be asked counts as having one (the safe assumption: weaker diff
// direction only for NEW versions, never for old ones).

const (
	minioHoldBy         = "infra-update:minio"
	minioGateWait       = 10 * time.Minute // a running cold-tier round is waited for this long
	minioSwapWait       = 25 * time.Minute // the host half (stop, copy, start, wait) is awaited this long
	minioRollbackWait   = 20 * time.Minute
	minioHoldRenewEvery = time.Minute
)

// minioText is a message in both languages (everything the admin can read is).
type minioText struct{ TR, EN string }

func bi(tr, en string) minioText { return minioText{tr, en} }

// ---- the update service (token-authenticated, internal) ----

// minioRunView is what GET /v1/infra/minio/run of the update service answers.
type minioRunView struct {
	Active       bool                   `json:"active"`
	Waiting      bool                   `json:"waiting"`
	Busy         bool                   `json:"busy"`
	SuiteRunning bool                   `json:"suite_running"`
	Journal      *infraupg.MinioJournal `json:"journal,omitempty"`
}

type minioUpdater interface {
	run(ctx context.Context) (minioRunView, error)
	swap(ctx context.Context, runID string) error
	rollback(ctx context.Context, runID string) error
	progress(ctx context.Context, runID, key, state string, t minioText)
	finish(ctx context.Context, runID, outcome string, t minioText) error
}

type minioUpdaterHTTP struct{ p *patchAdmin }

func (u minioUpdaterHTTP) call(ctx context.Context, method, path string, body any) (int, []byte, error) {
	var rd io.Reader
	n := int64(-1)
	if body != nil {
		b, _ := json.Marshal(body)
		rd, n = bytes.NewReader(b), int64(len(b))
	}
	return u.p.do(ctx, method, path, rd, n, nil)
}

func (u minioUpdaterHTTP) run(ctx context.Context) (minioRunView, error) {
	var v minioRunView
	st, data, err := u.call(ctx, "GET", "/v1/infra/minio/run", nil)
	if err != nil {
		return v, err
	}
	if st != 200 {
		return v, fmt.Errorf("update service answered %d", st)
	}
	return v, json.Unmarshal(data, &v)
}

func (u minioUpdaterHTTP) post(ctx context.Context, path string, body map[string]string) error {
	st, _, err := u.call(ctx, "POST", path, body)
	if err != nil {
		return err
	}
	if st != 202 {
		return fmt.Errorf("update service answered %d", st)
	}
	return nil
}

func (u minioUpdaterHTTP) swap(ctx context.Context, id string) error {
	return u.post(ctx, "/v1/infra/minio/swap", map[string]string{"run_id": id})
}
func (u minioUpdaterHTTP) rollback(ctx context.Context, id string) error {
	return u.post(ctx, "/v1/infra/minio/rollback", map[string]string{"run_id": id})
}
func (u minioUpdaterHTTP) progress(ctx context.Context, id, key, state string, t minioText) {
	_ = u.post(ctx, "/v1/infra/minio/progress", map[string]string{"run_id": id, "key": key, "state": state, "tr": t.TR, "en": t.EN})
}
func (u minioUpdaterHTTP) finish(ctx context.Context, id, outcome string, t minioText) error {
	var err error
	for i := 0; i < 5; i++ { // the verdict must reach the update service; a short outage of it is waited out
		if err = u.post(ctx, "/v1/infra/minio/finish", map[string]string{"run_id": id, "outcome": outcome, "tr": t.TR, "en": t.EN}); err == nil || ctx.Err() != nil {
			return err
		}
		time.Sleep(3 * time.Second)
	}
	return err
}

// ---- the gate data, kept on the durable volume ----

// minioGate is what the gate compares against: the inventory before, the sample and its digests, and whether new versions are admitted.
type minioGate struct {
	Inv      coldtier.Inventory              `json:"inv"`
	Versions map[string]coldtier.VersionInfo `json:"versions"`
	Sample   []string                        `json:"sample"`
	Digests  map[string]string               `json:"digests"`
	AllowNew bool                            `json:"allow_new"`
}

func (g minioGate) inventory() coldtier.Inventory {
	inv := g.Inv
	inv.Versions = g.Versions
	return inv
}

func (j *minioLocalJob) gatePath(runID string) string {
	return filepath.Join(j.dir, "minio-gate-"+sanitizeFile(runID)+".json.gz")
}

func sanitizeFile(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.' {
			return r
		}
		return '_'
	}, s)
}

// saveGate writes the gate data atomically (0600) with its SHA-256 beside it; loadGate refuses a file that does not match its checksum.
func (j *minioLocalJob) saveGate(runID string, g minioGate) error {
	if err := os.MkdirAll(j.dir, 0o700); err != nil {
		return err
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if err := json.NewEncoder(zw).Encode(g); err != nil {
		return err
	}
	if err := zw.Close(); err != nil {
		return err
	}
	sum := sha256.Sum256(buf.Bytes())
	p := j.gatePath(runID)
	if err := writeFileSync(p, buf.Bytes()); err != nil {
		return err
	}
	return writeFileSync(p+".sha256", []byte(hex.EncodeToString(sum[:])+"\n"))
}

func writeFileSync(p string, b []byte) error {
	tmp := p + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

func (j *minioLocalJob) loadGate(runID string) (minioGate, bool) {
	p := j.gatePath(runID)
	raw, err := os.ReadFile(p)
	if err != nil {
		return minioGate{}, false
	}
	want, _ := os.ReadFile(p + ".sha256")
	sum := sha256.Sum256(raw)
	if strings.TrimSpace(string(want)) != hex.EncodeToString(sum[:]) {
		return minioGate{}, false
	}
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return minioGate{}, false
	}
	var g minioGate
	if json.NewDecoder(zr).Decode(&g) != nil || len(g.Versions) == 0 && g.Inv.Objects+g.Inv.Markers > 0 {
		return minioGate{}, false
	}
	return g, true
}

func (j *minioLocalJob) dropGate(runID string) {
	_ = os.Remove(j.gatePath(runID))
	_ = os.Remove(j.gatePath(runID) + ".sha256")
}

// ---- the job ----

// minioLocalJob is the control plane's part of one local MinIO swap. Everything that touches PostgreSQL, the store, ClickHouse or the update service is a
// field, so that the sequence can be tested without any of them.
type minioLocalJob struct {
	up  minioUpdater
	dir string // the durable state volume (SECRETS_DIR/infra-minio-gate)

	writeHold func(ctx context.Context, h restoremode.ColdHold, lease time.Duration) error
	readHold  func(ctx context.Context) (restoremode.ColdHold, error)
	clearHold func(ctx context.Context) error
	lock      func(ctx context.Context, wait time.Duration) (func(), error) // the cluster lock of the cold-tier round
	inventory func(ctx context.Context) (coldtier.Inventory, error)
	digests   func(ctx context.Context, keys []string) (map[string]string, error)
	verify    func(ctx context.Context, before coldtier.Inventory, sample []string, digests map[string]string, allowNew bool) (coldtier.Inventory, *gateFailure)
	commit    func(ctx context.Context) (stage string, err error)
	hasS3Disk func(ctx context.Context) bool
	vaultReq  func(ctx context.Context)
	// vaultNow runs the vault check at once and returns its one-line result (nil: only the request is made, as in the unit tests of the step order).
	vaultNow func(ctx context.Context) (tr, en string, err error)
	audit    func(outcome string, details map[string]any)

	// keeper stops the renewal of the hold that is running (and waits until it has ended); releaseHold calls it before the row is cleared
	keepMu sync.Mutex
	keeper func()

	poll        time.Duration
	gateWait    time.Duration
	swapWait    time.Duration
	rollbackMax time.Duration
	renewEvery  time.Duration
	lease       time.Duration
}

func (j *minioLocalJob) defaults() {
	if j.poll == 0 {
		j.poll = 3 * time.Second
	}
	if j.gateWait == 0 {
		j.gateWait = minioGateWait
	}
	if j.swapWait == 0 {
		j.swapWait = minioSwapWait
	}
	if j.rollbackMax == 0 {
		j.rollbackMax = minioRollbackWait
	}
	if j.renewEvery == 0 {
		j.renewEvery = minioHoldRenewEvery
	}
	if j.lease == 0 {
		j.lease = restoremode.DefaultColdHoldLease
	}
	if j.audit == nil {
		j.audit = func(string, map[string]any) {}
	}
}

func sleepOrDone(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// drive follows the swap of the update service until there is nothing left to do: it takes its part at the phases that need it and leaves the host's phases
// to the update service. It returns when the journal is closed and the suite run is over, or when ctx ends.
func (j *minioLocalJob) drive(ctx context.Context) {
	j.defaults()
	quiet := 0
	for ctx.Err() == nil {
		v, err := j.up.run(ctx)
		if err != nil {
			if !sleepOrDone(ctx, j.poll) {
				return
			}
			continue
		}
		switch {
		case !v.Active && !v.SuiteRunning:
			if quiet++; quiet >= 2 { // two quiet looks in a row: the run is over
				j.settle(ctx, v.Journal)
				return
			}
		case !v.Active:
			quiet = 0
			j.settle(ctx, v.Journal) // a previous run's journal that is closed but left a hold behind
		case v.Journal != nil && v.Journal.Phase == infraupg.MinioWaiting && v.Waiting:
			quiet = 0
			j.swapPart(ctx, *v.Journal)
		case v.Journal != nil && v.Journal.Phase == infraupg.MinioSwapped:
			quiet = 0
			j.resumeGate(ctx, *v.Journal)
		default:
			quiet = 0
		}
		if !sleepOrDone(ctx, j.poll) {
			return
		}
	}
}

// settle removes what a closed swap left behind: our hold row (never one somebody else wrote) and the gate file.
func (j *minioLocalJob) settle(ctx context.Context, jr *infraupg.MinioJournal) {
	if jr == nil || jr.Phase.Open() || j.readHold == nil {
		return
	}
	if h, err := j.readHold(ctx); err == nil && h.Active && h.By == minioHoldBy {
		_ = j.releaseHold(ctx)
	}
	j.dropGate(jr.RunID)
}

// holdKeeper keeps the durable hold valid: written now, renewed every renewEvery until stop is called. stop does NOT clear the row: the caller does that
// when the swap is settled, and a job that gives up on a broken store lets the lease end it.
func (j *minioLocalJob) holdKeeper(ctx context.Context, jr infraupg.MinioJournal) (stop func(), err error) {
	h := restoremode.ColdHold{By: minioHoldBy, Reason: "MinIO " + jr.NewImage + " (" + jr.RunID + ")"}
	if err := j.writeHold(ctx, h, j.lease); err != nil {
		return nil, err
	}
	done := make(chan struct{})
	exited := make(chan struct{})
	var once sync.Once
	go func() {
		defer close(exited)
		t := time.NewTicker(j.renewEvery)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-t.C:
				// a stop that arrived while the ticker fired wins: nothing is written after it
				select {
				case <-done:
					return
				default:
				}
				if err := j.writeHold(ctx, h, j.lease); err != nil {
					log.Printf("[infra-update] the hold of the cold-store writers could not be renewed: %v", err)
				}
			}
		}
	}()
	stopFn := func() {
		once.Do(func() { close(done) })
		<-exited // a renewal that is already writing finishes first: the clear that follows is the last word
	}
	j.keepMu.Lock()
	j.keeper = stopFn
	j.keepMu.Unlock()
	return stopFn, nil
}

// releaseHold clears the durable hold. The renewal is stopped first and waited for: a renewal that fired between the clear and the stop would write the hold again
// and keep the cold-store writers held until the lease ran out.
func (j *minioLocalJob) releaseHold(ctx context.Context) error {
	j.keepMu.Lock()
	k := j.keeper
	j.keepMu.Unlock()
	if k != nil {
		k()
	}
	return j.clearHold(ctx)
}

// swapPart is the hand-off at "waiting": hold, inventory before, swap, then the gate.
func (j *minioLocalJob) swapPart(ctx context.Context, jr infraupg.MinioJournal) {
	rid := jr.RunID
	j.up.progress(ctx, rid, "hold", "running", bi("soğuk katman yazarları bekletiliyor", "holding the cold-store writers"))
	stop, err := j.holdKeeper(ctx, jr)
	if err != nil {
		j.abortBeforeSwap(ctx, jr, nil, nil, bi("Bekletme kaydı yazılamadı (PostgreSQL): "+err.Error()+"; MinIO'ya dokunulmadı", "The hold could not be written (PostgreSQL): "+err.Error()+"; MinIO was not touched"))
		return
	}
	defer stop()
	unlock, err := j.lock(ctx, j.gateWait)
	if err != nil {
		j.abortBeforeSwap(ctx, jr, nil, nil, bi("Soğuk katman turu "+j.gateWait.String()+" içinde bitmedi ya da bir Guardium geri yüklemesi sürüyor; MinIO'ya dokunulmadı ("+err.Error()+")", "The cold-tier round did not finish within "+j.gateWait.String()+" or a Guardium restore is running; MinIO was not touched ("+err.Error()+")"))
		return
	}
	defer unlock()
	before, err := j.inventory(ctx)
	if err != nil {
		j.abortBeforeSwap(ctx, jr, nil, nil, bi("Önceki envanter alınamadı; MinIO'ya dokunulmadı: "+err.Error(), "The inventory before could not be taken; MinIO was not touched: "+err.Error()))
		return
	}
	sample := before.SampleKeys(8)
	digests, err := j.digests(ctx, sample)
	if err != nil {
		j.abortBeforeSwap(ctx, jr, nil, nil, bi("Örnek nesneler okunamadı; MinIO'ya dokunulmadı: "+err.Error(), "The sample objects could not be read; MinIO was not touched: "+err.Error()))
		return
	}
	g := minioGate{Inv: before, Versions: before.Versions, Sample: sample, Digests: digests, AllowNew: j.hasS3Disk(ctx)}
	if err := j.saveGate(rid, g); err != nil {
		j.abortBeforeSwap(ctx, jr, nil, nil, bi("Önceki envanter kalıcı birime yazılamadı; MinIO'ya dokunulmadı: "+err.Error(), "The inventory before could not be written to the durable volume; MinIO was not touched: "+err.Error()))
		return
	}
	mode := bi("sıkı karşılaştırma", "strict comparison")
	if g.AllowNew {
		mode = bi("ClickHouse'un kendi S3 diski var: önceki her sürüm birebir aynı olmalı, ClickHouse'un yeni nesnelerine izin var", "ClickHouse has its own S3 disk: every version from before must be identical, ClickHouse's own new objects are admitted")
	}
	j.up.progress(ctx, rid, "hold", "done", bi("yazarlar bekletildi; önceki envanter: "+invSummary(before)+" ("+mode.TR+")", "writers held; inventory before: "+invSummaryEN(before)+" ("+mode.EN+")"))
	if err := j.up.swap(ctx, rid); err != nil {
		j.abortBeforeSwap(ctx, jr, &g, stop, bi("Güncelleme servisi değişimi başlatmadı: "+err.Error()+"; MinIO'ya dokunulmadı", "The update service did not start the swap: "+err.Error()+"; MinIO was not touched"))
		return
	}
	// the host half
	var cur infraupg.MinioJournal
	deadline := time.Now().Add(j.swapWait)
	for {
		v, err := j.up.run(ctx)
		if err == nil && v.Journal != nil && v.Journal.RunID == rid {
			cur = *v.Journal
			if p := cur.Phase; p == infraupg.MinioSwapped || p == infraupg.MinioRolledBack || p == infraupg.MinioAborted || p == infraupg.MinioDone {
				break
			}
		}
		if ctx.Err() != nil || time.Now().After(deadline) {
			// the update service is still working or unreachable: the hold stays by its lease, the resume at the next look continues
			log.Printf("[infra-update] MinIO swap: the host half did not finish in %s; the job resumes when it does", j.swapWait)
			return
		}
		sleepOrDone(ctx, j.poll)
	}
	switch cur.Phase {
	case infraupg.MinioAborted:
		_ = j.releaseHold(ctx) // the update service put everything back: nothing changed
		j.dropGate(rid)
		j.audit("failure", map[string]any{"stage": "swap", "phase": "aborted", "detail": cur.DetailEN})
	case infraupg.MinioRolledBack:
		j.afterRollback(ctx, cur, g, bi("Yeni sürüm başlamadı; eski sürüme dönüldü", "The new version did not start; the old one was put back"))
	case infraupg.MinioSwapped:
		j.gate(ctx, cur, g)
	}
}

// resumeGate continues a swapped store after the control plane itself was restarted: the hold and the lock are taken again, the gate data comes from the file.
func (j *minioLocalJob) resumeGate(ctx context.Context, jr infraupg.MinioJournal) {
	g, ok := j.loadGate(jr.RunID)
	if !ok {
		// the inventory before is gone: nothing can be proven and nothing is rolled back by guess
		j.vaultReq(ctx)
		_ = j.up.finish(ctx, jr.RunID, "unverified", bi(
			"MinIO yeni sürümde çalışıyor ancak önceki envanter kaybolduğu için kapı kanıtlanamadı. Kasa denetimi istendi (bakım turu bir dakika içinde çalıştırır). Eski .minio.sys kopyası: "+jr.Snapshot+". Elle dönüş: install.sh'ı yeniden çalıştırmadan önce destek ile görüşün.",
			"MinIO runs the new version but the gate could not be proven because the inventory before is gone. The vault check was requested (the maintenance round runs it within a minute). Copy of the old .minio.sys: "+jr.Snapshot+". Talk to support before any manual way back."))
		_ = j.releaseHold(ctx)
		j.audit("failure", map[string]any{"stage": "resume", "reason": "inventory_before_missing"})
		return
	}
	stop, err := j.holdKeeper(ctx, jr)
	if err != nil {
		return // retried at the next look
	}
	defer stop()
	unlock, err := j.lock(ctx, j.gateWait)
	if err != nil {
		return
	}
	defer unlock()
	j.gate(ctx, jr, g)
}

// vaultNowText runs the vault check right after the step and says what it found, with the true number of versions in the store. When it cannot run now the request
// stays and the round answers it within a minute; the text says so.
func (j *minioLocalJob) vaultNowText(ctx context.Context) minioText {
	if j.vaultNow == nil {
		return bi("istek yazıldı; bakım turu bir dakika içinde çalıştırır", "requested; the maintenance round runs it within a minute")
	}
	tr, en, err := j.vaultNow(ctx)
	if errors.Is(err, errVaultCheckNotInEdition) {
		return bi("kasa denetimi bu sürümde yok; adım atlandı", "the vault check is not part of this edition; the step is skipped")
	}
	if err != nil {
		return bi("kasa denetimi şimdi çalışamadı ("+err.Error()+"); istek duruyor, bakım turu bir dakika içinde yeniden dener", "the vault check could not run now ("+err.Error()+"); the request stays and the maintenance round retries within a minute")
	}
	return bi("kasa denetimi çalıştı: "+tr, "the vault check ran: "+en)
}

// abortBeforeSwap ends the step with nothing changed on the host: the hold is released and the verdict is "failed" (the update service closes its journal).
func (j *minioLocalJob) abortBeforeSwap(ctx context.Context, jr infraupg.MinioJournal, g *minioGate, stop func(), t minioText) {
	if stop != nil {
		stop()
	}
	j.up.progress(ctx, jr.RunID, "hold", "failed", t)
	_ = j.up.finish(ctx, jr.RunID, "failed", t)
	_ = j.releaseHold(ctx)
	j.dropGate(jr.RunID)
	j.audit("failure", map[string]any{"stage": "hold", "detail": t.EN})
}

// gate is the check after the swap, the commit probes and the verdict.
func (j *minioLocalJob) gate(ctx context.Context, jr infraupg.MinioJournal, g minioGate) {
	rid := jr.RunID
	j.up.progress(ctx, rid, "gate", "running", bi("envanter, kilit ayarı ve örnek içerik karşılaştırılıyor", "comparing the inventory, the lock configuration and the sample contents"))
	after, gf := j.verify(ctx, g.inventory(), g.Sample, g.Digests, g.AllowNew)
	if gf != nil {
		j.up.progress(ctx, rid, "gate", "failed", bi("kapı geçmedi: "+gf.Detail, "the gate did not pass: "+gf.Detail))
		j.rollbackFlow(ctx, jr, g, bi("Kapı geçmedi ("+gf.Detail+")", "The gate did not pass ("+gf.Detail+")"))
		return
	}
	j.up.progress(ctx, rid, "gate", "done", bi("envanter eşit ("+invSummary(after)+"); "+fmt.Sprint(len(g.Sample))+" örnek nesnenin içeriği aynı", "inventory equal ("+invSummaryEN(after)+"); the content of "+fmt.Sprint(len(g.Sample))+" sample objects is identical"))
	j.up.progress(ctx, rid, "commit", "running", bi("kilit sınaması ve ClickHouse sınaması", "lock probe and ClickHouse probe"))
	if stage, err := j.commit(ctx); err != nil {
		t := bi("Yeni sürümde "+map[string]string{"lock": "kilit sınaması", "clickhouse": "ClickHouse sınaması"}[stage]+" geçmedi: "+err.Error()+". MinIO yeni sürümde kaldı (sınama yazdığı için tam geri dönüş yok); eski .minio.sys kopyası: "+jr.Snapshot+". Kasa denetimi istendi.",
			"The "+map[string]string{"lock": "lock probe", "clickhouse": "ClickHouse probe"}[stage]+" failed on the new version: "+err.Error()+". MinIO stays on the new version (the probe writes, so there is no exact way back); copy of the old .minio.sys: "+jr.Snapshot+". The vault check was requested.")
		j.up.progress(ctx, rid, "commit", "failed", t)
		j.vaultReq(ctx)
		_ = j.up.finish(ctx, rid, "failed", t)
		_ = j.releaseHold(ctx)
		j.dropGate(rid)
		j.audit("failure", map[string]any{"stage": "commit", "probe": stage, "detail": err.Error()})
		return
	}
	j.up.progress(ctx, rid, "commit", "done", bi("silme reddedildi; ClickHouse yazıp okuyabildi", "the delete was refused; ClickHouse could write and read"))
	// the vault check is requested BEFORE anything else is recorded: a bucket changed by the old build is then reported by the next round
	j.up.progress(ctx, rid, "vaultcheck", "running", bi("kasa denetimi çalışıyor", "running the vault check"))
	j.vaultReq(ctx)
	j.up.progress(ctx, rid, "vaultcheck", "done", j.vaultNowText(ctx))
	j.up.progress(ctx, rid, "finish", "running", bi("bekletme kaldırılıyor", "releasing the hold"))
	_ = j.releaseHold(ctx)
	j.dropGate(rid)
	j.up.progress(ctx, rid, "finish", "done", bi("soğuk katman yazarları serbest", "the cold-store writers are free again"))
	if err := j.up.finish(ctx, rid, "committed", bi("MinIO "+infraupg.MinIOTargetLabel+" sürümünde; eski .minio.sys kopyası "+jr.Snapshot+" (elle silinene dek kalır)", "MinIO runs "+infraupg.MinIOTargetLabel+"; the copy of the old .minio.sys is at "+jr.Snapshot+" (kept until you remove it by hand)")); err != nil {
		log.Printf("[infra-update] the verdict of the MinIO swap could not be delivered: %v", err)
	}
	j.audit("success", map[string]any{"image": jr.NewImage, "snapshot": jr.Snapshot, "inventory": invSummaryEN(after)})
}

// rollbackFlow asks the update service to put the old image, the old files and the saved .minio.sys back, and compares the inventory again.
func (j *minioLocalJob) rollbackFlow(ctx context.Context, jr infraupg.MinioJournal, g minioGate, why minioText) {
	rid := jr.RunID
	if err := j.up.rollback(ctx, rid); err != nil {
		j.giveUp(ctx, jr, bi(why.TR+"; geri dönüş başlatılamadı: "+err.Error()+" (kayıt açık; güncelleme servisi yeniden başlayınca kurtarma çalışır)", why.EN+"; the rollback could not be started: "+err.Error()+" (the record stays open; the recovery runs when the update service starts again)"))
		return
	}
	deadline := time.Now().Add(j.rollbackMax)
	for {
		v, err := j.up.run(ctx)
		if err == nil && v.Journal != nil && v.Journal.RunID == jr.RunID && v.Journal.Phase == infraupg.MinioRolledBack {
			j.afterRollback(ctx, *v.Journal, g, why)
			return
		}
		if ctx.Err() != nil || time.Now().After(deadline) {
			j.giveUp(ctx, jr, bi(why.TR+"; geri dönüş "+j.rollbackMax.String()+" içinde bitmedi. Güncelleme servisi yeniden başlayınca tekrarlar; kopya: "+jr.Snapshot, why.EN+"; the rollback did not finish within "+j.rollbackMax.String()+". It is repeated when the update service starts again; copy: "+jr.Snapshot))
			return
		}
		sleepOrDone(ctx, j.poll)
	}
}

// afterRollback compares the inventory of the old store with the one before and gives the verdict.
func (j *minioLocalJob) afterRollback(ctx context.Context, jr infraupg.MinioJournal, g minioGate, why minioText) {
	rid := jr.RunID
	t := bi(why.TR+"; MinIO eski sürümde, eski .minio.sys geri konuldu", why.EN+"; MinIO runs the old version again with the saved .minio.sys put back")
	after, err := j.inventory(ctx)
	if err == nil {
		if d := g.inventory().Diff(after, g.AllowNew, 5); len(d) > 0 {
			err = errors.New(strings.Join(d, "; "))
			t = bi(t.TR+"; AMA geri dönüşten sonra envanter farklı: "+err.Error()+" (kopya "+jr.Snapshot+")", t.EN+"; BUT after the rollback the inventory differs: "+err.Error()+" (copy "+jr.Snapshot+")")
		} else {
			err = nil
			t = bi(t.TR+"; envanter birebir aynı", t.EN+"; the inventory is identical")
		}
	} else {
		t = bi(t.TR+"; geri dönüşten sonra envanter alınamadı: "+err.Error(), t.EN+"; the inventory after the rollback could not be taken: "+err.Error())
	}
	j.up.progress(ctx, rid, "gate", "failed", t)
	_ = j.up.finish(ctx, rid, "rolled_back", t)
	_ = j.releaseHold(ctx)
	j.dropGate(rid)
	j.audit("failure", map[string]any{"stage": "gate", "rolled_back": true, "inventory_equal_after_rollback": err == nil, "detail": t.EN})
}

// giveUp ends the job when the way back did not complete: the hold is NOT cleared (its lease ends it) because the store is in a state nobody has proven.
func (j *minioLocalJob) giveUp(ctx context.Context, jr infraupg.MinioJournal, t minioText) {
	j.up.progress(ctx, jr.RunID, "gate", "failed", t)
	_ = j.up.finish(ctx, jr.RunID, "failed", t)
	j.audit("failure", map[string]any{"stage": "rollback", "detail": t.EN})
}

func invSummaryEN(inv coldtier.Inventory) string {
	return fmt.Sprintf("%d versions, %d delete markers, %d locked, %.1f MB", inv.Objects, inv.Markers, inv.Locked, float64(inv.Bytes)/1e6)
}

// ---- the production wiring ----

// minioWatch makes sure one job follows the swap.
type minioWatch struct {
	mu      sync.Mutex
	running bool
}

// startMinioWatch follows the local MinIO swap of the update service: called when a single-server run that includes MinIO was accepted, and at start
// of the control plane (a swap the previous process was in the middle of is continued).
func (a *Assurance) startMinioWatch(ctx context.Context) {
	if a == nil || a.patchProxy == nil || a.patchProxy.base == "" {
		return
	}
	a.minioWatch.mu.Lock()
	if a.minioWatch.running {
		a.minioWatch.mu.Unlock()
		return
	}
	a.minioWatch.running = true
	a.minioWatch.mu.Unlock()
	go func() {
		defer func() { a.minioWatch.mu.Lock(); a.minioWatch.running = false; a.minioWatch.mu.Unlock() }()
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[infra-update] MinIO job panicked: %v", r)
			}
		}()
		a.newMinioLocalJob().drive(ctx)
	}()
}

// resumeMinioAtStart looks for an unfinished swap shortly after the control plane started (the update service may start at the same moment).
func (a *Assurance) resumeMinioAtStart(ctx context.Context) {
	go func() {
		if !sleepOrDone(ctx, 5*time.Second) { // the routes (and with them the update service client) are registered right after Start
			return
		}
		for i := 0; i < 12 && ctx.Err() == nil; i++ {
			if a.patchProxy != nil && a.patchProxy.base != "" {
				if v, err := (minioUpdaterHTTP{a.patchProxy}).run(ctx); err == nil {
					if v.Active || v.SuiteRunning || (v.Journal != nil && v.Journal.Phase.Open()) {
						a.startMinioWatch(ctx)
					}
					return
				}
			}
			if !sleepOrDone(ctx, 10*time.Second) {
				return
			}
		}
	}()
}

func (a *Assurance) minioGateDir() string {
	if d := strings.TrimSpace(os.Getenv("SECRETS_DIR")); d != "" {
		return filepath.Join(d, "infra-minio-gate")
	}
	return filepath.Join(os.TempDir(), "qs-infra-minio-gate")
}

func (a *Assurance) newMinioLocalJob() *minioLocalJob {
	j := &minioLocalJob{up: minioUpdaterHTTP{a.patchProxy}, dir: a.minioGateDir()}
	open := func(ctx context.Context) (*coldtier.Store, error) {
		cfg, ok, err := a.ColdTier.Config(ctx)
		if err != nil {
			return nil, err
		}
		if !ok || cfg.Mode != coldtier.ModeLocal {
			return nil, errors.New("the cold tier does not use the local MinIO")
		}
		return coldtier.Open(cfg)
	}
	j.writeHold = func(ctx context.Context, h restoremode.ColdHold, lease time.Duration) error {
		return restoremode.WriteColdHold(ctx, a.pg(), h, time.Now(), lease)
	}
	j.readHold = func(ctx context.Context) (restoremode.ColdHold, error) { return restoremode.ReadColdHold(ctx, a.pg()) }
	j.clearHold = func(ctx context.Context) error { return restoremode.ClearColdHold(ctx, a.pg()) }
	j.lock = a.holdColdTier
	j.inventory = func(ctx context.Context) (coldtier.Inventory, error) {
		st, err := open(ctx)
		if err != nil {
			return coldtier.Inventory{}, err
		}
		return st.TakeInventory(ctx, true)
	}
	j.digests = func(ctx context.Context, keys []string) (map[string]string, error) {
		st, err := open(ctx)
		if err != nil {
			return nil, err
		}
		return st.ContentDigests(ctx, keys)
	}
	j.verify = func(ctx context.Context, before coldtier.Inventory, sample []string, digests map[string]string, allowNew bool) (coldtier.Inventory, *gateFailure) {
		st, err := open(ctx)
		if err != nil {
			return before, &gateFailure{Detail: err.Error(), Reason: err}
		}
		return verifyAgainst(ctx, st, before, sample, digests, allowNew)
	}
	j.commit = func(ctx context.Context) (string, error) {
		st, err := open(ctx)
		if err != nil {
			return "lock", err
		}
		return a.commitProbe(ctx, st)
	}
	j.hasS3Disk = a.clickHouseHasS3Disk
	j.vaultReq = a.ColdTier.RequestVaultCheck
	j.vaultNow = a.vaultCheckNowText
	j.audit = func(outcome string, details map[string]any) {
		details["mode"] = "single"
		details["service"] = "minio"
		a.auditEnqueue(AuditEvent{Category: AuditCatBackup, Action: "infra_update", Outcome: outcome, Severity: "info", Actor: "system", ActorRole: "user", AuthMethod: "session",
			TargetType: infraAuditResource, TargetID: "minio", Details: details})
	}
	return j
}

// clickHouseHasS3Disk reports whether ClickHouse has a disk on object storage (the tiered policy of storage.xml). A ClickHouse that cannot be asked counts
// as having one; no ClickHouse at all counts as not having one.
func (a *Assurance) clickHouseHasS3Disk(ctx context.Context) bool {
	if !a.chReady() {
		return false
	}
	c, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var n uint64
	if err := a.GM.Repo.Conn.QueryRow(c, "SELECT count() FROM system.disks WHERE lower(type) NOT IN ('local')").Scan(&n); err != nil {
		return true
	}
	return n > 0
}

// minioStoreFact is the fact the update service needs to refuse a MinIO that is not the cold tier's store: "local" when the cold tier uses the MinIO of this
// server, "other" when it is switched off or points elsewhere (a separate vault, an external store), "" when it cannot be read.
func (a *Assurance) minioStoreFact(ctx context.Context) string {
	if a.ColdTier == nil {
		return ""
	}
	cfg, ok, err := a.ColdTier.Config(ctx)
	if err != nil {
		return ""
	}
	if ok && cfg.Mode == coldtier.ModeLocal {
		return "local"
	}
	return "other"
}

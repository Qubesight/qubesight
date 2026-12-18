// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lib/pq"
	"github.com/qubesight/control-plane/internal/coldtier"
	"github.com/qubesight/control-plane/internal/humantime"
	"github.com/qubesight/control-plane/internal/secrets"
)

// Cold tier (immutable archive). Activity logs are transferred as Parquet in 10-minute blocks to a locked (Object Lock, COMPLIANCE) S3/MinIO store
// (short lock); when the event day is final the blocks are merged into a single daily file (long lock, coldtier_daily.go). The locked
// copy is the evidence, the backup, and the query source for old data that has dropped out of the hot tier. There is a single rule: the locked copy is the
// record of truth, and if the ClickHouse version differs from it that is a violation. Guardium live (SNMP/LEEF) rows are temporary (replaced by the archive the next day):
// they are not transferred in the block they arrive in; those with no counterpart in the archive after LiveFinalizeHours are transferred as "fin". Details: docs/IMMUTABLE_ARCHIVE.md.

const (
	settingColdTier  = "cold_tier"
	coldActivityTbl  = "global_db_activity_logs"
	coldExportPerRun = 72               // at most per round (12 hours when catching up)
	coldExportBudget = 90 * time.Second // the transfer time of one round (verification follows)
	coldMergeBudget  = 60 * time.Second // the merge time of one round
	coldMaintBudget  = 60 * time.Second // maintenance round (lock extension, completing seals, deleting expired block files)
	coldVerifyPerRun = 60
)

// coldLiveCond: Guardium live rows (temporary; replaced by the archive).
// coldBlockViolationOpen: the block's unclosed violation. The violation of a block whose day has been merged is tracked in the day check (merged_days @> days); a block transferred with no rows (days empty)
// has no day file it will be merged into, and `merged_days @> '{}'` is always true: the violation of rows added later to an empty block stays only in this block's record,
// and if the condition hid it the violation would appear in neither the list, nor the count, nor the alarm, nor the count of approvals (completions).
const coldBlockViolationOpen = "status = 'violation' AND (cardinality(days) = 0 OR NOT (merged_days @> days))"

const coldLiveCond = "source = 'kafka:raw-db-logs' AND product = 'Guardium'"

// ColdTierService is the hot/cold tier service.
type ColdTierService struct {
	a   *Assurance
	now func() time.Time

	mu            sync.Mutex
	lastErr       string
	lastErrT      time.Time
	lastExp       time.Time
	store         ColdStoreInfo
	usageAt       time.Time
	ensured       string               // the store (address/bucket) audited in this process under the bucket setting
	fence         *fencedLock          // the cluster lock of the process running the round (fencing: Alive before the late-row slices); nil outside a round
	node          string               // tests: the node name written to the transfer records (empty: host name)
	dropFailedAt  map[string]time.Time // month -> the check before the last failed drop (coldtier_dropguard.go)
	dropFailedWhy map[string]string
	gateLogged    string // the last skip reason of the version gate written to the log (the same reason is not written again)
	runner        string // "worker": the jobs are run by this process (worker); empty: the control-plane (backup if there is no worker)
	deferred      bool   // control-plane: the jobs are in the worker (last state, written to the log when it changes)
	ident         *coldRunnerIdent
	tblMu         sync.Mutex // table proof state cache (coldtier_tableread.go)
	tbl           tableState
	tblID         tableIdent                // table identity cache
	track         trackState                // part tracking + daily "verified" flags (coldtier_tableread_track.go; memory only)
	tblSnap       atomic.Pointer[tableSnap] // the watcher's last snapshot (the request path reads only this)
	// Request-path metadata cache (coldtier_verify.go oldestHotMonthCached): the oldest hot month and the server time zone.
	metaMu   sync.Mutex
	ohm      string
	ohmAt    time.Time
	ohmEpoch int64
	ohmOK    bool
	tzName   string
	tzAt     time.Time
	tblIdle  int // watcher: the number of consecutive rounds without a proven day
	// fpSeen: day -> the stable fingerprint (table identity + mutation trace) the watcher saw in the previous round that DIFFERS from the record; the day is proven again only if the same new fingerprint is seen in two consecutive rounds.
	fpSeen map[string]string
	// proofWrites: the number of proof row writes (rows that really changed; tests and diagnostics).
	proofWrites atomic.Int64
	// simRepl: test only; on a single-server ClickHouse it imitates the "replicated table, this local uuid" view (nil: the real system.tables/system.replicas).
	simRepl *simReplica
	standby bool      // last round: the store is not visible from this node (reachability gate closed), the round was left to the other node (written to the log when it changes)
	reach   reachGate // archive reachability gate (coldtier_reach.go)
	// vaultCheckRan: the vault integrity check completed once in this process (coldtier_vaultcheck_ee.go: it runs at the start of a process, after a vault update and daily).
	vaultCheckRan atomic.Bool
}

func NewColdTierService(a *Assurance) *ColdTierService {
	return &ColdTierService{a: a, now: time.Now}
}

func (s *ColdTierService) db() *sql.DB { return s.a.pg() }

func (s *ColdTierService) chReady() bool {
	return s.a.GM != nil && s.a.GM.Repo != nil && s.a.GM.Repo.Conn != nil
}

// ---- ayar ----

type storedColdConfig struct {
	coldtier.Config
	FromInstall bool `json:"from_install"`
}

// Config returns the saved setting (the secret key decrypted). If never saved, the installation's environment variables are saved and used.
func (s *ColdTierService) Config(ctx context.Context) (coldtier.Config, bool, error) {
	db := s.db()
	if db == nil {
		return coldtier.Defaults(), false, errNoDB
	}
	var raw []byte
	err := db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, settingColdTier).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		c, ok := coldtier.FromEnv(os.Getenv)
		if !ok {
			return coldtier.Defaults(), false, nil
		}
		c.ConfiguredAt, c.ConfiguredBy = s.now().UTC(), "install"
		if verr := c.Validate(); verr != nil {
			log.Printf("[coldtier] the installation setting is invalid, the cold tier is disabled: %v", verr)
			return coldtier.Defaults(), false, nil
		}
		if err := s.save(ctx, c, true); err != nil {
			return c, true, err
		}
		return c, true, nil
	}
	if err != nil {
		return coldtier.Defaults(), false, err
	}
	var st storedColdConfig
	if err := json.Unmarshal(raw, &st); err != nil {
		return coldtier.Defaults(), false, err
	}
	c := st.Config.Normalize()
	if c.SecretEnc != "" {
		if sec, derr := secrets.Decrypt(c.SecretEnc); derr == nil {
			c.SecretKey = sec
		} else {
			return c, st.FromInstall, fmt.Errorf("depo gizli anahtarı çözülemedi: %w", derr)
		}
	}
	return c, st.FromInstall, nil
}

func (s *ColdTierService) save(ctx context.Context, c coldtier.Config, fromInstall bool) error {
	db := s.db()
	if db == nil {
		return errNoDB
	}
	if c.SecretKey != "" {
		enc, err := secrets.Encrypt(c.SecretKey)
		if err != nil {
			return err
		}
		c.SecretEnc = enc
	}
	c.SecretKey = ""
	b, _ := json.Marshal(storedColdConfig{Config: c, FromInstall: fromInstall})
	_, err := db.ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, settingColdTier, string(b))
	return err
}

// keepCloudAuth: if the UI (an old version or a form that does not show the field) does not send the access path/lock mode and the store (address + bucket) is the same,
// the saved values are kept; otherwise saving a store set up with cloud identity (AWS Marketplace) would leave it without a key and lose access.
func keepCloudAuth(c, cur coldtier.Config) coldtier.Config {
	if c.Endpoint != cur.Endpoint || c.Bucket != cur.Bucket {
		return c
	}
	if c.Auth == "" && cur.UsesIAM() && c.AccessKey == "" {
		c.Auth = cur.Auth
	}
	if c.LockMode == "" {
		c.LockMode = cur.LockMode
	}
	return c
}

// applyTransportInput: if the placement and CA fields are absent in the input (old UI) the saved value is kept for the same store (address + bucket); if sent (including "") that is used.
func applyTransportInput(c, cur coldtier.Config, in ColdTierConfigInput) coldtier.Config {
	same := c.Endpoint == cur.Endpoint && c.Bucket == cur.Bucket
	switch {
	case in.Placement != nil:
		c.Placement = strings.ToLower(strings.TrimSpace(*in.Placement))
	case same:
		c.Placement = cur.Placement
	}
	switch {
	case in.CAPEM != nil:
		c.CAPEM = strings.TrimSpace(*in.CAPEM)
	case same:
		c.CAPEM = cur.CAPEM
	}
	return c
}

// SaveConfig validates and saves the setting coming from the UI (if the secret key is empty the saved one is kept). The lock period cannot be shortened.
func (s *ColdTierService) SaveConfig(ctx context.Context, in ColdTierConfigInput, by string, externalAllowed bool) (coldtier.Config, error) {
	cur, _, _ := s.Config(ctx)
	c := coldtier.Config{Mode: in.Mode, HotDays: in.HotDays, HotMode: in.HotMode, HotDiskPercent: in.HotDiskPercent, ColdYears: in.ColdYears, Endpoint: in.Endpoint,
		Secure: in.Secure, Bucket: in.Bucket, AccessKey: strings.TrimSpace(in.AccessKey), SecretKey: in.SecretKey, LiveFinalizeHours: in.LiveFinalizeHours,
		Auth: strings.ToLower(strings.TrimSpace(in.Auth)), LockMode: strings.ToUpper(strings.TrimSpace(in.LockMode))}.Normalize()
	c = keepCloudAuth(c, cur)
	c = applyTransportInput(c, cur, in)
	if c.SecretKey == "" && c.Endpoint == cur.Endpoint && c.AccessKey == cur.AccessKey {
		c.SecretKey = cur.SecretKey
	}
	// 2.0.140: the product-managed archive on the witness node (placement=witness) is part of the cluster (ha_cluster); a separate vault licence (immutable_vault) is not needed.
	witnessOK := c.Placement == coldtier.PlacementWitness && s.a != nil && s.a.haClusterAllowed()
	if c.Mode == coldtier.ModeExternal && !externalAllowed && !witnessOK {
		return c, errL("ayrı sunucudaki kilitli depo Enterprise özelliğidir", "A locked store on a separate server is an Enterprise feature")
	}
	if err := c.Validate(); err != nil {
		return c, err
	}
	if c.Enabled() && c.SecretKey == "" && !c.UsesIAM() {
		return c, errors.New("depo gizli anahtarı gerekli")
	}
	if cur.Enabled() && c.Enabled() && c.Endpoint == cur.Endpoint && c.Bucket == cur.Bucket && c.ColdYears < cur.ColdYears {
		return c, fmt.Errorf("kilit süresi %d yıldan %d yıla kısaltılamaz: kilitli verinin korunması zayıflar (yeni bir bucket adı verin)", cur.ColdYears, c.ColdYears)
	}
	if c.Enabled() {
		st, err := coldtier.Open(c)
		if err != nil {
			return c, err
		}
		cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		if _, err := st.Ensure(cctx); err != nil {
			return c, err
		}
	}
	c.ConfiguredAt, c.ConfiguredBy = s.now().UTC(), by
	if err := s.save(ctx, c, false); err != nil {
		return c, err
	}
	s.a.forgetStores()
	s.a.auditEnqueue(AuditEvent{Category: AuditCatIntegrity, Action: "cold_tier_configured", Actor: by, ActorRole: "admin", AuthMethod: "session", Severity: "high",
		TargetType: "cold_tier", TargetID: c.Bucket, Details: map[string]any{"mode": c.Mode, "hot_days": c.HotDays, "hot_mode": c.HotMode, "hot_disk_percent": c.HotDiskPercent, "cold_years": c.ColdYears,
			"endpoint": c.Endpoint, "bucket": c.Bucket}})
	return c, nil
}

// ---- arka plan ----

// coldTickEvery: the interval of the background rounds (tests shorten it).
var coldTickEvery = time.Minute

// Start starts the transfer, finalisation and verification loop.
func (s *ColdTierService) Start(ctx context.Context) {
	s.startReachLoop(ctx)
	s.startArchiveProbeLoop(ctx)
	if s.runner != runnerWorker {
		s.a.startMoveResumer(ctx)
	}
	s.StartTableProofSweep(ctx)
	s.StartTableWatcher(ctx)
	s.StartDupSweep(ctx)
	s.StartRestoreResumeLoop(ctx)
	go func() {
		t := time.NewTicker(coldTickEvery)
		defer t.Stop()
		lastVerify := time.Time{}
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			s.runOnce(ctx, &lastVerify)
		}
	}()
}

// setFence records the cluster lock (fencing) of the process running the round for the round; nil when the round ends.
func (s *ColdTierService) setFence(l *fencedLock) {
	s.mu.Lock()
	s.fence = l
	s.mu.Unlock()
}

func (s *ColdTierService) currentFence() *fencedLock {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fence
}

// runOnce is one round of the Start loop (tests also run this production path). The cluster lock is taken FENCED (clusterTryLockFenced): throughout the round, before each write, it is verified that the lock is still
// held in this session (PostgreSQL failover, pg_terminate_backend, network outage): a process that loses the lock stops writing and the new owner continues the work.
func (s *ColdTierService) runOnce(ctx context.Context, lastVerify *time.Time) {
	// The job of the return from disaster reads the locked store itself; transfer and verification do not run on partial data (they would think "different from the copy").
	if restoreHold(ctx, s.db(), "cold tier") {
		return
	}
	// The locked store is being updated (the local MinIO step of "Update infrastructure"): no round writes into a store that is stopped or half swapped. The
	// durable hold outlives the update job's PostgreSQL session, which the cluster lock below does not.
	if coldWriterHold(ctx, s.db(), "cold tier") {
		return
	}
	cfg, _, err := s.Config(ctx)
	if err != nil || !cfg.Enabled() || !s.chReady() {
		return
	}
	if s.runner == runnerWorker {
		s.beat(ctx)
	} else if active := s.workerActive(ctx); active != s.deferred {
		s.deferred = active
		if active {
			log.Println("[coldtier] the worker runs the jobs; the control-plane only serves the screens")
		} else {
			log.Println("[coldtier] no worker heartbeat: the control-plane runs the jobs (fallback)")
		}
	}
	if s.deferred {
		return
	}
	// Reachability gate (2.0.140): if the store is not visible from this process (no "minio" name in local mode, network cut, certificate cannot be verified, store down) the round is NOT TAKEN:
	// taking the cluster lock would block the other node's work and every archive statement going to ClickHouse would hang for hours (lab, jobs 11/12/30). The process records the reason
	// ("waiting: archive unreachable"); the old error is deleted from this node's record. When the store becomes visible the gate opens and the process joins the rounds.
	if d := s.reachCheck(ctx, cfg, true); !d.Up {
		if !s.standby {
			log.Printf("[coldtier] the archive store (%s) is not visible from this process (%s): the rounds are left to the process that sees the store", cfg.Endpoint, d.Reason)
			s.clearRunnerError(ctx)
			s.standby = true
		}
		s.putWaiting(ctx, coldWaitingArchive, d.Reason, d.Since)
		return
	}
	if s.standby {
		log.Printf("[coldtier] the archive store (%s) is visible from this process: joining the rounds", cfg.Endpoint)
		s.standby = false
		s.putWaiting(ctx, "", "", time.Time{})
	}
	lock, ok, lerr := clusterTryLockFenced(ctx, s.db(), lockColdTier)
	if lerr != nil || !ok {
		return
	}
	s.setFence(lock)
	defer func() {
		s.setFence(nil)
		lock.Release()
	}()
	// Version gate (rolling upgrade): the round does not run while a node is older than the schema or versions are mixed (coldtier_gate.go).
	if s.versionGate(ctx) {
		return
	}
	// This process is running the round: it is written to the node record (the screen learns from here which node is running it), the heartbeat continues while the round runs.
	s.claimRun(ctx)
	stopBeat := s.keepBeating(ctx)
	defer stopBeat()
	// If the lock was lost during the round (PostgreSQL failover, session termination) the round's error is because of that and the work passes to the new owner: the error record
	// is not written, the "transfer is failing" alarm does not fire (2.0.138 lab observation: an alarm that sounded for 30 s on failover and closed by itself). If a real
	// error persists, the process that takes the lock records the same error itself in the next round.
	terr := s.tick(ctx, cfg)
	lost := lock.Alive(ctx) != nil
	if terr != nil && ctx.Err() == nil {
		if coldRunErrorCounts(lost) {
			s.recordRun(ctx, terr)
		}
		log.Printf("[coldtier] %v", terr)
	}
	if lost {
		log.Printf("[coldtier] the cluster lock is no longer held by this session: round abandoned, the new owner continues the work")
		lock.Discard()
		return
	}
	// Newly transferred blocks are verified every minute; the rotating re-check of old blocks happens every 10 minutes.
	rotate := s.now().Sub(*lastVerify) >= 10*time.Minute
	if rotate {
		*lastVerify = s.now()
	}
	if _, err := s.verifyScheduled(ctx, cfg, rotate); err != nil && ctx.Err() == nil {
		log.Printf("[coldtier] verification: %v", err)
	}
	if rotate {
		if st, err := coldtier.Open(cfg); err == nil {
			if err := s.maintain(ctx, cfg, st, time.Now().Add(coldMaintBudget)); err != nil && ctx.Err() == nil {
				if coldRunErrorCounts(lock.Alive(ctx) != nil) {
					s.recordRun(ctx, fmt.Errorf("bakım: %w", err))
				}
				log.Printf("[coldtier] maintenance: %v", err)
			}
		}
		s.refreshStore(ctx, cfg)
	} else if s.storeSetUp(cfg) && s.vaultCheckRequested(ctx) {
		// An explicit request (a vault image update) does not wait for the 10-minute rotation: the check runs in this round (the request row is one cheap query).
		if st, err := coldtier.Open(cfg); err == nil {
			s.vaultCheckRound(ctx, st)
		}
	}
}

// coldRunErrorCounts: whether a round's error is written to the node record (and from there to the "cold_lag|error" alarm). It is not written if the cluster lock was lost:
// the round was cut short, the error is a by-product of the failover, and the lock's new owner continues the work.
func coldRunErrorCounts(lockLost bool) bool { return !lockLost }

// tick transfers the next blocks, completes the late rows and seals the days that are due. A stage's error does NOT STOP the following stages (one day's or
// block's error must not block the sealing of other days and the drop from the hot tier); errors are collected, returned together and shown in the status/alarm.
func (s *ColdTierService) tick(ctx context.Context, cfg coldtier.Config) error {
	st, err := coldtier.Open(cfg)
	if err != nil {
		return err
	}
	// The bucket's default lock is checked once per process: the earlier versions' default measured in years is pulled to the block lock (30 days).
	if key := cfg.Endpoint + "/" + cfg.Bucket; s.ensured != key {
		if _, err := st.Ensure(ctx); err != nil {
			return fmt.Errorf("kilitli bucket denetlenemedi: %w", err)
		}
		s.ensured = key
		s.noteBucketEnsured(ctx, cfg.Endpoint, cfg.Bucket)
	}
	ex, err := newColdExporter(ctx, s, cfg, st)
	if err != nil {
		return err
	}
	ex.lock = s.currentFence()
	var errs []error
	// If the archive disk is under the reserve, export and daily merge are skipped in this round (reads and verification continue); the rows wait in ClickHouse and when space is freed it continues from the boundary.
	diskPaused := s.archiveDiskGate(ctx, cfg)
	// Only a round that transferred rows writes the last transfer time (the transferred blocks are locked even if the next step errors).
	if !diskPaused {
		n, err := ex.exportPending(ctx, coldtier.KindBlock, coldExportPerRun)
		if n > 0 {
			s.noteExport(ctx)
		}
		if err != nil {
			errs = append(errs, err)
		}
		m, err := ex.exportPending(ctx, coldtier.KindFinal, coldExportPerRun)
		if m > 0 {
			s.noteExport(ctx)
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	// Completions with administrator approval, then the automatic completion of late rows inside the window (as separate files, without touching the locked copy);
	// the day seal waits for these.
	if err := ex.runAcks(ctx, time.Now().Add(coldMergeBudget)); err != nil && ctx.Err() == nil {
		errs = append(errs, err)
	}
	// "Seal without N rows" decisions: the decision takes effect once the rows are written to the locked quarantine (if it cannot be written the decision waits, no row is excluded).
	if err := ex.sealPendingExceptions(ctx); err != nil && ctx.Err() == nil {
		errs = append(errs, err)
	}
	if _, err := ex.healLateRows(ctx, time.Now().Add(coldMergeBudget)); err != nil && ctx.Err() == nil {
		errs = append(errs, err)
	}
	ex.sealLateRecords(ctx)
	// The daily merge waits while a Guardium restore or a long write to ClickHouse is running (it may be adding rows to that day).
	if diskPaused {
		// the archive disk is under the reserve: the merge also writes a new file; it is left to the next round
	} else if s.restoreRunning(ctx) {
		log.Println("[coldtier] a restore is in progress: the daily merge is left to the next round")
	} else if s.longInsertRunning(ctx) {
		log.Println("[coldtier] a long write is running in ClickHouse: the daily merge is left to the next round")
	} else if _, err := ex.mergeDays(ctx, time.Now().Add(coldMergeBudget)); err != nil && ctx.Err() == nil {
		errs = append(errs, err)
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	s.recordRun(ctx, nil)
	return nil
}

func (s *ColdTierService) refreshStore(ctx context.Context, cfg coldtier.Config) {
	// If the store is not visible from this process (gate closed) Inspect/Usage are not sent (it would wait for minutes on a dead store). In local mode the last probe of the other node (the one that sees the store)
	// is used: the store is visible only from there and this node's "unreachable" alarm is not wrong but the real information is on that node; this node's own view is in the per-node record (reach).
	if d := s.reachCheck(ctx, cfg, false); !d.Up {
		info, ok := s.loadStoreProbe(ctx, cfg)
		if !ok || cfg.Mode != coldtier.ModeLocal {
			info = ColdStoreInfo{Endpoint: cfg.Endpoint, Bucket: cfg.Bucket, CheckedAt: s.now().UTC(), Error: "depoya bu düğümden ulaşılamıyor: " + orStr(d.Reason, "?") + " " + trunc(d.Detail, 200)}
		}
		s.mu.Lock()
		s.store = info
		s.mu.Unlock()
		return
	}
	defer func() { s.saveStoreProbe(ctx, s.storeState()) }()
	s.mu.Lock()
	prev := s.store
	s.mu.Unlock()
	info := ColdStoreInfo{Endpoint: cfg.Endpoint, Bucket: cfg.Bucket, CheckedAt: s.now().UTC(), Objects: prev.Objects, Bytes: prev.Bytes}
	st, err := coldtier.Open(cfg)
	if err == nil {
		cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		var li coldtier.LockInfo
		li, err = st.Inspect(cctx)
		if err == nil {
			info.Reachable, info.LockMode, info.LockYears, info.LockDays = true, li.Mode, li.Years, li.TotalDays()
			// The object count walks the whole list: at most once an hour.
			if s.usageAt.IsZero() || s.now().Sub(s.usageAt) > time.Hour || prev.Endpoint != cfg.Endpoint {
				if objs, by, uerr := st.Usage(cctx, ""); uerr == nil {
					info.Objects, info.Bytes = int64(objs), by
					s.usageAt = s.now()
				}
			}
		}
		cancel()
	}
	if err != nil {
		info.Error = err.Error()
	}
	s.mu.Lock()
	s.store = info
	s.mu.Unlock()
}

// storeState is the last (cached) result of the store probe.
func (s *ColdTierService) storeState() ColdStoreInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.store
}

// ---- durum ----

// Status is the summary state on the dashboard.
func (s *ColdTierService) Status(ctx context.Context) (ColdTierStatus, error) {
	cfg, _, err := s.Config(ctx)
	st := ColdTierStatus{Enabled: cfg.Enabled(), Mode: cfg.Mode, ColdYears: cfg.ColdYears, Hot: ColdHotInfo{HotDays: cfg.HotDays}, Runners: []ColdRunnerNode{}, Reach: []coldReach{}, Late: ColdLateInfo{Issues: []ColdLateIssue{}, Recent: []ColdLateRecord{}, Exceptions: []ColdLateException{}, CatalogConflicts: []ColdCatalogConflict{}}}
	if err != nil || !cfg.Enabled() {
		return st, err
	}
	s.mu.Lock()
	stale := s.now().Sub(s.store.CheckedAt) > 15*time.Minute || s.store.Endpoint != cfg.Endpoint
	s.mu.Unlock()
	if stale {
		s.refreshStore(ctx, cfg)
	}
	s.mu.Lock()
	st.Store = s.store
	s.mu.Unlock()
	// Single source of truth (F9): "store.reachable" agrees with the decision of this process's gate (the cached Inspect result could stay "true" for hours).
	reconcileStoreWithGate(&st.Store, s.reachCheck(ctx, cfg, false))
	s.fillRunners(ctx, &st)
	_ = s.db().QueryRowContext(ctx, `SELECT count(*) FROM cold_store_events WHERE at > $1 AND acknowledged_at IS NULL`, s.now().Add(-7*24*time.Hour)).Scan(&st.Store.Tampered)
	if st.Store.Endpoint == "" {
		st.Store = ColdStoreInfo{Endpoint: cfg.Endpoint, Bucket: cfg.Bucket}
	}
	db := s.db()
	var through sql.NullTime
	_ = db.QueryRowContext(ctx, `SELECT max(block_start), count(*), coalesce(sum(rows), 0) FROM cold_blocks WHERE kind = 'blk'`).Scan(&through, &st.Blocks, &st.Rows)
	if through.Valid {
		st.ExportedThrough = through.Time.Add(coldtier.BlockDur).UTC()
		st.LagSeconds = int64(s.now().Sub(st.ExportedThrough).Seconds())
		if lag := s.now().Add(-coldtier.ExportLag).Sub(st.ExportedThrough); lag > 0 {
			st.BacklogBlocks = int64(lag / coldtier.BlockDur)
		}
	}
	var last sql.NullTime
	_ = db.QueryRowContext(ctx, `SELECT max(finished_at) FROM cold_verify_runs`).Scan(&last)
	if last.Valid {
		st.Verify.LastRunAt = last.Time.UTC()
	}
	// The violation of a block whose day has been merged is tracked in the day check (the block is no longer re-checked on rotation).
	_ = db.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE verified_at IS NOT NULL), count(*) FILTER (WHERE status IN ('ok','cold_only')),
		count(*) FILTER (WHERE `+coldBlockViolationOpen+`), count(*) FILTER (WHERE status = 'pending') FROM cold_blocks`).Scan(&st.Verify.BlocksChecked, &st.Verify.OK, &st.Verify.Violations, &st.Verify.Pending)
	d := &st.Daily
	var mergedThrough sql.NullString
	var rmin sql.NullTime
	_ = db.QueryRowContext(ctx, `SELECT count(DISTINCT day), count(*), coalesce(sum(rows), 0), max(day), count(*) FILTER (WHERE retain_until IS NULL), min(retain_until) FROM cold_days`).
		Scan(&d.Days, &d.Files, &d.Rows, &mergedThrough, &d.Unsealed, &rmin)
	d.MergedThrough = strings.TrimSpace(mergedThrough.String)
	if rmin.Valid {
		d.RetainUntilMin = rmin.Time.UTC()
	}
	_ = db.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE rows > 0 AND purged_at IS NULL AND NOT (merged_days @> days)), count(*) FILTER (WHERE purged_at IS NOT NULL) FROM cold_blocks`).
		Scan(&d.UnmergedBlocks, &d.PurgedBlocks)
	_ = db.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE verified_at IS NOT NULL), count(*) FILTER (WHERE status IN ('ok','cold_only')),
		count(*) FILTER (WHERE status = 'violation'), count(*) FILTER (WHERE status = 'pending') FROM cold_day_checks`).Scan(&d.DaysChecked, &d.DaysOK, &d.DayViolations, &d.DaysPending)
	st.Verify.Violations += d.DayViolations
	var vt sql.NullTime
	_ = db.QueryRowContext(ctx, `SELECT min(block_start) FROM cold_blocks WHERE status = 'pending'`).Scan(&vt)
	if vt.Valid {
		st.Verify.VerifiedThrough = vt.Time.UTC()
	} else if through.Valid {
		st.Verify.VerifiedThrough = st.ExportedThrough
	}
	st.Late = s.lateInfo(ctx)
	st.Gate = s.loadGate(ctx)
	st.Reach = s.reachNodes(ctx)
	if st.Reach == nil {
		st.Reach = []coldReach{}
	}
	// This node's own probe row is the same source: on the first (not yet confirmed) failure the suspect does not stop the gate statements but the store is not shown "reachable" (F9).
	node, host := s.reachNodeKey()
	reconcileStoreWithRows(&st.Store, st.Reach, node, host)
	if ad := s.loadArchiveDisk(ctx); ad.Known {
		st.ArchiveDisk = &ad
	}
	if s.chReady() {
		hot := s.hotInfo(ctx, cfg)
		st.Hot = hot
		var pending uint64
		fin := s.finalizeCutoff(cfg)
		_ = s.a.GM.Repo.Conn.QueryRow(ctx, `SELECT count() FROM `+coldActivityTbl+` WHERE `+coldLiveCond+` AND received_at >= ?`, fin).Scan(&pending)
		st.PendingLiveRows = int64(pending)
	}
	return st, nil
}

// fillRunners fills the status's running-process fields: the per-node view (runners), the last transfer/error and the
// runner / runner_info that the old screens read (the process that ran the round most recently; if there is no fresh record, this control-plane).
func (s *ColdTierService) fillRunners(ctx context.Context, st *ColdTierStatus) {
	view, rows := s.runnersView(ctx)
	st.Runners = view
	st.LastError, st.LastErrorAt, st.LastExportAt = s.runtimeState(ctx, rows)
	st.Runner, st.RunnerInfo = runnerControlPlane, ColdRunnerInfo{Kind: runnerControlPlane, Node: strings.TrimSpace(os.Getenv("QUBESIGHT_NODE_NAME"))}
	st.RunnerInfo.Host, _ = os.Hostname()
	for _, r := range view {
		if r.Active {
			st.RunnerInfo = ColdRunnerInfo{Kind: r.Kind, Node: r.Node, Host: r.Host, NodeInferred: r.NodeInferred, At: r.At}
			st.Runner = r.Kind
			if r.Kind == runnerWorker {
				st.Runner = "worker · " + firstNonEmpty(r.Node, r.Host)
			}
		}
	}
}

// finalizeCutoff: live rows that arrived before this moment count as final.
func (s *ColdTierService) finalizeCutoff(cfg coldtier.Config) time.Time {
	return coldtier.BlockStart(s.now().Add(-time.Duration(cfg.LiveFinalizeHours) * time.Hour))
}

// Blocks, blok listesidir.
func (s *ColdTierService) Blocks(ctx context.Context, from, to time.Time, status string, limit int) ([]ColdBlock, error) {
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	where, args := []string{"TRUE"}, []any{}
	if !from.IsZero() {
		args = append(args, from)
		where = append(where, fmt.Sprintf("block_start >= $%d", len(args)))
	}
	if !to.IsZero() {
		args = append(args, to)
		where = append(where, fmt.Sprintf("block_start < $%d", len(args)))
	}
	if status != "" && status != "all" {
		args = append(args, status)
		where = append(where, fmt.Sprintf("status = $%d", len(args)))
	}
	args = append(args, limit)
	rows, err := s.db().QueryContext(ctx, `SELECT block_start, kind, rows, days, digest, exported_at, verified_at, status, detail, merged_days @> days, purged_at IS NOT NULL FROM cold_blocks WHERE `+
		strings.Join(where, " AND ")+fmt.Sprintf(" ORDER BY block_start DESC, kind LIMIT $%d", len(args)), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ColdBlock{}
	for rows.Next() {
		var b ColdBlock
		var ver sql.NullTime
		var days pq.StringArray
		if err := rows.Scan(&b.BlockStart, &b.Kind, &b.Rows, &days, &b.Digest, &b.ExportedAt, &ver, &b.Status, &b.Detail, &b.Merged, &b.Purged); err != nil {
			return nil, err
		}
		b.Days = []string(days)
		if b.Days == nil {
			b.Days = []string{}
		}
		b.DetailEN = coldTextEN(b.Detail)
		if ver.Valid {
			b.VerifiedAt = ver.Time.UTC()
		}
		b.BlockStart, b.ExportedAt = b.BlockStart.UTC(), b.ExportedAt.UTC()
		out = append(out, b)
	}
	return out, rows.Err()
}

// Violations are the open violation blocks.
func (s *ColdTierService) Violations(ctx context.Context, limit int) ([]ColdViolation, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	// The result of the day check is shown instead of the violation of a block whose day has been merged (the same rows).
	rows, err := s.db().QueryContext(ctx, `SELECT violation FROM (
		SELECT violation, block_start AS t FROM cold_blocks WHERE `+coldBlockViolationOpen+` AND violation IS NOT NULL
		UNION ALL
		SELECT violation, to_date(day, 'YYYYMMDD')::timestamptz AS t FROM cold_day_checks WHERE status = 'violation' AND violation IS NOT NULL) x
		ORDER BY t DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ColdViolation{}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var v ColdViolation
		if json.Unmarshal(raw, &v) == nil {
			if v.Samples == nil {
				v.Samples = []ColdDiffSample{}
			}
			v.Completable = v.Missing == 0 && v.Modified == 0 && v.Extra > 0
			if v.Completable {
				v.AckStatus, v.AckError, v.AckErrorEN = s.ackStatusFor(ctx, v)
				// Acceptance ("Seal without N rows": the rows are put in the locked quarantine) is possible for day and block violations even if the day is sealed; a summary is needed.
				v.Acceptable = v.Digest != ""
			}
			out = append(out, v)
		}
	}
	return out, rows.Err()
}

// ---- alarmlar ----

// evalColdTier: a mismatch with the locked copy (violation), transfer delay/error (lag) and store access/lock (store).
func evalColdTier(ctx context.Context, e *AlertEngine, ec evalContext) (evalResult, error) {
	s := e.asr().ColdTier
	if s == nil {
		return stateful(nil), nil
	}
	cfg, _, err := s.Config(ctx)
	if err != nil || !cfg.Enabled() {
		return stateful(nil), nil
	}
	st, err := s.Status(ctx)
	if err != nil {
		return evalResult{}, err
	}
	var ms []Match
	switch pStr(ec.Rule.Params, "check", "") {
	case "violation":
		vs, err := s.Violations(ctx, 50)
		if err != nil {
			return evalResult{}, err
		}
		for _, v := range vs {
			id := v.Kind + "-" + v.BlockStart.Format(time.RFC3339)
			ms = append(ms, Match{Fingerprint: "cold_violation|" + id, Title: "Log verisi kilitli kopyadan farklı: " + humantime.DateTime(v.BlockStart, "tr") + " UTC",
				Summary:   fmt.Sprintf("%s bloğunda ClickHouse kilitli kopyadan farklı: %d silinmiş, %d değiştirilmiş, %d sonradan eklenmiş satır. Kilitli kopya asıl kayıttır.", humantime.DateTime(v.BlockStart, "tr"), v.Missing, v.Modified, v.Extra),
				TitleEN:   "Log data differs from the locked copy: " + humantime.DateTime(v.BlockStart, "en") + " UTC",
				SummaryEN: fmt.Sprintf("In block %s ClickHouse differs from the locked copy: %d deleted, %d modified, %d later-added %s. The locked copy is the record of truth.", humantime.DateTime(v.BlockStart, "en"), v.Missing, v.Modified, v.Extra, pluralWord(v.Extra, "row", "rows")),
				Count:     v.Missing + v.Modified + v.Extra, Evidence: map[string]any{"block_start": v.BlockStart, "kind": v.Kind, "missing": v.Missing, "modified": v.Modified, "extra": v.Extra}})
		}
	case "lag":
		maxLag := time.Duration(pInt(ec.Rule.Params, "max_lag_minutes", 60)) * time.Minute
		ms = append(ms, coldLagMatches(s, st, maxLag)...)
	case "tamper":
		if rows, err := s.db().QueryContext(ctx, `SELECT object_key, kind, detail, healed, at FROM cold_store_events WHERE at > $1 AND acknowledged_at IS NULL ORDER BY at DESC LIMIT 20`, s.now().Add(-7*24*time.Hour)); err == nil {
			for rows.Next() {
				var key, kind, detail string
				var healed bool
				var at time.Time
				if rows.Scan(&key, &kind, &detail, &healed, &at) != nil {
					continue
				}
				title := map[string]string{"hidden": "Kilitli depoda dosya gizlenmiş", "overwritten": "Kilitli depoda dosyanın üstüne yazılmış", "changed": "Kilitli depoda blok dosyası değişmiş"}[kind]
				titleEN := map[string]string{"hidden": "File hidden in the locked store", "overwritten": "File overwritten in the locked store", "changed": "Block file changed in the locked store"}[kind]
				if t, tEN := vaultCheckEventTitle(kind); t != "" {
					title, titleEN = t, tEN // found by the vault integrity check (Enterprise: coldtier_vaultcheck_ee.go)
				}
				if title == "" {
					title, titleEN = "Kilitli depoda müdahale", "Tampering in the locked store"
				}
				sum, sumEN := key+": "+detail, key+": "+orTR(coldTextEN(detail), detail)
				if isVaultCheckKind(kind) {
					// Found by the vault integrity check: the product never repairs these itself; the next step is for the administrator.
					tr, en := vaultFindingNextStep(kind)
					sum += " " + tr
					sumEN += " " + en
				} else if healed {
					sum += " Asıl (kilitli) sürüm geri getirildi; depoya erişimi olan hesapları inceleyin."
					sumEN += " The original (locked) version was restored; review the accounts that have access to the store."
				} else {
					sum += " Otomatik düzeltilemedi; asıl sürüm depoda kilitli duruyor."
					sumEN += " Could not be repaired automatically; the original version is still locked in the store."
				}
				ms = append(ms, Match{Fingerprint: "cold_store|tamper|" + kind + "|" + key, Title: title, Summary: trunc(sum, 600), TitleEN: titleEN, SummaryEN: trunc(sumEN, 600),
					Evidence: map[string]any{"key": key, "kind": kind, "healed": healed, "at": at}})
			}
			rows.Close()
		}
	case "store":
		// Per-node reachability (2.0.140): every node that cannot see the store opens its own alarm (reason + since when); the alarm closes when it sees it.
		perNode := 0
		for _, r := range st.Reach {
			if r.Reachable || !r.Confirmed || s.now().Sub(r.CheckedAt) > 10*time.Minute {
				continue
			}
			// 2.0.140: in local mode (an unmigrated cluster) the store is by design only on the first node; the other node's not seeing it is not a persistent high alarm but a recommendation + runner badge.
			if !s.storeExpectedOn(ctx, cfg, r.Node) {
				continue
			}
			perNode++
			why, whyEN := reachReasonText(r.Reason)
			fp := "cold_store|unreachable"
			if r.Node != "" {
				fp += "|" + r.Node
			}
			who, whoEN := "Bu düğüm", "This node"
			if r.Node != "" {
				who, whoEN = "Düğüm "+r.Node, "Node "+r.Node
			}
			ms = append(ms, Match{Fingerprint: fp, Title: "Kilitli depoya ulaşılamıyor" + map[bool]string{true: " (" + r.Node + ")", false: ""}[r.Node != ""],
				Summary:   fmt.Sprintf("%s: %s adresindeki depoya %s'ten beri ulaşamıyor: %s. Arşiv günleri okunamıyor, canlı veri gösteriliyor; arşiv işleri bu düğümde başlamıyor.", who, r.Endpoint, humantime.DateTime(r.Since, "tr"), why),
				TitleEN:   "Locked store unreachable" + map[bool]string{true: " (" + r.Node + ")", false: ""}[r.Node != ""],
				SummaryEN: fmt.Sprintf("%s cannot reach the store at %s since %s: %s. Archive days cannot be read (live data is shown) and archive jobs do not start on this node.", whoEN, r.Endpoint, humantime.DateTime(r.Since, "en"), whyEN),
				Evidence:  map[string]any{"node": r.Node, "endpoint": r.Endpoint, "reason": r.Reason, "detail": r.Detail, "since": r.Since}})
		}
		for _, r := range st.Reach {
			if r.Reachable && r.CertExpiring && s.now().Sub(r.CheckedAt) <= 10*time.Minute {
				ms = append(ms, Match{Fingerprint: "cold_store|cert_expiring|" + r.Node, Title: "Arşiv sunucusunun sertifikası yakında bitiyor",
					Summary:   fmt.Sprintf("%s: sertifikanın bitişine %d gün kaldı (%s). Süresi dolunca arşive ulaşılamaz.", r.Endpoint, r.CertDaysLeft, humantime.DateTime(r.CertNotAfter, "tr")),
					TitleEN:   "The archive server certificate expires soon",
					SummaryEN: fmt.Sprintf("%s: the certificate expires in %d days (%s). The archive becomes unreachable when it expires.", r.Endpoint, r.CertDaysLeft, humantime.DateTime(r.CertNotAfter, "en")),
					Evidence:  map[string]any{"node": r.Node, "days_left": r.CertDaysLeft, "not_after": r.CertNotAfter}})
			}
		}
		if perNode > 0 {
			// The per-node alarm is the real information; the old general alarm must not say the same event a second time.
		} else if !st.Store.CheckedAt.IsZero() && !st.Store.Reachable {
			ms = append(ms, Match{Fingerprint: "cold_store|unreachable", Title: "Kilitli depoya ulaşılamıyor", Summary: cfg.Endpoint + ": " + trunc(st.Store.Error, 300),
				TitleEN: "Locked store unreachable", SummaryEN: cfg.Endpoint + ": " + trunc(st.Store.Error, 300),
				Evidence: map[string]any{"endpoint": cfg.Endpoint, "error": st.Store.Error}})
		} else if want := int(cfg.BlockLock() / (24 * time.Hour)); st.Store.Reachable && (st.Store.LockMode != cfg.ObjectLockMode() || st.Store.LockDays < want) {
			ms = append(ms, Match{Fingerprint: "cold_store|lock", Title: "Kilitli deponun kilidi beklenenden zayıf",
				Summary:   fmt.Sprintf("Bucket %s: varsayılan kilit %q, %d gün (beklenen %s, en az %d gün).", cfg.Bucket, st.Store.LockMode, st.Store.LockDays, cfg.ObjectLockMode(), want),
				TitleEN:   "Locked store's lock is weaker than expected",
				SummaryEN: fmt.Sprintf("Bucket %s: default lock %q, %d days (expected %s, at least %d days).", cfg.Bucket, st.Store.LockMode, st.Store.LockDays, cfg.ObjectLockMode(), want),
				Evidence:  map[string]any{"lock_mode": st.Store.LockMode, "lock_days": st.Store.LockDays}})
		}
		ms = append(ms, clockSkewMatches(st.Reach, s.now())...)
		if st.ArchiveDisk != nil {
			ms = append(ms, archiveDiskMatches(*st.ArchiveDisk, s.now())...)
		}
		var late int64
		_ = s.db().QueryRowContext(ctx, `SELECT count(*) FROM cold_days WHERE retain_until IS NULL AND created_at < $1`, s.now().Add(-time.Hour)).Scan(&late)
		if late > 0 {
			ms = append(ms, Match{Fingerprint: "cold_store|unsealed", Title: "Günlük dosyaların uzun kilidi kurulamadı",
				Summary:   fmt.Sprintf("%d günlük dosyanın %d yıllık kilidi bir saattir kurulamadı; dosyalar yalnız kısa (blok) kilidiyle korunuyor. Bakım turu yeniden deniyor.", late, cfg.ColdYears),
				TitleEN:   "Long-term lock could not be set on daily files",
				SummaryEN: fmt.Sprintf("The %d-year lock on %s could not be set for an hour; %s protected only by the short (block) lock. The maintenance cycle keeps retrying.", cfg.ColdYears, enCount(late, "daily file", "daily files"), pluralWord(late, "the file is", "the files are")),
				Count:     late, Evidence: map[string]any{"unsealed": late}})
		}
	}
	return stateful(ms), nil
}

// clearRunnerError deletes the last error in this process's node record (so that a node not joining the rounds does not look "stalled" with its old error).
func (s *ColdTierService) clearRunnerError(ctx context.Context) {
	db := s.db()
	if db == nil {
		return
	}
	s.mu.Lock()
	s.lastErr = ""
	s.mu.Unlock()
	_, _ = db.ExecContext(ctx, `UPDATE system_settings SET value = value - 'error' - 'error_at', updated_at = NOW() WHERE key = $1`, settingColdRunnerPrefix+s.identity().ID)
}

const settingColdStoreProbe = "cold_tier_store_probe" // the last probe of the process that sees the store (the other nodes read it in local mode)

// saveStoreProbe shares the store probe.
func (s *ColdTierService) saveStoreProbe(ctx context.Context, info ColdStoreInfo) {
	db := s.db()
	if db == nil || info.CheckedAt.IsZero() || dropPlanReadOnly(ctx) { // the plan (-cold-drop-plan) writes no state: the probe is not shared
		return
	}
	raw, _ := json.Marshal(info)
	_, _ = db.ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, settingColdStoreProbe, string(raw))
}

// loadStoreProbe is another node's last probe (the same store, the last 30 minutes).
func (s *ColdTierService) loadStoreProbe(ctx context.Context, cfg coldtier.Config) (ColdStoreInfo, bool) {
	db := s.db()
	if db == nil {
		return ColdStoreInfo{}, false
	}
	var raw []byte
	if err := db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, settingColdStoreProbe).Scan(&raw); err != nil {
		return ColdStoreInfo{}, false
	}
	var info ColdStoreInfo
	if json.Unmarshal(raw, &info) != nil || info.Endpoint != cfg.Endpoint || info.Bucket != cfg.Bucket || s.now().Sub(info.CheckedAt) > 30*time.Minute {
		return ColdStoreInfo{}, false
	}
	return info, true
}

// coldLagMatches are the matches of the "lag" alarm check: transfer error, transfer wait (reason), completion/seal errors, transfer delay.
func coldLagMatches(s *ColdTierService, st ColdTierStatus, maxLag time.Duration) []Match {
	var ms []Match
	if st.LastError != "" && s.now().Sub(st.LastErrorAt) < 30*time.Minute {
		ms = append(ms, Match{Fingerprint: "cold_lag|error", Title: "Kilitli depoya aktarım hata veriyor", Summary: "Son aktarım hatası: " + trunc(st.LastError, 400),
			TitleEN: "Export to the locked store failing", SummaryEN: "Last export error: " + trunc(st.LastError, 400),
			Evidence: map[string]any{"error": st.LastError, "at": st.LastErrorAt}})
	}
	// The version gate is holding the round (fourth review H2): if an old node keeps writing heartbeats or this binary is older than the schema, no new data is written to the archive; the alarm names the node.
	if g := st.Gate; g != nil {
		ms = append(ms, Match{Fingerprint: "cold_lag|gate", Title: "Soğuk katman turu sürüm kapısında bekliyor: arşive yeni veri yazılmıyor",
			Summary:   g.Reason + fmt.Sprintf(" (çalışan sürüm %s, gereken en az %s).", orStr(g.Running, "?"), g.Required),
			TitleEN:   "The cold-tier cycle is waiting on the version gate: no new data is archived",
			SummaryEN: g.ReasonEN + fmt.Sprintf(" (running %s, required at least %s).", orStr(g.Running, "?"), g.Required),
			Evidence:  map[string]any{"required": g.Required, "running": g.Running, "waiting_on": g.WaitingOn, "reason": g.ReasonEN, "since": g.At}})
	}
	// In ordinary replication part downloads produce a short wait: only a wait longer than ~10 minutes becomes an alarm (always visible in the status).
	if h := st.Late.Hold; h != nil && s.now().Sub(h.Since) >= coldHoldAlarmAfter {
		ms = append(ms, Match{Fingerprint: "cold_lag|hold", Title: "Kilitli depoya aktarım bir yazım yüzünden bekliyor",
			Summary:   fmt.Sprintf("%s: %s (%s'ten beri; kapsam: %s). Yazım bitince blok tam hâliyle aktarılır.", humantime.DateTime(h.Block, "tr"), h.Reason, humantime.DateTime(h.Since, "tr"), orStr(h.Scope, h.ScopeEN)),
			TitleEN:   "Export to the locked store is held by an insert",
			SummaryEN: fmt.Sprintf("Block %s: %s (since %s; scope: %s). The block is exported in full when the insert finishes.", humantime.DateTime(h.Block, "en"), h.ReasonEN, humantime.DateTime(h.Since, "en"), orStr(h.ScopeEN, h.Scope)),
			Evidence:  map[string]any{"reason": h.ReasonEN, "scope": h.ScopeEN, "since": h.Since, "block": h.Block}})
	}
	for _, is := range st.Late.Issues {
		if is.Hold {
			continue
		}
		ms = append(ms, Match{Fingerprint: "cold_lag|heal|" + is.Scope + "|" + is.ID, Title: "Geç satır tamamlama / günlük mühür hatası: " + is.ID,
			Summary: "Neden: " + trunc(is.Message, 400), TitleEN: "Late-row completion / day sealing failed: " + is.ID, SummaryEN: "Reason: " + trunc(orStr(is.MessageEN, is.Message), 400),
			Evidence: map[string]any{"scope": is.Scope, "id": is.ID, "error": orStr(is.MessageEN, is.Message), "tried_at": is.TriedAt}})
	}
	for _, c := range st.Late.CatalogConflicts {
		ms = append(ms, Match{Fingerprint: "cold_lag|catalog_conflict|" + strconv.FormatInt(c.ExceptionID, 10), Title: fmt.Sprintf("Karar #%d: kilitli depo ile PostgreSQL farklı kayıt taşıyor", c.ExceptionID),
			Summary:   fmt.Sprintf("Karar #%d hem kilitli depoda hem PostgreSQL'de var ve satır kümeleri farklı (depo %s, PostgreSQL %s). Yönetici incelemesi gerekir.", c.ExceptionID, c.StoreDigest, c.PGDigest),
			TitleEN:   fmt.Sprintf("Decision #%d: the locked store and PostgreSQL hold different records", c.ExceptionID),
			SummaryEN: fmt.Sprintf("Decision #%d exists in both the locked store and PostgreSQL with different row sets (store %s, PostgreSQL %s). An administrator must review it.", c.ExceptionID, c.StoreDigest, c.PGDigest),
			Evidence:  map[string]any{"exception_id": c.ExceptionID, "store_digest": c.StoreDigest, "pg_digest": c.PGDigest, "pg_state": c.PGState}})
	}
	if !st.ExportedThrough.IsZero() && time.Duration(st.LagSeconds)*time.Second > maxLag {
		ms = append(ms, Match{Fingerprint: "cold_lag|behind", Title: "Kilitli depoya aktarım geride",
			Summary:   fmt.Sprintf("Son aktarılan an %s; aktarım %s geride (eşik %s). Bu süredeki veri henüz kilitli değil.", humantime.DateTime(st.ExportedThrough, "tr"), roundDur(time.Duration(st.LagSeconds)*time.Second), roundDur(maxLag)),
			TitleEN:   "Export to the locked store lagging",
			SummaryEN: fmt.Sprintf("Exported through %s; the export is %s behind (threshold %s). Data from this period is not locked yet.", humantime.DateTime(st.ExportedThrough, "en"), roundDurEN(time.Duration(st.LagSeconds)*time.Second), roundDurEN(maxLag)),
			Evidence:  map[string]any{"exported_through": st.ExportedThrough, "lag_seconds": st.LagSeconds}})
	}
	return ms
}

// simReplica: replicated table imitation in tests (local uuid, host, replica state row).
type simReplica struct {
	uuid, host string
	row        replicaRow
}

// storeExpectedOn: is this node expected to see the store. The local MinIO (mode local, no placement) in a cluster is only on the source node; for the other nodes a migration recommendation
// is shown instead of a warning. An external store, vault, witness and company S3 are expected to be visible from every node.
func (s *ColdTierService) storeExpectedOn(ctx context.Context, cfg coldtier.Config, node string) bool {
	if node == "" || cfg.Mode != coldtier.ModeLocal || cfg.Placement != "" {
		return true
	}
	spec, ok, err := loadClusterSpec(ctx, s.db())
	if err != nil || !ok || clusterSourceNode(spec) == "" {
		return true
	}
	return node == clusterSourceNode(spec)
}

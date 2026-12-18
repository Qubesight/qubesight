// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/qubesight/control-plane/internal/api"
	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/buildinfo"
	"github.com/qubesight/control-plane/internal/capabilities"
	"github.com/qubesight/control-plane/internal/db"
	"github.com/qubesight/control-plane/internal/dnsfanout"
	"github.com/qubesight/control-plane/internal/eehook"
	"github.com/qubesight/control-plane/internal/ingestallow"
	"github.com/qubesight/control-plane/internal/jobs"
	"github.com/qubesight/control-plane/internal/license"
	"github.com/qubesight/control-plane/internal/metadata"
	"github.com/qubesight/control-plane/internal/secrets"
	"github.com/qubesight/control-plane/internal/setup"
	"github.com/qubesight/control-plane/internal/snmpd"
	"github.com/qubesight/control-plane/internal/worker"
)

var (
	startTime  = time.Now()
	isDraining atomic.Bool

	// buildVersion is the release this binary was built from (-ldflags "-X main.buildVersion=2.1.0"); the in-app
	// updater reads it from /healthz to prove a new replica runs the release a patch declares.
	buildVersion = "dev"
)

// workerRole selects which part of the worker a process runs. The default ("all") is the historical single-process
// worker. Production stacks run "processing" (Kafka/Event Hub/Kinesis ingestion, restore, health; any number of
// replicas, which is what makes blue/green updates possible) and one "snmp" process that owns the UDP trap port.
type workerRole struct {
	name       string
	processing bool
	snmp       bool
}

// waitPostgresSchema verifies that PostgreSQL is reachable and the schema is current. The schema is updated by the control-plane
// migrations; during a patch the worker may start before it, or a Patroni failover may be in progress. So the processing
// role does not exit immediately, it waits 10 minutes with increasing intervals. Only the SNMP role does not wait: the error is logged and trap
// ingest continues (jobs that need PostgreSQL give their own error).
// recoverAggregationLoop recovers an aggregate pause left half-done when there is no ongoing restore; it keeps retrying while the marker remains.
func recoverAggregationLoop(ctx context.Context, repo *db.ClickHouseRepo, pg func() *sql.DB) {
	restoreActive := func(ctx context.Context) (bool, error) {
		conn := pg()
		if conn == nil {
			return false, errors.New("PostgreSQL bağlantısı yok")
		}
		var n int
		err := conn.QueryRowContext(ctx, `SELECT count(*) FROM background_jobs WHERE type = 'restore' AND status = 'running' AND lease_expires_at > NOW()`).Scan(&n)
		return n > 0, err
	}
	for {
		if !repo.RecoverActivityAggregation(ctx, restoreActive) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Minute):
		}
	}
}

func waitPostgresSchema(repo *metadata.PostgresRepository, role workerRole) error {
	check := func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := repo.Ping(ctx); err != nil {
			return err
		}
		return repo.Init(ctx)
	}
	err := check()
	if err == nil {
		return nil
	}
	if !role.processing {
		log.Printf("[worker] could not verify the PostgreSQL schema, SNMP ingestion starts anyway: %v", err)
		return nil
	}
	deadline := time.Now().Add(10 * time.Minute)
	wait := 2 * time.Second
	for time.Now().Before(deadline) {
		log.Printf("[worker] the PostgreSQL schema is not ready yet, will retry after %s: %v", wait, err)
		time.Sleep(wait)
		if err = check(); err == nil {
			return nil
		}
		if wait < 30*time.Second {
			wait *= 2
		}
	}
	return err
}

func parseWorkerRole(v string) workerRole {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "processing":
		return workerRole{name: "processing", processing: true}
	case "snmp":
		return workerRole{name: "snmp", snmp: true}
	default:
		return workerRole{name: "all", processing: true, snmp: true}
	}
}

type workerLogBuffer struct {
	mu        sync.RWMutex
	lines     []string
	max       int
	listeners map[chan string]struct{}
}

func newWorkerLogBuffer(max int) *workerLogBuffer {
	return &workerLogBuffer{
		max:       max,
		lines:     make([]string, 0, max),
		listeners: make(map[chan string]struct{}),
	}
}

func (b *workerLogBuffer) Write(p []byte) (n int, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := string(p)
	for _, l := range strings.Split(strings.TrimRight(s, "\r\n"), "\n") {
		clean := strings.TrimSpace(l)
		if clean == "" {
			continue
		}
		b.lines = append(b.lines, clean)
		if len(b.lines) > b.max {
			b.lines = b.lines[len(b.lines)-b.max:]
		}
		for ch := range b.listeners {
			select {
			case ch <- clean:
			default:
			}
		}
	}
	return len(p), nil
}

func (b *workerLogBuffer) GetLines(tail int) []string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if tail <= 0 || tail > len(b.lines) {
		tail = len(b.lines)
	}
	start := len(b.lines) - tail
	res := make([]string, tail)
	copy(res, b.lines[start:])
	return res
}

func (b *workerLogBuffer) Subscribe() chan string {
	b.mu.Lock()
	defer b.mu.Unlock()
	ch := make(chan string, 100)
	b.listeners[ch] = struct{}{}
	return ch
}

func (b *workerLogBuffer) Unsubscribe(ch chan string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.listeners, ch)
	close(ch)
}

func main() {
	// "-build-info": what this binary is (release checks of images read it; no secrets, no network, exits at once).
	if len(os.Args) > 1 && os.Args[1] == "-build-info" {
		fmt.Printf("build=%s code=%s version=%s\n", buildinfo.Label(), buildinfo.CodeEdition(), buildVersion)
		os.Exit(0)
	}
	// the worker and snmp-trap are on two networks (default + metadata_private): service names are asked of all name servers (internal/dnsfanout).
	dnsfanout.Install()
	if err := secrets.ValidateProductionKey(); err != nil {
		log.Fatal(err)
	}
	logBuf := newWorkerLogBuffer(1000)
	log.SetOutput(io.MultiWriter(os.Stderr, logBuf))

	// The api package reports this binary's release too (cold-tier heartbeat, manifests, backup escrow), not the stack's .env value.
	api.BuildVersion = buildVersion
	role := parseWorkerRole(os.Getenv("WORKER_ROLE"))
	log.Printf("[worker] Qubesight Dedicated Background Worker %s starting (role: %s)...", buildVersion, role.name)
	dnsfanout.LogStartup("[worker]", 45*time.Second)

	clickhouseAddr := os.Getenv("CLICKHOUSE_ADDR")
	if clickhouseAddr == "" {
		clickhouseAddr = "qubesight_clickhouse:9000"
	}
	repo, err := db.NewClickHouseRepo(clickhouseAddr)
	if err != nil {
		log.Fatalf("[worker] ClickHouse connection error (%s): %v", clickhouseAddr, err)
	}

	if strings.EqualFold(os.Getenv("CLICKHOUSE_SCHEMA_MANAGED"), "true") {
		if err := repo.VerifyActivityAggregateTables(context.Background()); err != nil {
			log.Fatalf("[worker] setup-managed ClickHouse schema validation failed: %v", err)
		}
	} else {
		if err := repo.Conn.Exec(context.Background(),
			"ALTER TABLE global_db_activity_logs ADD COLUMN IF NOT EXISTS signature_hash String, ADD COLUMN IF NOT EXISTS source String"); err != nil {
			log.Printf("[worker] signature_hash/source column check warning: %v", err)
		}
		if err := repo.EnsureAggregateTables(context.Background()); err != nil {
			log.Fatalf("[worker] aggregate migration failed: %v", err)
		}
		// Session events + statement measurements (2.0.101): best effort; if it cannot be set up ingest continues (derived information).
		db.EnsureSessionMetricTables(context.Background(), repo.Conn)
	}

	// Restore keeps long-lived maps of millions of objects; with the default GOGC=100 GC
	// ate ~35-40% of CPU (pprof). On a worker with plenty of memory the threshold is raised.
	if os.Getenv("GOGC") == "" {
		debug.SetGCPercent(400)
	}

	// With GOGC=400 the heap target is 5 times the live data; with events with large SQL this exceeds the container limit (default 1 GiB) and the kernel kills the worker with OOM,
	// the worker re-reads the same messages and dies again. If GOMEMLIMIT is not given, 80% of the limit becomes a soft memory ceiling: GC becomes more frequent near the ceiling, the worker does not die.
	if os.Getenv("GOMEMLIMIT") == "" {
		if lim := containerMemoryLimit(); lim > 0 {
			debug.SetMemoryLimit(lim / 100 * 80)
			log.Printf("[worker] memory ceiling: container limit %d MiB, GC ceiling %d MiB", lim>>20, (lim/100*80)>>20)
		}
	}

	// Restore resolves the verb/object information at write time; old behaviour if the column is absent.
	api.EnsureResolvedMetadataColumn(context.Background(), repo.Conn)
	repo.EnsureRedundantColumnsDropped(context.Background())
	// The column for unmapped alarm template keys (additional_info): added if absent; if there is no permission ingest continues with the old INSERT (no event is rejected).
	db.EnsureAdditionalInfoColumn(context.Background(), repo.Conn)

	// Background worker context for graceful shutdown
	workerCtx, cancelWorkers := context.WithCancel(context.Background())
	defer cancelWorkers()

	// Kafka Ingestion Worker
	// KAFKA_BROKERS can take several comma-separated addresses (cluster: even if the local broker is down, start from the others).
	var kafkaBrokers []string
	for _, b := range strings.Split(os.Getenv("KAFKA_BROKERS"), ",") {
		if b = strings.TrimSpace(b); b != "" {
			kafkaBrokers = append(kafkaBrokers, b)
		}
	}
	if len(kafkaBrokers) == 0 {
		kafkaBrokers = []string{"qubesight_redpanda:29092"}
	}
	gm := api.NewGuardiumManager(repo)
	if role.processing {
		go func() {
			// Complete the Guardium self-audit records written to the mirror (ga_*) into the report table (idempotent).
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			gm.BackfillSelfAudit(ctx)
		}()
	}
	gm.SetBaseContext(workerCtx)
	// The worker carries no administrator credentials: the control-plane (admin role) prepares the schema, the worker connects only
	// with the qubesight_app working role. If the DSN is not given directly it is built from the POSTGRES_HOST/..._PASSWORD_FILE settings.
	postgresDSN := setup.MetadataRuntimeDSNFromEnv()
	if postgresDSN == "" {
		log.Fatal("worker requires POSTGRES_METADATA_DSN (or POSTGRES_HOST with POSTGRES_RUNTIME_PASSWORD_FILE) for durable schedules and restore jobs")
	}
	postgresRepo, err := metadata.NewPostgresRepositoryFromDSN(postgresDSN)
	if err != nil {
		log.Fatalf("[worker] could not open the PostgreSQL connection: %v", err)
	}
	defer postgresRepo.Close()
	if err := waitPostgresSchema(postgresRepo, role); err != nil {
		log.Fatalf("[worker] could not verify the PostgreSQL schema: %v", err)
	}
	// If there was a crash during a restore, recover the stopped aggregate views. Runs in the background: recovery can reprocess data for hours
	// and must not hold up startup (the health endpoint). If there is an ongoing restore (including that of the old copy in a side-by-side switch)
	// the marker is not touched; while the marker remains it is checked again every 5 minutes.
	if role.processing {
		go recoverAggregationLoop(workerCtx, repo, postgresRepo.DB)
		// Heartbeat: cluster status and the alarm see by this a node whose worker is not running (2.0.101, B5).
		api.StartWorkerBeat(workerCtx, postgresRepo.DB(), repo.Conn)
	}
	gm.SetDBProvider(postgresRepo)
	// Edition gate (same as the control-plane): Enterprise background jobs (e.g. Guardium daily automatic restore, scheduled report
	// delivery) run with a valid Enterprise license. The license is read from PostgreSQL, refreshed every minute.
	licMgr := license.NewLicenseManager(postgresRepo, license.NewEmbeddedTrustedKeyStore(), os.Getenv("DEPLOYMENT_ID"), os.Getenv("NODE_ID"))
	// On an AWS Marketplace install the marketplace entitlement the control-plane recorded is trusted (the worker does not ask AWS).
	// If the setting is not in this node's .env (a node joining the cluster) the cluster setting the first node wrote to PostgreSQL is used.
	if mc, ok, _ := license.ResolveAWSMarketplaceConfig(workerCtx, postgresRepo.DB(), os.Getenv); ok {
		licMgr.RegisterMarketplaceAdapter(license.NewAWSLicenseManagerAdapter(mc, nil))
	}
	licMgr.SetTrialStore(postgresRepo.DB)
	// On an Azure Marketplace install the entitlement the control-plane recorded from the IMDS plan is trusted (the worker does not ask IMDS).
	if license.AzureMarketplaceFromEnv(os.Getenv) {
		licMgr.RegisterMarketplaceAdapter(license.NewAzurePlanAdapter())
	}
	if err := licMgr.Init(workerCtx); err != nil {
		log.Printf("[worker] could not read the license (starting as the Community edition, retried every minute): %v", err)
	}
	capabilities.SetLicenseCheck(licMgr.IsEnterprise)
	licMgr.StartAutoReload(workerCtx, time.Minute)
	// All settings are in PostgreSQL (ingest policies, integrations...): the worker reads them from here with the application role.
	worker.SetConfigDB(postgresRepo.DB)
	// While disaster recovery data is arriving events are not written (they wait in Kafka): the first read is done before ingest starts.
	worker.StartRestoreGateWatcher(workerCtx)
	// Slow operation log / duration line switches (system_settings slowlog_ingest; off by default).
	worker.StartSlowlogSettingsLoader(workerCtx)

	controlPlaneURL := os.Getenv("CONTROL_PLANE_URL")
	if controlPlaneURL == "" {
		controlPlaneURL = "http://control-plane:8080"
	}
	// The same resolution as AuthMiddleware: INTERNAL_API_TOKEN, WORKER_SHARED_SECRET, INTERNAL_API_TOKEN_FILE, SECRETS_DIR/internal_service_token.
	sharedSecret := auth.GetInternalServiceToken()
	if sharedSecret == "" {
		log.Fatal("worker metadata service credential is required")
	}
	workerID, hostErr := os.Hostname()
	if hostErr != nil || strings.TrimSpace(workerID) == "" {
		workerID = "worker"
	}
	gm.SetHealthLeaseProvider(api.NewHTTPGuardiumHealthLeaseProvider(controlPlaneURL, sharedSecret), "guardium-health-"+workerID)
	metaClient := metadata.NewInternalClient(controlPlaneURL, sharedSecret)

	var ingestionWorker *worker.IngestionWorker
	ingestionDone := make(chan struct{})
	if role.processing {
		ingestionWorker = worker.NewIngestionWorker(kafkaBrokers, []string{"raw-db-logs", "filebeat-db-logs"}, repo.Conn)
		ingestionWorker.SetMetadataClient(metaClient)
		go func() { defer close(ingestionDone); ingestionWorker.Start(workerCtx) }()
		log.Printf("[worker] Kafka ingestion worker started (%v)", kafkaBrokers)

		// Cloud ingest sources (Event Hub, AWS Kinesis / Database Activity Streams, CloudWatch Logs direct read) are Enterprise code that registers itself
		// (internal/eehook, cloud_sources_ee.go); empty in the Community build. They start here, before the ingest-policy and lifecycle watchers, as before.
		eehook.Apply(eehook.WorkerSources, &eehook.Env{Ctx: workerCtx, Values: map[string]any{"conn": repo.Conn, "meta": metaClient, "pgdb": postgresRepo.DB}})

		// Ingest policy watcher (LOG/IGNORE decision on all integration lines; the policy from PostgreSQL)
		worker.StartIngestPolicyWatcher(workerCtx, repo.Conn)
		worker.StartLifecycleWatcher(workerCtx, repo.Conn)
	} else {
		close(ingestionDone)
	}

	vectorAddr := os.Getenv("VECTOR_SYSLOG_ADDR")
	if vectorAddr == "" {
		vectorAddr = "qubesight_vector:5140"
	}

	// SNMP live stream: Guardium alerter "Notification by SNMP using LEEF
	// message template" traps (v1/v2c and v3 USM, UDP).
	snmpAddr := os.Getenv("SNMP_TRAP_ADDR")
	if snmpAddr == "" {
		snmpAddr = "0.0.0.0:162"
	}
	// v1/v2c community: from the SNMP setting in PostgreSQL (the value entered in the UI and applied to Guardium; it returns with the backup). Until it is read the product's
	// default applies; the setting is applied at every reload (startup, snmp-reload).
	var snmpServer *snmpd.Server
	if role.snmp {
		snmpServer = snmpd.New(snmpAddr, snmpd.DefaultCommunity, vectorAddr)
	}

	snmpLoader := &snmpConfigLoader{read: gm.GetSMTPSettingsWithDecryptedPasswords}
	if snmpServer != nil {
		snmpLoader.setCommunity = snmpServer.SetCommunity
	}
	loadSNMPConfig := snmpLoader.load
	// Source IP allow list of the log ingest endpoints (ingestallow): the SNMP listener reads the list from PostgreSQL (before it starts listening, then every 15 s
	// and immediately on snmp-reload); it prefixes the lines it forwards to Vector with the internal transport marker. Accept/reject counters (SNMP sources, the TCP peer of events from Vector,
	// summaries of sources Vector rejected) are written to the ingest_source_seen table. On a read error the last applied list is kept.
	seenRec := ingestallow.NewSeenRecorder(workerID)
	worker.SetSourceSeenRecorder(seenRec)
	go seenRec.Run(workerCtx, postgresRepo.DB, 30*time.Second)
	var allowErrLogged atomic.Bool
	loadSourceAllowlist := func(ctx context.Context) {
		if snmpServer == nil {
			return
		}
		dbx := postgresRepo.DB()
		st, err := ingestallow.Load(ctx, dbx)
		if err != nil {
			if allowErrLogged.CompareAndSwap(false, true) {
				log.Printf("[worker] could not read the ingest source allow list (the last applied list is kept): %v", err)
			}
			return
		}
		allowErrLogged.Store(false)
		if tok, err := ingestallow.InternalToken(ctx, dbx); err == nil {
			snmpServer.SetForwardToken(tok)
		}
		snmpServer.SetSourceAllowlist(st)
	}

	if snmpServer != nil {
		snmpServer.SetV3Config(loadSNMPConfig())
		snmpServer.SetSeenRecorder(seenRec)
		func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			loadSourceAllowlist(ctx)
		}()
		go func() {
			t := time.NewTicker(15 * time.Second)
			defer t.Stop()
			for {
				select {
				case <-workerCtx.Done():
					return
				case <-t.C:
					ctx, cancel := context.WithTimeout(workerCtx, 10*time.Second)
					loadSourceAllowlist(ctx)
					cancel()
					// If the SNMP setting could not be read at startup (the listener is on the product default) it is retried until the setting is read.
					if !snmpLoader.loaded() {
						snmpServer.SetV3Config(snmpLoader.load())
					}
				}
			}
		}()
		if err := snmpServer.Start(); err != nil {
			log.Printf("[worker] could not start the SNMP trap listener (%s): %v", snmpAddr, err)
		}
	}

	if role.processing {
		// 2. Guardium Health Checker
		gm.StartGuardiumHealthWorker()
		log.Println("[worker] Guardium device health checker is active")

		// 3. Data Restore Engine & Scheduler
		api.SetRestoreJobStore(jobs.NewPostgresJobStoreWithProvider(postgresRepo))
		log.Println("[worker] restore jobs and schedules run directly on PostgreSQL")

		gm.StartRestoreRecoveryLoop()
		if os.Getenv("RESTORE_SCHEDULER_MODE") != "external" {
			gm.StartRestoreScheduler()
			log.Println("[worker] automatic restore recovery loop and the built-in scheduler are active")
		} else {
			log.Println("[worker] automatic restore recovery loop is active; the scheduler runs as a separate service")
		}

		// 4. Immutable archive (cold tier): transfer to the locked store, daily merge, verification, store maintenance. Runs in the same process
		// as Restore (merge waits while a restore is running); in a cluster a single copy runs with the cluster lock, the control-plane runs it only if there is no worker.
		api.StartColdTierWorker(workerCtx, gm)
	}

	// 4. REST API (for the Control Plane Gateway and UI tracking)
	// snmp-reload: together with the SNMP settings the ingest source allow list is also re-read immediately (the control-plane calls it when the list is saved).
	reloadSNMP := func() snmpd.V3Config {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		loadSourceAllowlist(ctx)
		return loadSNMPConfig()
	}
	mux := createWorkerMux(repo, ingestionWorker, snmpServer, gm, logBuf, clickhouseAddr, reloadSNMP, role)

	port := os.Getenv("PORT")
	if port == "" {
		port = "8088"
	}

	server := &http.Server{
		Addr:         ":" + port,
		Handler:      api.CorrelationAndTimingMiddleware(auth.WorkerAuthMiddleware(mux)),
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 30 * time.Minute, // For long-running restore/scan requests
	}

	go func() {
		log.Printf("[worker] REST API listening on :%s", port)
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("[worker] HTTP server error: %v", err)
		}
	}()

	// Graceful shutdown
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	sig := <-quit

	log.Printf("[worker] Shutting down gracefully (signal: %v)...", sig)
	isDraining.Store(true)

	// Cancel background workers context
	cancelWorkers()

	// Stop SNMP trap listener
	if snmpServer != nil {
		snmpServer.Stop()
	}

	// Close Kafka ingestion worker
	select {
	case <-ingestionDone:
	case <-time.After(20 * time.Second):
		log.Printf("[worker] ingestion drain timed out; uncommitted records will replay")
	}
	drainCtx, drainCancel := context.WithTimeout(context.Background(), 45*time.Second)
	if err := worker.WaitCloudConsumers(drainCtx); err != nil {
		log.Printf("[worker] cloud drain: %v", err)
	}
	drainCancel()
	if ingestionWorker != nil {
		if err := ingestionWorker.Close(); err != nil {
			log.Printf("[worker] Ingestion worker close error: %v", err)
		}
	}

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		log.Printf("[worker] HTTP server shutdown error: %v", err)
	}
	log.Println("[worker] Worker stopped cleanly.")
}

func createWorkerMux(
	repo *db.ClickHouseRepo,
	ingestionWorker *worker.IngestionWorker,
	snmpServer *snmpd.Server,
	gm *api.GuardiumManager,
	logBuf *workerLogBuffer,
	clickhouseAddr string,
	loadSNMPConfig func() snmpd.V3Config,
	role workerRole,
) *http.ServeMux {
	mux := http.NewServeMux()

	// Restore API (processing replicas only; the CP proxies these paths to the processing worker)
	if gm != nil && role.processing {
		mux.HandleFunc("/api/v1/guardium/restore/envs", gm.RestoreEnvsHandler)
		mux.HandleFunc("/api/v1/guardium/restore/envs/test", gm.RestoreTestHandler)
		mux.HandleFunc("/api/v1/guardium/restore/paths/discover", gm.RestorePathsDiscoverHandler)
		mux.HandleFunc("/api/v1/guardium/restore/scan", gm.RestoreScanHandler)
		mux.HandleFunc("/api/v1/guardium/restore/scan/cancel", gm.RestoreScanCancelHandler)
		mux.HandleFunc("/api/v1/guardium/restore/scan/progress", gm.RestoreScanProgressHandler)
		mux.HandleFunc("/api/v1/guardium/restore/files", gm.RestoreFilesHandler)
		mux.HandleFunc("/api/v1/guardium/restore/files/delete-secret-errors", gm.RestoreFilesDeleteSecretErrorsHandler)
		mux.HandleFunc("/api/v1/guardium/restore/start", gm.RestoreStartHandler)
		mux.HandleFunc("/api/v1/guardium/restore/progress", gm.RestoreProgressHandler)
		mux.HandleFunc("/api/v1/guardium/restore/stop", gm.RestoreStopHandler)
		mux.HandleFunc("/api/v1/guardium/restore/resume", gm.RestoreResumeHandler)
		mux.HandleFunc("/api/v1/guardium/restore/mirror-stats", gm.RestoreMirrorStatsHandler)
		mux.HandleFunc("/api/v1/guardium/restore/proofs", gm.RestoreProofsHandler)
		mux.HandleFunc("/api/v1/guardium/restore/verify", gm.RestoreVerifyHandler)
		mux.HandleFunc("/api/v1/guardium/restore/auto/trigger", gm.RestoreAutoTriggerHandler)
	}

	// Worker Status & Health (Liveness probe)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if isDraining.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte(`{"status":"shutting_down","service":"qubesight_worker"}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok", "service": "qubesight_worker", "version": buildVersion, "role": role.name})
	})

	// Worker Readiness probe: checks ClickHouse, Ingestion worker, and SNMP listener
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if isDraining.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte(`{"status":"not_ready","service":"qubesight_worker","error":"shutting_down"}`))
			return
		}

		checks := map[string]string{
			"clickhouse": "ok",
			"ingestion":  "ok",
			"snmp":       "ok",
		}
		ready := true

		if repo != nil && repo.Conn != nil {
			pingCtx, pingCancel := context.WithTimeout(r.Context(), 2*time.Second)
			defer pingCancel()
			if err := repo.Conn.Ping(pingCtx); err != nil {
				// Response without a session: the error text (may contain an address/user) stays only in the server log.
				log.Printf("[worker] readyz: ClickHouse is not reachable: %v", err)
				checks["clickhouse"] = "unreachable"
				ready = false
			}
		} else {
			checks["clickhouse"] = "uninitialized"
			ready = false
		}

		if role.processing {
			if ingestionWorker == nil || !ingestionWorker.IsHealthy() {
				checks["ingestion"] = "not healthy or stopped"
				ready = false
			}
		} else {
			delete(checks, "ingestion")
		}

		if role.snmp {
			if snmpServer == nil || !snmpServer.IsRunning() {
				checks["snmp"] = "listener not running"
				// A dedicated trap process exists only to hold the UDP port: not listening means not ready.
				if !role.processing {
					ready = false
				}
			}
		} else {
			delete(checks, "snmp")
		}

		if !ready {
			w.WriteHeader(http.StatusServiceUnavailable)
			json.NewEncoder(w).Encode(map[string]interface{}{
				"status":  "not_ready",
				"service": "qubesight_worker",
				"checks":  checks,
			})
			return
		}

		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(map[string]interface{}{
			"status":  "ready",
			"service": "qubesight_worker",
			"checks":  checks,
		})
	})

	// In-product benchmark (Settings -> Benchmark): on the processing worker, measures this environment's events/s rate. It does not touch real data (temporary database).
	if role.processing && repo != nil && repo.Conn != nil {
		worker.NewBenchmarkManager(repo.Conn, db.ConfiguredDatabase(), func(database string) (driver.Conn, error) {
			return db.OpenConnForDatabase(clickhouseAddr, database, 4)
		}).RegisterRoutes(mux)
	}

	// Ingest policy state and counters
	mux.HandleFunc("/api/v1/worker/policy-stats", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(worker.IngestPolicyStats())
	})

	// SNMP trap listener statistics + sending a sample LEEF trap (self-test)
	if snmpServer != nil {
		mux.HandleFunc("/api/v1/worker/snmp-stats", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(snmpServer.Stats())
		})
		mux.HandleFunc("/api/v1/worker/snmp-raw-packets", func(w http.ResponseWriter, r *http.Request) {
			limitStr := r.URL.Query().Get("limit")
			limit := 50
			if n, err := strconv.Atoi(limitStr); err == nil && n > 0 {
				limit = n
			}
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Access-Control-Allow-Origin", "*")
			json.NewEncoder(w).Encode(map[string]interface{}{
				"status":  "ok",
				"stats":   snmpServer.Stats(),
				"packets": snmpServer.GetRawPackets(limit),
			})
		})
		if loadSNMPConfig != nil {
			mux.HandleFunc("/api/v1/worker/snmp-reload", func(w http.ResponseWriter, r *http.Request) {
				cfg := loadSNMPConfig()
				snmpServer.SetV3Config(cfg)
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(map[string]interface{}{
					"status":     "ok",
					"v3_enabled": cfg.Enabled,
					"v3_user":    cfg.User,
					"v3_auth":    cfg.AuthProto,
					"v3_priv":    cfg.PrivProto,
				})
			})
		}
		if gm != nil {
			mux.HandleFunc("/api/v1/worker/snmp-test", func(w http.ResponseWriter, r *http.Request) {
				settings, _ := gm.GetSMTPSettingsWithDecryptedPasswords(context.Background())
				leef := fmt.Sprintf("LEEF:1.0|IBM|Guardium|test|qubesight-snmp-selftest|devTime=%s|src=127.0.0.1|usrName=qubesight-test|dbUser=snmp_test|sql=SELECT 1 -- qubesight snmp self test",
					time.Now().Format("2006-01-02 15:04:05"))

				var pkt []byte
				var mode string
				if settings.SnmpVersion == "v3" {
					user := settings.SnmpV3User
					if user == "" {
						user = "qubesight"
					}
					pkt = snmpd.EncodeV3Trap(user, settings.SnmpV3AuthPass, settings.SnmpV3PrivPass, leef)
					mode = fmt.Sprintf("SNMPv3 (user=%s, auth=%s, priv=%s)", user, settings.SnmpV3AuthProto, settings.SnmpV3PrivProto)
				} else {
					comm := settings.SnmpCommunity
					if comm == "" {
						comm = "qubesight"
					}
					pkt = snmpd.EncodeV2CTrap(comm, map[string]string{
						"1.3.6.1.4.1.9999.1.1": leef,
					})
					mode = "SNMPv2c (kayıtlı community)" // the value is not written to the response (SEC-02 R2)
				}

				if err := snmpServer.SendSelfTest(pkt); err != nil {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusBadGateway)
					json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
					return
				}
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(map[string]interface{}{
					"status":    "ok",
					"mode":      mode,
					"detail":    fmt.Sprintf("Örnek LEEF %s trap'i dinleyiciye gönderildi; akış Vector → Kafka → ClickHouse hattıyla devam eder.", mode),
					"detail_en": fmt.Sprintf("A sample LEEF %s trap was sent to the listener; the flow continues through the Vector → Kafka → ClickHouse pipeline.", mode),
					"leef":      leef,
				})
			})
		}
	}

	if logBuf != nil {
		mux.HandleFunc("/api/v1/worker/logs", func(w http.ResponseWriter, r *http.Request) {
			tailStr := r.URL.Query().Get("tail")
			tail := 100
			if n, err := strconv.Atoi(tailStr); err == nil && n > 0 {
				tail = n
			}

			if r.URL.Query().Get("stream") == "true" || strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
				w.Header().Set("Content-Type", "text/event-stream")
				w.Header().Set("Cache-Control", "no-cache")
				w.Header().Set("Connection", "keep-alive")
				w.Header().Set("Access-Control-Allow-Origin", "*")

				flusher, ok := w.(http.Flusher)
				if !ok {
					http.Error(w, "Streaming unsupported", http.StatusInternalServerError)
					return
				}

				for _, line := range logBuf.GetLines(tail) {
					fmt.Fprintf(w, "data: %s\n\n", secrets.RedactString(line))
				}
				flusher.Flush()

				ch := logBuf.Subscribe()
				defer logBuf.Unsubscribe(ch)

				for {
					select {
					case <-r.Context().Done():
						return
					case line, ok := <-ch:
						if !ok {
							return
						}
						fmt.Fprintf(w, "data: %s\n\n", secrets.RedactString(line))
						flusher.Flush()
					}
				}
			}

			rawLines := logBuf.GetLines(tail)
			redactedLines := make([]string, len(rawLines))
			for i, l := range rawLines {
				redactedLines[i] = secrets.RedactString(l)
			}

			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Access-Control-Allow-Origin", "*")
			json.NewEncoder(w).Encode(map[string]interface{}{
				"service": "qubesight_worker",
				"lines":   redactedLines,
			})
		})
	}

	mux.HandleFunc("/api/v1/worker/status", func(w http.ResponseWriter, r *http.Request) {
		var mem runtime.MemStats
		runtime.ReadMemStats(&mem)

		status := map[string]interface{}{
			"service":         "qubesight_worker",
			"status":          "healthy",
			"uptime_seconds":  int(time.Since(startTime).Seconds()),
			"go_routines":     runtime.NumGoroutine(),
			"memory_alloc_mb": float64(mem.Alloc) / 1024 / 1024,
			"clickhouse_addr": clickhouseAddr,
			"timestamp":       time.Now().Format(time.RFC3339),
			"draining":        isDraining.Load(),
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(status)
	})

	return mux
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/qubesight/control-plane/internal/api"
	"github.com/qubesight/control-plane/internal/apidocs"
	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/buildinfo"
	"github.com/qubesight/control-plane/internal/capabilities"
	"github.com/qubesight/control-plane/internal/db"
	"github.com/qubesight/control-plane/internal/dnsfanout"
	"github.com/qubesight/control-plane/internal/eehook"
	"github.com/qubesight/control-plane/internal/jobs"
	"github.com/qubesight/control-plane/internal/license"
	"github.com/qubesight/control-plane/internal/locerr"
	"github.com/qubesight/control-plane/internal/metadata"
	"github.com/qubesight/control-plane/internal/secrets"
	"github.com/qubesight/control-plane/internal/setup"
	"github.com/qubesight/control-plane/internal/updateauth"
	"github.com/qubesight/control-plane/internal/updatechannel"
)

// buildVersion is the release this binary was built from; set with -ldflags "-X main.buildVersion=2.1.0".
// The in-app updater reads it from /healthz to prove a new replica really runs the release a patch declares.
var buildVersion = "dev"

func main() {
	// In a container on more than one network, service names are asked of all name servers (Podman CNI + external DNS: internal/dnsfanout). It is set up before
	// anything that touches the network; CLI commands (cluster, backup) resolve the same names too.
	dnsfanout.Install()
	api.BuildVersion = buildVersion
	// "-build-info": what this binary is (release checks of images read it; no secrets, no network, exits at once).
	if len(os.Args) > 1 && os.Args[1] == "-build-info" {
		fmt.Printf("build=%s code=%s version=%s\n", buildinfo.Label(), buildinfo.CodeEdition(), buildVersion)
		os.Exit(0)
	}
	if len(os.Args) > 1 && os.Args[1] == "-dns-check" {
		os.Exit(runDNSCheck(os.Args[2:]))
	}
	// The embedded stack is connected before the CLI commands: cluster commands (-cluster-pg-tls, -cluster-keeper-acl) read the
	// ClickHouse settings files from here while renewing the members (in 2.0.43 -cluster-pg-tls could not renew the wizard node for this reason).
	api.StackAsset = setup.StackAsset
	if len(os.Args) > 1 && os.Args[1] == "-migrate-only" {
		os.Exit(runMigrateOnly())
	}
	// Subcommands that exist only in the Enterprise build register themselves (internal/eehook); the Community build has none.
	if len(os.Args) > 1 {
		if cmd, ok := eehook.Command(os.Args[1]); ok {
			os.Exit(cmd(os.Args[2:]))
		}
	}
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "-export-recovery-bundle":
			os.Exit(runExportRecoveryBundle(os.Args[2:]))
		case "-open-recovery-bundle":
			os.Exit(runOpenRecoveryBundle(os.Args[2:]))
		case "-cluster-ch-convert", "-cluster-ch-join", "-cluster-ch-status", "-cluster-ch-publish":
			os.Exit(runClusterCH(os.Args[1], os.Args[2:]))
		case "-cluster-spec-import":
			os.Exit(runClusterSpecImport())
		case "-cluster-ssh-pubkey":
			os.Exit(runClusterSSHPubKey())
		case "-cluster-self-enroll":
			os.Exit(runClusterSelfEnroll(os.Args[2:]))
		case "-cluster-orphans":
			os.Exit(runClusterOrphans(os.Args[2:]))
		case "-cluster-keeper-acl":
			os.Exit(runClusterKeeperACL())
		case "-cluster-pg-tls":
			os.Exit(runClusterPGTLS())
		case "-cluster-kafka-tls":
			os.Exit(runClusterKafkaTLS(os.Args[2:]))
		case "-cluster-patroni-tls":
			os.Exit(runClusterPatroniTLS(os.Args[2:]))
		case "-cluster-keeper-upgrade":
			os.Exit(runClusterKeeperUpgrade(os.Args[2:]))
		case "-cluster-ingest-tls":
			os.Exit(runClusterIngestTLS(os.Args[2:]))
		case "-cluster-tls-init", "-cluster-tls-issue", "-cluster-tls-etcd", "-cluster-tls-etcd-peers", "-cluster-tls-keeper":
			os.Exit(runClusterTLS(os.Args[1], os.Args[2:]))
		case "-cluster-spec-etcd":
			os.Exit(runClusterSpecEtcd())
		case "-cluster-spec-kafka":
			os.Exit(runClusterSpecKafka())
		case "-cluster-spec-images":
			os.Exit(runClusterSpecImages(os.Args[2:]))
		case "-coldtier-vault":
			os.Exit(runColdVault(os.Args[2:]))
		case "-coldtier-vault-upgrade":
			os.Exit(runColdVaultUpgrade(os.Args[2:]))
		case "-cluster-archive-rotate-key":
			os.Exit(runClusterArchiveRotate(os.Args[2:]))
		case "-cluster-archive-move":
			os.Exit(runClusterArchiveMove(os.Args[2:]))
		case "-vault-ssh-check":
			os.Exit(runVaultSSHCheck(os.Args[2:]))
		case "-rotate-secret-key":
			os.Exit(runRotateSecretKey(os.Args[2:]))
		case "-restore-backup":
			os.Exit(runRestoreBackup(os.Args[2:]))
		case "-disaster-restore":
			os.Exit(runDisasterRestore(os.Args[2:]))
		case "-set-backup-passphrase":
			os.Exit(runSetBackupPassphrase(os.Args[2:]))
		case "-set-backup-destination":
			os.Exit(runSetBackupDestination(os.Args[2:]))
		case "-require-password-change":
			os.Exit(runRequirePasswordChange(os.Args[2:]))
		case "-reset-password":
			os.Exit(runResetPassword(os.Args[2:]))
		case "-start-trial":
			os.Exit(runStartTrial(os.Args[2:]))
		case "-record-install-tuning":
			os.Exit(runRecordInstallTuning(os.Args[2:]))
		case "-set-install-profile":
			os.Exit(runSetInstallProfile(os.Args[2:]))
		case "-run-backup":
			os.Exit(runBackupCLI(os.Args[2:]))
		case "-cold-drop-plan":
			os.Exit(runColdDropPlan(os.Args[2:]))
		case "-cold-vault-check":
			os.Exit(runColdVaultCheck(os.Args[2:]))
		default:
			// An unknown subcommand does not start the server: if "docker compose exec ... ./control-plane -new-command" does not exist in this version, a second full control-plane
			// would be started inside the running container (migrations, schedulers, background jobs; it dies half-way when the port is taken).
			if strings.HasPrefix(os.Args[1], "-") {
				fmt.Fprintf(os.Stderr, "unknown subcommand: %s (this control-plane version is %s)\n", os.Args[1], buildVersion)
				os.Exit(2)
			}
		}
	}
	if err := secrets.ValidateProductionKey(); err != nil {
		log.Fatal(err)
	}
	addr := os.Getenv("CLICKHOUSE_ADDR")
	if addr == "" {
		addr = "clickhouse:9000"
	}
	repo, err := db.NewClickHouseRepo(addr)
	if err != nil {
		log.Fatalf("Failed to init clickhouse: %v", err)
	}

	// ClickHouse startup steps (ch_startup.go): the first pass runs here, in the same order as always. If this node's ClickHouse is not reachable (a stopped container, a
	// half-way "Update infrastructure"), the control plane starts anyway and repeats the steps in the background; data endpoints answer 503 until they are done.
	// A real schema error of a reachable ClickHouse still ends the process (fail closed: no partial dashboard counts).
	chBoot := newCHStartup()
	var chSteps []chStep
	if strings.EqualFold(os.Getenv("CLICKHOUSE_SCHEMA_MANAGED"), "true") {
		chSteps = append(chSteps, chStep{name: "verify the setup-managed schema", fatal: "setup-managed ClickHouse schema validation failed",
			run: repo.VerifyActivityAggregateTables})
	} else {
		// Legacy deployments still run the additive migration until they are
		// moved to the setup-managed schema contract.
		chSteps = append(chSteps,
			chStep{name: "additive columns", run: func(ctx context.Context) error {
				err := repo.Conn.Exec(ctx, "ALTER TABLE global_db_activity_logs ADD COLUMN IF NOT EXISTS signature_hash String, ADD COLUMN IF NOT EXISTS source String")
				if err != nil && chStartupRetryable(err) {
					return err // ClickHouse is not there yet: this step must run once it is, not be skipped
				}
				if err != nil {
					log.Printf("could not add the signature_hash/source columns (they may already exist): %v", err)
				}
				return nil
			}},
			chStep{name: "aggregate tables", fatal: "activity aggregate migration failed; refusing partial dashboard counts", run: repo.EnsureAggregateTables},
			// Session events + statement measurements (2.0.101): best effort; if it cannot be set up, ingest continues (derived information).
			chStep{name: "session metric tables", run: func(ctx context.Context) error { db.EnsureSessionMetricTables(ctx, repo.Conn); return nil }},
		)
	}
	// The worker runs the restore; it recovers stopped aggregate views only at worker startup
	// (if control-plane recovered them here, it would break the views of a running restore).
	chSteps = append(chSteps,
		// Prepare the meta_resolved column so that the verb/object information of restore rows is resolved at write time
		// (without it the old query-time resolution is used).
		chStep{name: "resolved metadata column", run: func(ctx context.Context) error { api.EnsureResolvedMetadataColumn(ctx, repo.Conn); return nil }},
		chStep{name: "session id index", run: func(ctx context.Context) error { api.EnsureSessionIDIndex(ctx, repo.Conn); return nil }},
		chStep{name: "redundant columns", run: func(ctx context.Context) error { repo.EnsureRedundantColumnsDropped(ctx); return nil }},
		// The column for unmapped alarm template keys (additional_info): added if missing; without privilege ingest continues with the old INSERT (no event is rejected).
		chStep{name: "additional_info column", run: func(ctx context.Context) error { db.EnsureAdditionalInfoColumn(ctx, repo.Conn); return nil }},
		// Stored flag columns for report speed (has_sql, has_object, is_failed, command_class; MATERIALIZED, old binaries work without knowing them). The backfill is a separate, throttled background job.
		chStep{name: "flag columns", run: func(ctx context.Context) error { api.EnsureFlagColumns(ctx, repo.Conn); return nil }},
	)
	chBoot.Begin(context.Background(), chSteps)

	// Dashboard snapshot warmer: frequent windows are computed in the background every 5 s;
	// UI requests return from memory in ~0 ms (previous calculation + delta). It starts when the schema steps are done (at once on a healthy start).
	chBoot.WhenReady(func() { repo.StartDashWarmer([]int{24, 168, 720, db.MaxWindowHours}) })

	// Metadata & Asset Contract (PostgreSQL required / fail-closed in production)
	var metaRepo metadata.Repository
	var pgRepo *metadata.PostgresRepository

	// 2.0.141: if a PostgreSQL setting exists but PostgreSQL is unreachable the process exits (metadata_policy.go); the in-memory store comes into play only when there is no PostgreSQL setting at all or
	// with QUBESIGHT_ALLOW_MEMORY_METADATA=true (local development).
	requirePG := metadataFailClosed(osGetenv)

	metaCfg, cfgErr := setup.DefaultMetadataConfig()
	hasPGConfig := cfgErr == nil && (os.Getenv("POSTGRES_HOST") != "" || os.Getenv("POSTGRES_PASSWORD_FILE") != "" || os.Getenv("POSTGRES_PASSWORD") != "" || os.Getenv("POSTGRES_METADATA_DSN") != "")

	// 1. DDL Migration: Run with admin role before opening runtime pool
	adminDSN := os.Getenv("POSTGRES_ADMIN_DSN")
	if adminDSN == "" && hasPGConfig && metaCfg != nil {
		adminDSN = metaCfg.AdminDSN()
	}

	if adminDSN != "" {
		adminRepo, adminErr := metadata.NewPostgresRepositoryFromDSN(adminDSN)
		if adminErr != nil {
			if requirePG {
				log.Fatalf("[metadata] CRITICAL SECURITY ERROR: could not open the PostgreSQL admin pool: %v (fail-closed startup)", adminErr)
			}
			log.Printf("[metadata] could not open the PostgreSQL admin pool (%v)", adminErr)
		} else {
			initCtx, initCancel := context.WithTimeout(context.Background(), 15*time.Second)
			initErr := adminRepo.Init(initCtx)
			initCancel()
			_ = adminRepo.Close()
			if initErr != nil {
				if requirePG {
					log.Fatalf("[metadata] CRITICAL SECURITY ERROR: could not prepare the PostgreSQL metadata schema with the admin role: %v (fail-closed startup)", initErr)
				}
				log.Printf("[metadata] could not prepare the PostgreSQL schema with the admin role (%v)", initErr)
			} else {
				log.Printf("[metadata] PostgreSQL schema verified/prepared with the admin role (%s)", setup.MaskDSN(adminDSN))
			}
		}
	}

	// 2. Runtime DML Pool: Open with least-privileged application role (qubesight_app)
	runtimeDSN := os.Getenv("POSTGRES_METADATA_DSN")
	if runtimeDSN == "" && hasPGConfig && metaCfg != nil {
		runtimeDSN = metaCfg.RuntimeDSN()
	}

	if runtimeDSN != "" {
		pr, err := metadata.NewPostgresRepositoryFromDSN(runtimeDSN)
		if err != nil {
			if requirePG {
				log.Fatalf("[metadata] CRITICAL SECURITY ERROR: could not connect to the PostgreSQL metadata runtime pool: %v (fail-closed startup)", err)
			}
			log.Printf("[metadata] could not open the PostgreSQL metadata runtime pool (%v), development fallback is active", err)
		} else {
			pingCtx, pingCancel := context.WithTimeout(context.Background(), 5*time.Second)
			pingErr := pr.Ping(pingCtx)
			pingCancel()
			if pingErr != nil {
				_ = pr.Close()
				if requirePG {
					log.Fatalf("[metadata] CRITICAL SECURITY ERROR: PostgreSQL runtime ping failed: %v (fail-closed startup)", pingErr)
				}
				log.Printf("[metadata] PostgreSQL runtime ping failed (%v), development fallback is active", pingErr)
			} else {
				log.Printf("[metadata] PostgreSQL metadata runtime repository is active (%s)", setup.MaskDSN(runtimeDSN))
				if metaCfg != nil && metaCfg.RuntimeSecretFile != "" {
					pr.SetSecretFilePath(metaCfg.RuntimeSecretFile)
				} else if pFile := os.Getenv("POSTGRES_PASSWORD_FILE"); pFile != "" {
					pr.SetSecretFilePath(pFile)
				}
				metaRepo = pr
				pgRepo = pr
			}
		}
	} else if requirePG {
		log.Fatalf("[metadata] CRITICAL SECURITY ERROR: the PostgreSQL metadata DSN (POSTGRES_METADATA_DSN) is required in production! Started fail-closed.")
	}

	// If PostgreSQL is configured but unreachable at startup, it continues with an in-memory fallback store (development mode only); /readyz counts this
	// as "not ready": otherwise users, policies and alarms would be kept silently in memory and lost on restart (on a podman+CNI
	// host, names could not be resolved on the internal network, so the installation had looked "successful" this way).
	metadataFallback := false
	if metaRepo == nil {
		log.Println("[metadata] WARNING: the built-in in-memory metadata repository is active (local development fallback only)")
		metaRepo = metadata.NewMemoryRepository()
		metadataFallback = runtimeDSN != ""
	}

	// Authentication & Session Management (fail-closed startup)
	authStore, err := auth.NewSessionStore()
	if err != nil {
		log.Fatalf("Critical security error: the authentication subsystem could not be started: %v", err)
	}
	var pgJobStore *jobs.PostgresJobStore
	if pgRepo != nil {
		if err := authStore.SetDBProvider(pgRepo); err != nil {
			if requirePG {
				log.Fatalf("[auth] CRITICAL ERROR: could not connect to the PostgreSQL auth store: %v (fail-closed startup)", err)
			}
			log.Printf("[auth] could not connect to the PostgreSQL auth store (%v), the in-memory auth store is active", err)
		} else {
			log.Println("[auth] the persistent PostgreSQL user and session store is active")
		}

		// Give the restore job store the PostgreSQL connection
		pgJobStore = jobs.NewPostgresJobStoreWithProvider(pgRepo)
		api.SetRestoreJobStore(pgJobStore)
		log.Println("[jobs] the persistent PostgreSQL background job store is active")
	}
	authHandler := auth.NewAuthHandler(authStore)
	configureTrustedProxies()
	// Sessions that exceeded the idle / maximum duration limit are closed even if their owner never sends another request (they do not stay in the active sessions list).
	go authStore.RunSessionSweeper(context.Background(), time.Minute)

	// 2.0.140: the licence manager and the edition gate are set up BEFORE EVERYTHING. The gate starts closed (fail-closed); if Enterprise background jobs
	// (assurance loops, Guardium schedulers, notifications) ask for the licence before Init finishes, even a licensed installation would see "no licence" in the first seconds.
	// The order is pinned by main_start_order_test.go.
	// Offline licences are verified with the release signing key embedded in the product (license.NewEmbeddedTrustedKeyStore). If the store is left empty
	// (key revoked), loading is rejected with a clear error.
	keyStore := license.NewEmbeddedTrustedKeyStore()
	if keyStore.Len() == 0 {
		log.Printf("[license] WARNING: no trusted license signing key; offline license files cannot be verified")
	}
	licMgr := license.NewLicenseManager(metaRepo, keyStore, os.Getenv("DEPLOYMENT_ID"), os.Getenv("NODE_ID"))
	if pgRepo != nil {
		// Monitored database counted in the licence: servers whose activity was seen in the logs in the last 30 days (not the registered asset inventory; see license.SetMonitoredDatabaseCounter).
		licMgr.SetMonitoredDatabaseCounter(func(ctx context.Context) (int, error) {
			return api.CountMonitoredServers(ctx, pgRepo.DB(), repo.Conn, license.MonitoredWindowDays)
		})
	}
	// AWS Marketplace installation (QUBESIGHT_MARKETPLACE=aws, written by first boot): the Enterprise entitlement is checked hourly against AWS License Manager.
	// The failure safety is in license/awslm.go: no check result stops log ingest.
	// In a cluster the setting is only in the first node's .env: that node writes to PostgreSQL, the other nodes read from there (license/awslm_cluster.go).
	var marketplaceDB func() *sql.DB
	if pgRepo != nil {
		marketplaceDB = pgRepo.DB
	}
	if mc, ok, src := license.ResolveAWSMarketplaceConfig(context.Background(), dbOrNil(marketplaceDB), os.Getenv); ok {
		licMgr.UseAWSMarketplace(license.NewAWSLicenseManagerAdapter(mc, nil))
		licMgr.SetMarketplaceConfigSource(src)
		log.Printf("[license] AWS Marketplace entitlement check is on (product %q, entitlement %q, region %s, setting: %s)", mc.ProductSKU, mc.Entitlement, mc.Region, src)
	}
	// Marketplace trial (system_settings 'license_trial'; first boot writes it with -start-trial): 30 days of Enterprise while there is no real licence.
	licMgr.SetTrialStore(marketplaceDB)
	// Azure Marketplace installation (QUBESIGHT_MARKETPLACE=azure, written by first boot): the Enterprise entitlement comes from the VM's plan (IMDS).
	if license.AzureMarketplaceFromEnv(os.Getenv) {
		licMgr.UseAzureMarketplace("", nil)
		log.Printf("[license] Azure Marketplace plan check is on (IMDS compute.plan)")
	}
	if err := licMgr.Init(context.Background()); err != nil {
		log.Printf("[license] could not read the stored license: %v", err)
	}
	if licMgr.AzurePlanStatus() != nil {
		licMgr.StartAzurePlanRefresh(context.Background(), license.DefaultAzureInterval, log.Printf)
	}
	// Edition gate: capabilities in the Enterprise category (endpoints, menus, background jobs) are opened with a valid Enterprise licence.
	// The licence is loaded from one node in the cluster; the other nodes re-read it every minute.
	if licMgr.MarketplaceStatus() != nil {
		if marketplaceDB != nil {
			// In a cluster a single node does the check (PostgreSQL advisory lock); if that node goes down another takes over.
			licMgr.StartMarketplaceRefresh(context.Background(), license.DefaultMarketplaceInterval, log.Printf, license.NewMarketplaceLeader(marketplaceDB).IsLeader)
		} else {
			licMgr.StartMarketplaceRefresh(context.Background(), license.DefaultMarketplaceInterval, log.Printf)
		}
	}
	capabilities.SetLicenseCheck(licMgr.IsEnterprise)
	licMgr.StartAutoReload(context.Background(), time.Minute)
	// Marketplace installation: first boot writes the trial a few seconds after the UI opens; it becomes visible without waiting for the per-minute read.
	trialEvery := license.DefaultTrialWatch
	if mp := strings.ToLower(strings.TrimSpace(os.Getenv("QUBESIGHT_MARKETPLACE"))); mp == "aws" || mp == "azure" {
		licMgr.ExpectMarketplaceTrial()
		trialEvery = license.MarketplaceTrialWatch
	}
	licMgr.StartTrialWatch(context.Background(), trialEvery, license.DefaultTrialWatchFor)

	// Capability enforcement is installed at the gateway route boundary. The
	// server-level AuthMiddleware below remains the outer middleware, so
	// authentication and RBAC decisions always precede a capability response.
	cm := api.NewCapabilitiesManager(repo.Conn)
	// CORE-04D disposable production smoke profiles are deliberately opt-in.
	// A disabled capability must never be accidentally enabled in a normal
	// production deployment: the profile is accepted only when the caller marks
	// the instance as disposable and names the exact smoke profile.
	if profile := strings.TrimSpace(os.Getenv("CORE04D_PROFILE")); profile != "" {
		if os.Getenv("CORE04D_DISPOSABLE_PROFILE") != "true" {
			log.Fatalf("CORE04D_PROFILE requires CORE04D_DISPOSABLE_PROFILE=true")
		}
		switch profile {
		case "enabled":
			// Default registry is the enabled profile.
		case "disabled":
			if err := cm.Registry().SetEnabled(capabilities.CapIngestEventHub, false); err != nil {
				log.Fatalf("CORE-04D disabled profile setup failed: %v", err)
			}
		default:
			log.Fatalf("unsupported CORE04D_PROFILE %q (want enabled or disabled)", profile)
		}
		log.Printf("CORE-04D disposable capability profile selected: %s", profile)
	}
	requireCapability := func(id capabilities.CapabilityID, handler http.HandlerFunc) http.HandlerFunc {
		return capabilities.RequireCapabilityFunc(cm.Registry(), id, handler)
	}

	http.HandleFunc("/api/v1/auth/login", authHandler.LoginHandler)
	http.HandleFunc("/api/v1/auth/logout", authHandler.LogoutHandler)
	http.HandleFunc("/api/v1/auth/me", authHandler.MeHandler)
	http.HandleFunc("/api/v1/auth/change-password", authHandler.ChangePasswordHandler)
	http.HandleFunc("/api/v1/auth/password-policy", authHandler.PasswordPolicyHandler)
	// Built-in two-step verification (EE-15): TOTP + recovery codes. verify is public (single-use token + code); the others require a session.
	http.HandleFunc("/api/v1/auth/mfa/verify", authHandler.MFAVerifyHandler)
	http.HandleFunc("/api/v1/auth/mfa/status", authHandler.MFAStatusHandler)
	http.HandleFunc("/api/v1/auth/mfa/enroll/begin", authHandler.MFAEnrollBeginHandler)
	http.HandleFunc("/api/v1/auth/mfa/enroll/confirm", authHandler.MFAEnrollConfirmHandler)
	http.HandleFunc("/api/v1/auth/mfa/disable", authHandler.MFADisableHandler)
	http.HandleFunc("/api/v1/auth/mfa/recovery-codes", authHandler.MFARecoveryCodesHandler)
	// SSO (OIDC authorization code + PKCE): the setting is made in the Identity and Access > SSO tab; while off, the endpoints redirect to the login page.
	authHandler.SetSSOGate(func() bool { return cm.Registry().IsEnabled(capabilities.CapEnterpriseAuth) })
	authHandler.SetEditionSource(func() string { return cm.Registry().Edition() })
	http.HandleFunc("/api/v1/auth/sso/status", authHandler.SSOStatusHandler)
	http.HandleFunc("/api/v1/auth/login-info", authHandler.LoginInfoHandler)
	http.HandleFunc(auth.SSOAuthorizePath, authHandler.OIDCAuthorizeHandler)
	http.HandleFunc(auth.SSOCallbackPath, authHandler.OIDCCallbackHandler)

	http.HandleFunc("/api/v1/analytics/heatmap", requireCapability(capabilities.CapAnalytics, func(w http.ResponseWriter, r *http.Request) {
		hours := 24
		if v := r.URL.Query().Get("hours"); v != "" {
			if n, err := strconv.Atoi(v); err == nil {
				hours = n
			}
		}

		// Custom range (2.0.100): if from/to are given, a closed past range; no age or length limit (2.0.141), a window over 1 year is read from the summaries only.
		wctx, hours := db.WindowFromQuery(r.Context(), r.URL.Query().Get("from"), r.URL.Query().Get("to"), hours)
		heatmap, err := repo.GetHeatmap(wctx, hours)
		if err != nil {
			writeAnalyticsReadError(w, err)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(heatmap)
	}))

	http.HandleFunc("/api/v1/analytics/threats", requireCapability(capabilities.CapAnalytics, func(w http.ResponseWriter, r *http.Request) {
		threats, err := repo.GetThreats(r.Context())
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(threats)
	}))

	// Home page dashboard totals: device/user/database/client breakdowns.
	http.HandleFunc("/api/v1/analytics/overview", requireCapability(capabilities.CapAnalytics, func(w http.ResponseWriter, r *http.Request) {
		hours := 24
		if v := r.URL.Query().Get("hours"); v != "" {
			if n, err := strconv.Atoi(v); err == nil {
				hours = n
			}
		}
		// Custom range (2.0.100): if from/to are given, a closed past range; no age or length limit (2.0.141), a window over 1 year is read from the summaries only.
		wctx, hours := db.WindowFromQuery(r.Context(), r.URL.Query().Get("from"), r.URL.Query().Get("to"), hours)
		overview, err := repo.GetDashboardOverview(wctx, hours)
		if err != nil {
			writeAnalyticsReadError(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(overview)
	}))

	// Home page metric details: active users, databases, devices, clients (paged & searchable).
	http.HandleFunc("/api/v1/analytics/dimension", requireCapability(capabilities.CapAnalytics, func(w http.ResponseWriter, r *http.Request) {
		dim := r.URL.Query().Get("dimension")
		if dim == "" {
			dim = "users"
		}
		hours := 24
		if v := r.URL.Query().Get("hours"); v != "" {
			if n, err := strconv.Atoi(v); err == nil {
				hours = n
			}
		}
		page := 1
		if v := r.URL.Query().Get("page"); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n > 0 {
				page = n
			}
		}
		pageSize := 20
		if v := r.URL.Query().Get("page_size"); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n > 0 {
				pageSize = n
			}
		}
		search := r.URL.Query().Get("search")
		bypassCache := r.URL.Query().Get("refresh") == "true"

		wctx, hours := db.WindowFromQuery(r.Context(), r.URL.Query().Get("from"), r.URL.Query().Get("to"), hours)
		res, err := repo.GetDashboardDimension(wctx, dim, hours, page, pageSize, search, bypassCache)
		if err != nil {
			writeAnalyticsReadError(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(res)
	}))

	vc := api.NewVectorConfigHandler()
	http.HandleFunc("/api/v1/system/vector-config", requireCapability(capabilities.CapIngestFilebeat, vc.Handle))

	// Migrate the old Vector JSON catalog once, then keep all editable report
	// definitions and deletion markers in PostgreSQL.
	reportCatalog := api.NewReportCatalog(pgRepo, api.ReportDefinitionsPath())
	if pgRepo != nil {
		importCtx, importCancel := context.WithTimeout(context.Background(), 15*time.Second)
		importErr := reportCatalog.ImportLegacy(importCtx)
		importCancel()
		if importErr != nil {
			log.Fatalf("[reports] PostgreSQL report catalog initialization failed: %v", importErr)
		}
		seedCtx, seedCancel := context.WithTimeout(context.Background(), 15*time.Second)
		if seedErr := reportCatalog.EnsureStarterTemplates(seedCtx); seedErr != nil {
			log.Printf("[reports] could not add the built-in templates (continuing): %v", seedErr)
		}
		if seedErr := reportCatalog.EnsureAuditTemplates(seedCtx); seedErr != nil {
			log.Printf("[reports] could not add the audit templates (continuing): %v", seedErr)
		}
		if n, fixErr := reportCatalog.EnsureTemplateFixes(seedCtx); fixErr != nil {
			log.Printf("[reports] could not apply the built-in template fixes (continuing): %v", fixErr)
		} else if n > 0 {
			log.Printf("[reports] %d built-in templates updated (2.0.75: 7-day default range, session reports)", n)
		}
		if n, fixErr := reportCatalog.EnsureTemplateFixes2127(seedCtx); fixErr != nil {
			log.Printf("[reports] could not apply the built-in template fixes (2.0.127) (continuing): %v", fixErr)
		} else if n > 0 {
			log.Printf("[reports] Server Name column added to %d built-in templates (2.0.127)", n)
		}
		if res, fixErr := reportCatalog.EnsureTemplateFixes2139(seedCtx); fixErr != nil {
			log.Printf("[reports] could not apply the built-in template filters (2.0.139) (continuing): %v", fixErr)
		} else if len(res.Upgraded) > 0 {
			log.Printf("[reports] %d built-in reports upgraded to the filtered version (2.0.139): %v", len(res.Upgraded), res.Upgraded)
		}
		if _, fixErr := reportCatalog.EnsureRetiredReports2140(seedCtx); fixErr != nil {
			log.Printf("[reports] could not run the duplicate report cleanup (2.0.140) (continuing; it is retried at the next start): %v", fixErr)
		}
		seedCancel()
	}
	rm := api.NewReportManager(reportCatalog, repo)
	http.HandleFunc("/api/v1/system/reports", requireCapability(capabilities.CapReports, rm.Handler))
	http.HandleFunc("/api/v1/system/reports/catalog", requireCapability(capabilities.CapReports, rm.ReportTemplatesHandler))
	// Running a report is POST only: the same handler also does list (GET) and delete (DELETE), so the method is restricted here.
	http.HandleFunc("POST /api/v1/system/reports/execute", requireCapability(capabilities.CapReports, rm.Handler))
	http.HandleFunc("/api/v1/system/reports/suggest", requireCapability(capabilities.CapReports, rm.SuggestHandler))
	// Adds a single report definition (add only; does not replace the full list): Ask AI / MCP "save report" (administrator only: auth configAdminPaths).
	http.HandleFunc("POST /api/v1/system/reports/create", requireCapability(capabilities.CapReports, rm.CreateHandler))
	// Restores deleted ready-made templates (administrator only: auth configAdminPaths).
	http.HandleFunc("POST /api/v1/system/reports/restore-builtins", requireCapability(capabilities.CapReports, rm.Handler))

	th := api.NewTraceHandler(repo)
	http.HandleFunc("/api/v1/pipeline/trace", requireCapability(capabilities.CapAnalytics, th.GetTraces))

	ha := api.NewHealthAggregator()
	http.HandleFunc("/api/v1/system/topology", requireCapability(capabilities.CapTopology, ha.TopologyHandler))

	pol := api.NewPolicyManager(repo)
	http.HandleFunc("/api/v1/system/policies", requireCapability(capabilities.CapPolicies, pol.PoliciesHandler))
	http.HandleFunc("/api/v1/system/policies/simulate", requireCapability(capabilities.CapPolicies, pol.SimulateHandler))
	http.HandleFunc("/api/v1/system/policies/reprocess", requireCapability(capabilities.CapPolicies, pol.ReprocessHandler))
	// Pipeline > Parsing rules: built-in parsers (read-only) and rule preview (New rule wizard; does not save).
	http.HandleFunc("/api/v1/system/policies/preview", requireCapability(capabilities.CapPolicies, pol.PolicyPreviewHandler))
	http.HandleFunc("/api/v1/system/parsers/builtin", requireCapability(capabilities.CapPolicies, pol.BuiltinParsersHandler))
	// Pipeline > Flow: recorded / unrecognised / ignored / summarised in the last N hours; Unrecognised logs > Delete from queue (does not create a rule).
	http.HandleFunc("/api/v1/pipeline/summary", requireCapability(capabilities.CapPolicies, pol.PipelineSummaryHandler))
	http.HandleFunc("/api/v1/system/unparsed/discard", requireCapability(capabilities.CapPolicies, pol.UnparsedDiscardHandler))
	http.HandleFunc("/api/v1/system/unparsed/groups", requireCapability(capabilities.CapPolicies, pol.UnparsedGroupsHandler))
	http.HandleFunc("/api/v1/system/unparsed/reevaluate", requireCapability(capabilities.CapPolicies, pol.UnparsedReevaluateHandler))
	http.HandleFunc("/api/v1/system/unparsed/span-regex", requireCapability(capabilities.CapPolicies, pol.UnparsedSpanRegexHandler))
	http.HandleFunc("/api/v1/system/unparsed/ai-parse", requireCapability(capabilities.CapPolicies, pol.UnparsedAIParseHandler))
	registerUnparsedRoute(http.DefaultServeMux, cm.Registry(), pol.UnparsedQueueHandler)

	// Health & Readiness endpoints
	http.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if metaRepo != nil {
			ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
			defer cancel()
			if err := metaRepo.Ping(ctx); err != nil {
				// Response without a session: the error text (may contain an address/user) stays only in the server log.
				log.Printf("[healthz] metadata (PostgreSQL) is not reachable: %v", err)
				w.WriteHeader(http.StatusServiceUnavailable)
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"status":  "unhealthy",
					"error":   "metadata unreachable",
					"service": "qubesight_control_plane",
				})
				return
			}
		}
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok", "service": "qubesight_control_plane", "version": buildVersion})
	})

	http.HandleFunc("/ready", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if metaRepo != nil {
			ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
			defer cancel()
			if err := metaRepo.Ping(ctx); err != nil {
				log.Printf("[ready] metadata (PostgreSQL) is not reachable: %v", err)
				w.WriteHeader(http.StatusServiceUnavailable)
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"status":  "unready",
					"error":   "metadata unreachable",
					"service": "qubesight_control_plane",
				})
				return
			}
		}
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"ready","service":"qubesight_control_plane"}`))
	})

	// Guardium Integration
	gm := api.NewGuardiumManager(repo)
	cm.SetMetadataDB(gm.MetadataDB)
	pol.SetMetadataDB(gm.MetadataDB)
	// Dashboard pre-computation (checkpoint) loop and the throttled, hot-partition-only backfill of the stored flag columns (report_flag_backfill.go): both need the schema
	// the startup steps prepare, so they start when those are done (at once on a healthy start).
	chBoot.WhenReady(func() {
		gm.StartDashRollup()
		gm.StartFlagBackfill(context.Background())
	})
	gm.ReportCatalog = reportCatalog
	if pgRepo != nil {
		gm.SetDBProvider(pgRepo)
		// Guardium certificate trust is in PostgreSQL: the old installation's .env choice (GUARDIUM_TLS_INSECURE_SKIP_VERIFY) is migrated here once.
		api.WarmGuardiumTLS()
		// Settings that earlier versions wrote to ClickHouse are migrated to PostgreSQL once (all settings are in PostgreSQL).
		// It reads ClickHouse: with ClickHouse down it waits (it was always "retried at the next start"; now it also runs when ClickHouse comes up).
		chBoot.WhenReady(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			gm.MigrateConfigFromClickHouse(ctx)
		})
		pgRepo.OnReload(func(ctx context.Context, newDB *sql.DB) error {
			log.Println("[metadata] DB pool reloaded; updating authStore, pgJobStore and GuardiumManager")
			_ = authStore.UpdateDB(newDB)
			if pgJobStore != nil {
				pgJobStore.UpdateDB(newDB)
			}
			if gm != nil {
				gm.UpdateDB(newDB)
			}
			return nil
		})
	}
	gm.StartGuardiumHealthSnapshotWorker()
	gm.StartGuardiumSNMPScheduler()
	gm.StartGuardiumBufferUsageScheduler()
	// Assurance Center: self-audit, notification channels, alarms, sensitive data, integrity, backup/DR.
	assuranceCtx, assuranceCancel := context.WithCancel(context.Background())
	defer assuranceCancel()
	assurance := api.NewAssurance(gm)
	assurance.SetAuthStore(authStore)
	// Policy record/reprocessing: the number of deleted rows and the pattern are written to the detailed self-audit.
	pol.SetAuditor(assurance)
	assurance.Start(assuranceCtx)
	assurance.RegisterRoutes(http.DefaultServeMux, cm.Registry())
	// Source IP allowlist of the log ingest endpoints (administrator only). The sync loop keeps this node's Vector configuration equal to the list in PostgreSQL
	// (in a cluster each node's control-plane writes its own Vector) and generates the internal forwarding token.
	api.NewIngestAllowlistHandler(assurance, pol).RegisterRoutes(http.DefaultServeMux)
	pol.StartIngestAllowlistReconciler(assuranceCtx, 30*time.Second)
	// System and Cluster > Update (patch management): administrator-only update API (signed patch upload, blue/green apply, rollback).
	assurance.RegisterPatchRoutes(http.DefaultServeMux)
	// System and Cluster > Service logs: the Docker socket is only in the update service; logs flow from there (on a cluster node without an update service, from the source node).
	assurance.RegisterLogRoutes(http.DefaultServeMux, requireCapability)
	// System and Cluster > Map (component topology): the locked store (if the cold tier is on) is probed with its own box; its address is in the assurance service's store setting.
	ha.SetLockedStoreSource(assurance.LockedStoreEndpoint)
	// Settings > GUI Certificate: administrator-only; forwards certificate upload/CSR/rollback requests to the front door. In a cluster the certificate is single cluster-wide:
	// it lives in PostgreSQL (key encrypted) and the sync loop aligns this node's front door with the cluster certificate every 30 s (does nothing on a single server).
	assurance.StartTLSAdmin(assuranceCtx, http.DefaultServeMux, 30*time.Second)
	// System and Cluster > Capacity: administrator-only; measures this environment's TPS (in the worker), recommends an environment by the expected TPS.
	assurance.RegisterBenchmarkRoutes(http.DefaultServeMux)
	// Data and Backup > Retention: administrator-only; retention period and disk protection (drop incoming when the disk is full / delete the oldest).
	assurance.RegisterLifecycleRoutes(http.DefaultServeMux)
	assurance.RegisterReportDeliveryRoutes(http.DefaultServeMux, cm.Registry())
	assurance.RegisterReportAlertRoutes(http.DefaultServeMux, cm.Registry()) // report alarms: Reports > Alarm on this, Alarms > Report alarms (2.0.124)
	// Reports > Semantic search (experimental): the embedding server exists only on the server where it was installed manually; otherwise the screen shows the status.
	assurance.RegisterAnalysisRoutes(http.DefaultServeMux, cm.Registry())
	assurance.RegisterAssistantRoutes(http.DefaultServeMux, cm.Registry())
	assurance.RegisterMCPRoutes(http.DefaultServeMux, cm.Registry()) // MCP server (Enterprise): the tools call endpoints on the same router
	assurance.RegisterMCPKeyRoutes(http.DefaultServeMux, cm.Registry())
	assurance.RegisterChangeRoutes(http.DefaultServeMux, cm.Registry())
	assurance.RegisterSensitiveReviewRoutes(http.DefaultServeMux, cm.Registry()) // Hassas Veri -> Asistan analizi (Enterprise, 2.0.100)
	assurance.RegisterMaskingRoutes(http.DefaultServeMux, cm.Registry())         // Sensitive Data > Masking (Enterprise, 2.0.101; suggestions are readable in Community)
	assurance.RegisterEntitlementRoutes(http.DefaultServeMux, cm.Registry())     // Assurance Center > Entitlement inventory (Enterprise, 2.0.139)
	assurance.RegisterInvestigateRoutes(http.DefaultServeMux, cm.Registry())
	assurance.RegisterSessionTimelineRoutes(http.DefaultServeMux, cm.Registry())  // session timeline (2.0.139, docs/SESSION_TIMELINE.md)
	assurance.RegisterAlertExplainRoutes(http.DefaultServeMux, cm.Registry())     // Alarm > Explain with AI (2.0.119)
	assurance.RegisterChatRoutes(http.DefaultServeMux, cm.Registry())             // Ask AI (Enterprise + enabled large model): chat with MCP tools
	assurance.RegisterBriefingRoutes(http.DefaultServeMux, cm.Registry())         // good-morning summary: a short summary of the last 24 hours every morning
	assurance.RegisterAssistantSessionRoutes(http.DefaultServeMux, cm.Registry()) // Assistant page: the person's saved chat sessions (migration 072)
	assurance.RegisterUserPreferenceRoutes(http.DefaultServeMux)                  // personal UI preferences (dashboard layout; migration 099)
	assurance.RegisterOrgInstructionRoutes(http.DefaultServeMux, cm.Registry())   // Settings > Assistant: organisation instructions (appended to the end of the core prompts)
	// 2.0.119 skeleton: the owners (WP-A/B/C/F) fill in the bodies in their own files; the main file never changes again.
	assurance.RegisterDirectoryRoutes(http.DefaultServeMux, cm.Registry())    // Identity and Access > Account directory
	assurance.RegisterPersonTicketRoutes(http.DefaultServeMux, cm.Registry()) // Assurance Center > Tickets (Enterprise ai_tickets)
	assurance.RegisterAutomationRoutes(http.DefaultServeMux, cm.Registry())   // Orkestrasyon -> Otomasyonlar (Enterprise ai_tickets)
	assurance.RegisterComplianceRoutes(http.DefaultServeMux, cm.Registry())   // Denetim -> Uyum raporu (Enterprise audit_export)
	assurance.RegisterAIHubRoutes(http.DefaultServeMux, cm.Registry())        // Assistant > AI center
	assurance.WireAIFeatures()                                                // Q&A service accounts + AI center Ticket counter (2.0.119)
	assurance.StartBriefing(assuranceCtx)
	// Routes of Enterprise packages that register themselves (internal/eehook); empty in the Community build.
	eehook.Apply(eehook.ControlPlaneRoutes, &eehook.Env{Ctx: assuranceCtx, Mux: http.DefaultServeMux, Registry: cm.Registry(), Values: map[string]any{"assurance": assurance}})
	http.HandleFunc("/api/v1/system/time-zone", gm.DisplayTimeZoneHandler)
	http.HandleFunc("/api/v1/analytics/dash", requireCapability(capabilities.CapAnalytics, gm.AnalyticsDashboardHandler))
	// Home page: the selected window's security posture and SQL command breakdown (from the pre-computed tables) and the live stream silence warning.
	http.HandleFunc("/api/v1/analytics/home-posture", requireCapability(capabilities.CapAnalytics, gm.HomePostureHandler))
	http.HandleFunc("/api/v1/analytics/live-feed", requireCapability(capabilities.CapAnalytics, gm.LiveFeedHandler))
	http.HandleFunc("/api/v1/analytics/dash/events", requireCapability(capabilities.CapAnalytics, gm.SecurityEventsHandler))
	http.HandleFunc("/api/v1/analytics/dash/list", requireCapability(capabilities.CapAnalytics, gm.DashListHandler))
	// Dashboards > Mindmap: per-person session (open/close) and query review. User-based endpoints are written to the self-audit.
	http.HandleFunc("/api/v1/analytics/mindmap/users", requireCapability(capabilities.CapAnalytics, assurance.MindmapUsersHandler))
	http.HandleFunc("/api/v1/analytics/mindmap/user", requireCapability(capabilities.CapAnalytics, assurance.MindmapUserHandler))
	http.HandleFunc("/api/v1/analytics/mindmap/events", requireCapability(capabilities.CapAnalytics, assurance.MindmapEventsHandler))
	// Slow operation logs and statement durations (2.0.101): the setting (Pipeline) and Dashboards > Slow queries.
	http.HandleFunc("/api/v1/ingest/slowlogs", requireCapability(capabilities.CapPolicies, assurance.SlowlogSettingsHandler))
	http.HandleFunc("/api/v1/analytics/slow-queries", requireCapability(capabilities.CapAnalytics, assurance.SlowQueriesHandler))

	// Guardium live ingest handlers are disabled as one source module. Report
	// queries follow the reports capability used by the /reports UI; two-way
	// Guardium groups and policy management keep their management boundary.
	http.HandleFunc("/api/v1/guardium/ingest/mode", requireCapability(capabilities.CapIngestGuardiumLive, gm.IngestModeHandler))
	http.HandleFunc("/api/v1/guardium/settings", requireCapability(capabilities.CapIngestGuardiumLive, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost || r.Method == http.MethodDelete {
			defer cm.InvalidateCache()
		}
		gm.SettingsHandler(w, r)
	}))
	// Guardium appliance certificate trust (PostgreSQL setting; travels with the backup).
	http.HandleFunc("/api/v1/guardium/tls", requireCapability(capabilities.CapIngestGuardiumLive, gm.GuardiumTLSHandler))
	http.HandleFunc("/api/v1/guardium/tls/peer", requireCapability(capabilities.CapIngestGuardiumLive, gm.GuardiumTLSPeerHandler))
	http.HandleFunc("/api/v1/guardium/devices", requireCapability(capabilities.CapIngestGuardiumLive, gm.DevicesHandler))
	http.HandleFunc("/api/v1/guardium/recheck", requireCapability(capabilities.CapIngestGuardiumLive, gm.RecheckHandler))
	http.HandleFunc("/api/v1/guardium/bootstrap", requireCapability(capabilities.CapIngestGuardiumLive, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			defer cm.InvalidateCache()
		}
		gm.BootstrapHandler(w, r)
	}))
	http.HandleFunc("/api/v1/guardium/dashboard", requireCapability(capabilities.CapIngestGuardiumLive, gm.DashboardHandler))
	registerGuardiumHealthRoutes(http.DefaultServeMux, cm.Registry(), gm.GuardiumHealthHandler, gm.GuardiumEngineConfigHandler, gm.GuardiumSNMPHistoryHandler, gm.GuardiumSNMPCommunityHandler)
	registerGuardiumBufferUsageRoute(http.DefaultServeMux, cm.Registry(), gm.GuardiumBufferUsageHandler)
	http.HandleFunc("/api/v1/guardium/health/buffer-usage/import-status", requireCapability(capabilities.CapIngestGuardiumLive, gm.ImportStatusHandler))
	registerGuardiumHealthLeaseRoute(http.DefaultServeMux, cm.Registry(), gm.GuardiumHealthLeaseHandler)
	registerReportRoutes(http.DefaultServeMux, cm.Registry(), gm.GuardiumReportsListHandler, gm.GuardiumReportsExecuteHandler, gm.GuardiumReportsParamsHandler)
	http.HandleFunc("/api/v1/guardium/reports/export/prepare", capabilities.RequireCapabilityFunc(cm.Registry(), capabilities.CapReports, gm.ReportExportPrepareHandler))
	http.HandleFunc("/api/v1/guardium/reports/export/download", capabilities.RequireCapabilityFunc(cm.Registry(), capabilities.CapReports, gm.ReportExportDownloadHandler))
	registerGuardiumManagementHTTP(gm, requireCapability) // Guardium group/policy/snapshot/rollback/diff/audit (Enterprise, guardium_management): guardium_mgmt_routes_ee.go

	// Sistem yetenekleri (capability registry ve endpoint)
	http.HandleFunc("/api/v1/system/capabilities", cm.CapabilitiesHandler)
	// API documentation (OpenAPI 3, English; /apidocs in the UI). Requires a session.
	http.HandleFunc(apidocs.SpecPath, apidocs.Handler)

	// Filebeat Integration (MongoDB / Couchbase native audit)
	fm := api.NewFilebeatManager(repo)
	fm.SetMetadataDB(gm.MetadataDB)
	fm.SetAuditor(assurance)
	http.HandleFunc("/api/v1/filebeat/integrations", capabilities.RequireCapabilityFunc(cm.Registry(), capabilities.CapIngestFilebeat, fm.FilebeatIntegrationsHandler))
	http.HandleFunc("/api/v1/filebeat/settings", capabilities.RequireCapabilityFunc(cm.Registry(), capabilities.CapIngestFilebeat, fm.FilebeatSettingsHandler))
	// Database audit export jobs (SQL Server / Oracle / ClickHouse / SAP HANA), embedded in the binary (2.0.115).
	http.HandleFunc("GET /api/v1/audit-export", api.HandleAuditExportList)
	http.HandleFunc("GET /api/v1/audit-export/{engine}/{file}", api.HandleAuditExportFile)

	// Event Hub / Kinesis / CloudWatch Logs integrations (Enterprise ingest sources): cloud_ingest_ee.go; roots returning 501 in the Community build (cloud_ingest_ce.go).
	registerCloudIngestRoutes(cm.Registry(), repo, gm, assurance)

	// Ingest policies: the log/ignore decision for events coming from integrations
	ipm := api.NewIngestPolicyManager(repo, gm)
	ipm.SetAuditor(assurance)
	http.HandleFunc("/api/v1/ingest/policies", capabilities.RequireCapabilityFunc(cm.Registry(), capabilities.CapPolicies, ipm.IngestPoliciesHandler))
	http.HandleFunc("/api/v1/ingest/policies/activate", capabilities.RequireCapabilityFunc(cm.Registry(), capabilities.CapPolicies, ipm.IngestPolicyActivateHandler))
	http.HandleFunc("/api/v1/ingest/policies/builtin", capabilities.RequireCapabilityFunc(cm.Registry(), capabilities.CapPolicies, ipm.IngestBuiltinRulesHandler))
	http.HandleFunc("/api/v1/ingest/policies/guardium", capabilities.RequireCapabilityFunc(cm.Registry(), capabilities.CapPolicies, ipm.IngestPolicyGuardiumListHandler))
	http.HandleFunc("/api/v1/ingest/policies/guardium/import", capabilities.RequireCapabilityFunc(cm.Registry(), capabilities.CapPolicies, ipm.IngestPolicyGuardiumImportHandler))

	// Guardium live stream: SNMP (LEEF trap) is the main path; SMTP is only the outgoing alarm e-mail
	http.HandleFunc("/api/v1/guardium/smtp", requireCapability(capabilities.CapIngestGuardiumLive, gm.SMTPSettingsHandler))
	http.HandleFunc("/api/v1/guardium/snmp/apply", requireCapability(capabilities.CapIngestGuardiumLive, gm.SNMPApplyHandler))
	http.HandleFunc("/api/v1/guardium/snmp/test", requireCapability(capabilities.CapIngestGuardiumLive, gm.SNMPTestHandler))
	http.HandleFunc("/api/v1/guardium/snmp/raw-packets", requireCapability(capabilities.CapIngestGuardiumLive, gm.SNMPRawPacketsHandler))
	// Merging live (SNMP/LEEF) records with records returning from the archive: GET latest rounds, POST round (default dry run). /api/v1/admin/ is open only to the administrator.
	http.HandleFunc("/api/v1/admin/guardium/live-reconcile", requireCapability(capabilities.CapIngestGuardiumLive, gm.LiveReconcileHandler))

	metaMgr := metadata.NewManager(metaRepo)
	http.HandleFunc("/api/v1/assets", metaMgr.AssetsHandler)
	http.HandleFunc("/api/v1/internal/checkpoints", metadata.InternalAuthMiddleware(metaMgr.CheckpointHandler))
	http.HandleFunc("/api/v1/internal/quarantine", metadata.InternalAuthMiddleware(metaMgr.QuarantineHandler))

	// CORE-03: Internal Job endpoints for remote workers via authenticated control-plane API
	jobHandler := jobs.NewInternalJobHandler(api.GetRestoreJobStore())
	registerInternalJobRoutes(http.DefaultServeMux, cm.Registry(), jobHandler)

	// SETUP-06: Dynamic PostgreSQL credentials reload endpoint
	metadataReloadHandler := func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			locerr.MethodNotAllowed(w)
			return
		}
		if pgRepo == nil {
			locerr.WriteError(w, http.StatusServiceUnavailable, "PostgreSQL meta veri deposu yapılandırılmamış", "Postgres metadata repository not configured")
			return
		}
		reloadCtx, reloadCancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer reloadCancel()
		if err := pgRepo.ReloadCredentials(reloadCtx, ""); err != nil {
			log.Printf("[metadata] Credential reload error: %v", err)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(map[string]interface{}{
				"status": "error",
				"error":  err.Error(),
			})
			return
		}
		log.Println("[metadata] database credentials and connection pool refreshed successfully")
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"status":  "ok",
			"message": "Metadata credentials and connection pool reloaded successfully",
		})
	}

	// Admin route (requires Admin role via session/token)
	http.Handle("/api/v1/admin/metadata/reload", auth.RequireRole(auth.RoleAdmin)(http.HandlerFunc(metadataReloadHandler)))

	// The version label on the login page: "Community" is not shown while a marketplace trial is about to be written (empty = no label).
	authHandler.SetEditionSource(func() string {
		if licMgr.TrialPending(time.Now()) {
			return ""
		}
		return cm.Registry().Edition()
	})
	// Expiry warnings of the marketplace trial (7/3/1 days before and at expiry; to the notification channels, once in a cluster).
	// Licence scope exceeded (monitored databases > licence limit): ingest continues; a critical item, a banner and a daily notification in the Assurance Center.
	assurance.SetLicenseOver(licMgr.OverEntitlement)
	api.SetLicenseEndSource(api.LicenseEndFromManager(licMgr)) // licence/period end warnings (2.0.140, health-license-end)
	assurance.StartTrialNotices(assuranceCtx, licMgr.Trial, licMgr.OnTrial, licMgr.IsEnterprise)
	// Auto-update (auto_update: Community and Enterprise, docs/UPDATES.md). Proof: in Enterprise the installed offline licence file (JWS), or on an
	// AWS Marketplace installation the AWS-signed instance identity document; on an unlicensed installation an anonymous "community" proof (update_proof.go).
	// The AWS Marketplace trial also sends aws-iid; Azure Marketplace (plan or trial) sends azure-attested (2.0.101, update_proof.go).
	assurance.StartUpdateChannel(assuranceCtx, func(ctx context.Context) (updateauth.Proof, error) {
		return updateProof(ctx, licMgr, updatechannel.AWSIdentity, updatechannel.AzureAttested, func(ctx context.Context) (string, error) {
			if pgRepo == nil {
				return "", errors.New("no database")
			}
			return api.InstallID(ctx, pgRepo.DB())
		})
	})
	// Background jobs of Enterprise packages that register themselves (internal/eehook); after the licence check, empty in the Community build.
	eehook.Apply(eehook.ControlPlaneJobs, &eehook.Env{Ctx: assuranceCtx, Registry: cm.Registry(), Values: map[string]any{"assurance": assurance}})
	log.Printf("[license] edition: %s", cm.Registry().Edition())
	licHandler := api.NewLicenseHandler(licMgr)
	http.HandleFunc("/api/v1/license", requireCapability(capabilities.CapOfflineLicense, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			licHandler.HandleGetLicense(w, r)
		case http.MethodPost:
			licHandler.HandleUploadLicense(w, r)
		default:
			locerr.MethodNotAllowed(w)
		}
	}))
	http.HandleFunc("/api/v1/license/audit", requireCapability(capabilities.CapOfflineLicense, licHandler.HandleGetLicenseAudit))
	http.HandleFunc("/api/v1/license/marketplace", requireCapability(capabilities.CapOfflineLicense, licHandler.HandleMarketplaceActivate))
	http.HandleFunc("/api/v1/license/marketplace/refresh", requireCapability(capabilities.CapOfflineLicense, licHandler.HandleMarketplaceRefresh))
	http.HandleFunc("/api/v1/license/metering", requireCapability(capabilities.CapOfflineLicense, licHandler.HandleGetMetering))
	http.HandleFunc("/api/v1/license/metering/flush", requireCapability(capabilities.CapOfflineLicense, licHandler.HandleFlushMetering))

	workerURL := os.Getenv("WORKER_URL")
	if workerURL == "" {
		log.Fatalf("Configuration error: the WORKER_URL environment variable is required. In the QubeSight architecture the background consumption and scheduling jobs (Kafka, Event Hub, Kinesis, SNMP, Restore) always run in a separate worker process. Set WORKER_URL (e.g. http://worker:8088 or http://127.0.0.1:8088).")
	}

	log.Printf("[gateway] worker mode is active (target: %s)", workerURL)
	target, err := url.Parse(workerURL)
	if err != nil {
		log.Fatalf("Invalid WORKER_URL: %v", err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.ErrorHandler = workerProxyError
	origDirector := proxy.Director
	proxy.Director = func(req *http.Request) {
		origDirector(req)
		if tok := auth.GetInternalServiceToken(); tok != "" {
			req.Header.Set(auth.HeaderInternalToken, tok)
		}
	}

	// Restore and Worker routes are proxied to the worker service
	registerRestoreRoutes(http.DefaultServeMux, cm.Registry(), func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/guardium/restore/envs" && (r.Method == http.MethodPost || r.Method == http.MethodDelete) {
			cm.InvalidateCache()
			defer cm.InvalidateCache()
		}
		proxy.ServeHTTP(w, r)
	})
	registerWorkerRoutes(http.DefaultServeMux, proxy.ServeHTTP, cm.Registry())

	// Readiness probe: verifies together that PostgreSQL metadata, ClickHouse and the Worker are ready.
	// Production acceptance must not pass on a process
	// that only has the analytical dependencies available.
	// /readyz?scope=serving: the cheap, cached "can this node serve the UI/API" view for the cluster's virtual-IP check (metadata + ClickHouse,
	// no worker; see serving_ready.go). The gateway publishes it as /_qs/ready. Plain /readyz below is unchanged.
	serving := newServingReadiness(metaRepo.Ping, chServingPing(chBoot, repo.Conn.Ping), func() bool { return metadataFallback })
	http.HandleFunc("/readyz", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("scope") == "serving" {
			serving.handler(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		checks := map[string]string{
			"metadata":   "ok",
			"clickhouse": "ok",
			"worker":     "ok",
		}
		ready := true

		pingCtx, pingCancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer pingCancel()
		if metaRepo == nil {
			checks["metadata"] = "unconfigured"
			ready = false
		} else if metadataFallback {
			checks["metadata"] = "in-memory fallback: PostgreSQL is configured but was unreachable at startup"
			ready = false
		} else if err := metaRepo.Ping(pingCtx); err != nil {
			checks["metadata"] = "unreachable"
			ready = false
		}
		if err := repo.Conn.Ping(pingCtx); err != nil {
			checks["clickhouse"] = "unreachable"
			ready = false
		} else if !chBoot.Ready() {
			checks["clickhouse"] = "starting: the schema steps of the startup are not done yet"
			ready = false
		}

		workerCheckURL := strings.TrimRight(workerURL, "/") + "/healthz"
		wReq, err := http.NewRequestWithContext(pingCtx, http.MethodGet, workerCheckURL, nil)
		if err != nil {
			checks["worker"] = "request error"
			ready = false
		} else {
			resp, err := http.DefaultClient.Do(wReq)
			if err != nil {
				checks["worker"] = "unreachable"
				ready = false
			} else {
				defer resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					checks["worker"] = fmt.Sprintf("status: %d", resp.StatusCode)
					ready = false
				}
			}
		}

		if !ready {
			w.WriteHeader(http.StatusServiceUnavailable)
			json.NewEncoder(w).Encode(map[string]interface{}{
				"status":  "not_ready",
				"service": "qubesight_control_plane",
				"checks":  checks,
			})
			return
		}

		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(map[string]interface{}{
			"status":  "ready",
			"service": "qubesight_control_plane",
			"checks":  checks,
		})
	})

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	server := &http.Server{
		Addr:        ":" + port,
		Handler:     api.CorrelationAndTimingMiddleware(auth.AuthMiddleware(authStore)(chDataGate(chBoot, http.DefaultServeMux))),
		ReadTimeout: 30 * time.Second,
		// Administrative Guardium actions can restart inspection-core on each
		// managed collector serially. Keep the request alive long enough for the
		// operator to receive the per-collector result.
		WriteTimeout: 10 * time.Minute,
	}

	go func() {
		log.Printf("Starting API on :%s", port)
		dnsfanout.LogStartup("[control-plane]", 45*time.Second)
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("Server failed: %v", err)
		}
	}()

	// SETUP-06: SIGHUP signal listener to trigger dynamic metadata credential reload
	hupCh := make(chan os.Signal, 1)
	signal.Notify(hupCh, syscall.SIGHUP)
	go func() {
		for range hupCh {
			log.Println("[metadata] SIGHUP received, refreshing the database credentials and connection pool...")
			if pgRepo != nil {
				reloadCtx, reloadCancel := context.WithTimeout(context.Background(), 10*time.Second)
				if err := pgRepo.ReloadCredentials(reloadCtx, ""); err != nil {
					log.Printf("[metadata] credential refresh on SIGHUP failed: %v", err)
				} else {
					log.Println("[metadata] credentials and pool refreshed successfully on SIGHUP")
				}
				reloadCancel()
			} else {
				log.Println("[metadata] pgRepo is not active, SIGHUP ignored")
			}
		}
	}()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	sig := <-quit
	log.Printf("Control-plane shutting down gracefully (signal: %v)...", sig)
	assurance.Shutdown(context.Background())
	assuranceCancel()
	// Dashboard summary round: no new slice is started, the running slice is waited for; if it does not finish it is cut off and the days are written to repair (compose stop_grace_period 40 s).
	if !gm.StopDashRollup(25 * time.Second) {
		log.Println("[dash-rollup] the running slice did not finish in the expected time; the half-done slice is repaired at the next start")
	}

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		log.Printf("HTTP server shutdown error: %v", err)
	}
	log.Println("Control-plane stopped cleanly.")
}

func registerRestoreRoutes(mux *http.ServeMux, reg *capabilities.Registry, proxy http.HandlerFunc) {
	routes := []string{
		"/api/v1/guardium/restore/envs",
		"/api/v1/guardium/restore/envs/test",
		"/api/v1/guardium/restore/paths/discover",
		"/api/v1/guardium/restore/scan",
		"/api/v1/guardium/restore/scan/cancel",
		"/api/v1/guardium/restore/scan/progress",
		"/api/v1/guardium/restore/files",
		"/api/v1/guardium/restore/files/delete-secret-errors",
		"/api/v1/guardium/restore/start",
		"/api/v1/guardium/restore/progress",
		"/api/v1/guardium/restore/stop",
		"/api/v1/guardium/restore/resume",
		"/api/v1/guardium/restore/mirror-stats",
		"/api/v1/guardium/restore/proofs",
		"/api/v1/guardium/restore/verify",
		"/api/v1/guardium/restore/auto/trigger",
	}
	for _, route := range routes {
		mux.HandleFunc(route, capabilities.RequireCapabilityFunc(reg, capabilities.CapIngestGuardiumRestore, proxy))
	}
}

// registerUnparsedRoute keeps the log-sources data boundary on the same
// policies capability used by the UI route matrix. The handler is injected so
// the capability boundary can be tested without a live ClickHouse instance.
func registerUnparsedRoute(mux *http.ServeMux, reg *capabilities.Registry, handler http.HandlerFunc) {
	mux.HandleFunc("/api/v1/system/unparsed", capabilities.RequireCapabilityFunc(reg, capabilities.CapPolicies, handler))
}

// registerReportRoutes keeps every endpoint consumed by the /reports page on
// the same reports capability. Handlers are injected so both capability
// states can be tested without a live Guardium or ClickHouse dependency.
func registerReportRoutes(mux *http.ServeMux, reg *capabilities.Registry, list, execute, params http.HandlerFunc) {
	mux.HandleFunc("/api/v1/guardium/reports/list", capabilities.RequireCapabilityFunc(reg, capabilities.CapReports, list))
	mux.HandleFunc("/api/v1/guardium/reports/execute", capabilities.RequireCapabilityFunc(reg, capabilities.CapReports, execute))
	mux.HandleFunc("/api/v1/guardium/reports/params", capabilities.RequireCapabilityFunc(reg, capabilities.CapReports, params))
}

// registerGuardiumHealthRoutes keeps health collection and its controlled
// engine-setting mutation on the same live-Guardium capability boundary as the
// Guardium integration page.
func registerGuardiumHealthRoutes(mux *http.ServeMux, reg *capabilities.Registry, health, engineConfig, snmpHealth, snmpCommunity http.HandlerFunc) {
	mux.HandleFunc("/api/v1/guardium/health", capabilities.RequireCapabilityFunc(reg, capabilities.CapIngestGuardiumLive, health))
	mux.HandleFunc("/api/v1/guardium/health/engine-config", capabilities.RequireCapabilityFunc(reg, capabilities.CapIngestGuardiumLive, engineConfig))
	mux.HandleFunc("/api/v1/guardium/health/snmp", capabilities.RequireCapabilityFunc(reg, capabilities.CapIngestGuardiumLive, snmpHealth))
	mux.HandleFunc("/api/v1/guardium/health/snmp/community", capabilities.RequireCapabilityFunc(reg, capabilities.CapIngestGuardiumLive, snmpCommunity))
}

func registerGuardiumBufferUsageRoute(mux *http.ServeMux, reg *capabilities.Registry, handler http.HandlerFunc) {
	mux.HandleFunc("/api/v1/guardium/health/buffer-usage", capabilities.RequireCapabilityFunc(reg, capabilities.CapIngestGuardiumLive, handler))
}

func registerGuardiumHealthLeaseRoute(mux *http.ServeMux, reg *capabilities.Registry, handler http.HandlerFunc) {
	guard := metadata.InternalAuthMiddleware(capabilities.RequireCapabilityFunc(reg, capabilities.CapIngestGuardiumLive, handler))
	mux.HandleFunc("/api/v1/internal/guardium-health/lease", guard)
}

func registerInternalJobRoutes(mux *http.ServeMux, reg *capabilities.Registry, handler *jobs.InternalJobHandler) {
	guard := func(next http.HandlerFunc) http.HandlerFunc {
		// Internal authentication is deliberately the inner route boundary; the
		// server-level AuthMiddleware still runs before both checks.
		return metadata.InternalAuthMiddleware(capabilities.RequireCapabilityFunc(reg, capabilities.CapIngestGuardiumRestore, next))
	}
	mux.HandleFunc("/api/v1/internal/jobs", guard(handler.HandleJobs))
	mux.HandleFunc("/api/v1/internal/jobs/resumable", guard(handler.HandleResumable))
	mux.HandleFunc("/api/v1/internal/jobs/lease/acquire", guard(handler.HandleLeaseAcquire))
	mux.HandleFunc("/api/v1/internal/jobs/lease/renew", guard(handler.HandleLeaseRenew))
	mux.HandleFunc("/api/v1/internal/jobs/progress", guard(handler.HandleProgress))
	mux.HandleFunc("/api/v1/internal/jobs/complete", guard(handler.HandleComplete))
	mux.HandleFunc("/api/v1/internal/jobs/fail", guard(handler.HandleFail))
	mux.HandleFunc("/api/v1/internal/jobs/cancel", guard(handler.HandleCancel))
}

// registerWorkerRoutes installs every worker route behind its capability
// boundary. The registry is intentionally required: there must be no legacy
// call shape that can accidentally register an unguarded worker proxy.
func registerWorkerRoutes(mux *http.ServeMux, proxy http.HandlerFunc, reg *capabilities.Registry) {
	register := func(path string, id capabilities.CapabilityID) {
		mux.HandleFunc(path, capabilities.RequireCapabilityFunc(reg, id, proxy))
	}
	// Worker status is part of the worker-backed live-ingest surface and must
	// fail closed with that optional module disabled.
	register("/api/v1/worker/status", capabilities.CapIngestGuardiumLive)
	register("/api/v1/worker/policy-stats", capabilities.CapPolicies)
}

func workerProxyError(w http.ResponseWriter, r *http.Request, err error) {
	log.Printf("[gateway] worker proxy error (%s): %v", r.URL.Path, err)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusServiceUnavailable)
	w.Write([]byte(`{"error":"worker_unavailable","message":"Worker servisine ulaşılamıyor"}`))
}

// configureTrustedProxies sets the proxies whose X-Forwarded-For/X-Real-IP headers control-plane will trust (see auth.ClientIP).
// If CONTROL_PLANE_TRUSTED_PROXIES is given, that list; otherwise, when running in a container, the networks the container is attached to (front door, UI) - except the
// gateway. Outside a container (development) only loopback is trusted.
func configureTrustedProxies() {
	if spec := strings.TrimSpace(os.Getenv("CONTROL_PLANE_TRUSTED_PROXIES")); spec != "" {
		nets, err := auth.ParseTrustedProxies(spec)
		if err != nil {
			log.Fatalf("[auth] CONTROL_PLANE_TRUSTED_PROXIES: %v", err)
		}
		auth.SetTrustedProxies(nets, nil)
	} else if auth.InContainer() {
		auth.SetTrustedProxies(auth.ContainerNetworks())
	}
	log.Printf("[auth] proxies trusted for client-address headers: %s", auth.TrustedProxyNets())
}

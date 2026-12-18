// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/setup"
	"github.com/qubesight/control-plane/internal/tlsmgr"
)

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}

	command := os.Args[1]
	switch command {
	case "serve":
		runServe(os.Args[2:])
	case "verify-bundle":
		runVerifyBundle(os.Args[2:])
	case "init-secrets":
		runInitSecrets(os.Args[2:])
	case "preflight":
		runPreflight(os.Args[2:])
	case "rotate-postgres":
		runRotatePostgres(os.Args[2:])
	case "backup-postgres":
		runBackupPostgres(os.Args[2:])
	case "restore-postgres":
		runRestorePostgres(os.Args[2:])
	case "upgrade-postgres":
		runUpgradePostgres(os.Args[2:])
	case "maintenance-unlock":
		runMaintenanceUnlock(os.Args[2:])
	case "info":
		runInfo(os.Args[2:])
	default:
		fmt.Fprintf(os.Stderr, "Unknown command: %s\n\n", command)
		printUsage()
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Println("Qubesight Setup & Offline Infrastructure Tool (qubesight-setup)")
	fmt.Println("Usage:")
	fmt.Println("  qubesight-setup <command> [options]")
	fmt.Println()
	fmt.Println("Commands:")
	fmt.Println("  serve               Start the embedded setup wizard (single-host apply installs and starts all services; --no-deploy only prepares config)")
	fmt.Println("  verify-bundle       Verify offline bundle signature, OS compatibility, and checksums")
	fmt.Println("  init-secrets        Initialize or verify CSPRNG secrets idempotently (preserves existing on restart)")
	fmt.Println("  preflight           Run offline preflight environment and port isolation checks")
	fmt.Println("  rotate-postgres     Rotate metadata PostgreSQL role password with atomic secret sync and graceful reconnection")
	fmt.Println("  backup-postgres     Create a consistent PostgreSQL metadata backup with SHA-256 manifest")
	fmt.Println("  restore-postgres    Restore PostgreSQL metadata from backup after verifying SHA-256 checksum")
	fmt.Println("  upgrade-postgres    Apply migrations to PostgreSQL metadata with automated pre-upgrade backup")
	fmt.Println("  maintenance-unlock  Restore application write permissions if an upgrade or maintenance was interrupted")
	fmt.Println("  info                Show metadata topology and database settings (redacted)")
}

func runInitSecrets(args []string) {
	fs := flag.NewFlagSet("init-secrets", flag.ExitOnError)
	secretsDir := fs.String("dir", "./secrets", "Directory to store secrets with 0700 permissions")
	_ = fs.Parse(args)

	adminSecretPath := filepath.Join(*secretsDir, "metadata_db_password")
	appSecretPath := filepath.Join(*secretsDir, "metadata_db_app_password")

	adminSec, adminCreated, err := setup.EnsureSecretFile(adminSecretPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error initializing admin secret: %v\n", err)
		os.Exit(1)
	}

	appSec, appCreated, err := setup.EnsureSecretFile(appSecretPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error initializing app secret: %v\n", err)
		os.Exit(1)
	}

	if adminCreated {
		fmt.Printf("[OK] Generated new 32-byte CSPRNG admin secret at %s (permissions: 0600)\n", adminSecretPath)
	} else {
		fmt.Printf("[OK] Existing admin secret preserved at %s (restart/resume safe)\n", adminSecretPath)
	}

	if appCreated {
		fmt.Printf("[OK] Generated new 32-byte CSPRNG app secret at %s (permissions: 0600)\n", appSecretPath)
	} else {
		fmt.Printf("[OK] Existing app secret preserved at %s (restart/resume safe)\n", appSecretPath)
	}

	// Secret length sanity check
	if len(adminSec) < 64 || len(appSec) < 64 {
		fmt.Fprintf(os.Stderr, "Warning: Secret entropy below recommended minimum!\n")
	}
}

func runPreflight(args []string) {
	fs := flag.NewFlagSet("preflight", flag.ExitOnError)
	secretsDir := fs.String("dir", "./secrets", "Directory to verify secrets permissions")
	_ = fs.Parse(args)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	fmt.Println("Running Qubesight Offline Preflight Checks...")
	results := setup.RunPreflightChecks(ctx, *secretsDir)

	allPassed := true
	for _, r := range results {
		status := "PASS"
		if !r.Passed {
			status = "FAIL"
			allPassed = false
		}
		fmt.Printf("[%s] %-30s - %s (%s)\n", status, r.Name, r.Description, r.Details)
	}

	if !allPassed {
		fmt.Fprintln(os.Stderr, "\nPreflight verification failed! Please address issues above.")
		os.Exit(1)
	}
	fmt.Println("\nAll preflight checks passed successfully.")
}

func runRotatePostgres(args []string) {
	fs := flag.NewFlagSet("rotate-postgres", flag.ExitOnError)
	role := fs.String("role", setup.DefaultRuntimeUser, "Database role to rotate password for")
	secretFile := fs.String("secret-file", setup.DefaultRuntimeSecretPath, "Secret file path to update")
	_ = fs.Parse(args)

	cfg, err := setup.DefaultMetadataConfig()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Configuration error: %v\n", err)
		os.Exit(1)
	}

	newSecret, err := setup.GenerateCSPRNGSecret(setup.MinSecretBytes)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to generate CSPRNG secret: %v\n", err)
		os.Exit(1)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	fmt.Printf("Rotating password for role %q on database %s...\n", *role, cfg.Database)
	err = setup.RotateRolePassword(ctx, cfg.AdminDSN(), *role, newSecret, *secretFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Password rotation failed: %v\n", err)
		os.Exit(1)
	}

	fmt.Printf("[OK] Password successfully rotated for role %q. Secret file %s updated.\n", *role, *secretFile)
}

func runInfo(args []string) {
	cfg, err := setup.DefaultMetadataConfig()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Configuration error: %v\n", err)
		os.Exit(1)
	}

	fmt.Println("Qubesight Internal PostgreSQL Metadata Topology:")
	fmt.Printf("  Host:         %s\n", cfg.Host)
	fmt.Printf("  Port:         %s\n", cfg.Port)
	fmt.Printf("  Database:     %s\n", cfg.Database)
	fmt.Printf("  Admin Role:   %s\n", cfg.AdminUser)
	fmt.Printf("  Runtime Role: %s\n", cfg.RuntimeUser)
	fmt.Printf("  Admin DSN:    %s\n", setup.MaskDSN(cfg.AdminDSN()))
	fmt.Printf("  Runtime DSN:  %s\n", setup.MaskDSN(cfg.RuntimeDSN()))
}

func runServe(args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	port := fs.Int("port", 8090, "HTTP port for setup wizard")
	host := fs.String("host", "127.0.0.1", "Host interface to bind")
	bundleDir := fs.String("bundle-dir", "./deploy/offline", "Path to offline bundle directory")
	manifest := fs.String("manifest", "", "Path to bundle manifest.json (default: <bundle-dir>/manifest.json)")
	secretsDir := fs.String("secrets-dir", "./secrets", "Directory for cryptographic secrets")
	stackDir := fs.String("stack-dir", "", "Directory that receives docker-compose.yml, pipeline/ and .env for the single-host install (default: parent of --secrets-dir)")
	noDeploy := fs.Bool("no-deploy", false, "Only prepare secrets and configuration; do NOT install or start services (legacy behavior)")
	imageTag := fs.String("image-tag", "", "Image tag of the QubeSight images (default: offline bundle release, else \"latest\")")
	publicHost := fs.String("public-host", "", "Host name or IP that remote log shippers (Filebeat/Kafka) use to reach this server (default: auto-detected)")
	tlsMode := fs.String("tls", "auto", "Transport of the wizard: auto (HTTPS whenever it is reachable from the network, plain HTTP on loopback), on (HTTPS), off (plain HTTP; loopback only)")
	_ = fs.Parse(args)

	useTLS, err := wizardUsesTLS(*tlsMode, *host)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		os.Exit(2)
	}

	var deploy *setup.LocalDeployOptions
	if !*noDeploy {
		absSecrets, absErr := filepath.Abs(*secretsDir)
		if absErr != nil {
			fmt.Fprintf(os.Stderr, "Invalid --secrets-dir: %v\n", absErr)
			os.Exit(1)
		}
		resolvedStack := *stackDir
		if resolvedStack == "" {
			resolvedStack = filepath.Dir(absSecrets)
		}
		deploy = &setup.LocalDeployOptions{Enabled: true, StackDir: resolvedStack, ImageTag: *imageTag, PublicHost: *publicHost}
	}

	server, err := setup.NewSetupServerWithOptions(*bundleDir, *manifest, *secretsDir, nil, setup.SetupServerOptions{LocalDeploy: deploy})
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to initialize setup server: %v\n", err)
		os.Exit(1)
	}

	// HTTPS: the certificate lives in <secrets-dir>/tls (created with the secrets directory above) and is the gateway's seed.
	var seed *tlsmgr.SeedResult
	if useTLS {
		if seed, err = wizardCertificate(*secretsDir, *host, *publicHost, time.Now()); err != nil {
			fmt.Fprintf(os.Stderr, "Failed to prepare the HTTPS certificate: %v\n", err)
			os.Exit(1)
		}
	}

	requestedAddr := net.JoinHostPort(*host, strconv.Itoa(*port))
	listener, err := net.Listen("tcp", requestedAddr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to bind setup server on %s: %v\n", requestedAddr, err)
		os.Exit(1)
	}
	addr := listener.Addr().String()
	scheme := "http"
	if seed != nil {
		scheme = "https"
	}
	url := fmt.Sprintf("%s://%s/", scheme, addr)
	// The listener is intentionally created before announcing the URL. This
	// makes --port 0 safe for smoke runners and removes the free-port/then-bind
	// race while preserving the normal fixed-port behavior for operators.

	fmt.Println("================================================================================")
	fmt.Println("           QUBESIGHT OFFLINE SETUP & BOOTSTRAP WIZARD ACTIVE")
	fmt.Printf("URL:   %s\n", url)
	fmt.Printf("BOOTSTRAP TOKEN FILE: %s (owner-readable; token is not printed)\n", setup.BootstrapTokenPath(*secretsDir))
	fmt.Println("Read the token locally and enter it in the setup form. It expires and can be used only once.")
	for _, line := range certificateNotes(seed) {
		fmt.Println(line)
	}
	if deploy != nil {
		fmt.Printf("MODE:  single-host apply installs and starts ALL services on this machine (Docker + Compose v2 required).\n       Stack directory: %s\n", deploy.StackDir)
	} else {
		fmt.Println("MODE:  prepare-only (--no-deploy): secrets and configuration are written; NO service is started.")
	}
	fmt.Println("================================================================================")

	httpServer, serveListener := newWizardServer(addr, server.Router(), listener, seed, log.Printf)

	if err := httpServer.Serve(serveListener); err != nil && err != http.ErrServerClosed {
		fmt.Fprintf(os.Stderr, "Setup server terminated with error: %v\n", err)
		os.Exit(1)
	}
}

func runVerifyBundle(args []string) {
	fs := flag.NewFlagSet("verify-bundle", flag.ExitOnError)
	bundleDir := fs.String("dir", "./deploy/offline", "Root directory of offline bundle")
	manifestPath := fs.String("manifest", "", "Explicit path to manifest.json (defaults to <dir>/manifest.json)")
	skipHostCheck := fs.Bool("skip-host-check", false, "Skip host OS/arch verification (for offline packaging verification)")
	_ = fs.Parse(args)

	targetManifest := *manifestPath
	if targetManifest == "" {
		targetManifest = filepath.Join(*bundleDir, "manifest.json")
	}

	fmt.Printf("Loading and validating bundle manifest from %s...\n", targetManifest)
	manifest, err := setup.LoadManifest(targetManifest)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
		os.Exit(1)
	}

	report := manifest.ValidateFullBundle(*bundleDir, nil)

	if *skipHostCheck && !report.TargetValid {
		var filteredErrors []string
		for _, e := range report.Errors {
			if !strings.HasPrefix(e, "Target compatibility error") {
				filteredErrors = append(filteredErrors, e)
			}
		}
		report.Errors = filteredErrors
		report.Valid = len(filteredErrors) == 0
	}

	fmt.Println("--------------------------------------------------------------------------------")
	fmt.Println("Bundle Verification Report:")
	fmt.Printf("  Target OS:          %s %v (%s)\n", manifest.Target.OS, manifest.Target.SupportedReleases, manifest.Target.Architecture)
	fmt.Printf("  Detected Host:      %s %s (%s)\n", report.HostInfo.OS, report.HostInfo.VersionID, report.HostInfo.Arch)
	fmt.Printf("  Signature Valid:    %t\n", report.SignatureValid)
	fmt.Printf("  Target Compatible:  %t\n", report.TargetValid)
	fmt.Printf("  Files & Checksums:  %t\n", report.FilesValid)
	fmt.Println("--------------------------------------------------------------------------------")

	for _, check := range report.FileChecks {
		status := "PASS"
		if !check.Passed {
			status = "FAIL"
		}
		detail := check.Actual
		if check.Error != "" {
			detail = check.Error
		}
		fmt.Printf("[%s] [%-7s] %-40s %s\n", status, check.Type, check.Filename, detail)
	}

	if !report.Valid {
		fmt.Fprintln(os.Stderr, "\nBundle validation FAILED:")
		for _, e := range report.Errors {
			fmt.Fprintf(os.Stderr, "  - %s\n", e)
		}
		os.Exit(1)
	}

	fmt.Println("\nBundle validation SUCCEEDED. All packages and cryptographic digests verified.")
}

func runBackupPostgres(args []string) {
	fs := flag.NewFlagSet("backup-postgres", flag.ExitOnError)
	backupDir := fs.String("dir", "./backups", "Target directory for backup and manifest")
	version := fs.String("version", "1.0.0", "Release or schema version tag")
	_ = fs.Parse(args)

	cfg, err := setup.DefaultMetadataConfig()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Configuration error: %v\n", err)
		os.Exit(1)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	fmt.Printf("Starting PostgreSQL metadata backup for database %q...\n", cfg.Database)
	manifest, err := setup.BackupMetadata(ctx, cfg, *backupDir, *version)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Backup failed: %v\n", err)
		os.Exit(1)
	}

	fmt.Printf("[OK] Backup created successfully:\n")
	fmt.Printf("     Dump File: %s\n", filepath.Join(*backupDir, manifest.DumpFile))
	fmt.Printf("     SHA-256:   %s\n", manifest.SHA256Checksum)
	fmt.Printf("     Manifest:  %s\n", filepath.Join(*backupDir, "qubesight_metadata_manifest.json"))
}

func runRestorePostgres(args []string) {
	fs := flag.NewFlagSet("restore-postgres", flag.ExitOnError)
	manifestPath := fs.String("manifest", "./backups/qubesight_metadata_manifest.json", "Path to qubesight_metadata_manifest.json")
	_ = fs.Parse(args)

	cfg, err := setup.DefaultMetadataConfig()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Configuration error: %v\n", err)
		os.Exit(1)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	fmt.Printf("Verifying checksum and restoring PostgreSQL metadata from %s...\n", *manifestPath)
	err = setup.RestoreMetadata(ctx, cfg, *manifestPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Restore failed: %v\n", err)
		os.Exit(1)
	}

	fmt.Println("[OK] Database restored and verified successfully.")
}

func runUpgradePostgres(args []string) {
	fs := flag.NewFlagSet("upgrade-postgres", flag.ExitOnError)
	migrationsDir := fs.String("migrations-dir", "./cmd/control-plane/migrations/postgres", "Directory containing migration SQL files")
	_ = fs.Parse(args)

	cfg, err := setup.DefaultMetadataConfig()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Configuration error: %v\n", err)
		os.Exit(1)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	fmt.Printf("Starting PostgreSQL metadata upgrade from %s...\n", *migrationsDir)
	applied, err := setup.UpgradeMetadata(ctx, cfg, *migrationsDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Upgrade failed: %v\n", err)
		os.Exit(1)
	}

	if len(applied) == 0 {
		fmt.Println("[OK] Database schema is already up to date (no pending migrations).")
	} else {
		fmt.Printf("[OK] Successfully applied %d migration(s):\n", len(applied))
		for _, m := range applied {
			fmt.Printf("     - %s\n", m)
		}
	}
}

func runMaintenanceUnlock(args []string) {
	fs := flag.NewFlagSet("maintenance-unlock", flag.ExitOnError)
	_ = fs.Parse(args)

	cfg, err := setup.DefaultMetadataConfig()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Configuration error: %v\n", err)
		os.Exit(1)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := setup.RestoreApplicationPrivileges(ctx, cfg.AdminDSN()); err != nil {
		fmt.Fprintf(os.Stderr, "Failed to restore application privileges: %v\n", err)
		os.Exit(1)
	}

	fmt.Println("[OK] Maintenance unlock complete: application write privileges restored.")
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/api"
	"github.com/qubesight/control-plane/internal/backup"
	"github.com/qubesight/control-plane/internal/chbackup"
	"github.com/qubesight/control-plane/internal/db"
	"github.com/qubesight/control-plane/internal/metadata"
	"github.com/qubesight/control-plane/internal/recovery"
	"github.com/qubesight/control-plane/internal/secrets"
	"github.com/qubesight/control-plane/internal/setup"
)

// Disaster recovery (DR) commands. All run with the product's own image; logs go to stderr, the machine-readable result to stdout.
//
//	control-plane -export-recovery-bundle FILE      primary: writes the active keys to a passphrase-encrypted bundle (QUBESIGHT_RECOVERY_PASSPHRASE)
//	control-plane -open-recovery-bundle FILE        DR installation: opens the bundle, prints the .env lines (install.sh --recovery-bundle)
//	control-plane -restore-backup [options]         DR: restores the primary's latest backups (PostgreSQL + ClickHouse) from S3

func recoveryPassphrase() (string, error) {
	p := os.Getenv("QUBESIGHT_RECOVERY_PASSPHRASE")
	if p == "" {
		return "", fmt.Errorf("QUBESIGHT_RECOVERY_PASSPHRASE is not set (the bundle passphrase; never given on the command line)")
	}
	return p, nil
}

func runExportRecoveryBundle(args []string) int {
	log.SetOutput(os.Stderr)
	if len(args) != 1 || args[0] == "" {
		log.Printf("usage: control-plane -export-recovery-bundle FILE")
		return 2
	}
	pass, err := recoveryPassphrase()
	if err != nil {
		log.Print(err)
		return 2
	}
	b := recovery.Current(buildVersion)
	data, err := recovery.Seal(b, pass)
	if err != nil {
		log.Printf("could not create the recovery bundle: %v", err)
		return 1
	}
	if err := os.WriteFile(args[0], data, 0o600); err != nil {
		log.Printf("could not write: %v", err)
		return 1
	}
	if b.DefaultKey {
		log.Printf("WARNING: this installation is running with the default (publicly known) GUARDIUM_SECRET_KEY; the DR server will receive the same key. Key rotation is recommended.")
	}
	out, _ := json.Marshal(map[string]any{"file": args[0], "keys": len(b.Env), "default_key": b.DefaultKey, "source_version": b.SourceVersion})
	fmt.Println(string(out))
	return 0
}

func runOpenRecoveryBundle(args []string) int {
	log.SetOutput(os.Stderr)
	if len(args) != 1 {
		log.Printf("usage: control-plane -open-recovery-bundle FILE")
		return 2
	}
	pass, err := recoveryPassphrase()
	if err != nil {
		log.Print(err)
		return 2
	}
	data, err := os.ReadFile(args[0])
	if err != nil {
		log.Printf("could not read: %v", err)
		return 1
	}
	b, err := recovery.Open(data, pass)
	if err != nil {
		log.Print(err)
		return 1
	}
	lines, err := b.EnvLines()
	if err != nil {
		log.Print(err)
		return 1
	}
	if b.DefaultKey {
		log.Printf("WARNING: the primary was running with the default GUARDIUM_SECRET_KEY (source version %s, %s).", b.SourceVersion, b.SourceHost)
	}
	fmt.Println(strings.Join(lines, "\n"))
	return 0
}

func runRestoreBackup(args []string) int {
	log.SetOutput(os.Stderr)
	fs := flag.NewFlagSet("restore-backup", flag.ContinueOnError)
	src := recovery.S3Source{}
	fs.StringVar(&src.Endpoint, "s3-endpoint", "", "S3 address where the backups are kept (e.g. http://192.0.2.183:19000)")
	fs.StringVar(&src.CHEndpoint, "s3-clickhouse-endpoint", "", "address the ClickHouse server uses to reach S3 (--s3-endpoint if empty)")
	fs.StringVar(&src.Region, "s3-region", "us-east-1", "S3 region")
	fs.StringVar(&src.Bucket, "s3-bucket", "", "bucket")
	fs.StringVar(&src.Prefix, "s3-prefix", "qubesight", "prefix in the primary's backup settings")
	caFile := fs.String("s3-ca-file", "", "CA certificate (PEM, public) of the https S3 endpoint; for the archive on the witness: the cluster CA")
	pgKey := fs.String("pg-key", "", "S3 key of the PostgreSQL backup (the newest if empty)")
	sourceDB := fs.String("clickhouse-source-db", "default", "name of the primary's ClickHouse database")
	skipPG := fs.Bool("skip-postgres", false, "do not restore PostgreSQL")
	skipCH := fs.Bool("skip-clickhouse", false, "do not restore ClickHouse")
	yes := fs.Bool("yes", false, "the contents of the DR databases are REPLACED with the primary's: confirmation")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	src.AccessKey, src.SecretKey = os.Getenv("QS_RESTORE_S3_ACCESS_KEY"), os.Getenv("QS_RESTORE_S3_SECRET_KEY")
	if !*yes || src.Endpoint == "" || src.Bucket == "" || src.AccessKey == "" || src.SecretKey == "" {
		log.Printf("required: --yes, --s3-endpoint, --s3-bucket and the QS_RESTORE_S3_ACCESS_KEY / QS_RESTORE_S3_SECRET_KEY environment variables")
		return 2
	}
	if *caFile != "" {
		b, err := os.ReadFile(*caFile)
		if err != nil {
			log.Print(err)
			return 2
		}
		src.CAPEM = string(b)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Hour)
	defer cancel()
	report := map[string]any{"started_at": time.Now().UTC()}
	started := time.Now()
	failed := false

	if !*skipPG {
		r, err := restorePG(ctx, src, *pgKey)
		report["postgres"] = r
		if err != nil {
			report["postgres_error"] = err.Error()
			log.Printf("[restore] PostgreSQL: %v", err)
			failed = true
		}
	}
	if !*skipCH && !failed {
		r, err := restoreCH(ctx, src, *sourceDB)
		report["clickhouse"] = r
		if err != nil {
			report["clickhouse_error"] = err.Error()
			log.Printf("[restore] ClickHouse: %v", err)
			failed = true
		}
		for _, t := range r.Tables {
			if t.Error != "" {
				failed = true
			}
		}
	}
	report["seconds"] = time.Since(started).Seconds()
	report["ok"] = !failed
	out, _ := json.Marshal(report)
	fmt.Println(string(out))
	if failed {
		return 1
	}
	return 0
}

func restorePG(ctx context.Context, src recovery.S3Source, key string) (map[string]any, error) {
	out := map[string]any{}
	if key == "" {
		k, err := recovery.LatestPostgres(ctx, src)
		if err != nil {
			return out, err
		}
		key = k
	}
	out["backup"] = key
	adminDSN := os.Getenv("POSTGRES_ADMIN_DSN")
	if adminDSN == "" {
		cfg, err := setup.DefaultMetadataConfig()
		if err != nil || cfg == nil {
			return out, fmt.Errorf("PostgreSQL is not configured: %v", err)
		}
		adminDSN = cfg.AdminDSN()
	}
	repo, err := metadata.NewPostgresRepositoryFromDSN(adminDSN)
	if err != nil {
		return out, err
	}
	defer repo.Close()
	if _, err := repo.Migrate(ctx); err != nil { // the DR schema must be current (the backup may be from an older version)
		return out, fmt.Errorf("could not update the schema: %w", err)
	}
	body, err := recovery.OpenObject(ctx, src, key)
	if err != nil {
		return out, err
	}
	defer body.Close()
	log.Printf("[restore] PostgreSQL: restoring %s", key)
	rd, archiveKey := backup.PickKey(body, backupReadKeysFromEnv()...)
	// A "Back up now" job that is left "running" in the backup is closed in the same transaction (otherwise the DR server would write it to the audit as "interrupted").
	r, err := recovery.RestorePostgresGuarded(ctx, repo.DB(), rd, archiveKey, recovery.SchemaGuard{Known: metadata.LatestMigration()}, api.SettleRestoredBackupNow)
	if r.BackupPaused {
		log.Printf("[restore] the primary's scheduled backup was turned off on the DR server (turn it on again with the new target after the takeover)")
	}
	out["tables"], out["rows"], out["sequences"], out["problems"], out["seconds"], out["skipped"], out["backup_paused"] = r.Tables, r.Rows, r.Sequences, r.Problems, r.Seconds, r.Skipped, r.BackupPaused
	if err == nil && len(r.Problems) > 0 {
		err = fmt.Errorf("%d problems: %s", len(r.Problems), strings.Join(r.Problems, "; "))
	}
	return out, err
}

// backupKeyFromEnv is the same as the backup key in internal/api (BACKUP_ENCRYPTION_KEY, otherwise from GUARDIUM_SECRET_KEY).
func backupKeyFromEnv() []byte {
	if v := os.Getenv("BACKUP_ENCRYPTION_KEY"); v != "" {
		return backup.KeyFromSecret([]byte(v))
	}
	return backup.KeyFromSecret(secrets.SharedKey())
}

// backupReadKeysFromEnv is the same as internal/api backupReadKeys: the current key and the explicitly given BACKUP_LEGACY_SECRETS.
func backupReadKeysFromEnv() [][]byte {
	keys := [][]byte{backupKeyFromEnv()}
	for _, v := range strings.Split(os.Getenv("BACKUP_LEGACY_SECRETS"), ",") {
		if v = strings.TrimSpace(v); v != "" {
			k := sha256.Sum256([]byte(v))
			keys = append(keys, backup.KeyFromSecret(k[:]))
		}
	}
	return keys
}

func restoreCH(ctx context.Context, src recovery.S3Source, sourceDB string) (recovery.CHReport, error) {
	addr := os.Getenv("CLICKHOUSE_ADDR")
	if addr == "" {
		addr = "clickhouse:9000"
	}
	repo, err := db.NewClickHouseRepo(addr)
	if err != nil {
		return recovery.CHReport{}, err
	}
	b, err := recovery.LatestClickHouse(ctx, src)
	if err != nil {
		return recovery.CHReport{}, err
	}
	list := recovery.FolderTables(b.Tables, sourceDB)
	if len(list) == 0 {
		return recovery.CHReport{Backup: b.Folder}, fmt.Errorf("the backup has no tables for database %q", sourceDB)
	}
	if b.Base != "" {
		log.Printf("[restore] ClickHouse: %s differential backup, base %s", b.Folder, b.Base)
	}
	log.Printf("[restore] ClickHouse: restoring %s (%d tables)", b.Folder, len(list))
	// A table that takes long shows signs of life: the running RESTORE reports what it has read (internal/chbackup, at most every 30 s) with the table it belongs to.
	cur, no, total := "", 0, len(list)
	rctx := chbackup.WithProgress(ctx, func(p chbackup.Progress) {
		log.Printf("[restore] ClickHouse RESTORE %s: %s", p.ID, recovery.ProgressLine(p, cur, no, total))
	})
	return recovery.RestoreClickHouseWith(rctx, repo.Conn, src, b, sourceDB, list, recovery.RestoreOptions{
		Progress: func(current string, done, tot int, _ uint64) {
			cur, no, total = current, done+1, tot
			if current != "" {
				log.Printf("[restore] ClickHouse: table %d/%d: %s", no, total, current)
			}
		},
	})
}

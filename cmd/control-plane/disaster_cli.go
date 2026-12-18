// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/qubesight/control-plane/internal/secrets"
	"io"
	"log"
	"os"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/api"
	"github.com/qubesight/control-plane/internal/backupdest"
	"github.com/qubesight/control-plane/internal/backupkey"
	"github.com/qubesight/control-plane/internal/db"
	"github.com/qubesight/control-plane/internal/metadata"
	"github.com/qubesight/control-plane/internal/recovery"
	"github.com/qubesight/control-plane/internal/setup"
)

// Disaster restore (with the backup passphrase). When all servers are lost, a new installation comes back with only the backup location (locked store or SFTP) and
// the backup passphrase:
//
//	1) control-plane -disaster-restore --print-env ...   opens the key definition in the backup with the passphrase and prints the server's secret keys
//	                                                     (.env lines); the installer writes them to .env (the encrypted values in the database are opened with this key)
//	2) control-plane -disaster-restore --yes ...         loads the latest (or --backup) settings backup into PostgreSQL and adapts the installation to a
//	                                                     single server; if the locked store has a ClickHouse backup it restores it as it is; completes
//	                                                     the record of the blocks written after the backup from the manifests in the store; then fills
//	                                                     the rows after the ClickHouse backup (the last --hot-days days if there is no backup) from the locked store into ClickHouse
//
// The passphrase is given through the QUBESIGHT_BACKUP_PASSPHRASE environment variable (so it does not appear on the command line); store access is
// QS_RESTORE_S3_ACCESS_KEY / QS_RESTORE_S3_SECRET_KEY, the SFTP password is QS_RESTORE_SFTP_PASSWORD.

type disasterOpts struct {
	source   string
	minio    backupdest.MinIOConfig
	sftp     backupdest.SFTPConfig
	sftpKey  string
	backup   string
	hotDays  int
	printEnv bool
	yes      bool
	// noCHBackup: the ClickHouse backup in the locked store is not used (only the activity data is filled from the store).
	noCHBackup bool
	// background: the ClickHouse part runs in the background in control-plane (the installer waits only for PostgreSQL).
	background bool
	// plan: prints the restore form according to the cluster in the backup (QS_PLAN_* lines); rejoin: while the cluster is up, leaves a "come back in my place" request and waits.
	plan, rejoin bool
	// check: only tests for the installation wizard (location, backup, passphrase); writes nothing, prints no secret (single-line JSON).
	// describe: in addition to check, reads the backup from start to end: this server's place in the cluster, installation settings, source version and schema.
	check, describe bool
	// This server (given by the installer script): addresses, SSH host key fingerprints, installation directory.
	hostAddrs, hostKeyFPs, installDir string
	// kitFile: --source kit (2.0.140): the "rejoin kit" produced from a running cluster (rejoin_kit_cli.go).
	kitFile string
}

func parseDisasterFlags(args []string) (disasterOpts, error) {
	var o disasterOpts
	fs := flag.NewFlagSet("disaster-restore", flag.ContinueOnError)
	fs.StringVar(&o.source, "source", "", "backup location: minio | sftp")
	fs.StringVar(&o.minio.Endpoint, "endpoint", "", "minio: address of the locked store, host:port")
	fs.BoolVar(&o.minio.Secure, "secure", false, "minio: https")
	fs.StringVar(&o.minio.Region, "region", "us-east-1", "minio: region")
	var caFile string
	fs.StringVar(&caFile, "ca-file", "", "minio: CA certificate of the https endpoint (PEM, public certificate; the cluster CA for the archive on the witness node)")
	fs.StringVar(&o.minio.Bucket, "bucket", "qubesight-worm", "minio: locked bucket")
	fs.StringVar(&o.sftp.Host, "sftp-host", "", "sftp: server")
	fs.IntVar(&o.sftp.Port, "sftp-port", 22, "sftp: port")
	fs.StringVar(&o.sftp.User, "sftp-user", "", "sftp: user")
	fs.StringVar(&o.sftp.Path, "sftp-path", "", "sftp: backup directory (absolute)")
	fs.StringVar(&o.sftp.HostKey, "sftp-host-key", "", "sftp: SHA256 fingerprint of the server key (without it no connection is made and the presented fingerprint is printed)")
	fs.StringVar(&o.sftpKey, "sftp-key-file", "", "sftp: private key file (instead of a password)")
	fs.StringVar(&o.backup, "backup", "", "name of the backup file to restore (the newest if empty)")
	fs.IntVar(&o.hotDays, "hot-days", 0, "days to backfill into ClickHouse from the locked store (0: the hot days in the restored settings; -1: do not backfill)")
	fs.BoolVar(&o.noCHBackup, "no-clickhouse-backup", false, "do not use the ClickHouse backup in the locked store (only backfill the activity data from the store)")
	fs.BoolVar(&o.background, "background", false, "restore the ClickHouse data in the background (control-plane); the command ends after PostgreSQL")
	fs.BoolVar(&o.printEnv, "print-env", false, "print only the server keys (.env lines)")
	fs.BoolVar(&o.check, "check", false, "check only: connect to the backup location, find the latest backup, open the key definition with the passphrase (JSON; writes nothing)")
	fs.BoolVar(&o.describe, "describe", false, "with --check: read the backup and also report this server's place in the cluster (--host-addrs), the install settings, the source version and the schema")
	fs.BoolVar(&o.plan, "plan", false, "print the restore mode for the cluster in the backup (standalone | first | rejoin)")
	fs.BoolVar(&o.rejoin, "rejoin", false, "cluster is up: bring this server back to its place in the backup from the cluster (the data comes from the cluster)")
	fs.StringVar(&o.hostAddrs, "host-addrs", "", "IPv4 addresses of this server (space-separated)")
	fs.StringVar(&o.hostKeyFPs, "host-key-fps", "", "SHA256 fingerprints of this server's SSH host keys (space-separated)")
	fs.StringVar(&o.installDir, "install-dir", "", "install directory (on the first node returned to the cluster and on rejoin: the cluster records are updated to it)")
	fs.StringVar(&o.kitFile, "kit-file", "", "--source kit: rejoin kit file")
	fs.BoolVar(&o.yes, "yes", false, "the contents of this installation's databases are REPLACED with the backup: confirmation")
	if err := fs.Parse(args); err != nil {
		return o, err
	}
	o.minio.AccessKey, o.minio.SecretKey = os.Getenv("QS_RESTORE_S3_ACCESS_KEY"), os.Getenv("QS_RESTORE_S3_SECRET_KEY")
	o.sftp.Password = os.Getenv("QS_RESTORE_SFTP_PASSWORD")
	if o.sftpKey != "" {
		b, err := os.ReadFile(o.sftpKey)
		if err != nil {
			return o, err
		}
		o.sftp.PrivateKey = string(b)
	}
	if caFile != "" {
		b, err := os.ReadFile(caFile)
		if err != nil {
			return o, err
		}
		o.minio.CAPEM = string(b)
	}
	switch o.source {
	case backupdest.MethodMinIO, backupdest.MethodSFTP:
	case "kit":
		if o.kitFile == "" || o.check || o.describe || !(o.printEnv || o.plan || o.rejoin) {
			return o, errors.New("with --source kit --kit-file FILE only --print-env, --plan or --rejoin can be used")
		}
	default:
		return o, errors.New("--source must be minio, sftp or kit")
	}
	if o.describe {
		o.check = true
	}
	if !o.printEnv && !o.yes && !o.plan && !o.rejoin && !o.check {
		return o, errors.New("the restore replaces this installation's databases: confirm with --yes (or use --print-env only)")
	}
	return o, nil
}

func openDisasterDest(ctx context.Context, o disasterOpts) (backupdest.Destination, error) {
	if o.source == backupdest.MethodMinIO {
		return backupdest.OpenMinIO(o.minio)
	}
	return backupdest.DialSFTP(ctx, o.sftp)
}

func runDisasterRestore(args []string) int {
	log.SetOutput(os.Stderr)
	o, err := parseDisasterFlags(args)
	if err != nil {
		log.Printf("disaster-restore: %v", err)
		return 2
	}
	if o.source == "kit" {
		return runRejoinKit(o)
	}
	pass := os.Getenv("QUBESIGHT_BACKUP_PASSPHRASE")
	if o.check {
		return runDisasterCheck(o, pass)
	}
	if pass == "" {
		log.Printf("QUBESIGHT_BACKUP_PASSPHRASE is not set: the default backup passphrase will be tried (the backup passphrase is never given on the command line)")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Hour)
	defer cancel()
	dest, err := retryNet(ctx, "backup location", func() (backupdest.Destination, error) { return openDisasterDest(ctx, o) })
	if err != nil {
		var hk *backupdest.HostKeyError
		if errors.As(err, &hk) {
			log.Printf("%v\nIf the server is the right one, run again with --sftp-host-key %s.", hk, hk.Fingerprint)
			return 3
		}
		log.Printf("could not connect to the backup location: %v", err)
		return 1
	}
	defer dest.Close()
	name, err := retryNet(ctx, "backup list", func() (string, error) { return recovery.LatestBackup(ctx, dest, o.backup) })
	if err != nil {
		log.Print(err)
		return 1
	}
	body, err := retryNet(ctx, "settings backup", func() (io.ReadCloser, error) { return dest.Get(ctx, name) })
	if err != nil {
		log.Printf("could not read the backup (%s): %v", name, err)
		return 1
	}
	defer body.Close()
	// The size and SHA-256 of the object read are written to the run record of the backup being restored (FinishDisasterRestore).
	objSum, objSize := sha256.New(), &byteCounter{}
	br := bufio.NewReaderSize(io.TeeReader(body, io.MultiWriter(objSum, objSize)), 1<<16)
	keyID, err := recovery.ArchiveKeyID(br)
	if err != nil {
		log.Print(err)
		return 1
	}
	type unlocked struct {
		key    []byte
		bundle recovery.Bundle
	}
	u, err := retryNet(ctx, "key definition", func() (unlocked, error) {
		k, b, err := recovery.UnlockBackup(ctx, dest, keyID, pass)
		return unlocked{k, b}, err
	})
	key, bundle := u.key, u.bundle
	if err != nil {
		log.Print(err)
		return 1
	}
	if o.plan || o.rejoin {
		return runDisasterCluster(ctx, o, br, key, bundle.SourceVersion, bundle.Env["GUARDIUM_SECRET_KEY"])
	}
	if o.printEnv {
		lines, err := bundle.EnvLines()
		if err != nil {
			log.Print(err)
			return 1
		}
		if bundle.DefaultKey {
			log.Printf("WARNING: the source server was running with the default (publicly known) GUARDIUM_SECRET_KEY; key rotation is recommended.")
		}
		log.Printf("backup %s (key %s, source %s %s) opened with the passphrase", name, keyID, bundle.SourceHost, bundle.SourceVersion)
		fmt.Println(strings.Join(lines, "\n"))
		return 0
	}
	// This installation's server key must be the same as the one in the backup: otherwise the restored encrypted values (integration passwords, backup key) cannot be opened.
	if want, have := bundle.Env["GUARDIUM_SECRET_KEY"], os.Getenv("GUARDIUM_SECRET_KEY"); have != want && !(bundle.DefaultKey && have == "") {
		log.Printf("this installation's GUARDIUM_SECRET_KEY differs from the backup's source: first write the --print-env output to .env and restart the services")
		return 1
	}
	report := map[string]any{"backup": name, "key_id": keyID, "source": dest.Describe(), "started_at": time.Now().UTC()}
	started := time.Now()
	pgr, err := restorePGFromReader(ctx, br, key, recovery.SchemaGuard{Known: metadata.LatestMigration(), SourceVersion: bundle.SourceVersion})
	report["postgres"] = pgr
	if err != nil {
		report["postgres_error"] = err.Error()
		var tooNew *recovery.SchemaTooNewError
		if errors.As(err, &tooNew) {
			report["code"], report["required_version"] = "schema_newer", tooNew.Version
		}
		log.Printf("[disaster] PostgreSQL: %v", err)
		report["ok"] = false
		out, _ := json.Marshal(report)
		fmt.Println(string(out))
		return 1
	}
	a, closeAll, err := disasterServices()
	if err != nil {
		report["clickhouse_error"] = err.Error()
		report["ok"] = false
		out, _ := json.Marshal(report)
		fmt.Println(string(out))
		return 1
	}
	defer closeAll()
	// The new installation is a single server and becomes the primary server (cluster definition, GUI certificate, scheduled backup).
	restored := api.RestoredBackup{Name: name, Self: api.RestoreSelf{Addrs: strings.Fields(o.hostAddrs), Fingerprints: strings.Fields(o.hostKeyFPs), InstallDir: o.installDir}}
	if _, err := io.Copy(io.Discard, br); err == nil { // padding at the end of the archive: the digest must cover the whole object
		restored.Size, restored.SHA256 = objSize.n, hex.EncodeToString(objSum.Sum(nil))
	}
	fix, err := api.FinishDisasterRestore(ctx, a.GM.DB, pgr.BackupPaused, restored)
	report["fixups"] = fix
	if err != nil {
		report["fixups_error"] = err.Error()
		log.Printf("[disaster] adapting to a single server: %v", err)
	}
	// The ClickHouse part is a job (its state is in PostgreSQL): the newest ClickHouse backup in the locked store, the catalog of the blocks
	// written after the backup, and the rows after the backup. While the job waits/runs, the system is in restore mode (ingest waits, dashboards/alarms stop).
	// --background: the job is recorded and the command ends; control-plane runs the job in the background (the installer does not wait for ClickHouse).
	p := api.DisasterCHParams{HotDays: o.hotDays, NoCHBackup: o.noCHBackup, Source: o.source}
	if o.source == backupdest.MethodMinIO {
		p.Endpoint, p.Secure, p.Region, p.Bucket = o.minio.Endpoint, o.minio.Secure, o.minio.Region, o.minio.Bucket
		p.AccessKey, p.SecretKey, p.CAPEM = o.minio.AccessKey, o.minio.SecretKey, o.minio.CAPEM
	}
	if err := api.BeginDisasterCHRestore(ctx, a.GM.DB, p); err != nil {
		report["clickhouse_error"] = err.Error()
		report["ok"] = false
		out, _ := json.Marshal(report)
		fmt.Println(string(out))
		return 1
	}
	if o.background {
		log.Printf("[disaster] ClickHouse data comes back in the background (control plane); progress: Settings and the restore banner")
		report["clickhouse"] = "background"
		report["seconds"] = time.Since(started).Seconds()
		report["ok"] = true
		out, _ := json.Marshal(report)
		fmt.Println(string(out))
		return 0
	}
	var st api.DisasterRestoreState
	for {
		var ran bool
		st, ran, err = a.RunDisasterRestoreAttempt(ctx)
		if ctx.Err() != nil || st.Status == "done" || st.Status == "failed" {
			break
		}
		if !ran {
			select {
			case <-ctx.Done():
			case <-time.After(5 * time.Second):
			}
		}
	}
	report["clickhouse"] = st
	report["seconds"] = time.Since(started).Seconds()
	report["ok"] = st.Status == "done"
	if err != nil && st.Status != "done" {
		report["clickhouse_error"] = err.Error()
	}
	out, _ := json.Marshal(report)
	fmt.Println(string(out))
	if st.Status != "done" {
		return 1
	}
	return 0
}

func metadataAdminDSN() (string, error) {
	if dsn := os.Getenv("POSTGRES_ADMIN_DSN"); dsn != "" {
		return dsn, nil
	}
	cfg, err := setup.DefaultMetadataConfig()
	if err != nil || cfg == nil {
		return "", fmt.Errorf("PostgreSQL is not configured: %v", err)
	}
	return cfg.AdminDSN(), nil
}

// restorePGFromReader loads the settings backup (with the schema updated) into this installation's PostgreSQL. If the backup's schema is newer
// than the one this binary knows (guard), it is rejected without persisting anything: "the installation package of at least version X is required".
func restorePGFromReader(ctx context.Context, r io.Reader, key []byte, guard recovery.SchemaGuard) (recovery.PGReport, error) {
	dsn, err := metadataAdminDSN()
	if err != nil {
		return recovery.PGReport{}, err
	}
	repo, err := metadata.NewPostgresRepositoryFromDSN(dsn)
	if err != nil {
		return recovery.PGReport{}, err
	}
	defer repo.Close()
	if _, err := repo.Migrate(ctx); err != nil {
		return recovery.PGReport{}, fmt.Errorf("could not update the schema: %w", err)
	}
	log.Printf("[disaster] restoring PostgreSQL")
	// A "Back up now" job that is left "running" in the backup is closed in the same transaction (otherwise the running server would write it to the audit as "interrupted").
	rep, err := recovery.RestorePostgresGuarded(ctx, repo.DB(), r, key, guard, api.SettleRestoredBackupNow)
	if err == nil && len(rep.Problems) > 0 {
		err = fmt.Errorf("%d problems: %s", len(rep.Problems), strings.Join(rep.Problems, "; "))
	}
	return rep, err
}

// disasterServices sets up the product services on the restored PostgreSQL and this installation's ClickHouse.
func disasterServices() (*api.Assurance, func(), error) {
	dsn, err := metadataAdminDSN()
	if err != nil {
		return nil, nil, err
	}
	repo, err := metadata.NewPostgresRepositoryFromDSN(dsn)
	if err != nil {
		return nil, nil, err
	}
	addr := os.Getenv("CLICKHOUSE_ADDR")
	if addr == "" {
		addr = "clickhouse:9000"
	}
	ch, err := db.NewClickHouseRepo(addr)
	if err != nil {
		repo.Close()
		return nil, nil, err
	}
	gm := api.NewGuardiumManager(ch)
	gm.SetDB(repo.DB())
	return api.NewAssurance(gm), func() { repo.Close() }, nil
}

// runSetBackupPassphrase: sets the backup passphrase during installation. The passphrase is read from the first line of standard input (it is not visible on the command line and
// in .env); if an active passphrase already exists it is left untouched unless --replace is given.
//
//	printf '%s\n' "$PASSPHRASE" | control-plane -set-backup-passphrase [--hint NOTE] [--replace]
func runSetBackupPassphrase(args []string) int {
	log.SetOutput(os.Stderr)
	fs := flag.NewFlagSet("set-backup-passphrase", flag.ContinueOnError)
	hint := fs.String("hint", "", "reminder note (optional; must not contain the passphrase)")
	replace := fs.Bool("replace", false, "replace the active passphrase with a new one if there is one")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		log.Printf("could not read the passphrase: %v", err)
		return 2
	}
	pass := strings.TrimRight(line, "\r\n")
	if err := backupkey.ValidatePassphrase(pass); err != nil {
		log.Print(err)
		return 2
	}
	dsn, err := metadataAdminDSN()
	if err != nil {
		log.Print(err)
		return 1
	}
	repo, err := metadata.NewPostgresRepositoryFromDSN(dsn)
	if err != nil {
		log.Print(err)
		return 1
	}
	defer repo.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if _, err := repo.Migrate(ctx); err != nil {
		log.Printf("could not update the schema: %v", err)
		return 1
	}
	gm := api.NewGuardiumManager(nil)
	gm.SetDB(repo.DB())
	a := api.NewAssurance(gm)
	if st, err := a.Backup.KeyStatus(ctx); err != nil {
		log.Print(err)
		return 1
	} else if st.Set && !st.Default && !*replace {
		log.Printf("the backup passphrase is already set (key %s); to change it use --replace or the Backup settings", st.KeyID)
		return 0
	}
	d, err := a.Backup.SetPassphrase(ctx, pass, *hint, "install")
	if err != nil {
		log.Print(err)
		return 1
	}
	out, _ := json.Marshal(map[string]any{"key_id": d.KeyID, "created_at": d.CreatedAt})
	fmt.Println(string(out))
	return 0
}

// byteCounter counts the bytes passing through it (the size of the backup object read).
type byteCounter struct{ n int64 }

func (c *byteCounter) Write(p []byte) (int, error) { c.n += int64(len(p)); return len(p), nil }

// runDisasterCluster: --plan (prints the restore form as QS_PLAN_* lines) or --rejoin (while the cluster is up, leaves a "come back in my place" request and
// waits, printing the steps of the job in the cluster). The backup is not loaded into the database; only the cluster record, the installation settings and the manifest are read.
//
// --plan also prints: QS_SOURCE_VERSION / QS_SOURCE_SCHEMA (the version that took the backup, the backup's schema), QS_KNOWN_SCHEMA (the one this binary knows),
// QS_GUI_FINGERPRINT (the cluster GUI certificate), QS_GUI_CERT_ORIGIN (its origin), QS_GUI_CERT_SERVED=1 (after the restore this server's front door
// serves that certificate; otherwise install.sh reports what the front door actually serves) and QS_PROFILE_* (those of the installation settings in the backup that can be applied to this server; install.sh
// writes them to .env for options the user did not give). If the data will come back from the backup (single server / first node) and the backup's schema is
// newer than this binary, QS_PLAN_BLOCKED=schema_newer and QS_REQUIRED_VERSION are printed and the exit code is 4: the installation stops before the services start.
func runDisasterCluster(ctx context.Context, o disasterOpts, br io.Reader, key []byte, bundleVersion, sourceSecret string) int {
	bc, err := api.ReadBackupCluster(br, key)
	if err != nil {
		log.Print(err)
		return 1
	}
	desc := api.DescribeBackup(bc, strings.Fields(o.hostAddrs), api.PatroniAliveFor(bc, sourceSecret), recovery.SchemaGuard{Known: metadata.LatestMigration(), SourceVersion: bundleVersion})
	plan := desc.Cluster
	log.Printf("[disaster] cluster: %s — %s", plan.Mode, plan.Reason)
	for _, p := range plan.Peers {
		state := "unreachable"
		if p.Reachable {
			state = "up"
		}
		log.Printf("[disaster]   %s %s (%s): %s", p.Name, p.Address, p.Role, state)
	}
	if o.plan {
		pub := ""
		if bc != nil {
			pub = bc.PublicKey
		}
		fmt.Print(planLines(desc, pub))
		if desc.SchemaError != "" {
			log.Printf("[disaster] %s", desc.SchemaError)
			return 4
		}
		return 0
	}
	if plan.Mode != "rejoin" {
		log.Printf("the cluster is not up or this server is not in the cluster (%s): it cannot be returned to its place", plan.Mode)
		return 1
	}
	err = api.RequestRejoin(ctx, bc.Spec, plan.Node, strings.Fields(o.hostKeyFPs), func(line string) { fmt.Println("[cluster] " + line) },
		api.RejoinOptions{InstallDir: o.installDir})
	if err == nil {
		err = api.RejoinResult(ctx, bc.Spec, plan.Node)
	}
	if err != nil {
		log.Printf("returning to the cluster did not complete: %v", err)
		return 1
	}
	fmt.Println("[cluster] " + plan.Node + " returned to its own place")
	return 0
}

// planLines is the --plan output (install.sh reads it line by line; values contain no spaces or quotes).
func planLines(d api.BackupDescription, publicKey string) string {
	var b strings.Builder
	p := d.Cluster
	fmt.Fprintf(&b, "QS_PLAN_MODE=%s\nQS_PLAN_NODE=%s\nQS_PLAN_LAYOUT=%s\nQS_PLAN_ROLE=%s\nQS_PLAN_PUBKEY_B64=%s\n", p.Mode, p.Node, p.Layout, p.Role,
		base64.StdEncoding.EncodeToString([]byte(publicKey)))
	fmt.Fprintf(&b, "QS_SOURCE_VERSION=%s\nQS_SOURCE_SCHEMA=%d\nQS_KNOWN_SCHEMA=%d\n", envSafe(d.SourceVersion), d.SourceSchema, d.KnownSchema)
	if d.GUIFingerprint != "" {
		fmt.Fprintf(&b, "QS_GUI_FINGERPRINT=%s\n", envSafe(d.GUIFingerprint))
		if d.GUICertOrigin != "" {
			fmt.Fprintf(&b, "QS_GUI_CERT_ORIGIN=%s\n", envSafe(d.GUICertOrigin))
		}
		if d.GUICertServed {
			b.WriteString("QS_GUI_CERT_SERVED=1\n")
		}
	}
	for _, l := range d.Settings.EnvLines() {
		b.WriteString(l + "\n")
	}
	if d.SchemaError != "" {
		fmt.Fprintf(&b, "QS_PLAN_BLOCKED=schema_newer\nQS_REQUIRED_VERSION=%s\n", envSafe(d.RequiredVersion))
	}
	return b.String()
}

// envSafe keeps only version/fingerprint characters in an inline value (so a value coming from the backup cannot split the line).
func envSafe(v string) string {
	return strings.Map(func(r rune) rune {
		if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || strings.ContainsRune(".:_+-", r) {
			return r
		}
		return -1
	}, v)
}

// runDisasterCheck: the installation wizard's "Test the backup". It connects to the backup location (with the host key approved for SFTP), finds the latest settings backup and
// tries to open the key definition with the backup passphrase. It writes nothing; prints no secret. The output is single-line JSON:
//
//	{"ok":true,"backup":"...","key_id":"...","source_host":"...","source_version":"...","created_at":"..."}
//	{"ok":false,"code":"unreachable|host_key|no_backup|passphrase","message":"...","fingerprint":"SHA256:..."}
//
// With --describe the backup is read from start to end and added to the output: "cluster" (this server's place in the cluster: mode standalone|first|rejoin, node,
// layout, peers), "install_profile" (the installation settings in the backup), "settings" (those of them that can be applied to this server), "source_schema",
// "known_schema", "gui_fingerprint", and, when rejoining in the cluster, "product_key_fingerprint" / "product_key_comment" (the product SSH key to be added to the
// root account; for confirmation). If the data will come back from the backup and the backup's schema is newer than this binary, ok:false, code "schema_newer",
// "required_version" (the installation package of at least this version is required). Unreadable/corrupt backup: code "backup_invalid".
func runDisasterCheck(o disasterOpts, pass string) int {
	out := map[string]any{"ok": false}
	defer func() { b, _ := json.Marshal(out); fmt.Println(string(b)) }()
	// If the passphrase is empty, the default backup passphrase is tried (backupkey.Unlock).
	timeout := 60 * time.Second
	if o.describe {
		timeout = 3 * time.Minute // the backup is read from start to end, the nodes in the cluster are probed
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	dest, err := openDisasterDest(ctx, o)
	if err != nil {
		var hk *backupdest.HostKeyError
		if errors.As(err, &hk) {
			out["code"], out["message"], out["fingerprint"] = "host_key", err.Error(), hk.Fingerprint
			return 0
		}
		out["code"], out["message"] = "unreachable", err.Error()
		return 0
	}
	defer dest.Close()
	name, err := recovery.LatestBackup(ctx, dest, o.backup)
	if err != nil {
		out["code"], out["message"] = "no_backup", err.Error()
		return 0
	}
	body, err := dest.Get(ctx, name)
	if err != nil {
		out["code"], out["message"] = "unreachable", err.Error()
		return 0
	}
	defer body.Close()
	br := bufio.NewReaderSize(body, 1<<16)
	keyID, err := recovery.ArchiveKeyID(br)
	if err != nil {
		out["code"], out["message"] = "no_backup", err.Error()
		return 0
	}
	key, bundle, err := recovery.UnlockBackup(ctx, dest, keyID, pass)
	if err != nil {
		code := "passphrase"
		if strings.Contains(err.Error(), "yok") || strings.Contains(strings.ToLower(err.Error()), "not found") {
			code = "no_backup"
		}
		out["code"], out["message"] = code, err.Error()
		return 0
	}
	out["backup"], out["key_id"] = name, keyID
	out["source_host"], out["source_version"], out["created_at"] = bundle.SourceHost, bundle.SourceVersion, bundle.CreatedAt
	if o.describe {
		bc, err := api.ReadBackupCluster(br, key)
		if err != nil {
			out["code"], out["message"] = "backup_invalid", err.Error()
			return 0
		}
		d := api.DescribeBackup(bc, strings.Fields(o.hostAddrs), api.PatroniAliveFor(bc, bundle.Env["GUARDIUM_SECRET_KEY"]), recovery.SchemaGuard{Known: metadata.LatestMigration(), SourceVersion: bundle.SourceVersion})
		out["cluster"], out["install_profile"], out["settings"] = d.Cluster, d.Profile, d.Settings
		out["source_version"], out["source_schema"], out["known_schema"] = d.SourceVersion, d.SourceSchema, d.KnownSchema
		if d.GUIFingerprint != "" {
			out["gui_fingerprint"], out["gui_cert_served"] = d.GUIFingerprint, d.GUICertServed
		}
		// The product SSH key to be added to the root account when rejoining in the cluster: the wizard shows the fingerprint and asks for confirmation (SEC-02 #12).
		if d.ProductKeyFingerprint != "" {
			out["product_key_fingerprint"], out["product_key_comment"] = d.ProductKeyFingerprint, d.ProductKeyComment
		}
		if d.SchemaError != "" {
			out["code"], out["message"], out["required_version"] = "schema_newer", d.SchemaError, d.RequiredVersion
			return 0
		}
	}
	out["ok"] = true
	return 0
}

// runSetBackupDestination: saves the backup location chosen during installation. The setting is read from standard input as JSON (the SFTP password is not visible on the command line
// and in .env):
//
//	{"method":"sftp","sftp":{"host":"H","port":22,"user":"U","path":"/srv/qs-yedek","host_key":"SHA256:...","password":"...","private_key":"..."}}
//	{"method":"minio","pg_lock_days":30}
//
// With SFTP it first connects and writes a test file; if the server key was not given or differs, nothing is saved and the output gives the
// fingerprint (exit 3). The output is single-line JSON: {"ok":true,"describe":"..."} | {"ok":false,"code":"host_key|unreachable|invalid","message":"...","fingerprint":"..."}
func runSetBackupDestination(args []string) int {
	log.SetOutput(os.Stderr)
	fs := flag.NewFlagSet("set-backup-destination", flag.ContinueOnError)
	replace := fs.Bool("replace", false, "change the saved backup location")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	out := map[string]any{"ok": false}
	defer func() { b, _ := json.Marshal(out); fmt.Println(string(b)) }()
	var in struct {
		Method     string         `json:"method"`
		PGLockDays int            `json:"pg_lock_days"`
		SFTP       api.SFTPTarget `json:"sftp"`
	}
	if err := json.NewDecoder(io.LimitReader(os.Stdin, 1<<20)).Decode(&in); err != nil {
		out["code"], out["message"] = "invalid", "could not read the settings: "+err.Error()
		return 2
	}
	if in.Method != backupdest.MethodMinIO && in.Method != backupdest.MethodSFTP {
		out["code"], out["message"] = "invalid", "method must be minio or sftp"
		return 2
	}
	dsn, err := metadataAdminDSN()
	if err != nil {
		out["code"], out["message"] = "invalid", err.Error()
		return 1
	}
	repo, err := metadata.NewPostgresRepositoryFromDSN(dsn)
	if err != nil {
		out["code"], out["message"] = "invalid", err.Error()
		return 1
	}
	defer repo.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if _, err := repo.Migrate(ctx); err != nil {
		out["code"], out["message"] = "invalid", "could not update the schema: "+err.Error()
		return 1
	}
	gm := api.NewGuardiumManager(nil)
	gm.SetDB(repo.DB())
	a := api.NewAssurance(gm)
	if in.Method == backupdest.MethodSFTP {
		probe := in.SFTP
		if probe.Port == 0 {
			probe.Port = 22
		}
		if probe.Password != "" {
			probe.PasswordEnc, _ = secrets.Encrypt(probe.Password)
		}
		if probe.PrivateKey != "" {
			probe.PrivateKeyEnc, _ = secrets.Encrypt(probe.PrivateKey)
		}
		res := a.Backup.ProbeSFTP(ctx, probe)
		if res["ok"] != true {
			out["message"] = res["error"]
			if fp, _ := res["fingerprint"].(string); fp != "" {
				out["code"], out["fingerprint"] = "host_key", fp
				return 3
			}
			out["code"] = "unreachable"
			return 1
		}
		out["describe"] = res["describe"]
	}
	cfg, err := a.Backup.SetInstallDestination(ctx, in.Method, in.SFTP, in.PGLockDays, *replace)
	if err != nil {
		out["code"], out["message"] = "invalid", err.Error()
		return 1
	}
	out["ok"], out["method"] = true, cfg.Method
	return 0
}

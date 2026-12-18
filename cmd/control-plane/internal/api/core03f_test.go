// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/google/uuid"
	"github.com/qubesight/control-plane/internal/db"
	"github.com/qubesight/control-plane/internal/jobs"
	"github.com/qubesight/control-plane/internal/testutil"
	"github.com/qubesight/control-plane/internal/worker"
)

// disposableOwnershipMarker represents the metadata stored in .qubesight_disposable_marker
// to cryptographically/heuristically verify container and datadir ownership.
type disposableOwnershipMarker struct {
	Container string `json:"container"`
	Token     string `json:"token"`
	Port      int    `json:"port,omitempty"`
}

// verifyDisposableOwnership validates that the specified MySQL instance and datadir
// belong exclusively to a verified disposable test harness and never a live/production database.
func verifyDisposableOwnership(containerName, hostDataDir, expectedToken, dsn string) error {
	if !strings.HasPrefix(containerName, "qubesight_disp_mysql_") {
		return fmt.Errorf("container name %q lacks required disposable prefix 'qubesight_disp_mysql_'", containerName)
	}

	markerPath := filepath.Join(hostDataDir, ".qubesight_disposable_marker")
	markerBytes, err := os.ReadFile(markerPath)
	if err != nil {
		return fmt.Errorf("disposable ownership marker missing at %s: %w", markerPath, err)
	}

	var marker disposableOwnershipMarker
	if err := json.Unmarshal(markerBytes, &marker); err != nil {
		return fmt.Errorf("invalid ownership marker content at %s: %w", markerPath, err)
	}

	if marker.Container != containerName {
		return fmt.Errorf("marker container mismatch: expected %s, got %s", containerName, marker.Container)
	}
	if expectedToken != "" && marker.Token != expectedToken {
		return fmt.Errorf("marker token mismatch: expected %s, got %s", expectedToken, marker.Token)
	}

	inspectOut, err := exec.Command("docker", "inspect", "-f", "{{.State.Running}}", containerName).CombinedOutput()
	if err != nil || strings.TrimSpace(string(inspectOut)) != "true" {
		return fmt.Errorf("docker inspect failed or container not running: %s (err: %v)", string(inspectOut), err)
	}

	dbConn, err := sql.Open("mysql", dsn)
	if err != nil {
		return fmt.Errorf("failed opening mysql connection: %w", err)
	}
	defer dbConn.Close()

	if err := dbConn.Ping(); err != nil {
		return fmt.Errorf("ping failed on disposable mysql: %w", err)
	}

	var dbToken, dbContainer string
	row := dbConn.QueryRow("SELECT token, container FROM AGG_TMP.__disposable_ownership LIMIT 1")
	if err := row.Scan(&dbToken, &dbContainer); err != nil {
		return fmt.Errorf("failed verifying __disposable_ownership table: %w", err)
	}
	if dbContainer != containerName || (expectedToken != "" && dbToken != expectedToken) {
		return fmt.Errorf("database ownership record mismatch (token: %s vs %s, container: %s vs %s)",
			dbToken, expectedToken, dbContainer, containerName)
	}

	return nil
}

// mysqlTestPlatform is the platform the disposable MySQL runs on: the host's own architecture. Without it Docker may start a cached
// image of another architecture under emulation; on an arm64 Mac the emulated mysqld (amd64) hit InnoDB's "dir_fd != -1" assertion
// on the bind-mounted datadir and died mid-restore (2.0.139 rc1: the CORE03F flake, "invalid connection"). Override for experiments:
// QUBESIGHT_TEST_MYSQL_PLATFORM=linux/amd64.
func mysqlTestPlatform() string {
	if p := os.Getenv("QUBESIGHT_TEST_MYSQL_PLATFORM"); p != "" {
		return p
	}
	return "linux/" + runtime.GOARCH
}

// mysqlReady runs a real query, not just a handshake: the server must answer a statement before the test uses it.
func mysqlReady(ctx context.Context, dbConn *sql.DB) error {
	var one int
	if err := dbConn.QueryRowContext(ctx, "SELECT 1").Scan(&one); err != nil {
		return err
	}
	if one != 1 {
		return fmt.Errorf("SELECT 1 returned %d", one)
	}
	return nil
}

// setupExec runs one of the test's OWN setup statements, retrying only when the connection itself was lost before the statement
// reached the server (driver.ErrBadConn / mysql.ErrInvalidConn). The product's restore connections are never retried here: a dropped
// connection during the restore must fail the test.
func setupExec(ctx context.Context, dbConn *sql.DB, query string, args ...any) error {
	var err error
	for attempt := 0; attempt < 5; attempt++ {
		if _, err = dbConn.ExecContext(ctx, query, args...); err == nil {
			return nil
		}
		if !errors.Is(err, driver.ErrBadConn) && !errors.Is(err, mysql.ErrInvalidConn) {
			return err
		}
		time.Sleep(time.Duration(attempt+1) * 200 * time.Millisecond)
		if perr := mysqlReady(ctx, dbConn); perr != nil {
			err = perr
		}
	}
	return err
}

// getOrStartDisposableMySQL obtains a verified disposable MySQL instance.
// CRITICAL INTEGRITY RULES:
// 1. Never reads or connects to default production RESTORE_MYSQL_DSN or RESTORE_MYSQL_DATADIR.
// 2. Requires verified ownership token and disposable marker if provided by test runner.
// 3. Otherwise launches an isolated, self-managed disposable Docker container.
// 4. Never logs plaintext DSNs or passwords.
func getOrStartDisposableMySQL(t core03fT) (*sql.DB, string, string, func()) {
	t.Helper()
	dbConn, dsn, dir, _, cleanup := startDisposableMySQL(t)
	return dbConn, dsn, dir, cleanup
}

// startDisposableMySQL is getOrStartDisposableMySQL that also names the container, so a failed attempt can read its log.
func startDisposableMySQL(t core03fT) (*sql.DB, string, string, string, func()) {
	t.Helper()

	// 1. Check if test runner provided an explicitly isolated disposable container
	dispDSN := os.Getenv("QUBESIGHT_DISPOSABLE_MYSQL_DSN")
	dispDataDir := os.Getenv("QUBESIGHT_DISPOSABLE_MYSQL_DATADIR")
	dispContainer := os.Getenv("QUBESIGHT_DISPOSABLE_MYSQL_CONTAINER")
	dispToken := os.Getenv("QUBESIGHT_DISPOSABLE_MYSQL_TOKEN")

	if dispDSN != "" && dispDataDir != "" && dispContainer != "" {
		if err := verifyDisposableOwnership(dispContainer, dispDataDir, dispToken, dispDSN); err == nil {
			dbConn, err := sql.Open("mysql", dispDSN)
			if err == nil && dbConn.Ping() == nil {
				t.Logf("Using verified runner disposable MySQL (container: %s, datadir: %s)", dispContainer, dispDataDir)
				t.Setenv("RESTORE_MYSQL_DSN", dispDSN)
				t.Setenv("RESTORE_MYSQL_DATADIR", dispDataDir)
				return dbConn, dispDSN, dispDataDir, dispContainer, func() {
					dbConn.Close()
				}
			}
		} else {
			t.Logf("Runner disposable verification failed (%v); falling back to self-managed container", err)
		}
	}

	// 2. Launch self-managed disposable MySQL container with verifiable ownership
	uid := uuid.NewString()[:8]
	containerName := "qubesight_disp_mysql_c03f_" + uid
	hostDir := filepath.Join(os.TempDir(), "qubesight_mysql_c03f_"+uid)
	if err := os.MkdirAll(hostDir, 0777); err != nil {
		t.Fatalf("failed to create temp dir for mysql datadir: %v", err)
	}
	_ = os.Chmod(hostDir, 0777)

	// Write ownership marker to host datadir prior to launching container
	markerData, _ := json.Marshal(disposableOwnershipMarker{
		Container: containerName,
		Token:     uid,
	})
	if err := os.WriteFile(filepath.Join(hostDir, ".qubesight_disposable_marker"), markerData, 0666); err != nil {
		_ = os.RemoveAll(hostDir)
		t.Fatalf("failed to write disposable marker: %v", err)
	}

	port := 53307
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err == nil {
		port = l.Addr().(*net.TCPAddr).Port
		l.Close()
	}

	args := []string{"run", "-d",
		"--name", containerName,
		"-p", fmt.Sprintf("127.0.0.1:%d:3306", port),
		"-v", fmt.Sprintf("%s:/var/lib/mysql", hostDir),
		"-e", "MYSQL_ROOT_PASSWORD=root",
		"-e", "MYSQL_DATABASE=AGG_TMP",
		"--platform", mysqlTestPlatform(),
	}
	// On Linux the files in the bind-mounted directory belong to the container user (mysql, 999) and the restore pipeline cannot read the tablespace
	// files; the MySQL test is run as the running user (Docker Desktop ownership already maps).
	if runtime.GOOS == "linux" {
		args = append(args, "--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()))
	}
	cmd := exec.Command("docker", append(args, "mysql:8.4")...)
	if out, err := cmd.CombinedOutput(); err != nil {
		_ = os.RemoveAll(hostDir)
		t.Fatalf("failed to start disposable mysql container: %v, output: %s", err, string(out))
	}

	cleanup := func() {
		_ = exec.Command("docker", "rm", "-f", containerName).Run()
		_ = os.RemoveAll(hostDir)
	}

	generatedDSN := fmt.Sprintf("root:root@tcp(127.0.0.1:%d)/?charset=utf8mb4&parseTime=true&sql_mode=''", port)
	var dbConn *sql.DB
	ready := false
	var lastErr error
	for i := 0; i < 90 && !ready; i++ {
		time.Sleep(1 * time.Second)
		dbConn, err = sql.Open("mysql", generatedDSN)
		if err != nil {
			lastErr = err
			continue
		}
		pctx, pcancel := context.WithTimeout(context.Background(), 3*time.Second)
		lastErr = mysqlReady(pctx, dbConn)
		pcancel()
		if lastErr == nil {
			ready = true
			break
		}
		dbConn.Close()
	}
	if !ready {
		logs, _ := exec.Command("docker", "logs", "--tail", "30", containerName).CombinedOutput()
		cleanup()
		t.Fatalf("disposable mysql container did not answer SELECT 1 within 90s: %v\n%s", lastErr, logs)
	}

	// Persist database ownership marker inside MySQL
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err = setupExec(ctx, dbConn, "CREATE DATABASE IF NOT EXISTS AGG_TMP"); err != nil {
		logs := mysqldLogTail(containerName)
		cleanup()
		t.Fatalf("failed creating disposable MySQL database: %v\nmysqld log:\n%s", err, logs)
	}
	if err = setupExec(ctx, dbConn, "CREATE TABLE IF NOT EXISTS AGG_TMP.__disposable_ownership (token VARCHAR(64), container VARCHAR(128))"); err != nil {
		logs := mysqldLogTail(containerName)
		cleanup()
		t.Fatalf("failed creating disposable MySQL ownership table: %v\nmysqld log:\n%s", err, logs)
	}
	if err = setupExec(ctx, dbConn, "INSERT INTO AGG_TMP.__disposable_ownership (token, container) VALUES (?, ?)", uid, containerName); err != nil {
		logs := mysqldLogTail(containerName)
		cleanup()
		t.Fatalf("failed initializing __disposable_ownership in MySQL: %v\nmysqld log:\n%s", err, logs)
	}

	t.Logf("Started self-managed disposable MySQL (container: %s, datadir: %s, port: %d)", containerName, hostDir, port)
	t.Setenv("RESTORE_MYSQL_DSN", generatedDSN)
	t.Setenv("RESTORE_MYSQL_DATADIR", hostDir)

	return dbConn, generatedDSN, hostDir, containerName, func() {
		if dbConn != nil {
			dbConn.Close()
		}
		cleanup()
	}
}

// TestCORE03F_DisposableMySQL_RejectsProductionVariables proves by negative test that:
// 1. Setting RESTORE_MYSQL_DSN or RESTORE_MYSQL_DATADIR to production targets is strictly ignored.
// 2. No connection or deletion is ever made against unauthorized endpoints.
// 3. Credentials/DSN strings are never leaked or logged.
func TestCORE03F_DisposableMySQL_RejectsProductionVariables(t *testing.T) {
	// Setup a trap listener on a random port simulating a production database endpoint
	trapListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to create trap listener: %v", err)
	}
	defer trapListener.Close()

	trapPort := trapListener.Addr().(*net.TCPAddr).Port
	var trapConnectionAttempted atomic.Bool

	go func() {
		for {
			conn, err := trapListener.Accept()
			if err != nil {
				return
			}
			trapConnectionAttempted.Store(true)
			conn.Close()
		}
	}()

	// Setup a mock production datadir with sentinel data
	prodFakeDir := t.TempDir()
	sentinelFile := filepath.Join(prodFakeDir, "PROD_CRITICAL_DATABASE_DO_NOT_TOUCH.ibd")
	sentinelContent := []byte("CRITICAL_PRODUCTION_DATA_SENTINEL_2026")
	if err := os.WriteFile(sentinelFile, sentinelContent, 0644); err != nil {
		t.Fatalf("failed to write sentinel file: %v", err)
	}

	const prodSecret = "SuperConfidentialProdPassword999!"
	fakeProdDSN := fmt.Sprintf("prod_admin:%s@tcp(127.0.0.1:%d)/AGG_TMP", prodSecret, trapPort)

	// Inject production environment variables
	t.Setenv("RESTORE_MYSQL_DSN", fakeProdDSN)
	t.Setenv("RESTORE_MYSQL_DATADIR", prodFakeDir)
	// Clear any test runner disposable variables so getOrStartDisposableMySQL must evaluate isolation
	t.Setenv("QUBESIGHT_DISPOSABLE_MYSQL_DSN", "")
	t.Setenv("QUBESIGHT_DISPOSABLE_MYSQL_DATADIR", "")
	t.Setenv("QUBESIGHT_DISPOSABLE_MYSQL_CONTAINER", "")
	t.Setenv("QUBESIGHT_DISPOSABLE_MYSQL_TOKEN", "")

	// Call getOrStartDisposableMySQL
	dbConn, dsn, dataDir, cleanup := getOrStartDisposableMySQL(t)
	defer cleanup()

	// Assertions:
	// A. Trap endpoint must never have received any TCP connection attempt
	if trapConnectionAttempted.Load() {
		t.Fatalf("SECURITY VIOLATION: getOrStartDisposableMySQL connected to unauthorized production DSN at port %d", trapPort)
	}

	// B. Returned datadir must never match production datadir
	if dataDir == prodFakeDir {
		t.Fatalf("SECURITY VIOLATION: getOrStartDisposableMySQL returned production datadir: %s", dataDir)
	}

	// C. Sentinel file must remain completely untouched
	currentSentinel, err := os.ReadFile(sentinelFile)
	if err != nil {
		t.Fatalf("SECURITY VIOLATION: sentinel file in production datadir was deleted or corrupted: %v", err)
	}
	if !bytes.Equal(currentSentinel, sentinelContent) {
		t.Fatalf("SECURITY VIOLATION: sentinel file content modified in production datadir")
	}

	// D. Returned DSN must not point to trap port or contain prod password
	if strings.Contains(dsn, fmt.Sprintf(":%d", trapPort)) {
		t.Fatalf("SECURITY VIOLATION: returned DSN connects to production port %d", trapPort)
	}
	if strings.Contains(dsn, prodSecret) || strings.Contains(dsn, "prod_admin") {
		t.Fatalf("SECURITY VIOLATION: production credentials leaked in returned DSN")
	}

	// E. Connection to disposable instance must be healthy
	if err := dbConn.Ping(); err != nil {
		t.Fatalf("disposable instance ping failed: %v", err)
	}

	t.Log("Verified: Production environment variables strictly ignored, zero connection/deletion to production targets")
}

// generateRealEncryptedGuardiumArchive creates a genuine GPG-encrypted tar.gz archive
// containing real InnoDB tablespace (.ibd) and schema metadata (.cfg) exported directly from MySQL.
// It populates exactly 2 authentic Guardium audit events to allow rigorous assertion.
func generateRealEncryptedGuardiumArchive(t core03fT, dbConn *sql.DB, hostDataDir, outDir, passphrase string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	if err := ensureRestoreSchema(dbConn); err != nil {
		t.Fatalf("ensureRestoreSchema failed: %v", err)
	}

	// 1. Insert authentic Guardium records into AGG_TMP (Event 1: SELECT, Event 2: UPDATE)
	_, err := dbConn.ExecContext(ctx, `
		INSERT INTO AGG_TMP.GDM_SESSION (SESSION_ID, ACCESS_ID, DB_NAME, SENDER_IP, SESSION_START, LOGIN_SUCCEEDED)
		VALUES 
			(5001, 'acc_c03f_1', 'qubesight_prod', '10.10.10.1', '2026-09-02 12:00:00', 1),
			(5002, 'acc_c03f_2', 'qubesight_prod', '10.10.10.1', '2026-09-02 12:00:02', 1);
	`)
	if err != nil {
		t.Fatalf("insert GDM_SESSION failed: %v", err)
	}

	_, err = dbConn.ExecContext(ctx, `
		INSERT INTO AGG_TMP.GDM_ACCESS (ACCESS_ID, CLIENT_IP, SERVER_IP, DB_USER, SOURCE_PROGRAM, SERVICE_NAME)
		VALUES 
			('acc_c03f_1', '192.168.10.20', '10.10.10.2', 'alice_c03f', 'psql', 'qubesight_service'),
			('acc_c03f_2', '192.168.10.21', '10.10.10.2', 'bob_c03f', 'dbeaver', 'qubesight_service');
	`)
	if err != nil {
		t.Fatalf("insert GDM_ACCESS failed: %v", err)
	}

	_, err = dbConn.ExecContext(ctx, `
		INSERT INTO AGG_TMP.GDM_CONSTRUCT_INSTANCE (INSTANCE_ID, RECORDS_AFFECTED, RESPONSE_LENGTH, APP_USER_NAME, CONSTRUCT_ID)
		VALUES 
			(6001, 1, 128, 'alice_c03f', 'c_c03f_1'),
			(6002, 1, 64, 'bob_c03f', 'c_c03f_2');
	`)
	if err != nil {
		t.Fatalf("insert GDM_CONSTRUCT_INSTANCE failed: %v", err)
	}

	_, err = dbConn.ExecContext(ctx, `
		INSERT INTO AGG_TMP.GDM_OBJECT (CONSTRUCT_ID, OBJECT_NAME, OBJECT_TYPE)
		VALUES 
			('c_c03f_1', 'audit_log', 'TABLE'),
			('c_c03f_2', 'sensitive_table', 'TABLE');
	`)
	if err != nil {
		t.Fatalf("insert GDM_OBJECT failed: %v", err)
	}

	_, err = dbConn.ExecContext(ctx, `
		INSERT INTO AGG_TMP.GDM_CONSTRUCT_TEXT (SESSION_ID, FULL_SQL, TIMESTAMP, SUCCESS, STATEMENT_TYPE, INSTANCE_ID)
		VALUES 
			(5001, 'SELECT * FROM audit_log WHERE event_id = 5001', '2026-09-02 12:00:01', 1, 0, 6001),
			(5002, 'UPDATE sensitive_table SET status = 1 WHERE user_id = 5002', '2026-09-02 12:00:03', 1, 2, 6002);
	`)
	if err != nil {
		t.Fatalf("insert GDM_CONSTRUCT_TEXT failed: %v", err)
	}

	// 2. Open dedicated connection and flush tables for export
	dedicatedConn, err := dbConn.Conn(ctx)
	if err != nil {
		t.Fatalf("dedicated conn failed: %v", err)
	}
	defer dedicatedConn.Close()

	flushQuery := fmt.Sprintf("FLUSH TABLES %s FOR EXPORT", strings.Join(func() []string {
		var out []string
		for _, tbl := range guardiumRestoreTables {
			out = append(out, "AGG_TMP."+tbl)
		}
		return out
	}(), ", "))

	if _, err := dedicatedConn.ExecContext(ctx, flushQuery); err != nil {
		t.Fatalf("FLUSH TABLES ... FOR EXPORT failed: %v", err)
	}

	// 3. Read .ibd and .cfg files while locked
	tableFiles := make(map[string][]byte)
	aggTmpDir := filepath.Join(hostDataDir, "AGG_TMP")
	for _, tbl := range guardiumRestoreTables {
		ibdPath := filepath.Join(aggTmpDir, tbl+".ibd")
		ibdBytes, err := os.ReadFile(ibdPath)
		if err != nil {
			t.Fatalf("failed reading %s: %v", ibdPath, err)
		}
		tableFiles[tbl+".ibd"] = ibdBytes

		cfgPath := filepath.Join(aggTmpDir, tbl+".cfg")
		cfgBytes, err := os.ReadFile(cfgPath)
		if err == nil && len(cfgBytes) > 0 {
			tableFiles[tbl+".cfg"] = cfgBytes
		}
	}

	// Unlock tables
	if _, err := dedicatedConn.ExecContext(ctx, "UNLOCK TABLES"); err != nil {
		t.Fatalf("UNLOCK TABLES failed: %v", err)
	}

	// 4. Create tar.gz archive in memory
	var tarGzBuf bytes.Buffer
	gw := gzip.NewWriter(&tarGzBuf)
	tw := tar.NewWriter(gw)

	for fname, fbytes := range tableFiles {
		hdr := &tar.Header{
			Name:     fname,
			Mode:     0640,
			Size:     int64(len(fbytes)),
			Typeflag: tar.TypeReg,
			ModTime:  time.Now(),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("tar header write failed: %v", err)
		}
		if _, err := tw.Write(fbytes); err != nil {
			t.Fatalf("tar content write failed: %v", err)
		}
	}
	tw.Close()
	gw.Close()

	// 5. Encrypt with gpg CLI
	archiveName := "740226-collector5.corp.example-w20260903.115241-d2026-09-02.agg.120.tar.gz.enc"
	encPath := filepath.Join(outDir, archiveName)

	gpgBin := getRestoreGpgBinary()
	gpgCmd := exec.CommandContext(ctx, gpgBin, "-c", "--batch", "--yes", "--pinentry-mode", "loopback", "--passphrase", passphrase, "-o", encPath)
	gpgCmd.Stdin = &tarGzBuf
	if out, err := gpgCmd.CombinedOutput(); err != nil {
		t.Fatalf("GPG encryption failed: %v, output: %s", err, string(out))
	}

	return encPath
}

// core03fT is what the CORE03F fixtures need from a test. *testing.T satisfies it; so does core03fAttempt, whose Fatalf ends
// only the current attempt.
type core03fT interface {
	Helper()
	Fatalf(format string, args ...any)
	Errorf(format string, args ...any)
	Logf(format string, args ...any)
	Log(args ...any)
	Setenv(key, value string)
	TempDir() string
}

// core03fAbort carries a fatal failure of one attempt together with the disposable mysqld's log at that moment.
type core03fAbort struct {
	msg       string
	container string
	mysqldLog string
}

type core03fAttempt struct {
	*testing.T
	container string // the disposable MySQL of this attempt, once started
}

func (a *core03fAttempt) Fatalf(format string, args ...any) {
	a.T.Helper()
	panic(core03fAbort{msg: fmt.Sprintf(format, args...), container: a.container, mysqldLog: mysqldLogTail(a.container)})
}

func mysqldLogTail(container string) string {
	if container == "" {
		return "(no disposable MySQL container yet)"
	}
	out, err := exec.Command("docker", "logs", container).CombinedOutput()
	if err != nil {
		return fmt.Sprintf("(docker logs %s: %v) %s", container, err, out)
	}
	// The crash report is long (backtrace first, the query last): keep the [ERROR] lines, which name the cause, and the tail.
	lines := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	var keep []string
	tailFrom := len(lines) - 15
	for i, l := range lines {
		if i >= tailFrom || strings.Contains(l, "[ERROR]") || strings.Contains(l, "got signal") {
			keep = append(keep, l)
		}
	}
	return strings.Join(keep, "\n")
}

// mysqldCrashed reports whether the disposable mysqld itself died. On Docker Desktop for macOS the official mysql:8.4 image
// with a bind-mounted datadir aborts now and then inside InnoDB ("Assertion failure: os0file.cc:2897:dir_fd != -1", then
// "mysqld got signal 6") while creating a table; every open connection then breaks. That is the test's throwaway database
// server dying, not a product decision: the product reports such a broken connection as a failed job, which is correct.
func mysqldCrashed(log string) bool {
	return strings.Contains(log, "Assertion failure") || strings.Contains(log, "mysqld got signal") ||
		strings.Contains(log, "got signal 6") || strings.Contains(log, "got signal 11")
}

// TestCORE03F_ProductionRestorePipelineWithLiveIngest runs the whole restore-with-live-ingest proof. Only when an attempt fails
// AND the disposable mysqld's own log shows that it crashed is the proof started again from scratch (fresh MySQL container,
// fresh ClickHouse database, fresh archive), at most five attempts; the crash is logged each time. Any other failure fails at once
// with the mysqld log attached, and every assertion of the proof is unchanged.
func TestCORE03F_ProductionRestorePipelineWithLiveIngest(t *testing.T) {
	const attempts = 5
	for i := 1; ; i++ {
		abort, failed := runCORE03FAttempt(t)
		if !failed {
			return
		}
		if mysqldCrashed(abort.mysqldLog+"\n"+abort.msg) && i < attempts {
			t.Logf("attempt %d: the disposable mysqld (%s) crashed, starting again on a fresh container. Failure: %s\nmysqld log:\n%s",
				i, abort.container, abort.msg, abort.mysqldLog)
			continue
		}
		t.Fatalf("%s\n(attempt %d of %d) disposable mysqld log (%s):\n%s", abort.msg, i, attempts, abort.container, abort.mysqldLog)
	}
}

func runCORE03FAttempt(rt *testing.T) (abort core03fAbort, failed bool) {
	defer func() {
		if r := recover(); r != nil {
			a, ok := r.(core03fAbort)
			if !ok {
				panic(r)
			}
			abort, failed = a, true
		}
	}()
	t := &core03fAttempt{T: rt}

	// 1. ClickHouse setup via testutil (ensures disposable DB and production init.sql schema)
	chConn := testutil.ClickHouse(rt)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	// 2. Disposable MySQL setup (strictly verified, no plaintext DSN logging)
	dbConn, _, dataDir, container, cleanupMySQL := startDisposableMySQL(t)
	defer cleanupMySQL()
	t.container = container

	// 3. Create authentic GPG-encrypted archive fixture with exactly 2 records
	archiveDir := t.TempDir()
	const passphrase = "production-test-secret-c03f"
	encPath := generateRealEncryptedGuardiumArchive(t, dbConn, dataDir, archiveDir, passphrase)
	archiveFileName := filepath.Base(encPath)

	t.Logf("Generated genuine encrypted archive fixture: %s (%d bytes)", encPath, func() int64 {
		fi, _ := os.Stat(encPath)
		if fi != nil {
			return fi.Size()
		}
		return 0
	}())

	// 4. Clean MySQL AGG_TMP tables to ensure pure restore from archive. Never swallow errors.
	for _, tbl := range guardiumRestoreTables {
		if err := setupExec(ctx, dbConn, fmt.Sprintf("DROP TABLE IF EXISTS AGG_TMP.%s", tbl)); err != nil {
			t.Fatalf("failed dropping AGG_TMP.%s: %v", tbl, err)
		}
		ibdFile := filepath.Join(dataDir, "AGG_TMP", tbl+".ibd")
		if err := os.Remove(ibdFile); err != nil && !os.IsNotExist(err) {
			t.Fatalf("failed removing staging file %s: %v", ibdFile, err)
		}
		cfgFile := filepath.Join(dataDir, "AGG_TMP", tbl+".cfg")
		if err := os.Remove(cfgFile); err != nil && !os.IsNotExist(err) {
			t.Fatalf("failed removing staging file %s: %v", cfgFile, err)
		}
	}

	// 5. Explicitly ensure production execution: NO stubs for archive processor or MySQL opener
	resetProcessor := SetRestoreArchiveProcessorForTest(nil)
	defer resetProcessor()

	memStore := jobs.NewMemoryJobStore()
	SetRestoreJobStore(memStore)
	defer SetRestoreJobStore(jobs.NewMemoryJobStore())

	gm := &GuardiumManager{
		Repo: &db.ClickHouseRepo{Conn: chConn},
	}
	if err := gm.ensureRestoreTables(ctx); err != nil {
		t.Fatalf("ensureRestoreTables failed: %v", err)
	}

	// Device name matching archive pattern
	const testDevice = "collector5.corp.example"
	env := &GuardiumRestoreEnvFull{
		GuardiumRestoreEnv: GuardiumRestoreEnv{
			EnvID:       "env-core03f-full",
			Name:        "Test Env CORE03F",
			SourceType:  ArchiveSourceLocal,
			ArchivePath: archiveDir,
		},
	}

	restoreFiles := []GuardiumRestoreFile{
		{
			FileName: archiveFileName,
			FilePath: archiveDir,
			Device:   testDevice,
			Status:   "available",
		},
	}

	// 6. Setup deterministic overlap coordination via non-invasive stage hook
	var liveBatchesDuringRestoreWrite atomic.Int64
	var restoreWriting atomic.Bool
	streamStartChan := make(chan struct{})
	restoreDone := make(chan struct{})
	var onceStreamStart sync.Once

	gm.restoreStageHook = (func(stage string, detail interface{}) {
		switch stage {
		case "clickhouse_stream_start":
			restoreWriting.Store(true)
			onceStreamStart.Do(func() {
				close(streamStartChan)
			})
		case "clickhouse_stream_done":
			restoreWriting.Store(false)
		}
	})

	// 7. Launch Concurrent Live Ingestion with 1,200 events across 6 batches
	const totalLiveEvents = 1200
	const liveBatchSize = 200
	const totalBatches = totalLiveEvents / liveBatchSize
	liveWorker := worker.NewTestIngestionWorker(chConn)

	var liveWg sync.WaitGroup
	var liveErr error
	liveWg.Add(1)

	go func() {
		defer liveWg.Done()
		now := time.Now().UTC()
		nowStr := now.Format(time.RFC3339Nano)

		for b := 0; b < totalBatches; b++ {
			// Batches 0 & 1 flush before restore write begins.
			// At batch 2, wait for restore ClickHouse streaming to start so overlap is deterministic.
			if b == 2 {
				select {
				case <-streamStartChan:
				case <-restoreDone:
					select {
					case <-streamStartChan: // streaming did start; both were ready and select picked this one
					default:
						liveErr = fmt.Errorf("the restore job ended before its ClickHouse streaming stage started")
						return
					}
				case <-time.After(15 * time.Second):
					liveErr = fmt.Errorf("timed out waiting for restore ClickHouse streaming stage to start")
					return
				}
			}

			batch := make([]worker.RawLog, liveBatchSize)
			for i := 0; i < liveBatchSize; i++ {
				idx := b*liveBatchSize + i
				batch[i] = worker.RawLog{
					IsParsed:         true,
					Source:           "kinesis:live_core03f",
					IntegrationID:    "int-core03f-live",
					StreamOrTopic:    "kinesis-audit",
					PartitionOrShard: "0",
					SequenceOrOffset: fmt.Sprintf("live-seq-%d", idx),
					SqlTimestamp:     nowStr,
					ReceivedAt:       nowStr,
					DbUser:           "live_app_user",
					DbName:           "qubesight_prod",
					ClientIp:         "192.168.1.150",
					SqlQuery:         fmt.Sprintf("SELECT live_event_%d()", idx),
					RequestType:      "DB_SQL",
					Succeeded:        "1",
					LogSource:        "kinesis",
				}
			}
			if err := liveWorker.FlushBatchForTest(ctx, batch); err != nil {
				liveErr = fmt.Errorf("live ingest batch %d failed: %w", b, err)
				return
			}

			// Record if this flush occurred while restore was streaming to ClickHouse
			if restoreWriting.Load() {
				liveBatchesDuringRestoreWrite.Add(1)
			}

			time.Sleep(15 * time.Millisecond) // concurrency pacing
		}
	}()

	// 8. Execute production runRestoreJob concurrently
	t.Log("Starting production runRestoreJob with genuine decrypt, extract, tablespace import, and ClickHouse streaming...")
	t0 := time.Now()
	gm.runRestoreJob(ctx, env, "", passphrase, restoreFiles)
	close(restoreDone)
	restoreDuration := time.Since(t0)
	t.Logf("runRestoreJob finished in %v", restoreDuration)

	// The job's own outcome, for every failure message below: a restore that failed early shows up first as "streaming never
	// started", which says nothing about why.
	jobOutcome := func() string {
		js := memStore.AllJobs()
		if len(js) == 0 {
			return "no restore job recorded"
		}
		return fmt.Sprintf("restore job status %q, last error: %s", js[0].Status, js[0].LastError)
	}

	// Wait for live ingest to finish
	liveWg.Wait()
	if liveErr != nil {
		t.Fatalf("live ingestion encountered error: %v (%s)", liveErr, jobOutcome())
	}

	// 9. Assertions & Acceptance Verification
	// A. Deterministic Overlap Assertion: live ingest and restore ClickHouse writing must have overlapped
	batchesDuringRestore := liveBatchesDuringRestoreWrite.Load()
	if batchesDuringRestore == 0 {
		t.Fatalf("FAIL: Live ingest and restore ClickHouse write did not overlap! batches during restore write: %d", batchesDuringRestore)
	}
	t.Logf("Verified: Deterministic overlap confirmed (%d live batches written while restore was writing to ClickHouse)", batchesDuringRestore)

	// B. Live Events Strict Equality: sent count must strictly equal persisted unique events
	var liveCount uint64
	err := chConn.QueryRow(ctx, "SELECT count() FROM global_db_activity_logs FINAL WHERE source = 'kinesis:live_core03f'").Scan(&liveCount)
	if err != nil {
		t.Fatalf("querying live events count: %v", err)
	}
	if liveCount != totalLiveEvents {
		t.Fatalf("live events count mismatch: sent %d, persisted %d", totalLiveEvents, liveCount)
	}
	t.Logf("Verified: Live events strictly equal (%d sent == %d persisted FINAL)", totalLiveEvents, liveCount)

	// C. Exact Restored Event Count & Attribute Verification
	const expectedRestoreCount = 2
	var restoreCount uint64
	err = chConn.QueryRow(ctx, fmt.Sprintf("SELECT count() FROM global_db_activity_logs FINAL WHERE source = 'restore:%s'", testDevice)).Scan(&restoreCount)
	if err != nil {
		t.Fatalf("querying restored events count: %v", err)
	}
	if restoreCount != expectedRestoreCount {
		t.Fatalf("expected exactly %d restored records, got %d", expectedRestoreCount, restoreCount)
	}

	// Verify exact event IDs, users, IPs, and SQL statements
	rows, err := chConn.Query(ctx, fmt.Sprintf(
		"SELECT session_id, sql_query, db_user, client_ip, db_name, service_name, source_program FROM global_db_activity_logs FINAL WHERE source = 'restore:%s' ORDER BY session_id", testDevice))
	if err != nil {
		t.Fatalf("querying restored event details: %v", err)
	}
	defer rows.Close()

	type restoredEvent struct {
		sessionID, sql, user, clientIP, dbName, serviceName, sourceProg string
	}
	var events []restoredEvent
	for rows.Next() {
		var e restoredEvent
		if err := rows.Scan(&e.sessionID, &e.sql, &e.user, &e.clientIP, &e.dbName, &e.serviceName, &e.sourceProg); err != nil {
			t.Fatalf("failed scanning restored row: %v", err)
		}
		events = append(events, e)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("error iterating restored rows: %v", err)
	}

	if len(events) != expectedRestoreCount {
		t.Fatalf("scanned %d restored events, want %d", len(events), expectedRestoreCount)
	}

	// Event 1 assertion
	e1 := events[0]
	if e1.sessionID != "5001" {
		t.Errorf("event 1 session_id mismatch: got %q, want '5001'", e1.sessionID)
	}
	if e1.user != "alice_c03f" {
		t.Errorf("event 1 user mismatch: got %q, want 'alice_c03f'", e1.user)
	}
	if e1.clientIP != "192.168.10.20" {
		t.Errorf("event 1 client_ip mismatch: got %q, want '192.168.10.20'", e1.clientIP)
	}
	if !strings.Contains(e1.sql, "SELECT * FROM audit_log WHERE event_id = 5001") {
		t.Errorf("event 1 sql mismatch: got %q", e1.sql)
	}

	// Event 2 assertion
	e2 := events[1]
	if e2.sessionID != "5002" {
		t.Errorf("event 2 session_id mismatch: got %q, want '5002'", e2.sessionID)
	}
	if e2.user != "bob_c03f" {
		t.Errorf("event 2 user mismatch: got %q, want 'bob_c03f'", e2.user)
	}
	if e2.clientIP != "192.168.10.21" {
		t.Errorf("event 2 client_ip mismatch: got %q, want '192.168.10.21'", e2.clientIP)
	}
	if !strings.Contains(e2.sql, "UPDATE sensitive_table SET status = 1 WHERE user_id = 5002") {
		t.Errorf("event 2 sql mismatch: got %q", e2.sql)
	}

	t.Logf("Verified: All restored event identities and field values matched exactly")

	// D. Deduplication Assertion: zero duplicate rows under FINAL, raw == FINAL
	var rawRestoreCount uint64
	err = chConn.QueryRow(ctx, fmt.Sprintf("SELECT count() FROM global_db_activity_logs WHERE source = 'restore:%s'", testDevice)).Scan(&rawRestoreCount)
	if err != nil {
		t.Fatalf("querying raw restore count: %v", err)
	}
	if rawRestoreCount != restoreCount {
		t.Fatalf("duplicate detected! raw count %d != FINAL count %d", rawRestoreCount, restoreCount)
	}

	var distinctLogIDs uint64
	err = chConn.QueryRow(ctx, fmt.Sprintf("SELECT count(DISTINCT log_id) FROM global_db_activity_logs WHERE source = 'restore:%s'", testDevice)).Scan(&distinctLogIDs)
	if err != nil {
		t.Fatalf("querying distinct log_ids: %v", err)
	}
	if distinctLogIDs != restoreCount {
		t.Fatalf("duplicate log_ids detected! distinct %d != count %d", distinctLogIDs, restoreCount)
	}
	t.Logf("Verified: Deduplication assertion passed (raw=%d, FINAL=%d, distinct_log_ids=%d)",
		rawRestoreCount, restoreCount, distinctLogIDs)

	// E. Durable Job Store and File State Completion Assertions
	durableJobs := memStore.AllJobs()
	if len(durableJobs) == 0 {
		t.Fatalf("no restore job found in durable job store")
	}
	completedJob := durableJobs[0]
	if completedJob.Status != jobs.StatusCompleted {
		t.Fatalf("expected durable job status %q, got %q (error: %s)",
			jobs.StatusCompleted, completedJob.Status, completedJob.LastError)
	}

	var chFileStatus string
	var chDuplicates, chSessions, chSQLs uint64
	err = chConn.QueryRow(ctx, "SELECT status, duplicates, sessions, sqls FROM guardium_restore_files FINAL WHERE env_id = ? AND file_name = ?",
		env.EnvID, archiveFileName).Scan(&chFileStatus, &chDuplicates, &chSessions, &chSQLs)
	if err != nil {
		t.Fatalf("querying guardium_restore_files record: %v", err)
	}
	if chFileStatus != "done" {
		t.Fatalf("expected guardium_restore_files status 'done', got %q", chFileStatus)
	}
	if chSQLs != expectedRestoreCount {
		t.Fatalf("expected guardium_restore_files sqls count %d, got %d", expectedRestoreCount, chSQLs)
	}

	t.Logf("Verified: Durable job status is 'completed' and file status is 'done' (sessions=%d, sqls=%d, duplicates=%d)",
		chSessions, chSQLs, chDuplicates)
	return core03fAbort{}, false
}

// Only the disposable mysqld's own crash report lets CORE03F start again; an ordinary failure must not.
func TestCORE03F_RetryOnlyOnMysqldCrash(t *testing.T) {
	crash := "2026-12-06T12:17:22.591969Z 8 [ERROR] [MY-013183] [InnoDB] Assertion failure: os0file.cc:2897:dir_fd != -1\n" +
		"2026-12-06T12:17:22Z UTC - mysqld got signal 6 ;"
	if !mysqldCrashed(crash) {
		t.Fatal("the InnoDB assertion crash was not recognised")
	}
	for _, ordinary := range []string{
		"expected exactly 2 restored records, got 1",
		"2026-12-06T12:17:20Z 0 [System] [MY-010931] [Server] /usr/sbin/mysqld: ready for connections.",
		"restore job status \"failed\", last error: GDM_OBJECT oluşturulamadı: invalid connection",
	} {
		if mysqldCrashed(ordinary) {
			t.Fatalf("an ordinary failure counted as a mysqld crash: %s", ordinary)
		}
	}
}

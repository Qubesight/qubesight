// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package chbackup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

// Live (lab) tests against a real ClickHouse. They answer the two questions the documentation does not pin to a version (the cancellation of an ASYNC backup by KILL QUERY and
// the columns of system.backups on 24.3 versus 26.8) and prove the round trip. Run them against BOTH servers (QUBESIGHT_TEST_CLICKHOUSE_ADDR = the 24.3 node, then the 26.8 node).
// NOT RUN ON THE MAC. Skipped without QUBESIGHT_TEST_CLICKHOUSE_ADDR. The backup destination is QUBESIGHT_TEST_CH_BACKUP_LOCATION, a format string with one %s for a unique name
// (default "Disk('backups', '%s.zip')": the disk the recovery tests use; an S3 form such as "S3('http://minio:9000/bucket/%s/', 'ak', 'sk')" works too).

func liveConn(t *testing.T) driver.Conn {
	t.Helper()
	addr := os.Getenv("QUBESIGHT_TEST_CLICKHOUSE_ADDR")
	if addr == "" {
		t.Skip("QUBESIGHT_TEST_CLICKHOUSE_ADDR yok")
	}
	user := os.Getenv("QUBESIGHT_TEST_CLICKHOUSE_USER")
	if user == "" {
		user = "default"
	}
	conn, err := clickhouse.Open(&clickhouse.Options{Addr: []string{addr}, Auth: clickhouse.Auth{Database: "default", Username: user, Password: os.Getenv("QUBESIGHT_TEST_CLICKHOUSE_PASSWORD")}, DialTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func liveLocation(name string) string {
	f := os.Getenv("QUBESIGHT_TEST_CH_BACKUP_LOCATION")
	if f == "" {
		// a .zip archive: the server compresses and writes it, so a big table takes seconds; a plain directory on the same local disk is made of hard links and finishes at once,
		// which would make the cancellation test meaningless
		f = "Disk('backups', '%s.zip')"
	}
	return fmt.Sprintf(f, name)
}

func liveTable(t *testing.T, conn driver.Conn, rows string) string {
	t.Helper()
	ctx := context.Background()
	tbl := fmt.Sprintf("qs_chbackup_%d", time.Now().UnixNano()%1_000_000_000_000)
	if err := conn.Exec(ctx, "CREATE TABLE "+tbl+" (k UInt64, v String) ENGINE = MergeTree ORDER BY k"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Exec(context.Background(), "DROP TABLE IF EXISTS "+tbl+" SYNC") })
	if err := conn.Exec(ctx, "INSERT INTO "+tbl+" SELECT number, toString(rand64()) FROM numbers("+rows+")"); err != nil {
		t.Fatal(err)
	}
	return tbl
}

// skipIfNoBackups skips when the server has no usable backup destination (not configured on this node).
func skipIfNoBackups(t *testing.T, err error) {
	t.Helper()
	var e *Error
	if errors.As(err, &e) && e.Kind == KindSubmit && (strings.Contains(e.ServerErr, "BACKUP_DISABLED") || strings.Contains(e.ServerErr, "not allowed") || strings.Contains(e.ServerErr, "Unknown disk") || strings.Contains(e.ServerErr, "BAD_ARGUMENTS")) {
		t.Skipf("no backup destination on this server: %v", err)
	}
}

func TestLiveAsyncBackupAndRestoreRoundTrip(t *testing.T) {
	conn := liveConn(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	tbl := liveTable(t, conn, "20000")
	loc := liveLocation(tbl + "_b")
	var seen int
	res, err := Run(WithProgress(ctx, func(Progress) { seen++ }), conn, Spec{Verb: "BACKUP", What: "TABLE default." + tbl, Location: loc}, Options{})
	skipIfNoBackups(t, err)
	if err != nil || res.Status != StatusCreated {
		t.Fatalf("backup: %+v %v", res, err)
	}
	if seen == 0 {
		t.Fatal("no progress was reported")
	}
	var status string
	if err := conn.QueryRow(ctx, "SELECT toString(status) FROM system.backups WHERE id = ?", res.ID).Scan(&status); err != nil || status != StatusCreated {
		t.Fatalf("system.backups says %q (%v) for the id the run returned", status, err)
	}
	if _, err := Run(ctx, conn, Spec{Verb: "RESTORE", What: "TABLE default." + tbl + " AS default." + tbl + "_r", Location: loc}, Options{}); err != nil {
		t.Fatalf("restore: %v", err)
	}
	t.Cleanup(func() { _ = conn.Exec(context.Background(), "DROP TABLE IF EXISTS "+tbl+"_r SYNC") })
	var n uint64
	if err := conn.QueryRow(ctx, "SELECT count() FROM "+tbl+"_r").Scan(&n); err != nil || n != 20000 {
		t.Fatalf("restored rows: %d %v", n, err)
	}
}

// KILL QUERY on the query id must end an ASYNC backup and system.backups must say so; if the server keeps running it, the test fails with the version's behaviour (the product then
// reports "unconfirmed" and refuses the next backup until it ends).
func TestLiveDeadlineCancelsARunningBackupOnTheServer(t *testing.T) {
	conn := liveConn(t)
	ctx0, cancel0 := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel0()
	tbl := liveTable(t, conn, "30000000") // incompressible strings: a backup that takes longer than the deadline below
	loc := liveLocation(tbl + "_slow")
	ctx, cancel := context.WithTimeout(ctx0, 1500*time.Millisecond)
	defer cancel()
	_, err := Run(ctx, conn, Spec{Verb: "BACKUP", What: "TABLE default." + tbl, Location: loc}, Options{})
	skipIfNoBackups(t, err)
	var e *Error
	if !errors.As(err, &e) {
		t.Skipf("the backup finished inside the deadline (%v); use a bigger table", err)
	}
	switch e.Kind {
	case KindStopped:
		if e.Status == StatusCreated {
			t.Skipf("the backup reached %s before the cancellation was seen; use a slower destination (QUBESIGHT_TEST_CH_BACKUP_LOCATION)", e.Status)
		}
		if e.Status != StatusBackupCancelled && e.Status != StatusBackupFailed {
			t.Fatalf("stopped with status %q", e.Status)
		}
	case KindUnconfirmed:
		t.Fatalf("KILL QUERY did not stop the ASYNC backup on this server (status %q): %v", e.Status, err)
	default:
		t.Fatalf("unexpected outcome: %v", err)
	}
	running, err := RunningOps(ctx0, conn)
	if err != nil || len(running) != 0 {
		t.Fatalf("after a confirmed stop nothing may run: %v %v", running, err)
	}
	// The product can back up again straight away (no stuck operation, no leftover concurrency slot).
	small := liveTable(t, conn, "100")
	if _, err := Run(ctx0, conn, Spec{Verb: "BACKUP", What: "TABLE default." + small, Location: liveLocation(small + "_b")}, Options{}); err != nil {
		t.Fatalf("backup after the cancelled one: %v", err)
	}
}

// A backup that is still running (started outside this package) is never stacked: the new one is refused with the running one named, nothing is sent.
func TestLiveRunningBackupRefusesANewOne(t *testing.T) {
	conn := liveConn(t)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	tbl := liveTable(t, conn, "30000000")
	qid := "qs-live-" + tbl
	rows, err := conn.Query(clickhouse.Context(ctx, clickhouse.WithQueryID(qid)), fmt.Sprintf("BACKUP TABLE default.%s TO %s SETTINGS id = '%s' ASYNC", tbl, liveLocation(tbl+"_x"), qid))
	if err != nil {
		t.Skipf("no backup destination: %v", err)
	}
	rows.Close()
	// Only the backup this test started is cancelled afterwards (never a pattern: the server is shared).
	t.Cleanup(func() { _ = conn.Exec(context.Background(), "KILL QUERY WHERE query_id = ? ASYNC", qid) })
	_, err = Run(ctx, conn, Spec{Verb: "BACKUP", What: "TABLE default." + tbl, Location: liveLocation(tbl + "_y")}, Options{})
	var e *Error
	if !errors.As(err, &e) || e.Kind != KindNotSubmitted {
		t.Fatalf("expected a refusal while another backup runs: %v", err)
	}
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/qubesight/control-plane/internal/backupdest/sftptest"
	"github.com/qubesight/control-plane/internal/testutil"
)

// rangedFetchEnv sets the address at which the test's ClickHouse will reach the internal endpoint. If the test ClickHouse is in Docker on this machine (HTTP address
// 127.0.0.1) the endpoint listens on 127.0.0.1 and host.docker.internal is reported to ClickHouse (can be changed with QUBESIGHT_TEST_CH_FETCH_HOST).
// A ClickHouse on a Docker bridge network cannot reach 127.0.0.1: in that layout QUBESIGHT_TEST_CH_FETCH_LISTEN is set to the bridge gateway address and QUBESIGHT_TEST_CH_FETCH_HOST becomes the same address.
func rangedFetchEnv(t *testing.T) {
	t.Helper()
	host, _, err := net.SplitHostPort(os.Getenv("QUBESIGHT_TEST_CLICKHOUSE_HTTP_ADDR"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("QUBESIGHT_CH_FETCH_LISTEN", "")
	t.Setenv("QUBESIGHT_CH_FETCH_HOST", "")
	if ip := net.ParseIP(host); host == "localhost" || (ip != nil && ip.IsLoopback()) {
		adv := os.Getenv("QUBESIGHT_TEST_CH_FETCH_HOST")
		if adv == "" {
			adv = "host.docker.internal"
		}
		listen := os.Getenv("QUBESIGHT_TEST_CH_FETCH_LISTEN")
		if listen == "" {
			listen = "127.0.0.1"
		}
		t.Setenv("QUBESIGHT_CH_FETCH_LISTEN", listen)
		t.Setenv("QUBESIGHT_CH_FETCH_HOST", adv)
	}
}

// A large log copy in a disaster is not taken into memory: ClickHouse reads the file with url() from the control-plane's short-lived internal endpoint; the read is only
// HEAD + ranged GET (there is no rangeless full file request). The rows and their contents return exactly, reloading produces no duplicate rows.
// A tampered copy is skipped (in the not-loaded list, the job does not stop); if ClickHouse cannot reach the internal endpoint the files are loaded the old way (HTTP body).
func TestSFTPLogRestoreReadsLargeCopiesByRange(t *testing.T) {
	testCHHTTP(t)
	rangedFetchEnv(t)
	ctx := context.Background()
	gm, conn := testGM(t)
	pg := testutil.Postgres(t)
	gm.SetDB(pg)
	ensureRestoreColumnsForTest(t, conn)
	a := NewAssurance(gm)
	b := a.Backup
	now := time.Now().UTC()
	b.now = func() time.Time { return now }
	big, small := now.AddDate(0, 0, -6).Truncate(24*time.Hour).Add(8*time.Hour), now.AddDate(0, 0, -5).Truncate(24*time.Hour).Add(8*time.Hour)
	// A large day: 500 rows x 6 KB of random SQL text (does not compress): the encrypted file is several chunks, the row group exceeds the chunks.
	if err := conn.Exec(ctx, `INSERT INTO global_db_activity_logs (log_id, received_at, log_source, sql_timestamp, client_ip, server_ip, db_user, sql_query, request_type, source, product)
		SELECT generateUUIDv4(), toDateTime64(?, 3, 'UTC') + toIntervalSecond(number + 1), 'x', toDateTime64(?, 3, 'UTC') + toIntervalSecond(number), '10.0.0.1', '10.0.0.9', 'app',
		randomPrintableASCII(6000), 'DB_SQL', 'syslog', 'Oracle' FROM numbers(500)`, big, big); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		insertActivity(t, ctx, gm, uuid.NewString(), small.Add(time.Duration(i)*time.Minute))
	}
	const pass = "aralik-okuma-parolasi-2026"
	if _, err := b.SetPassphrase(ctx, pass, "", "tester"); err != nil {
		t.Fatal(err)
	}
	srv := sftptest.Start(t, "yedekci", "sftp-parolasi")
	cfg := sftpBackupConfig(t, b, srv)
	if st, err := b.OffsiteLogsTick(ctx, true); err != nil || st.Files != 2 || st.Rows != 503 {
		t.Fatalf("iki gün SFTP'ye kopyalanmalı: %+v %v", st, err)
	}
	dest, err := b.backupDestination(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer dest.Close()
	objs, _ := dest.List(ctx, destLogsDir)
	var bigKey string
	for _, o := range objs {
		if strings.Contains(o.Key, big.Format("20060102")) {
			bigKey = o.Key
			if o.Size < 2<<20 {
				t.Fatalf("büyük günün kopyası birden çok şifreleme parçası olmalı: %d bayt", o.Size)
			}
		}
	}
	sumQ := `SELECT count(), sum(cityHash64(sql_query, toString(log_id))) FROM global_db_activity_logs`
	var wantN, wantSum uint64
	if err := conn.QueryRow(ctx, sumQ).Scan(&wantN, &wantSum); err != nil {
		t.Fatal(err)
	}

	oldMin := offsiteRangeMinBytes
	offsiteRangeMinBytes = 0 // the test files are small: all with range reads
	defer func() { offsiteRangeMinBytes = oldMin }()
	var mu sync.Mutex
	seen := map[string]offsiteFetchStats{}
	offsiteRangedHook = func(f string, st offsiteFetchStats) {
		mu.Lock()
		seen[f] = st
		mu.Unlock()
	}
	defer func() { offsiteRangedHook = nil }()
	restoreInto := func() (*Assurance, OffsiteLogRestore, error) {
		gm2, conn2 := testGM(t)
		gm2.SetDB(pg)
		ensureRestoreColumnsForTest(t, conn2)
		a2 := NewAssurance(gm2)
		rep, err := a2.Backup.restoreOffsiteLogs(ctx, dest, b.readKeys(ctx), "", nil)
		return a2, rep, err
	}

	a2, rep, err := restoreInto()
	if err != nil || rep.Files != 2 || rep.Ranged != 2 || rep.Rows != 503 || len(rep.Failed) != 0 {
		t.Fatalf("iki kopya aralık okumayla yüklenmeli: %+v %v", rep, err)
	}
	var gotN, gotSum uint64
	if err := a2.GM.Repo.Conn.QueryRow(ctx, sumQ).Scan(&gotN, &gotSum); err != nil || gotN != wantN || gotSum != wantSum {
		t.Fatalf("satırlar birebir dönmeli: %d/%d %d/%d %v", gotN, wantN, gotSum, wantSum, err)
	}
	st := seen[bigKey]
	if st.Heads < 1 || st.Ranges < 2 || st.Requests != st.Heads+st.Ranges || st.Corrupt != nil || st.ReadErr != nil {
		t.Fatalf("ClickHouse dosyayı yalnız HEAD + aralıklı GET ile okumalı: %+v", st)
	}
	t.Logf("büyük kopya: %d HEAD, %d aralık isteği, %d bayt", st.Heads, st.Ranges, st.Served)
	// Reloading (like an interrupted job): the rows are not written twice.
	if rep, err := a2.Backup.restoreOffsiteLogs(ctx, dest, b.readKeys(ctx), "", nil); err != nil || rep.Rows != 0 || rep.Ranged != 2 {
		t.Fatalf("yeniden yükleme: %+v %v", rep, err)
	}
	if n := chCount(t, ctx, a2.GM, `SELECT count() FROM global_db_activity_logs`); n != wantN {
		t.Fatalf("yeniden yükleme çift satır üretmemeli: %d", n)
	}

	// ClickHouse cannot reach the internal endpoint (the reported address is wrong): the files are loaded with the HTTP body, the job does not stop.
	t.Setenv("QUBESIGHT_CH_FETCH_HOST", "203.0.113.1") // TEST-NET-3: not routed
	if _, rep, err := restoreInto(); err != nil || rep.Files != 2 || rep.Ranged != 0 || rep.Rows != 503 || len(rep.Failed) != 0 {
		t.Fatalf("iç uca ulaşılamayınca eski yol: %+v %v", rep, err)
	}
	rangedFetchEnv(t)

	// Tampered copy: a single bit in a chunk in the middle. The file is skipped and appears in the not-loaded list; the other day returns.
	path := filepath.Join(cfg.SFTP.Path, bigKey)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	raw[24+(4+(1<<20)+16)+4+777] ^= 0x01
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	a3, rep, err := restoreInto()
	if err != nil || rep.Files != 1 || rep.Ranged != 1 || len(rep.Failed) != 1 || !strings.Contains(rep.Failed[0], bigKey) || !strings.Contains(rep.Failed[0], "kurcalanmış") {
		t.Fatalf("kurcalanmış kopya atlanmalı: %+v %v", rep, err)
	}
	if n := chCount(t, ctx, a3.GM, `SELECT count() FROM global_db_activity_logs WHERE toDate(sql_timestamp, 'UTC') = toDate('`+small.Format("2006-01-02")+`')`); n != 3 {
		t.Fatalf("sağlam gün dönmeli: %d", n)
	}
	if d := time.Since(started); d > 90*time.Second {
		t.Fatalf("bozuk dosya uzun yeniden denemelerle beklememeli: %s", d)
	}
}

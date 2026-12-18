// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
	"github.com/qubesight/control-plane/internal/db"
	"github.com/qubesight/control-plane/internal/testutil"
)

// End to end: archive table (MySQL AGG_TMP) -> ClickHouse mirror -> evidence. Restore requires MySQL (QS_PROOF_LIVE_MYSQL=1 and
// RESTORE_MYSQL_DSN; runs inside the worker container in the lab). It uses temporary tables with unique names and deletes them.
//   - keyed table: a new row is written, the same row is "already there", a different row with the same key goes to the version store -> digests equal;
//   - keyless table: the rows stay after merging too (previously ORDER BY tuple() collapsed them to one row) -> digests equal;
//   - re-verification (verifyMirrorTable) gives the same result.
func TestRestoreProofLiveMirror(t *testing.T) {
	if os.Getenv("QS_PROOF_LIVE_MYSQL") != "1" {
		t.Skip("QS_PROOF_LIVE_MYSQL=1 değil")
	}
	conn := testutil.ClickHouse(t)
	gm := &GuardiumManager{Repo: &db.ClickHouseRepo{Conn: conn}}
	ctx := context.Background()
	my, err := sql.Open("mysql", strings.Replace(guardiumRestoreMySQLDSN(), "parseTime=true", "parseTime=false", 1))
	if err != nil {
		t.Fatal(err)
	}
	defer my.Close()
	suffix := fmt.Sprintf("%d", time.Now().UnixNano()%1e9)
	keyed, keyless := "QS_PROOF_K_"+suffix, "QS_PROOF_N_"+suffix
	if _, err := my.Exec("CREATE DATABASE IF NOT EXISTS AGG_TMP"); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		"CREATE TABLE AGG_TMP.`" + keyed + "` (ID INT NOT NULL, TXT VARCHAR(200) NULL, TS DATETIME NULL, PRIMARY KEY (ID))",
		"CREATE TABLE AGG_TMP.`" + keyless + "` (A VARCHAR(50) NULL, B INT NULL)",
		"INSERT INTO AGG_TMP.`" + keyed + "` VALUES (1,'yeni',NULL),(2,'aynı','2024-01-01 00:00:00'),(3,'arşivdeki sürüm','0000-00-00 00:00:00')",
		"INSERT INTO AGG_TMP.`" + keyless + "` VALUES ('x',1),('x',1),(NULL,2),('Çağrı',3)",
	} {
		if _, err := my.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	defer my.Exec("DROP TABLE IF EXISTS AGG_TMP.`" + keyed + "`")
	defer my.Exec("DROP TABLE IF EXISTS AGG_TMP.`" + keyless + "`")

	// Rows that came from the earlier archive: 2 the same, 3 with different content.
	mtK, err := introspectMirrorTable(ctx, my, keyed)
	if err != nil {
		t.Fatal(err)
	}
	if err := gm.ensureMirrorTable(ctx, mtK); err != nil {
		t.Fatal(err)
	}
	chK := mirrorCHName(keyed)
	if err := conn.Exec(ctx, "INSERT INTO "+chK+" (ID, TXT, TS, _archive_file, _loaded_at, _version) VALUES ('2','aynı','2024-01-01 00:00:00','eski',now64(3),1), ('3','ilk sürüm',NULL,'eski',now64(3),1)"); err != nil {
		t.Fatal(err)
	}
	st, err := gm.mirrorOneTable(ctx, my, "f-yeni", mtK, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if st.Read != 3 || st.Inserted != 1 || st.Ignored != 2 || st.Different != 1 || st.ArchiveDigest == "" || st.ArchiveDigest != st.StoredDigest || st.StoredRows != 3 {
		t.Fatalf("anahtarlı tablo kanıtı: %+v", st)
	}
	var first string
	_ = conn.QueryRow(ctx, "SELECT TXT FROM "+chK+" FINAL WHERE ID = '3'").Scan(&first)
	if first != "ilk sürüm" {
		t.Fatalf("ayna Guardium kuralıyla ilk sürümü tutmalı, %q", first)
	}

	mtN, err := introspectMirrorTable(ctx, my, keyless)
	if err != nil {
		t.Fatal(err)
	}
	stN, err := gm.mirrorOneTable(ctx, my, "f-yeni", mtN, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	chN := mirrorCHName(keyless)
	if err := conn.Exec(ctx, "OPTIMIZE TABLE "+chN+" FINAL"); err != nil {
		t.Fatal(err)
	}
	var n uint64
	_ = conn.QueryRow(ctx, "SELECT count() FROM "+chN+" FINAL").Scan(&n)
	if n != 4 || stN.ArchiveDigest != stN.StoredDigest || stN.Read != 4 {
		t.Fatalf("anahtarsız tablo birleştirmeden sonra 4 satır tutmalı: n=%d %+v", n, stN)
	}

	// Re-verification must give the same result.
	vK := gm.verifyMirrorTable(ctx, my, "f-yeni", mtK, false)
	vN := gm.verifyMirrorTable(ctx, my, "f-yeni", mtN, false)
	if vK.ArchiveDigest != vK.StoredDigest || vK.Missing != 0 || vK.Different != 1 || vN.ArchiveDigest != vN.StoredDigest || vN.Missing != 0 {
		t.Fatalf("yeniden doğrulama: %+v / %+v", vK, vN)
	}
	if vK.ArchiveDigest != st.ArchiveDigest {
		t.Fatal("aynı arşivin özeti iki yolda aynı olmalı")
	}
}

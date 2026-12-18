// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
)

// TestImportExtraTablesFromFrmLive runs the product's own flow (importExtraTables -> DDL from .frm -> copy MYD -> FLUSH -> REPAIR) with the extracted members of a real old (schemaless MyISAM) Guardium archive
// against a disposable MySQL 8.4 and compares the row counts read with the expected values obtained by an independent route (opening the same files in MySQL 5.7 with .frm+.MYD+.MYI).
// Opt-in (2.0.101 E9 lab verification, docs/testing/2.0.101/guardium-myisam-frm.md):
//
//	QS_FRM_LIVE_MYSQL=1 RESTORE_MYSQL_DSN='root@tcp(127.0.0.1:33084)/?sql_mode=%27%27' RESTORE_MYSQL_DATADIR=<the server's /var/lib/mysql>
//	QS_FRM_WORKDIR=<the directory the archive was extracted to> QS_FRM_EXPECT='GDM_EXCEPTION=590,GUARD_USER_LOGIN=70,...'
func TestImportExtraTablesFromFrmLive(t *testing.T) {
	if os.Getenv("QS_FRM_LIVE_MYSQL") != "1" {
		t.Skip("QS_FRM_LIVE_MYSQL=1 değil")
	}
	workDir := os.Getenv("QS_FRM_WORKDIR")
	if _, err := os.Stat(workDir + "/tmp_db_schema.sql"); err == nil {
		t.Fatal("bu test şemasız (eski MyISAM) arşiv içindir")
	}
	db, err := sql.Open("mysql", os.Getenv("RESTORE_MYSQL_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	if _, err := db.ExecContext(ctx, "CREATE DATABASE IF NOT EXISTS AGG_TMP"); err != nil {
		t.Fatal(err)
	}
	imported, failed := importExtraTables(ctx, db, workDir)
	for k, v := range failed {
		t.Logf("atlandı %s: %s", k, v)
	}
	got := map[string]bool{}
	for _, n := range imported {
		got[n] = true
	}
	for _, kv := range strings.Split(os.Getenv("QS_FRM_EXPECT"), ",") {
		parts := strings.SplitN(strings.TrimSpace(kv), "=", 2)
		if len(parts) != 2 {
			continue
		}
		want, _ := strconv.ParseInt(parts[1], 10, 64)
		if !got[parts[0]] {
			t.Errorf("%s içe aktarılmadı (%s)", parts[0], failed[parts[0]])
			continue
		}
		var n int64
		if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM AGG_TMP.`"+parts[0]+"`").Scan(&n); err != nil {
			t.Errorf("%s: %v", parts[0], err)
			continue
		}
		if n != want {
			t.Errorf("%s: %d satır okundu, bağımsız yol %d", parts[0], n, want)
		} else {
			t.Logf("%s: %d = %d", parts[0], n, want)
		}
	}
}

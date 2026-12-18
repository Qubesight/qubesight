// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"database/sql"
	"net/url"
	"os"
	"strings"
	"testing"

	_ "github.com/lib/pq"
)

func TestMetadataDSNSingleHostUnchangedMultiHostTargetsPrimary(t *testing.T) {
	c := &MetadataConfig{Host: "metadata-db", Port: "5432", Database: "qubesight_metadata", AdminUser: "qubesight_admin", AdminPassword: "p@ss w'rd",
		RuntimeUser: "qubesight_app", RuntimePassword: "r", SSLMode: "disable"}
	if got := c.AdminDSN(); got != "postgres://qubesight_admin:p%40ss+w%27rd@metadata-db:5432/qubesight_metadata?sslmode=disable" {
		t.Fatalf("tek sunucuda biçim değişmemeli: %s", got)
	}
	c.Host, c.Port = "pg-a, pg-b ,pg-c", "5432"
	want := `host='pg-a,pg-b,pg-c' port='5432,5432,5432' user='qubesight_admin' password='p@ss w\'rd' dbname='qubesight_metadata' sslmode='disable' target_session_attrs=read-write connect_timeout=5`
	if got := c.AdminDSN(); got != want {
		t.Fatalf("çok sunucu:\n got %s\nwant %s", got, want)
	}
	c.Port = "5432,6432,7432"
	if got := c.RuntimeDSN(); !strings.Contains(got, "port='5432,6432,7432'") || !strings.Contains(got, "user='qubesight_app'") {
		t.Fatalf("sunucu başına port: %s", got)
	}
}

// Real PostgreSQL: the first server in the list is down, the second is up -> the driver connects to the second (configuration does not change on primary failover).
func TestMultiHostDSNFallsThroughToTheReachablePrimary(t *testing.T) {
	admin := os.Getenv("QUBESIGHT_TEST_POSTGRES_ADMIN_DSN")
	if admin == "" {
		t.Skip("QUBESIGHT_TEST_POSTGRES_ADMIN_DSN tanımlı değil")
	}
	u, err := url.Parse(admin)
	if err != nil {
		t.Fatal(err)
	}
	pass, _ := u.User.Password()
	c := &MetadataConfig{Host: "127.0.0.1," + u.Hostname(), Port: "1," + u.Port(), Database: strings.TrimPrefix(u.Path, "/"), AdminUser: u.User.Username(), AdminPassword: pass, SSLMode: "disable"}
	db, err := sql.Open("postgres", c.AdminDSN())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var ro string
	if err := db.QueryRow(`SHOW transaction_read_only`).Scan(&ro); err != nil || ro != "off" {
		t.Fatalf("yazılabilir sunucuya bağlanmalı: %q %v", ro, err)
	}
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package metadata

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"sort"
	"sync"
	"testing"
	"time"
)

// disposableDB creates a throwaway database on the PostgreSQL server named by QUBESIGHT_TEST_POSTGRES_ADMIN_DSN and
// returns a DSN for it. The test is skipped when no server is configured.
func disposableDB(t *testing.T) (dsn string, control *sql.DB) {
	t.Helper()
	adminDSN := os.Getenv("QUBESIGHT_TEST_POSTGRES_ADMIN_DSN")
	if adminDSN == "" {
		adminDSN = os.Getenv("POSTGRES_METADATA_DSN")
	}
	if adminDSN == "" {
		t.Skip("QUBESIGHT_TEST_POSTGRES_ADMIN_DSN (veya POSTGRES_METADATA_DSN) yok")
	}
	base, err := url.Parse(adminDSN)
	if err != nil {
		t.Fatalf("DSN çözümlenemedi: %v", err)
	}
	control, err = sql.Open("postgres", adminDSN)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("qs_mig_test_%d", time.Now().UnixNano()%100000000)
	if _, err := control.Exec("CREATE DATABASE " + name); err != nil {
		control.Close()
		t.Skipf("tek kullanımlık veritabanı oluşturulamadı: %v", err)
	}
	t.Cleanup(func() {
		_, _ = control.Exec("DROP DATABASE IF EXISTS " + name + " WITH (FORCE)")
		control.Close()
	})
	u := *base
	u.Path = "/" + name
	return u.String(), control
}

func TestMigrate_ReportsAndIsIdempotent(t *testing.T) {
	dsn, _ := disposableDB(t)
	repo, err := NewPostgresRepositoryFromDSN(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	first, err := repo.Migrate(ctx)
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if first.Before != 0 || first.After != LatestMigration() || len(first.Applied) != len(migrations) {
		t.Fatalf("fresh database: %+v", first)
	}
	second, err := repo.Migrate(ctx)
	if err != nil || len(second.Applied) != 0 || second.Before != LatestMigration() || second.After != LatestMigration() {
		t.Fatalf("a current schema must report no work: %+v %v", second, err)
	}
	var has bool
	if err := repo.DB().QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name='notification_outbox' AND column_name='claimed_at')`).Scan(&has); err != nil || !has {
		t.Fatalf("migration 20 did not add notification_outbox.claimed_at: %v", err)
	}
}

// Two control-plane instances that boot at the same moment (a blue/green update starts the new replica while the old
// one may still be starting up) must not both run the same migration.
func TestMigrate_ConcurrentInstancesApplyEachMigrationOnce(t *testing.T) {
	dsn, control := disposableDB(t)
	_ = control
	const instances = 6
	repos := make([]*PostgresRepository, instances)
	for i := range repos {
		r, err := NewPostgresRepositoryFromDSN(dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		repos[i] = r
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	reports := make([]MigrationReport, instances)
	errs := make([]error, instances)
	start := make(chan struct{})
	for i := range repos {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			reports[i], errs[i] = repos[i].Migrate(ctx)
		}(i)
	}
	close(start)
	wg.Wait()

	var all []int
	for i := range reports {
		if errs[i] != nil {
			t.Fatalf("instance %d: %v", i, errs[i])
		}
		if reports[i].After != LatestMigration() {
			t.Errorf("instance %d ended at schema %d", i, reports[i].After)
		}
		all = append(all, reports[i].Applied...)
	}
	sort.Ints(all)
	if len(all) != len(migrations) {
		t.Fatalf("each migration must be applied by exactly one instance, got %v", all)
	}
	for i, v := range all {
		if v != i+1 {
			t.Fatalf("applied versions must be 1..%d once each, got %v", len(migrations), all)
		}
	}
	var count int
	if err := repos[0].DB().QueryRowContext(ctx, `SELECT count(*) FROM schema_migrations`).Scan(&count); err != nil || count != len(migrations) {
		t.Fatalf("schema_migrations rows: %d %v", count, err)
	}
}

// The previous release (which only knows the older migration list) must start normally against a newer schema:
// that is what lets the old and the new replica run side by side during an update and makes a rollback safe.
func TestInit_PreviousReleaseToleratesNewerSchema(t *testing.T) {
	dsn, _ := disposableDB(t)
	repo, err := NewPostgresRepositoryFromDSN(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if _, err := repo.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	full := migrations
	defer func() { migrations = full }()
	migrations = full[:len(full)-1] // what release N-1 knows
	rep, err := repo.Migrate(ctx)
	if err != nil {
		t.Fatalf("the previous release must accept a schema that is one migration ahead: %v", err)
	}
	if len(rep.Applied) != 0 || rep.After != len(full) {
		t.Fatalf("the previous release must not touch the newer schema: %+v", rep)
	}
}

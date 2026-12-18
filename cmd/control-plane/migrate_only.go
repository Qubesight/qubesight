// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/qubesight/control-plane/internal/metadata"
	"github.com/qubesight/control-plane/internal/setup"
)

// runMigrateOnly applies the pending PostgreSQL metadata migrations with the admin role and exits. The in-app updater
// runs the NEW control-plane image this way before any replica is replaced, so the (online, expand-only) schema change is
// a separate, visible and retryable step. The single line on stdout is the machine-readable result; logs go to stderr.
func runMigrateOnly() int {
	log.SetOutput(os.Stderr)
	adminDSN := os.Getenv("POSTGRES_ADMIN_DSN")
	if adminDSN == "" {
		cfg, err := setup.DefaultMetadataConfig()
		if err != nil || cfg == nil {
			log.Printf("[migrate] no PostgreSQL configuration: %v", err)
			return 1
		}
		adminDSN = cfg.AdminDSN()
	}
	repo, err := metadata.NewPostgresRepositoryFromDSN(adminDSN)
	if err != nil {
		log.Printf("[migrate] cannot connect: %v", err)
		return 1
	}
	defer repo.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	report, err := repo.Migrate(ctx)
	if err != nil {
		log.Printf("[migrate] failed: %v", err)
		return 1
	}
	log.Printf("[migrate] schema %d -> %d (%d applied; this build knows up to %d)", report.Before, report.After, len(report.Applied), metadata.LatestMigration())
	if report.Applied == nil {
		report.Applied = []int{}
	}
	out, _ := json.Marshal(report)
	fmt.Println(string(out))
	return 0
}

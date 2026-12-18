// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/db"
	"github.com/qubesight/control-plane/internal/keyrotate"
	"github.com/qubesight/control-plane/internal/metadata"
	"github.com/qubesight/control-plane/internal/setup"
)

// control-plane -rotate-secret-key [--dry-run]
//
// Changes the server key (GUARDIUM_SECRET_KEY): every stored encrypted value is opened with the old key and sealed with the new one (internal/keyrotate).
// Old key: GUARDIUM_SECRET_KEY (if empty, the development key in the code). New key: QS_NEW_SECRET_KEY (not given on the command line).
// control-plane and worker MUST be STOPPED. Afterwards both services are started with GUARDIUM_SECRET_KEY=<new>.
func runRotateSecretKey(args []string) int {
	log.SetOutput(os.Stderr)
	fs := flag.NewFlagSet("rotate-secret-key", flag.ContinueOnError)
	dry := fs.Bool("dry-run", false, "only scan and report, do not write")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	newSecret := os.Getenv("QS_NEW_SECRET_KEY")
	if newSecret == "" {
		log.Print("QS_NEW_SECRET_KEY is not set (the new key; never given on the command line)")
		return 2
	}
	oldSecret := os.Getenv("GUARDIUM_SECRET_KEY")
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()

	adminDSN := os.Getenv("POSTGRES_ADMIN_DSN")
	if adminDSN == "" {
		if cfg, err := setup.DefaultMetadataConfig(); err == nil && cfg != nil {
			adminDSN = cfg.AdminDSN()
		}
	}
	repo, err := metadata.NewPostgresRepositoryFromDSN(adminDSN)
	if err != nil {
		log.Printf("PostgreSQL: %v", err)
		return 1
	}
	defer repo.Close()
	addr := os.Getenv("CLICKHOUSE_ADDR")
	if addr == "" {
		addr = "clickhouse:9000"
	}
	chRepo, err := db.NewClickHouseRepo(addr)
	if err != nil {
		log.Printf("ClickHouse: %v", err)
		return 1
	}
	// MFA secrets are sealed with the server key only if QUBESIGHT_MFA_KEY is not valid (same criterion as auth.mfaKey).
	includeMFA := len(strings.TrimSpace(os.Getenv("QUBESIGHT_MFA_KEY"))) < 16
	rep, err := keyrotate.Run(ctx, repo.DB(), chRepo.Conn, keyrotate.Options{OldSecret: oldSecret, NewSecret: newSecret, DryRun: *dry, IncludeMFA: includeMFA})
	out := map[string]any{"report": rep, "ok": err == nil, "old_was_default": oldSecret == ""}
	if err != nil {
		out["error"] = err.Error()
	}
	if includeMFA {
		out["warning_mfa"] = "QUBESIGHT_MFA_KEY is not set: the MFA secrets were rotated too; the MFA recovery codes become invalid (users must generate new ones)"
	}
	out["next_steps"] = "give the control-plane and the worker the same GUARDIUM_SECRET_KEY=<new>; take a new backup right away (old backups are encrypted with the old key); export the recovery bundle again"
	b, _ := json.Marshal(out)
	fmt.Println(string(b))
	if err != nil {
		log.Printf("[rotate] %v", err)
		return 1
	}
	return 0
}

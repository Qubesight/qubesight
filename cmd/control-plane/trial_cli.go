// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/qubesight/control-plane/internal/license"
	"github.com/qubesight/control-plane/internal/metadata"
)

// runStartTrial: starts the 30-day Enterprise trial on a server installed from the marketplace image (called by the first-boot scripts). The record is written
// once; re-running does not extend the period.
//
//	control-plane -start-trial --source azure-marketplace|aws-marketplace [--instance <vmId/instance-id>] [--days 30]
//
// Exit: 0 started or already existed; 1 error; 2 usage.
func runStartTrial(args []string) int {
	log.SetOutput(os.Stderr)
	fs := flag.NewFlagSet("start-trial", flag.ContinueOnError)
	source := fs.String("source", "", "install type: azure-marketplace | aws-marketplace")
	instance := fs.String("instance", "", "virtual machine ID (informational)")
	days := fs.Int("days", license.DefaultTrialDays, "trial length (days)")
	if err := fs.Parse(args); err != nil || *source == "" {
		fs.Usage()
		return 2
	}
	dsn, err := metadataAdminDSN()
	if err != nil {
		log.Print(err)
		return 1
	}
	repo, err := metadata.NewPostgresRepositoryFromDSN(dsn)
	if err != nil {
		log.Printf("PostgreSQL: %v", err)
		return 1
	}
	defer repo.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	t, created, err := license.StartTrial(ctx, repo.DB(), *source, *instance, *days, time.Now())
	if err != nil {
		log.Printf("could not start the trial: %v", err)
		if err == license.ErrTrialSource {
			return 2
		}
		return 1
	}
	if created {
		fmt.Printf("Enterprise trial started (%s): %s → %s\n", t.Source, t.StartedAt.Format(time.RFC3339), t.EndsAt.Format(time.RFC3339))
	} else {
		fmt.Printf("An Enterprise trial is already recorded (%s, ends %s); left untouched\n", t.Source, t.EndsAt.Format(time.RFC3339))
	}
	return 0
}

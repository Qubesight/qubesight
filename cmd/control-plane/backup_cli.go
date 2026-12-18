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
	"time"

	"github.com/qubesight/control-plane/internal/api"
)

// Manual backup (before maintenance, before moving the server): one run with the saved backup setting, without needing an administrator session.
//
//	control-plane -run-backup [--kind postgres|clickhouse|logs|all]
//
// The run is the same as the backup buttons on screen (same targets, verification, record and audit entry); "performed_by" is cli. --kind all is
// the "Back up now" job itself: the same locks (it does not start while a job is running on screen or on another node), its progress is visible on screen.
func runBackupCLI(args []string) int {
	log.SetOutput(os.Stderr)
	fs := flag.NewFlagSet("run-backup", flag.ContinueOnError)
	kind := fs.String("kind", "all", "postgres | clickhouse | logs | all")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *kind != "postgres" && *kind != "clickhouse" && *kind != "logs" && *kind != "all" {
		log.Printf("--kind must be postgres, clickhouse, logs or all")
		return 2
	}
	a, closeAll, err := disasterServices()
	if err != nil {
		log.Print(err)
		return 1
	}
	defer closeAll()
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Hour)
	defer cancel()
	out := map[string]any{}
	ok := true
	if *kind == "all" {
		return printBackupNow(ctx, a)
	}
	run := func(name string, f func(context.Context, string, string) (api.BackupRun, error)) {
		r, err := f(ctx, "manual", "cli")
		out[name] = r
		if err != nil || r.Status != "success" {
			ok = false
			if err != nil {
				out[name+"_error"] = err.Error()
			}
		}
	}
	if *kind == "postgres" {
		run("postgres", a.Backup.RunPostgres)
	}
	if *kind == "clickhouse" {
		run("clickhouse", a.Backup.RunClickHouse)
	}
	// Daily copies of the activity logs when the backup location is SFTP (one round; control-plane continues the rest in the background).
	if *kind == "logs" {
		st, err := a.Backup.OffsiteLogsTick(ctx, true)
		out["logs"] = st
		if err != nil {
			ok = false
			out["logs_error"] = err.Error()
		}
	}
	out["ok"] = ok
	b, _ := json.Marshal(out)
	fmt.Println(string(b))
	if !ok {
		return 1
	}
	return 0
}

// printBackupNow runs the "Back up now" job in this process. The output keeps the old --kind all format (postgres, clickhouse: run record; logs: log
// copy status) and adds the job. A skipped stage (e.g. ClickHouse backup disabled) is not counted as a failure.
func printBackupNow(ctx context.Context, a *api.Assurance) int {
	out := map[string]any{}
	j, err := a.Backup.RunBackupNow(ctx, "cli")
	if err != nil {
		out["ok"], out["error"] = false, err.Error()
		if j.ID != "" {
			out["job"] = j
		}
		b, _ := json.Marshal(out)
		fmt.Println(string(b))
		return 1
	}
	out["job"] = j
	for _, st := range j.Stages {
		key := st.Name
		if key == "offsite_logs" {
			key = "logs"
			out[key] = a.Backup.OffsiteState(ctx)
		} else if st.RunID != 0 {
			if r, err := a.Backup.GetRun(ctx, st.RunID); err == nil {
				out[key] = r
			}
		}
		if st.Status == "failed" {
			out[key+"_error"] = st.Error
		}
	}
	out["ok"] = j.Status == "success"
	b, _ := json.Marshal(out)
	fmt.Println(string(b))
	if j.Status != "success" {
		return 1
	}
	return 0
}

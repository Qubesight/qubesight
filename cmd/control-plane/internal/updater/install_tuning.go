// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"regexp"
	"sort"
	"time"
)

// Install tuning record (2.0.140, lead decision). A cluster that rejoins a lost node writes the node's tuned limits back from the install
// profile ("tuning", install_profile_tuning.go in the control plane); install.sh writes that field since 2.0.140, so a record made by an older
// install has none until install.sh runs again. When the updater starts, it reads the same keys from this node's .env and asks the control
// plane to record them, which happens only if this server's entry has no tuning yet (control-plane -record-install-tuning). Best effort: a
// control plane that does not know the command (older image) or a missing record ends the attempt quietly.

// TuningKeys: the .env keys install.sh records (must equal api.TuningKeyNames: TestUpdaterTuningKeysMatchControlPlane in package main).
var TuningKeys = []string{
	"CLICKHOUSE_CPUS", "CLICKHOUSE_MEMORY", "CONTROL_PLANE_CPUS", "CONTROL_PLANE_MEMORY", "QUBESIGHT_COLD_MODE", "QUBESIGHT_COLD_YEARS",
	"QUBESIGHT_HOT_DAYS", "QUBESIGHT_HOT_DISK_PERCENT", "QUBESIGHT_HOT_MODE", "REDPANDA_MEMORY", "REDPANDA_SMP", "VECTOR_CPUS", "VECTOR_MEMORY",
	"WORKER_CPUS", "WORKER_MEMORY",
}

// same shape install.sh accepts (letters, digits, dot); the control plane checks each key's exact format again.
var tuningValueRe = regexp.MustCompile(`^[A-Za-z0-9.]{1,16}$`)

const recordTuningFlag = "-record-install-tuning"

// tuningDocker: the narrow Docker surface the recorder uses (a fake in tests).
type tuningDocker interface {
	Replicas(ctx context.Context, service string) ([]Replica, error)
	Exec(ctx context.Context, id string, argv ...string) (string, error)
}

// TuningRecorder records the node's tuning once after the updater starts.
type TuningRecorder struct {
	Docker   tuningDocker
	EnvFile  string
	Every    time.Duration // wait between attempts while the control plane is not up yet
	Attempts int
	Logf     func(format string, args ...any)
}

// EnvTuning reads the tuning keys from the .env file (empty and malformed values are left out, as install.sh does).
func EnvTuning(envFile string) map[string]string {
	out := map[string]string{}
	for _, k := range TuningKeys {
		if v := ReadEnvValue(envFile, k); tuningValueRe.MatchString(v) {
			out[k] = v
		}
	}
	return out
}

// Run tries until the record is done, the control plane said it cannot, or the attempts run out.
func (r *TuningRecorder) Run(ctx context.Context) {
	every, attempts, logf := r.Every, r.Attempts, r.Logf
	if every <= 0 {
		every = time.Minute
	}
	if attempts <= 0 {
		attempts = 30
	}
	if logf == nil {
		logf = log.Printf
	}
	for i := 0; i < attempts; i++ {
		done, msg := r.Once(ctx)
		if done {
			if msg != "" {
				logf("[updater] install tuning: %s", msg)
			}
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
	logf("[updater] install tuning: control plane not ready after %d attempts; not recorded (install.sh records it on its next run)", attempts)
}

// Once makes one attempt. done=false: try again later (the control plane is not running yet or the call failed).
func (r *TuningRecorder) Once(ctx context.Context) (done bool, msg string) {
	tuning := EnvTuning(r.EnvFile)
	if len(tuning) == 0 {
		return true, ""
	}
	reps, err := r.Docker.Replicas(ctx, "control-plane")
	if err != nil {
		return false, ""
	}
	id := ""
	for _, rp := range reps {
		if rp.Ready() {
			id = rp.ID
			break
		}
	}
	if id == "" {
		return false, ""
	}
	cctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	// An older control plane does not know the command and would start a second full server in the container: look for it first (install.sh does the same).
	if _, err := r.Docker.Exec(cctx, id, "grep", "-qF", "-e", recordTuningFlag, "./control-plane"); err != nil {
		return true, "the running control plane cannot record it (older than 2.0.140); install.sh records it on its next run"
	}
	keys := make([]string, 0, len(tuning))
	for k := range tuning {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	argv := []string{"./control-plane", recordTuningFlag, ReadEnvValue(r.EnvFile, "QUBESIGHT_PUBLIC_HOST")}
	for _, k := range keys {
		argv = append(argv, k+"="+tuning[k])
	}
	out, err := r.Docker.Exec(cctx, id, argv...)
	var res struct {
		OK       bool   `json:"ok"`
		Recorded bool   `json:"recorded"`
		Message  string `json:"message"`
	}
	if jerr := json.Unmarshal([]byte(lastLine(out)), &res); jerr != nil {
		if err != nil {
			return false, ""
		}
		return true, fmt.Sprintf("unexpected answer %q", lastLine(out))
	}
	switch {
	case res.OK && res.Recorded:
		return true, fmt.Sprintf("recorded %d tuned settings in this server's install profile", len(keys))
	case res.OK:
		return true, ""
	default:
		return true, "not recorded: " + res.Message
	}
}

func lastLine(s string) string {
	for len(s) > 0 && (s[len(s)-1] == '\n' || s[len(s)-1] == '\r') {
		s = s[:len(s)-1]
	}
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == '\n' {
			return s[i+1:]
		}
	}
	return s
}

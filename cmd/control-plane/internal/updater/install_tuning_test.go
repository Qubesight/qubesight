// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type tuningFake struct {
	reps   []Replica
	known  bool
	answer string
	calls  [][]string
}

func (f *tuningFake) Replicas(context.Context, string) ([]Replica, error) { return f.reps, nil }

func (f *tuningFake) Exec(_ context.Context, _ string, argv ...string) (string, error) {
	f.calls = append(f.calls, argv)
	if argv[0] == "grep" {
		if f.known {
			return "", nil
		}
		return "", errors.New("exit status 1")
	}
	return f.answer, nil
}

func tuningEnv(t *testing.T, body string) string {
	p := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// The updater reads the tuning keys from .env and asks the running control plane to record them; malformed values are left out.
func TestTuningRecorderSendsEnvTuning(t *testing.T) {
	env := tuningEnv(t, "QUBESIGHT_PUBLIC_HOST=192.0.2.5\nCLICKHOUSE_CPUS=6\nCLICKHOUSE_MEMORY=24G\nWORKER_MEMORY=bad value\nPOSTGRES_PASSWORD=secret\n")
	f := &tuningFake{reps: []Replica{{ID: "abc123abc123", State: "running"}}, known: true, answer: "log line\n{\"ok\":true,\"recorded\":true}\n"}
	done, msg := (&TuningRecorder{Docker: f, EnvFile: env}).Once(context.Background())
	if !done || !strings.Contains(msg, "recorded 2") {
		t.Fatalf("done=%v msg=%q", done, msg)
	}
	got := strings.Join(f.calls[len(f.calls)-1], " ")
	if got != "./control-plane -record-install-tuning 192.0.2.5 CLICKHOUSE_CPUS=6 CLICKHOUSE_MEMORY=24G" {
		t.Fatalf("argv: %s", got)
	}
	if strings.Contains(got, "secret") {
		t.Fatal("a non-tuning key must never be sent")
	}
}

// Not ready yet: try again; older control plane: stop without running the unknown command; no tuning in .env: nothing to do.
func TestTuningRecorderWaitsAndStops(t *testing.T) {
	env := tuningEnv(t, "CLICKHOUSE_CPUS=4\n")
	f := &tuningFake{reps: []Replica{{ID: "abc123abc123", State: "created"}}}
	if done, _ := (&TuningRecorder{Docker: f, EnvFile: env}).Once(context.Background()); done || len(f.calls) != 0 {
		t.Fatalf("control plane not running: retry later (done=%v calls=%v)", done, f.calls)
	}
	f.reps[0].State = "running"
	if done, msg := (&TuningRecorder{Docker: f, EnvFile: env}).Once(context.Background()); !done || !strings.Contains(msg, "older") || len(f.calls) != 1 {
		t.Fatalf("older control plane: done=%v msg=%q calls=%v", done, msg, f.calls)
	}
	f.calls = nil
	empty := tuningEnv(t, "QUBESIGHT_PUBLIC_HOST=x\n")
	if done, _ := (&TuningRecorder{Docker: f, EnvFile: empty}).Once(context.Background()); !done || len(f.calls) != 0 {
		t.Fatalf("no tuning: done=%v calls=%v", done, f.calls)
	}
	f.known, f.answer = true, `{"ok":true,"recorded":false}`
	if done, msg := (&TuningRecorder{Docker: f, EnvFile: env}).Once(context.Background()); !done || msg != "" {
		t.Fatalf("already recorded: done=%v msg=%q", done, msg)
	}
}

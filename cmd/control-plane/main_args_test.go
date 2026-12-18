// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// An unknown subcommand (e.g. "-set-install-profile", which does not exist in this version) does not start the server: "docker compose exec ... ./control-plane -x"
// would start a second full control-plane inside the running container. The process exits immediately with code 2.
func TestMainRejectsUnknownSubcommand(t *testing.T) {
	if args := os.Getenv("QS_TEST_MAIN_ARGS"); args != "" {
		os.Args = append([]string{"control-plane"}, strings.Fields(args)...)
		main()
		os.Exit(0) // if main returned, the server did not switch to server mode but did not reject it either: the test catches this
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestMainRejectsUnknownSubcommand$")
	cmd.Env = append(os.Environ(), "QS_TEST_MAIN_ARGS=-yeni-alt-komut --x", "CLICKHOUSE_ADDR=127.0.0.1:1", "DATABASE_URL=postgres://127.0.0.1:1/x")
	out, err := cmd.CombinedOutput()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 2 || !strings.Contains(string(out), "unknown subcommand: -yeni-alt-komut") {
		t.Fatalf("unknown subcommand must be rejected (çıkış 2): %v\n%s", err, out)
	}
}

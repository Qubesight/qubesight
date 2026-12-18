// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// 2.0.141 does not ship a language model, so a clean install has none: the assistant service then sits in its wrapper loop (state=waiting_model) and llama-server is not
// started. That is a normal, healthy state; the container must not be reported "unhealthy" (found on a real clean offline install, AWS final1). Only when the wrapper
// says state=running must the server answer /health. The check is run for real with the state file of the models volume.
func TestAssistantHealthcheckIsHealthyWhileWaitingForAModel(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..")
	for _, rel := range []string{"docker-compose.yml", "cmd/control-plane/internal/setup/stack/docker-compose.yml"} {
		raw, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Skipf("%s okunamadı: %v", rel, err)
		}
		var doc struct {
			Services map[string]struct {
				Healthcheck struct {
					Test []string `yaml:"test"`
				} `yaml:"healthcheck"`
			} `yaml:"services"`
		}
		if err := yaml.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("%s: %v", rel, err)
		}
		test := doc.Services["assistant"].Healthcheck.Test
		if len(test) != 2 || test[0] != "CMD-SHELL" {
			t.Fatalf("%s: assistant healthcheck is not a CMD-SHELL command: %v", rel, test)
		}
		const volPath = "/var/lib/qubesight/models/.assistant-node"
		if !strings.Contains(test[1], volPath) {
			t.Fatalf("%s: the assistant healthcheck does not read the wrapper state %s: %q", rel, volPath, test[1])
		}
		run := func(state string, write bool) error {
			f := filepath.Join(t.TempDir(), ".assistant-node")
			if write {
				if err := os.WriteFile(f, []byte(state), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			// nothing listens on :8080 in the test, so a probe of /health fails: that is how "state=running but the server is down" shows
			return exec.Command("sh", "-c", strings.ReplaceAll(test[1], volPath, f)).Run()
		}
		if err := run("state=waiting_model mem_kb=1 cpus=1 wrapper=2\n", true); err != nil {
			t.Errorf("%s: waiting for a model must be healthy: %v", rel, err)
		}
		if err := run("state=disabled_resources mem_kb=1 cpus=1 wrapper=2\n", true); err != nil {
			t.Errorf("%s: disabled_resources must be healthy (the server is intentionally not started): %v", rel, err)
		}
		if err := run("", false); err != nil {
			t.Errorf("%s: no state file yet (wrapper just started) must be healthy: %v", rel, err)
		}
		if err := run("state=running mem_kb=1 cpus=1 wrapper=2\n", true); err == nil {
			t.Errorf("%s: state=running with no server answering /health must be unhealthy", rel)
		}
	}
}

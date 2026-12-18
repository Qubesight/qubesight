// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"os"
	"path/filepath"
	"testing"

	"gopkg.in/yaml.v3"
)

// Found on a real Rocky 9.9 + Podman 5.8 host with SELinux enforcing (AWS, 2.0.141 single-door test): the update service is a confined container (container_t) and was
// refused access to the engine's socket ("permission denied" on /var/run/docker.sock; with SELinux permissive the same call answered). Every patch and every Update
// infrastructure run then stopped at the preflight "docker daemon is not reachable". The update service is the only component that owns the socket, so only it must
// run unconfined (label=disable); the other services must stay confined.
func TestUpdaterRunsUnconfinedSoThatSELinuxDoesNotBlockTheEngineSocket(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..")
	for _, rel := range []string{"docker-compose.yml", "cmd/control-plane/internal/setup/stack/docker-compose.yml"} {
		raw, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Skipf("%s: %v", rel, err)
		}
		var doc struct {
			Services map[string]struct {
				Volumes     []string `yaml:"volumes"`
				SecurityOpt []string `yaml:"security_opt"`
			} `yaml:"services"`
		}
		if err := yaml.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("%s: %v", rel, err)
		}
		for name, s := range doc.Services {
			hasSocket := false
			for _, v := range s.Volumes {
				if len(v) >= len("/var/run/docker.sock:") && v[:len("/var/run/docker.sock:")] == "/var/run/docker.sock:" {
					hasSocket = true
				}
			}
			unconfined := false
			for _, o := range s.SecurityOpt {
				if o == "label=disable" || o == "label:disable" {
					unconfined = true
				}
			}
			if hasSocket && !unconfined {
				t.Errorf("%s: service %q mounts the engine socket but is SELinux-confined (security_opt label=disable missing): on an enforcing RHEL/Rocky/Oracle host it cannot reach the engine", rel, name)
			}
			if !hasSocket && unconfined {
				t.Errorf("%s: service %q runs unconfined but does not own the engine socket", rel, name)
			}
		}
		if doc.Services["updater"].Volumes == nil {
			t.Errorf("%s: no updater service found", rel)
		}
	}
}

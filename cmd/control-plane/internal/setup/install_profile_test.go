// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// profileDocker: fake docker; answers the control-plane -set-install-profile call.
type profileDocker struct {
	*fakeDocker
	out  string
	code int
}

func (d *profileDocker) RunWithInput(ctx context.Context, dir string, stdin []byte, name string, args ...string) ([]byte, []byte, int, error) {
	if strings.Contains(strings.Join(args, " "), "-set-install-profile") {
		d.mu.Lock()
		d.calls = append(d.calls, append([]string{}, args...))
		d.stdins = append(d.stdins, append([]byte(nil), stdin...))
		d.mu.Unlock()
		return []byte(d.out + "\n"), nil, d.code, nil
	}
	return d.fakeDocker.RunWithInput(ctx, dir, stdin, name, args...)
}

// A single-host install also (like install.sh) has the install settings written to PostgreSQL: values from the stack's .env, the virtual IP from the plan; no secrets.
// If it cannot be written, the install does not stop.
func TestStepInstallProfileWritesSettingsFromTheStackEnv(t *testing.T) {
	for _, tc := range []struct {
		name, out, want string
		code            int
	}{
		{"yazildi", `{"ok":true,"servers":1}`, "running Install settings", 0},
		{"yazilamadi", `{"ok":false,"message":"veritabanı yok"}`, "warning Install settings could not be saved in PostgreSQL (veritabanı yok)", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			docker := &profileDocker{fakeDocker: newFakeDocker(), out: tc.out, code: tc.code}
			executor, _, _, _, _ := deployExecutor(t, docker.fakeDocker)
			stackDir := filepath.Join(t.TempDir(), "stack")
			if err := os.MkdirAll(stackDir, 0o700); err != nil {
				t.Fatal(err)
			}
			env := "QUBESIGHT_PUBLIC_HOST=10.20.30.40\nBIND_PUBLIC=0.0.0.0\nUI_PORT=3443\nAPI_PORT=8085\nSYSLOG_PORT=6514\nKAFKA_PORT=9092\nSNMP_TRAP_PORT=162\n" +
				"CLICKHOUSE_HTTP_PORT=8123\nCLICKHOUSE_NATIVE_PORT=9002\nTZ=Europe/Berlin\nCOMPOSE_PROFILES=restore,updater,minio\nGATEWAY_TLS=on\nQUBESIGHT_VERSION=2.0.4\n" +
				"QUBESIGHT_HOST_DIR=/opt/qubesight\nBOOTSTRAP_ADMIN_PASSWORD=gizli-yonetici-0\nCLICKHOUSE_PASSWORD=gizli-ch-0\n"
			if err := os.WriteFile(filepath.Join(stackDir, stackEnvFile), []byte(env), 0o600); err != nil {
				t.Fatal(err)
			}
			executor.SetLocalDeploy(&LocalDeployOptions{Enabled: true, StackDir: stackDir, Runner: docker})
			p := &DetailedSetupPlan{IngestVIP: "10.20.30.200/24"}
			if err := executor.stepInstallProfile(context.Background(), p); err != nil {
				t.Fatalf("kurulum durmamalı: %v", err)
			}
			if len(docker.stdins) != 1 {
				t.Fatalf("control-plane bir kez çağrılmalı: %d", len(docker.stdins))
			}
			in := string(docker.stdins[0])
			var got struct {
				Address    string         `json:"address"`
				PublicHost string         `json:"public_host"`
				Ports      map[string]int `json:"ports"`
				Timezone   string         `json:"timezone"`
				Profiles   []string       `json:"profiles"`
				VIP        string         `json:"vip"`
				TLS        string         `json:"tls"`
				InstallDir string         `json:"install_dir"`
				Version    string         `json:"version"`
			}
			if err := json.Unmarshal(docker.stdins[0], &got); err != nil {
				t.Fatal(err)
			}
			if got.Address != "10.20.30.40" || got.PublicHost != "10.20.30.40" || got.Ports["ui"] != 3443 || got.Ports["syslog"] != 6514 || got.Timezone != "Europe/Berlin" ||
				len(got.Profiles) != 3 || got.VIP != "10.20.30.200/24" || got.TLS != "on" || got.InstallDir != "/opt/qubesight" || got.Version != "2.0.4" {
				t.Fatalf("girdi: %s", in)
			}
			if strings.Contains(in, "gizli-") {
				t.Fatalf("sır girmemeli: %s", in)
			}
			args := strings.Join(docker.calls[len(docker.calls)-1], " ")
			if !strings.HasSuffix(args, "exec -T control-plane ./control-plane -set-install-profile") {
				t.Fatalf("argümanlar: %s", args)
			}
			_, _, _, events := executor.GetProgress()
			found := ""
			for _, ev := range events {
				if ev.Step == "install_profile" {
					found = ev.Status + " " + ev.Message
				}
			}
			if !strings.HasPrefix(found, tc.want) {
				t.Fatalf("olay: %q", found)
			}
		})
	}
}

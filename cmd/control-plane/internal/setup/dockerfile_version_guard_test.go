// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The QUBESIGHT_VERSION build argument comes from the .env / VERSION file and goes into a RUN shell command in the Dockerfiles ("-ldflags ... ${QUBESIGHT_VERSION}", printf). A version containing a double quote or
// "$(...)" would run commands in the build container. Every such RUN must start with a check that restricts the value to letters/digits/"._+-" only.
const versionGuard = `case "${QUBESIGHT_VERSION}" in *[!0-9A-Za-z._+-]*)`

func TestDockerfilesRejectUnsafeVersionsBeforeUsingThemInShellCommands(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..")
	for _, rel := range []string{"cmd/control-plane/Dockerfile", "cmd/worker/Dockerfile", "cmd/gateway/Dockerfile", "cmd/updater/Dockerfile", "ui/Dockerfile"} {
		raw, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Skipf("%s okunamadı (depo dışından çalıştırılıyor): %v", rel, err)
		}
		shellUses := 0
		for _, line := range strings.Split(string(raw), "\n") {
			l := strings.TrimSpace(line)
			if !strings.HasPrefix(l, "RUN ") || !strings.Contains(l, "${QUBESIGHT_VERSION}") {
				continue
			}
			shellUses++
			// the guard must start before the first use of the version (the guard itself reads the version in the "case" statement)
			guardAt, firstUse := strings.Index(l, versionGuard), strings.Index(l, "${QUBESIGHT_VERSION}")
			if guardAt < 0 || guardAt > firstUse {
				t.Errorf("%s: sürüm bir RUN komutunda doğrulanmadan kullanılıyor: %s", rel, l)
			}
		}
		if shellUses == 0 {
			t.Errorf("%s: sürümü kullanan RUN satırı bulunamadı (test güncellenmeli)", rel)
		}
	}
}

func TestVersionGuardPatternRejectsInjectionAndAcceptsRealVersions(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh yok")
	}
	run := func(version string) bool { // true: kabul
		cmd := exec.Command(sh, "-c", versionGuard+` exit 1;; esac`)
		cmd.Env = append(os.Environ(), "QUBESIGHT_VERSION="+version)
		return cmd.Run() == nil
	}
	for _, ok := range []string{"dev", "2.0.11", "1.2.3-rc.1+build5", "v1_0"} {
		if !run(ok) {
			t.Errorf("meşru sürüm reddedildi: %q", ok)
		}
	}
	for _, bad := range []string{`1.0"; id; "`, "1.0$(id)", "1.0`id`", "1.0 2.0", "1.0\nRUN x", "a;b", "a|b", "a&b", "a\\b", "a'b"} {
		if run(bad) {
			t.Errorf("kötü niyetli sürüm kabul edildi: %q", bad)
		}
	}
}

// On every release make-release-patch.sh rebuilds the final stage's "apk upgrade" layer with --no-cache-filter; it can do this only if the final stage
// is named "AS runtime" (or "AS runner" for ui). An unnamed final stage silently comes from the cache (this is why the OpenSSL fix stayed old in 2.0.134).
// The updater's final stage was unnamed until 2.0.140: this test checks the name of the final stage of every product image.
func TestReleaseImagesFinalStageIsRefreshable(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..")
	want := map[string]string{
		"cmd/control-plane/Dockerfile": "runtime", "cmd/worker/Dockerfile": "runtime", "cmd/gateway/Dockerfile": "runtime", "cmd/updater/Dockerfile": "runtime", "ui/Dockerfile": "runner",
	}
	for rel, name := range want {
		raw, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Skipf("%s okunamadı (depo dışından çalıştırılıyor): %v", rel, err)
		}
		last := ""
		for _, line := range strings.Split(string(raw), "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "FROM ") {
				last = strings.TrimSpace(line)
			}
		}
		if !strings.HasSuffix(last, " AS "+name) {
			t.Errorf("%s: son aşama %q \"AS %s\" adını taşımalı (yayın betiği taban paketlerini bu adla tazeler)", rel, last, name)
		}
	}
}

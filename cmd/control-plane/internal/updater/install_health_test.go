// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func writeInstall(t *testing.T, dir string) {
	t.Helper()
	compose := "services:\n  a:\n    volumes:\n      - ./pipeline/vector:/etc/vector:ro\n      - ./pipeline/clickhouse/init.sql:/docker-entrypoint-initdb.d/init.sql:ro\n      - ${QUBESIGHT_DATA_DIR:-.}/x:/x\n"
	for p, body := range map[string]string{"docker-compose.yml": compose, ".env": "A=1\n", "pipeline/vector/vector.toml": "x", "pipeline/clickhouse/init.sql": "x", "secrets/a": "x"} {
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// Lab incident 2026-12-09: the install directory of a running node was deleted; nothing reported it.
func TestMissingInstallPathsSeesAVanishedInstallDir(t *testing.T) {
	dir := t.TempDir()
	writeInstall(t, dir)
	if m := MissingInstallPaths(dir); len(m) != 0 {
		t.Fatalf("an intact install reports nothing: %v", m)
	}
	// a bind-mounted config file disappears
	_ = os.Remove(filepath.Join(dir, "pipeline/clickhouse/init.sql"))
	if m := MissingInstallPaths(dir); !reflect.DeepEqual(m, []string{"pipeline/clickhouse/init.sql"}) {
		t.Fatalf("a missing bind source must be named: %v", m)
	}
	// the whole directory content is deleted (the bind mount of the updater still points at the emptied directory)
	_ = os.RemoveAll(filepath.Join(dir, "pipeline"))
	_ = os.RemoveAll(filepath.Join(dir, "secrets"))
	_ = os.Remove(filepath.Join(dir, ".env"))
	_ = os.Remove(filepath.Join(dir, "docker-compose.yml"))
	m := MissingInstallPaths(dir)
	for _, want := range []string{".env", "docker-compose.yml", "secrets", "pipeline/vector"} {
		found := false
		for _, g := range m {
			found = found || g == want
		}
		if !found {
			t.Errorf("%s must be reported: %v", want, m)
		}
	}
	// the directory itself is gone
	_ = os.RemoveAll(dir)
	if m := MissingInstallPaths(dir); !reflect.DeepEqual(m, []string{"."}) {
		t.Fatalf("a missing directory: %v", m)
	}
	if MissingInstallPaths("") != nil {
		t.Fatal("no directory configured: nothing to check")
	}
}

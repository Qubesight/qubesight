// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Install directory health (2.0.140 nodefix item 8). Lab incident 2026-12-09: the install directory of a running node was deleted by hand; the containers kept
// running in memory, but the next restart / update / recreate could not have started them, and nobody noticed. The update
// service mounts the install directory into itself at the same path (docker-compose.yml: ${QUBESIGHT_HOST_DIR}); when the directory is deleted, the mount
// points at the deleted directory and the files in it do not exist. So the missing files are seen here and published in /v1/state as "install_missing".

// installRequired: files and directories that must exist in every installation (relative to the install directory).
var installRequired = []string{"docker-compose.yml", ".env", "secrets"}

// installBindFallback: the known configuration directories bound into the containers, used if the compose file cannot be read (it was deleted too).
var installBindFallback = []string{"pipeline/vector", "pipeline/clickhouse", "pipeline/postgres"}

// composeRelBind: relative bind sources in the form "- ./path:/container[:ro]".
var composeRelBind = regexp.MustCompile(`(?m)^\s+-\s+\./([^:\s"']+):`)

// RequiredInstallPaths returns the paths an install directory must hold (relative, sorted): base plus the relative bind sources named in the
// compose file text; with no readable compose file (haveCompose false) the fixed fallback list is used instead. Paths that are not plain
// relative names are dropped (the list is also used to build shell tests by the cluster code).
func RequiredInstallPaths(base []string, compose string, haveCompose bool) []string {
	want := map[string]bool{}
	for _, r := range base {
		want[r] = true
	}
	if haveCompose {
		for _, m := range composeRelBind.FindAllStringSubmatch(compose, -1) {
			want[filepath.Clean(m[1])] = true
		}
	} else {
		for _, r := range installBindFallback {
			want[r] = true
		}
	}
	var out []string
	for p := range want {
		if p == "" || p == "." || strings.HasPrefix(p, "..") || strings.HasPrefix(p, "/") || !relPathOK.MatchString(p) {
			continue
		}
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

var relPathOK = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)

// InstallBase is the base list of an installer-script install (the cluster code adds node.env for wizard nodes itself).
func InstallBase() []string { return append([]string(nil), installRequired...) }

// MissingInstallPaths returns the required paths missing from the install directory (by directory, sorted). If the directory itself does not exist, it returns ["."].
func MissingInstallPaths(dir string) []string {
	if dir == "" {
		return nil
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return []string{"."}
	}
	raw, err := os.ReadFile(filepath.Join(dir, "docker-compose.yml"))
	var miss []string
	for _, p := range RequiredInstallPaths(installRequired, string(raw), err == nil) {
		if _, err := os.Stat(filepath.Join(dir, p)); err != nil {
			miss = append(miss, p)
		}
	}
	return miss
}

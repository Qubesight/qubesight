// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build linux

package updater

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// the replacement data directory takes the owner, mode and SELinux label of the retired one (Podman, SELinux enforcing: the broker could not write to a directory
// the engine had created with the label of its parent: a restart loop). The label is simulated with a user attribute so that the test needs no SELinux.
func TestInfraRedpandaRetireGivesTheNewDirectoryTheLabelOfTheOldOne(t *testing.T) {
	s, eng := rpEngine(t)
	old := rpDirXattrs
	rpDirXattrs = []string{"user.qs-test-label"}
	defer func() { rpDirXattrs = old }()
	dir := filepath.Join(s.dir, "redpanda_data")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o750); err != nil { // the sim has created it already, with the umask
		t.Fatal(err)
	}
	if err := syscall.Setxattr(dir, "user.qs-test-label", []byte("container_file_t"), 0); err != nil {
		t.Skipf("this file system has no user attributes: %v", err)
	}
	x := &rpExec{d: &redpandaDriver{eng}, sub: &InfraRun{}}
	to, err := x.retire(context.Background(), eng)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(dir)
	if err != nil || !fi.IsDir() {
		t.Fatalf("the new data directory must exist after the retire (the engine would create it root-owned with the label of its parent): %v", err)
	}
	if fi.Mode().Perm() != 0o750 {
		t.Fatalf("mode %v, want 0750", fi.Mode().Perm())
	}
	buf := make([]byte, 64)
	n, err := syscall.Getxattr(dir, "user.qs-test-label", buf)
	if err != nil || string(buf[:n]) != "container_file_t" {
		t.Fatalf("the label was not carried over: %q %v", buf[:max(n, 0)], err)
	}
	if _, err := os.Stat(to); err != nil {
		t.Fatalf("the retired directory must still be there: %v", err)
	}
}

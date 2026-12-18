// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Throwaway containers that tests of this package start themselves (the archive move tests: `qs140w-src-*` / `qs140w-dst-*`).
// Three layers keep them from being left behind: (1) t.Cleanup of the test removes them, with their volumes; (2) TestMain removes
// every one this process registered when the package finishes; (3) the next package start removes containers older than an hour that a killed or
// timed-out run (no cleanup runs after a panic) left behind. Every container carries the pid of its test process as a label: the sweep also removes
// the ones whose owner process is gone, at once, and never one whose owner is still running.
const (
	testContainerPrefix   = "qs140w-"
	testContainerPIDLabel = "qs140w.pid"
)

func testContainerOwnerLabel() string {
	return fmt.Sprintf("%s=%d", testContainerPIDLabel, os.Getpid())
}

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}

var (
	testContainersMu sync.Mutex
	testContainers   = map[string]bool{}
)

func registerTestContainers(names ...string) {
	testContainersMu.Lock()
	defer testContainersMu.Unlock()
	for _, n := range names {
		testContainers[n] = true
	}
}

// removeTestContainers force-removes the named containers and their anonymous volumes; missing ones are not an error.
func removeTestContainers(names ...string) {
	for _, n := range names {
		_ = exec.Command("docker", "rm", "-f", "-v", n).Run()
	}
}

func removeRegisteredTestContainers() {
	testContainersMu.Lock()
	names := make([]string, 0, len(testContainers))
	for n := range testContainers {
		names = append(names, n)
	}
	testContainersMu.Unlock()
	removeTestContainers(names...)
}

// sweepStaleTestContainers removes `qs140w-*` containers created more than maxAge ago (younger ones may belong to a test process that is still running).
func sweepStaleTestContainers(maxAge time.Duration) []string {
	if _, err := exec.LookPath("docker"); err != nil {
		return nil
	}
	out, err := exec.Command("docker", "ps", "-a", "--no-trunc", "--filter", "name="+testContainerPrefix, "--format", "{{.Names}}\t{{.CreatedAt}}\t{{.Label \""+testContainerPIDLabel+"\"}}").Output()
	if err != nil {
		return nil
	}
	return staleContainerNames(string(out), time.Now(), maxAge, processAlive)
}

// staleContainerNames picks from `name<TAB>created-at<TAB>owner-pid` lines (docker's "2006-01-02 15:04:05 -0700 MST" form) the containers whose owner
// process is gone, or, without an owner label, that are older than maxAge, and removes them.
func staleContainerNames(listing string, now time.Time, maxAge time.Duration, alive func(pid int) bool) []string {
	var gone []string
	for _, line := range strings.Split(strings.TrimSpace(listing), "\n") {
		f := strings.SplitN(line, "\t", 3)
		if len(f) < 2 || !strings.HasPrefix(f[0], testContainerPrefix) {
			continue
		}
		if len(f) == 3 && strings.TrimSpace(f[2]) != "" {
			if pid, err := strconv.Atoi(strings.TrimSpace(f[2])); err == nil {
				if alive(pid) {
					continue
				}
				removeTestContainers(f[0])
				gone = append(gone, f[0])
				continue
			}
		}
		created, err := time.Parse("2006-01-02 15:04:05 -0700 MST", strings.TrimSpace(f[1]))
		if err != nil || now.Sub(created) < maxAge {
			continue
		}
		removeTestContainers(f[0])
		gone = append(gone, f[0])
	}
	return gone
}

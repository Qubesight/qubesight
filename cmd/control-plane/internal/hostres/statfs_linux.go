// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build linux

package hostres

import (
	"os"
	"syscall"
)

type linuxStatter struct{}

func (linuxStatter) Statfs(path string) (FSStat, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return FSStat{}, err
	}
	bs := uint64(st.Bsize)
	out := FSStat{Total: st.Blocks * bs, Free: st.Bavail * bs, Files: st.Files, FilesFree: st.Ffree}
	if fi, err := os.Stat(path); err == nil {
		if s, ok := fi.Sys().(*syscall.Stat_t); ok {
			out.Dev = uint64(s.Dev)
		}
	}
	return out, nil
}

// Mounted: if the path's device differs from the container root it is a separate mount.
func (linuxStatter) Mounted(path string) bool {
	a, err1 := os.Stat(path)
	b, err2 := os.Stat("/")
	if err1 != nil || err2 != nil {
		return false
	}
	sa, ok1 := a.Sys().(*syscall.Stat_t)
	sb, ok2 := b.Sys().(*syscall.Stat_t)
	return ok1 && ok2 && sa.Dev != sb.Dev
}

// newPlatformCollector: if proc is given and readable (meminfo exists) the server's /proc is used; otherwise the container view (AM8).
func newPlatformCollector(proc string) *Collector {
	c := &Collector{FS: os.DirFS("/"), Stat: linuxStatter{}}
	if proc != "" {
		if _, err := os.Stat(proc + "/meminfo"); err == nil {
			c.Proc = os.DirFS(proc)
		}
	}
	return c
}

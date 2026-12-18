// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build linux

package updater

import (
	"errors"
	"os"
	"syscall"
)

// copyXattr copies one extended attribute (the SELinux label) from one path to another. An attribute that is not there, or a file system that has no such
// attributes, is not an error: there is nothing to carry over.
func copyXattr(from, to, name string) error {
	size, err := syscall.Getxattr(from, name, nil)
	if err != nil {
		if errors.Is(err, syscall.ENODATA) || errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.ENOSYS) {
			return nil
		}
		return err
	}
	if size == 0 {
		return nil
	}
	buf := make([]byte, size)
	n, err := syscall.Getxattr(from, name, buf)
	if err != nil {
		return err
	}
	if err := syscall.Setxattr(to, name, buf[:n], 0); err != nil {
		if errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.ENOSYS) {
			return nil
		}
		return err
	}
	return nil
}

// chownLike gives `to` the owner and group of `from`.
func chownLike(from, to string) error {
	fi, err := os.Stat(from)
	if err != nil {
		return err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	return os.Chown(to, int(st.Uid), int(st.Gid))
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build windows

package jobs

func getDiskFreeSpace(path string) (uint64, error) {
	// Fallback for Windows environments
	return 10 * 1024 * 1024 * 1024, nil
}

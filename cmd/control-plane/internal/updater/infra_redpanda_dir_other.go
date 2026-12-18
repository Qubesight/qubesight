// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !linux

package updater

func copyXattr(from, to, name string) error { return nil }

func chownLike(from, to string) error { return nil }

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !linux

package hostres

// No measurement is made outside Linux: the snapshot says "cannot be measured".
func newPlatformCollector(string) *Collector { return unavailableCollector() }

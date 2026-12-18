// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package recovery

// bundleRejoin: a Community build has no cluster, so a recovery bundle never carries a rejoin kit here (rejoin_kit_ee.go).
type bundleRejoin struct{}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package api

import "context"

// witnessArchiveDisk: no witness node exists in a source build (single server); the archive disk stays unknown for a witness placement
// stored during an earlier Enterprise period. Enterprise: coldtier_archdisk_witness_ee.go.
func (s *ColdTierService) witnessArchiveDisk(_ context.Context, d ColdArchiveDisk) ColdArchiveDisk {
	return d
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package api

import (
	"context"

	"github.com/qubesight/control-plane/internal/coldtier"
)

// The vault integrity check of the locked store (capability immutable_vault) is Enterprise: there is no check, no request, no state row and no alarm in a source
// build. The Community maintenance round and the local MinIO update step call these seams; they do nothing (the update step says the check is not part of this
// edition). Enterprise: coldtier_vaultcheck_ee.go.

func (s *ColdTierService) RequestVaultCheck(ctx context.Context) {}

func (s *ColdTierService) vaultCheckRound(ctx context.Context, st *coldtier.Store) {}

func (s *ColdTierService) vaultCheckRequested(ctx context.Context) bool { return false }

func (s *ColdTierService) storeSetUp(cfg coldtier.Config) bool { return false }

func (s *ColdTierService) noteBucketEnsured(ctx context.Context, endpoint, bucket string) {}

func (a *Assurance) vaultCheckNowText(ctx context.Context) (tr, en string, err error) {
	return "", "", errVaultCheckNotInEdition
}

func isVaultCheckKind(kind string) bool { return false }

func vaultFindingNextStep(kind string) (tr, en string) { return "", "" }

func vaultCheckEventTitle(kind string) (tr, en string) { return "", "" }

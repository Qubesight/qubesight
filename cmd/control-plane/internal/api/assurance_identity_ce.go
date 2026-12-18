// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package api

import (
	"context"

	"github.com/qubesight/control-plane/internal/auth"
)

// Separation of duties and single sign-on are Enterprise (capability enterprise_auth). The Community build never holds an enforced policy, so
// the identity-source lock is empty and the score has no separation-of-duties evidence (the score item stays "unknown").

// SoDReport: the Community build has no evidence report (the score item stays "unknown").
type SoDReport struct{}

func (s *IdentityService) sodForScore(ctx context.Context) (SoDReport, bool, error) {
	return SoDReport{}, false, nil
}

// identitySourceSoDLock: nothing is locked without an enforced separation-of-duties policy.
func identitySourceSoDLock(u *auth.User, sod auth.SoDPolicy, providerChanged bool, before, after []auth.GroupMapping) identitySourceLock {
	return identitySourceLock{}
}

func (l identitySourceLock) locked() bool { return false }

func (l identitySourceLock) message(source string) *auth.LocErr { return &auth.LocErr{} }

func fillSoDScore(it *ScoreItem, in *scoreInputs) {}

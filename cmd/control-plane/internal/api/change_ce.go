// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package api

import (
	"context"
)

// Community build: change-record reconciliation (ticket sources, change matching, the "unapproved change" alert) is an Enterprise feature and is
// not compiled in. ChangeService is an empty value with no job; the routes are the generated stubs in ee_routes_ce.go. change_matches stays an
// (empty) table of the one public migration sequence.

type ChangeService struct{}

func NewChangeService(a *Assurance) *ChangeService { return &ChangeService{} }

func (s *ChangeService) Start(ctx context.Context) {}

// evalChangeUnapproved: the "unapproved change" rule does nothing (what an unlicensed build does).
func evalChangeUnapproved(ctx context.Context, e *AlertEngine, ec evalContext) (evalResult, error) {
	return evalResult{Skip: true}, nil
}

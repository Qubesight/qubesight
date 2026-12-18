// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package api

import "context"

// Community build: the AI review of sensitive-data findings (Hassas Veri -> Asistan analizi) is an Enterprise feature and is not compiled in.
// SensitiveReviewService is an empty value with no job; its routes are the generated stubs in ee_routes_ce.go (501 capability_disabled).

type SensitiveReviewService struct{}

func NewSensitiveReviewService(a *Assurance) *SensitiveReviewService {
	return &SensitiveReviewService{}
}

func (s *SensitiveReviewService) Start(ctx context.Context) {}

// aiHubSensitiveDeps: no sensitive-review counter in the Community build (the hub row shows "Enterprise feature").
func (a *Assurance) aiHubSensitiveDeps(d *aiHubDeps) {}

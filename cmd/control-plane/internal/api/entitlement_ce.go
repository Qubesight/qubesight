// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package api

import "context"

// Community build: the database entitlement inventory (Enterprise, entitlements) is not compiled in. The service is an empty value with no job;
// its routes are the generated stubs (ee_routes_ce.go).

// EntitlementService: Enterprise entitlement inventory (entitlements_ee.go). Empty in the Community build.
type EntitlementService struct{}

func NewEntitlementService(a *Assurance) *EntitlementService { return &EntitlementService{} }

// Start: no collection schedule in the Community build.
func (e *EntitlementService) Start(ctx context.Context) {}

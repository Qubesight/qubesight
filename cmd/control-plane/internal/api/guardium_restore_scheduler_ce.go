// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package api

// runRestoreSchedulerTick (Community build): the daily automatic Guardium archive restore is Enterprise (guardium_management; the official build
// checks enterpriseOn() every tick and an unlicensed one returns here). Manual restore and the "run now" trigger stay Community.
func (gm *GuardiumManager) runRestoreSchedulerTick() {}

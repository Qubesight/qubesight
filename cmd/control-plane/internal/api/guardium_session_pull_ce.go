// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package api

// startGuardiumSessionPullLoop (Community build): pulling Guardium session details over the REST API is Guardium management (Enterprise); its
// setting can only have been switched on during an Enterprise period (stored-data class). Sessions pulled then are still read (pulledSessionFacts).
func (gm *GuardiumManager) startGuardiumSessionPullLoop() {}

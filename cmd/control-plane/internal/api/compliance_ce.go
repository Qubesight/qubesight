// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package api

import "context"

// Community build: compliance, evidence pack and audit export (Enterprise, audit_export) are not compiled in.

// pinnedGroupKeys: during an Enterprise compliance run the membership of a sensitive-data group is frozen at the start of the run and the
// Guardium group resolver (guardium_reports.go) reads it through the context. Without compliance runs nothing is ever pinned.
func pinnedGroupKeys(ctx context.Context, key string) ([]string, bool) { return nil, false }

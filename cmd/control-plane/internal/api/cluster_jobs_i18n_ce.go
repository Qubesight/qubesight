// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package api

// clusterJobTextEN: the cluster job text table is Enterprise (cluster_jobs_i18n_ee.go). A Community build has no cluster jobs, so there is
// nothing to translate; shared callers (moveTextEN) fall through to their other tables.
func clusterJobTextEN(string) string { return "" }

// moveStepTextEN: the archive move step text table is Enterprise (cluster_archive_move_render_ee.go).
func moveStepTextEN(string) string { return "" }

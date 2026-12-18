// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

// changeStatusRejected: the status a person gave a matched change record when they rejected it. Investigate (Community) reads it from
// change_matches; the matching engine that writes the rows is Enterprise (change_match_ee.go).
const changeStatusRejected = "rejected"

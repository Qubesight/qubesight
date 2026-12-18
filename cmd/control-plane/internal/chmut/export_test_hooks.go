// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package chmut

import "time"

// SetPollForTest / ResetPollForTest shorten the poll interval for tests of other packages that drive chmut through a fake connection (never called in production).
func SetPollForTest(first, max time.Duration) { pollFirst, pollMax = first, max }

// ResetPollForTest restores the production poll interval.
func ResetPollForTest() { pollFirst, pollMax = 250*time.Millisecond, 2*time.Second }

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
)

const entChangeKind = "entitlement_change"

const entChangeRuleID = "entitlement-change"

// evalPushedKind: for kinds that are not evaluated in the alarm round and whose event is pushed by another service (registered so that the rule can be edited).
func evalPushedKind(context.Context, *AlertEngine, evalContext) (evalResult, error) {
	return evalResult{Skip: true}, nil
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"encoding/json"
)

func toJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

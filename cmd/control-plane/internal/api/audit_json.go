// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import "encoding/json"

// jsonText converts a value to JSON text with encoding/json. The before/after fields of audit records are written to jsonb: a `{"k":"%s"}` text built by hand becomes invalid JSON when the value carries a quote, backslash or
// control character (the record silently drops) or injects an extra key.
func jsonText(v interface{}) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(b)
}

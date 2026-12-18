// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package secrets

import "regexp"

var (
	// URI credentials: postgres://user:password@host:port/db
	uriCredentialRegex = regexp.MustCompile(`://([^:]+):([^@]+)@`)

	// JSON key-values: "password": "...", "token": "..."
	jsonSecretRegex = regexp.MustCompile(`(?i)("(?:password|secret|token|api_key|client_secret|auth_pass|priv_pass|community|access_key|private_key)"\s*:\s*")([^"]+)(")`)

	// Key-value / CLI: password=..., token=...
	kvSecretRegex = regexp.MustCompile(`(?i)\b(password|secret|token|api_key|client_secret|auth_pass|priv_pass|community|access_key|private_key)\s*=\s*([^\s,;&]+)`)
)

// RedactString replaces sensitive secrets, credentials, passwords, and tokens in text with "***".
func RedactString(text string) string {
	if text == "" {
		return ""
	}
	// 1. URI masking
	text = uriCredentialRegex.ReplaceAllString(text, "://${1}:***@")
	// 2. JSON masking
	text = jsonSecretRegex.ReplaceAllString(text, "${1}***${3}")
	// 3. Key-Value masking
	text = kvSecretRegex.ReplaceAllString(text, "${1}=***")
	return text
}

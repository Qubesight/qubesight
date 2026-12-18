// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package secrets

import (
	"strings"
	"testing"
)

func TestRedactString(t *testing.T) {
	input := `Starting service with DSN postgres://qubesight:SuperSecretPass@localhost:5432/db and token=secret_token_12345`
	redacted := RedactString(input)

	if strings.Contains(redacted, "SuperSecretPass") {
		t.Errorf("Leaked password: %s", redacted)
	}
	if strings.Contains(redacted, "secret_token_12345") {
		t.Errorf("Leaked token: %s", redacted)
	}
	if !strings.Contains(redacted, "postgres://qubesight:***@localhost:5432/db") {
		t.Errorf("Expected masked URI, got: %s", redacted)
	}
	if !strings.Contains(redacted, "token=***") {
		t.Errorf("Expected token=***, got: %s", redacted)
	}
}

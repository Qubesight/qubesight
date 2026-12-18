// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"net/http"
	"strings"
)

// An appliance response must not redirect credential-bearing requests to a
// different host or forward a password grant body using HTTP 307/308.
func rejectGuardiumRedirect(_ *http.Request, _ []*http.Request) error {
	return http.ErrUseLastResponse
}

// CLI echoes contain passwords; OAuth responses contain bearer credentials.
func safeBootstrapStep(step GuardiumBootstrapStep) GuardiumBootstrapStep {
	if strings.HasPrefix(step.Step, "2.") || strings.HasPrefix(step.Step, "4.") {
		step.Command = "[credential exchange]"
		step.Output = ""
		step.Detail = ""
	}
	return step
}

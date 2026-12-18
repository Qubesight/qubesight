// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"net/http"

	"github.com/qubesight/control-plane/internal/capabilities"
)

// enterpriseOn is whether the Enterprise features are on (a valid Enterprise licence). Background jobs (the Guardium daily automatic
// restore, scheduled report sending, the active sensitive-data scan, remote log copies) check this every round: if there is no licence or it
// has expired the job is skipped. Log intake and stored data are never tied to the licence.
func enterpriseOn() bool { return capabilities.Licensed() }

// writeEnterpriseRequired is the case where an Enterprise option is requested in the Community edition (e.g. a Slack channel). If the whole endpoint
// is Enterprise, RequireCapability already returns 501 capability_disabled; this is for an Enterprise option inside a Community endpoint.
func writeEnterpriseRequired(w http.ResponseWriter, what Loc) {
	writeJSON(w, http.StatusForbidden, map[string]any{
		"error":      "enterprise_required",
		"message":    what.TR,
		"message_en": what.EN,
	})
}

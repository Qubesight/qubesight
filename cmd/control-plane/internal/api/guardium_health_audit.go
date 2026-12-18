// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"net/http"

	"github.com/qubesight/control-plane/internal/auth"
)

// auditGuardiumHealthChange writes the detailed self-audit record of a request that makes a change on the device (or in QubeSight's device setting) from the Guardium health screen:
// what was requested, on which Central Manager/device, and what the result was. The general record is turned off for the same request (with the request's own marker).
// It is called only for requests that passed validation and touched the device; the general hook records the requests rejected early.
// Secret values (community, password, token) are never put in the detail (SEC-02 #15).
func auditGuardiumHealthChange(r *http.Request, action, outcome, severity string, status int, targetType, targetID string, details map[string]any) {
	actor, role := getActorAndRole(r)
	if severity == "" {
		severity = "notice"
		if outcome != "success" {
			severity = "warning"
		}
	}
	auth.SuppressRequestAudit(r)
	auth.Emit(r.Context(), auth.Event{Category: AuditCatConfig, Action: action, Outcome: outcome, Severity: severity, Actor: actor, ActorRole: role,
		AuthMethod: "session", IP: auth.ClientIP(r), UserAgent: r.UserAgent(), TargetType: targetType, TargetID: targetID,
		RequestID: r.Header.Get("X-Request-ID"), Method: r.Method, Path: r.URL.Path, Status: status, Details: details})
}

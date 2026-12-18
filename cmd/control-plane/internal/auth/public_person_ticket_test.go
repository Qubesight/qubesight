// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import "testing"

// The person ticket reply link (decision D1) is sessionless on only two paths; the rest of the ticket endpoints and every path near them require a session.
func TestPersonTicketReplyEndpointsAreTheOnlyPublicTicketPaths(t *testing.T) {
	for _, p := range []string{"/api/v1/person-tickets/reply/preview", "/api/v1/person-tickets/reply"} {
		if !IsPublicEndpoint(p) {
			t.Errorf("%s herkese açık olmalı", p)
		}
	}
	for _, p := range []string{
		"/api/v1/person-tickets", "/api/v1/person-tickets/", "/api/v1/person-tickets/reply/", "/api/v1/person-tickets/reply/preview/",
		"/api/v1/person-tickets/reply/other", "/api/v1/person-tickets/reply/../plan", "/api/v1/person-tickets/plan", "/api/v1/person-tickets/settings",
		"/api/v1/person-tickets/pt_1", "/api/v1/person-tickets/pt_1/close", "/api/v1/person-tickets/pt_1/messages", "/api/v1/person-tickets/pt_1/reply",
		"/api/v1/person-tickets/replies", "/api/v1/person-tickets/Reply", "/api/v1/person-tickets/reply?x=1",
		"/api/v1/directory/accounts", "/api/v1/compliance/runs", "/api/v1/ai/overview",
	} {
		if IsPublicEndpoint(p) {
			t.Errorf("%s korumalı olmalı", p)
		}
	}
}

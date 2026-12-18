// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package api

import (
	"net/http"
	"sort"
	"strconv"

	"github.com/qubesight/control-plane/internal/capabilities"
	"github.com/qubesight/control-plane/internal/orchcatalog"
)

// Community build: answers of routes whose Enterprise handler gives a plain answer when there is nothing behind it (see ceCommunityRoutes in
// ee_routes_gen_ee_test.go).

// ceAgentAlertNotes: GET /api/v1/agents/alert-notes: the agent notes on an alert; a Community database has none.
func ceAgentAlertNotes(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, analysisReaderRoles...); !ok {
		return
	}
	id, err := strconv.ParseInt(r.URL.Query().Get("alert"), 10, 64)
	if err != nil || id < 1 {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("alert parametresi (alarm kimliği) gerekli", "the alert parameter (alert id) is required"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"notes": []any{}})
}

// ceAgentsList: GET /api/v1/agents. What an unlicensed official build answers: the "Enterprise feature" availability, no agents, no adapters, and the
// read-only catalogue (tools with their read roles, limits, read roles, automatic allow list, alert kinds) that the lock card of the screen shows.
func (a *Assurance) ceAgentsList(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, analysisReaderRoles...); !ok {
		return
	}
	out := map[string]any{"availability": agentNotLicensedAvailability(), "agents": []any{}, "adapters": []any{}}
	a.agentCatalogFields(out, append(a.aiWriteTools(), maskingDraftToolBase()))
	writeJSON(w, http.StatusOK, out)
}

// ceFlowsList: GET /api/v1/flows: not licensed, no flows (the read-only map of the screen).
func (a *Assurance) ceFlowsList(w http.ResponseWriter, r *http.Request) {
	withErrorCode(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireRole(w, r, analysisReaderRoles...); !ok {
			return
		}
		avail := map[string]any{"available": false, "reason": "not_licensed", "enterprise": enterpriseOn(), "licensed": false}
		writeJSON(w, http.StatusOK, map[string]any{"availability": avail, "flows": []any{}, "paused": false})
	})(w, r)
}

// ceFlowsCatalog: GET /api/v1/flows/catalog: the static trigger / action / operator catalogue (internal/orchcatalog) plus the read tools.
func (a *Assurance) ceFlowsCatalog(w http.ResponseWriter, r *http.Request) {
	withErrorCode(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireRole(w, r, analysisReaderRoles...); !ok {
			return
		}
		cat := orchcatalog.BuildCatalog()
		tools := []flowToolInfo{}
		for _, t := range a.allReadTools() {
			tools = append(tools, flowToolInfo{Name: t.Name, Title: t.Title, Description: t.Description, Roles: agentToolRoles(t.Name)})
		}
		kinds := []string{}
		for _, k := range alertKindCatalog() {
			kinds = append(kinds, k.Kind)
		}
		sort.Strings(kinds)
		writeJSON(w, http.StatusOK, map[string]any{"triggers": cat.Triggers, "actions": cat.Actions, "operators": cat.Operators, "output_types": cat.OutputTypes,
			"read_roles": cat.ReadRoles, "modes": cat.Modes, "automatic_allow_list": cat.AutomaticAllowList, "limits": cat.Limits, "read_tools": tools,
			"alert_kinds": kinds, "definition_version": 1})
	})(w, r)
}

// ceTicketAssess: POST /api/v1/person-tickets/{id}/assess. An unlicensed official build wraps the (refused) handler in the AI job mechanism for a
// client that sends `Prefer: respond-async`; the job runs the refusal and the answer is the 501 capability_disabled of the ticket capability.
func (a *Assurance) ceTicketAssess() http.HandlerFunc {
	return a.aiJobbed("ticket_assess", func(r *http.Request, _ []byte) string { return r.PathValue("id") },
		capabilities.AlwaysDisabled(capabilities.CapAITickets))
}

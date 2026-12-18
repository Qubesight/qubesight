// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

// Agent tool catalogue that the agent and flow screens show in EVERY build (an unlicensed install sees the same read-only list): which endpoints
// each tool calls, which read roles may use it, the write tools an agent can pick. Community code (shared with the Enterprise agent service).

import (
	"net/http"
	"sort"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/orchcatalog"
)

type agentEndpoint struct{ method, path string }

var agentToolEndpoints = map[string][]agentEndpoint{
	// read tools
	"ask_activity":               {{http.MethodPost, "/api/v1/analysis/ask"}},
	"list_reports":               {{http.MethodGet, "/api/v1/guardium/reports/list"}},
	"run_report":                 {{http.MethodPost, "/api/v1/guardium/reports/execute"}},
	"security_overview":          {{http.MethodGet, "/api/v1/analytics/dash"}, {http.MethodGet, "/api/v1/analysis/signals"}},
	"security_events":            {{http.MethodGet, "/api/v1/analytics/dash/events"}},
	"threat_signals":             {{http.MethodGet, "/api/v1/analysis/signals"}},
	"investigate_activity":       {{http.MethodPost, "/api/v1/analysis/investigate"}},
	"session_timeline":           {{http.MethodGet, "/api/v1/analysis/session-timeline"}},
	"list_alerts":                {{http.MethodGet, "/api/v1/assurance/alerts"}},
	"sensitive_data":             {{http.MethodGet, "/api/v1/assurance/sensitive/findings"}},
	"list_alert_rules":           {{http.MethodGet, "/api/v1/assurance/alert-rules"}},
	"list_notification_channels": {{http.MethodGet, "/api/v1/assurance/notifications/channels"}},
	"preview_alert_rule":         {{http.MethodPost, "/api/v1/assurance/alert-rules/preview"}},
	"test_alert_rule":            {{http.MethodPost, "/api/v1/assurance/alert-rules/x/backtest"}},
	// endpoints that write tools call with the read identity while preparing a proposal
	"open_person_tickets": {{http.MethodPost, "/api/v1/person-tickets/plan"}},
	"create_alert_rule":   {{http.MethodGet, "/api/v1/assurance/notifications/channels"}},
	"update_alert_rule":   {{http.MethodGet, "/api/v1/assurance/alert-rules"}, {http.MethodGet, "/api/v1/assurance/notifications/channels"}},
	// 2.0.139: the masking advisor's draft rule proposal (open to agents only; approval = the administrator's POST /api/v1/assurance/masking/rules, as a draft)
	toolProposeMaskingRules: {{http.MethodGet, "/api/v1/assurance/masking/suggestions"}},
}

// agentToolRoles: the read roles that can use the tool (in the order of orchcatalog.AgentReadRoles). For a tool not in the table, every role (it calls no endpoint).
func agentToolRoles(tool string) []string {
	eps := agentToolEndpoints[tool]
	out := []string{}
	for _, role := range orchcatalog.AgentReadRoles {
		ok := true
		for _, ep := range eps {
			if d := auth.Decide(auth.NormalizeRole(auth.Role(role)), nil, ep.method, ep.path, auth.SoDPolicy{}); !d.Allowed {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, role)
		}
	}
	return out
}

const toolProposeMaskingRules = "propose_masking_rules"

// agentToolInfo: a tool of the agent catalogue (GET /api/v1/agents "tools").
type agentToolInfo struct {
	Name        string `json:"name"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description"`
	Write       bool   `json:"write"`
	Automatic   bool   `json:"automatic_allowed"`
	// Roles: read roles that may use the tool (derived from auth.Decide); an agent's read role must be one of them.
	Roles []string `json:"roles"`
}

// maskingDraftToolBase: the listing part of the agent-only tool "propose draft masking rules" (the Enterprise build adds its plan function).
func maskingDraftToolBase() aiWriteTool {
	return aiWriteTool{
		Name:  toolProposeMaskingRules,
		Title: "Propose draft masking rules",
		Description: "Propose DRAFT masking rules (Enterprise, data_masking) for columns from the masking suggestions list (the suggestions in the trigger " +
			"data or GET masking suggestions): give rules [{target_id, db, schema, table, column, func?}] exactly as listed there; func is optional " +
			"(full|partial|email|random|year|null; default = the suggested function). At most 50 rules. A person approves creating the drafts; drafts are " +
			"never applied by this: applying masking stays a person's action with preview on Sensitive data -> Masking.",
		Schema: mcpSchema(`"rules":{"type":"array","maxItems":50,"items":{"type":"object","properties":{"target_id":{"type":"string"},"db":{"type":"string"},`+
			`"schema":{"type":"string"},"table":{"type":"string"},"column":{"type":"string"},"func":{"type":"string","enum":["full","partial","email","random","year","null"]}},`+
			`"required":["target_id","table","column"]}},"reason":{"type":"string","maxLength":500}`, "rules"),
	}
}

// agentToolCatalog: the tools list of the agent answer: every read tool and every write tool an agent can pick.
func (a *Assurance) agentToolCatalog(writeTools []aiWriteTool) []agentToolInfo {
	tools := []agentToolInfo{}
	for _, t := range a.allReadTools() {
		tools = append(tools, agentToolInfo{Name: t.Name, Title: t.Title, Description: t.Description, Roles: agentToolRoles(t.Name)})
	}
	for _, t := range writeTools {
		tools = append(tools, agentToolInfo{Name: t.Name, Title: t.Title, Description: t.Description, Write: true, Automatic: orchcatalog.AgentAutomaticAllowed(t.Name), Roles: agentToolRoles(t.Name)})
	}
	return tools
}

// agentCatalogFields: the catalogue part of GET /api/v1/agents (tools, limits, read roles, automatic allow list, alert kinds).
func (a *Assurance) agentCatalogFields(out map[string]any, writeTools []aiWriteTool) {
	out["tools"] = a.agentToolCatalog(writeTools)
	out["limits"] = map[string]any{"defaults": orchcatalog.AgentDefaultLimits(), "ceilings": orchcatalog.AgentCeilings(), "max_concurrent_runs": orchcatalog.AgentMaxConcurrentRuns}
	out["read_roles"] = orchcatalog.AgentReadRoles
	out["automatic_allow_list"] = orchcatalog.AgentAutomaticAllowList
	kinds := []string{}
	for _, k := range alertKindCatalog() {
		kinds = append(kinds, k.Kind)
	}
	sort.Strings(kinds)
	out["alert_kinds"] = kinds
}

// agentNotLicensed: the availability block of the agent list when Enterprise is not present.
func agentNotLicensedAvailability() map[string]any {
	return map[string]any{"available": false, "reason": "not_licensed", "enterprise": enterpriseOn(), "licensed": false,
		"message": L("İş ajanları bir Enterprise özelliğidir (Otomasyonlarla aynı lisans).", "Job agents are an Enterprise feature (the same licence as Automations).")}
}

type flowToolInfo struct {
	Name        string   `json:"name"`
	Title       string   `json:"title,omitempty"`
	Description string   `json:"description"`
	Roles       []string `json:"roles"`
}

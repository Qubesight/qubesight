// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"net/http"

	"strconv"
	"time"

	"github.com/qubesight/control-plane/internal/capabilities"
)

// Orchestration -> Decisions, Runs and run statistics (Community analytics; read roles). The three endpoints are the Community
// Decision Centre: they read the Community sources themselves (change proposals from chat and MCP, masking, sensitive review counts) and add the
// Enterprise orchestration sources through the seams orchDecisionEnterpriseDeps, orchRunRowsEnterprise and runStatsEnterprise (orchestration_ee.go;
// the Community build has none of them, so those sources are simply absent).

// orchRunQuery: the filters of GET /api/v1/agents/runs that the Enterprise sources need.
type orchRunQuery struct {
	AgentParam              string // the raw ?agent= value (a legacy filter)
	Kind                    string
	AgentID, RuleID, FlowID int64
	Limit                   int
}

// orchestrationDecisionDeps are the production dependencies (the same functions as the counters of the overview).
func (a *Assurance) orchestrationDecisionDeps(reg *capabilities.Registry, userID string, canAct bool) orchDecisionDeps {
	hub := a.aiHubDepsFor(reg, userID)
	on := func(c capabilities.CapabilityID) bool { return reg == nil || reg.IsEnabled(c) }
	d := orchDecisionDeps{canAct: canAct, ee: on(capabilities.CapOrchestration) && enterpriseOn(), masking: hub.masking}
	if on(capabilities.CapSensitiveAIReview) {
		d.sensitive = hub.sensitive
	}
	if a.GM != nil && a.pg() != nil {
		d.needsMapping = hub.inbox.needsMapping
		d.mcpProposals = func(ctx context.Context) ([]aiPendingView, error) { return a.pendingMCPProposals(ctx, userID) }
		d.chatProposals = func(ctx context.Context) ([]aiPendingView, error) { return a.pendingChatProposals(ctx, userID) }
	}
	a.orchDecisionEnterpriseDeps(reg, hub, canAct, &d)
	return d
}

func (a *Assurance) registerOrchestrationCommunityRoutes(mux *http.ServeMux, reg *capabilities.Registry) {
	mux.HandleFunc("GET /api/v1/agents/decisions", capabilities.RequireCapabilityFunc(reg, capabilities.CapAnalytics, func(w http.ResponseWriter, r *http.Request) {
		u, ok := requireRole(w, r, analysisReaderRoles...)
		if !ok {
			return
		}
		canAct := containsRole(alertActorRoles, u.Role)
		d := a.orchestrationDecisionDeps(reg, u.ID, canAct)
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		rows, failed := buildOrchDecisions(ctx, d)
		if src := r.URL.Query().Get("source"); src != "" {
			kept := []orchDecision{}
			for _, x := range rows {
				if x.Source == src {
					kept = append(kept, x)
				}
			}
			rows = kept
		}
		writeJSON(w, http.StatusOK, map[string]any{"decisions": rows, "failed_sources": failed, "can_act": canAct})
	}))

	mux.HandleFunc("GET /api/v1/agents/runs", capabilities.RequireCapabilityFunc(reg, capabilities.CapAnalytics, func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireRole(w, r, analysisReaderRoles...); !ok {
			return
		}
		qv := r.URL.Query()
		limit := queryInt(r, "limit", 100)
		if limit < 1 || limit > 500 {
			limit = 100
		}
		// Single-item filter (server side, in SQL): ?kind=agent|rule|flow&id=<item id>; the backward-compatible ?agent=<id> and ?rule=<id> also work.
		kind := qv.Get("kind")
		var aid, rid, fid int64
		if v := qv.Get("id"); v != "" {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil || n < 1 || (kind != "agent" && kind != "rule" && kind != "flow") {
				writeJSONErrorLoc(w, http.StatusBadRequest, L("id yalnız kind=agent, rule ya da flow ile ve pozitif sayı olarak verilir", "id needs kind=agent, rule or flow and a positive number"))
				return
			}
			switch kind {
			case "agent":
				aid = n
			case "rule":
				rid = n
			default:
				fid = n
			}
		}
		for _, p := range []struct {
			key string
			dst *int64
		}{{"agent", &aid}, {"rule", &rid}, {"flow", &fid}} {
			if v := qv.Get(p.key); v != "" {
				n, err := strconv.ParseInt(v, 10, 64)
				if err != nil || n < 0 {
					writeJSONErrorLoc(w, http.StatusBadRequest, Lf("%s bir sayı olmalı", "%s must be a number", p.key))
					return
				}
				*p.dst = n
			}
		}
		rows := a.orchRunRowsEnterprise(r.Context(), reg, orchRunQuery{AgentParam: qv.Get("agent"), Kind: kind, AgentID: aid, RuleID: rid, FlowID: fid, Limit: limit})
		writeJSON(w, http.StatusOK, map[string]any{"runs": filterOrchRuns(rows, qv.Get("q"), qv.Get("kind"), qv.Get("result"), limit)})
	}))

	mux.HandleFunc("GET /api/v1/agents/runs/stats", capabilities.RequireCapabilityFunc(reg, capabilities.CapAnalytics, func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireRole(w, r, analysisReaderRoles...); !ok {
			return
		}
		days := 7
		if v := r.URL.Query().Get("days"); v != "" { // if given it must be valid: it does not silently fall back to 7
			n, err := strconv.Atoi(v)
			if err != nil {
				writeJSONErrorLoc(w, http.StatusBadRequest, L("days 1 ile 30 arasında bir tamsayı olmalı", "days must be an integer between 1 and 30"))
				return
			}
			days = n
		}
		if days < 1 || days > orchStatsMaxDays {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("days 1 ile 30 arasında olmalı", "days must be between 1 and 30"))
			return
		}
		items, err := a.runStatsEnterprise(r.Context(), reg, time.Now().Add(-time.Duration(days)*24*time.Hour))
		if err != nil {
			writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("istatistik okunamadı: ", "statistics could not be read: ", err))
			return
		}
		total := 0
		for _, x := range items {
			total += x.Runs
		}
		writeJSON(w, http.StatusOK, map[string]any{"days": days, "total": total, "items": items})
	}))
}

type orchRunStat struct {
	Kind       string  `json:"kind"` // agent | rule | flow
	ID         int64   `json:"id"`   // the owner_id of the run list (agent / rule / flow id)
	Runs       int     `json:"runs"`
	Errors     int     `json:"errors"`
	Previews   int     `json:"previews"`
	LastAt     *string `json:"last_at"`
	LastStatus string  `json:"last_status"`
}

const orchStatsMaxDays = 30

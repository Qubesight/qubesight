// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package api

import (
	"context"
	"net/http"
	"strconv"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/llm"
)

// Community build: external large-model providers (OpenAI, Anthropic, Azure, Gemini, Mistral, Bedrock, OpenAI-compatible servers, Ollama) are an
// Enterprise feature; their registry (stored providers, secrets, the provider routes) is not compiled in. The assistant answers with the local
// model only: no provider is ever active. The local model runtime, Ask and Investigate stay Community (assistant_llm_runtime.go).
func (s *AssistantService) activeLLM(ctx context.Context) (*llmProvider, llm.Provider) {
	return nil, nil
}

// registerLLMProviderRoutes: the provider routes are the generated stubs in ee_routes_ce.go (501 capability_disabled).

// The provider list, delete and "back to the local model" routes stay answerable in every build; with no provider registry in this build there
// is nothing stored, so they answer what the Enterprise handlers answer for a database without providers.

func ceLLMAdmin(w http.ResponseWriter, r *http.Request) bool {
	_, ok := requireRole(w, r, auth.RoleAdmin)
	return ok
}

// ceLLMProvidersList: GET /api/v1/analysis/assistant/providers.
func (a *Assurance) ceLLMProvidersList(w http.ResponseWriter, r *http.Request) {
	if !ceLLMAdmin(w, r) {
		return
	}
	var st AssistantLLMStatus
	if a.Assistant != nil {
		st = a.Assistant.llmStatus(r.Context())
	}
	writeJSON(w, http.StatusOK, map[string]any{"providers": []any{}, "kinds": llm.Kinds, "enterprise": enterpriseOn(), "status": st})
}

// ceLLMProviderDelete: DELETE /api/v1/analysis/assistant/providers/{id}: no provider exists.
func (a *Assurance) ceLLMProviderDelete(w http.ResponseWriter, r *http.Request) {
	if !ceLLMAdmin(w, r) {
		return
	}
	if id, err := strconv.ParseInt(r.PathValue("id"), 10, 64); err != nil || id <= 0 {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("geçersiz sağlayıcı kimliği", "invalid provider id"))
		return
	}
	writeJSONErrorLoc(w, http.StatusNotFound, L("sağlayıcı bulunamadı", "provider not found"))
}

// ceLLMProvidersDeactivate: POST /api/v1/analysis/assistant/providers/deactivate: nothing is active.
func (a *Assurance) ceLLMProvidersDeactivate(w http.ResponseWriter, r *http.Request) {
	if !ceLLMAdmin(w, r) {
		return
	}
	var st AssistantLLMStatus
	if a.Assistant != nil {
		st = a.Assistant.llmStatus(r.Context())
	}
	writeJSON(w, http.StatusOK, st)
}

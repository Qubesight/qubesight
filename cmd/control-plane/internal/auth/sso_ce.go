// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package auth

import (
	"encoding/json"
	"net/http"
)

// Single sign-on (OIDC) is an Enterprise feature (capability enterprise_auth); the real runtime is sso_*_ee.go. The Community build carries
// empty values so the sign-in handler and the session store keep one shape.

// ssoFlowDDL: the SSO flow table is created by migration 023; the Community build has nothing to ensure.
const ssoFlowDDL = "SELECT 1"

// memSSOFlows: no in-memory SSO flows.
type memSSOFlows struct{}

// ssoRuntime: no SSO runtime.
type ssoRuntime struct{}

func newSSORuntime() *ssoRuntime { return &ssoRuntime{} }

// setReauthCookie: nothing to remember, no SSO session exists.
func setReauthCookie(w http.ResponseWriter, r *http.Request) {}

// SSOConfig: the Community build has no SSO settings; the fields are what Community screens read (the cluster map's outbound list, the
// last-administrator guard).
type SSOConfig struct {
	Enabled      bool
	Issuer       string
	ProviderName string
}

// Active: SSO is never active in the Community build.
func (c SSOConfig) Active() bool { return false }

func (s *SessionStore) SSOConfig() SSOConfig { return SSOConfig{} }

func (s *SessionStore) SSOConfigured() bool { return false }

// SSOPublicStatus is the narrow state the sign-in page reads (same JSON as the Enterprise build with SSO off).
type SSOPublicStatus struct {
	Supported    bool   `json:"supported"`
	Enabled      bool   `json:"enabled"`
	Configured   bool   `json:"configured"`
	ProviderName string `json:"provider_name,omitempty"`
}

// SetSSOGate: no SSO to gate.
func (h *AuthHandler) SetSSOGate(gate func() bool) {}

// SSOStatusHandler answers what an Enterprise build with SSO switched off answers.
func (h *AuthHandler) SSOStatusHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "Method not allowed")
		return
	}
	noStore(w)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(SSOPublicStatus{Supported: true})
}

func ssoNotConfigured(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "Method not allowed")
		return
	}
	noStore(w)
	http.Redirect(w, r, "/login?sso_error=not_configured", http.StatusFound)
}

// OIDCAuthorizeHandler / OIDCCallbackHandler send the browser back to the sign-in page ("not configured"), like an Enterprise build with SSO off.
func (h *AuthHandler) OIDCAuthorizeHandler(w http.ResponseWriter, r *http.Request) {
	ssoNotConfigured(w, r)
}
func (h *AuthHandler) OIDCCallbackHandler(w http.ResponseWriter, r *http.Request) {
	ssoNotConfigured(w, r)
}

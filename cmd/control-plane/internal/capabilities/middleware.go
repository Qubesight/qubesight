// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package capabilities

import (
	"encoding/json"
	"github.com/qubesight/control-plane/internal/locerr"
	"net/http"
)

// CapabilityErrorResponse: the 501 body. message is Turkish, message_en is English (2.0.131: bilingual and in the "Enterprise feature" pattern; the ID only in the `capability` field).
type CapabilityErrorResponse struct {
	Error      string       `json:"error"`
	Message    string       `json:"message"`
	MessageEN  string       `json:"message_en"`
	Capability CapabilityID `json:"capability"`
}

// RequireCapability returns a middleware that guards endpoints requiring a specific capability.
// If the capability is disabled or removed, the request is cleanly terminated with HTTP 501 Not Implemented
// without crashing or breaking the core platform.
func RequireCapability(reg *Registry, id CapabilityID) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if reg == nil || !reg.IsEnabled(id) {
				writeCapabilityDisabled(w, id)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// writeCapabilityDisabled answers 501 capability_disabled (the body the UI keys its lock cards on).
func writeCapabilityDisabled(w http.ResponseWriter, id CapabilityID) {
	body := CapabilityErrorResponse{
		Error:      "capability_disabled",
		Message:    "Enterprise özelliği: bu kurulumda kullanılamıyor",
		MessageEN:  "Enterprise feature: not available in this installation",
		Capability: id,
	}
	if b, err := json.Marshal(body); err == nil {
		locerr.Audit(http.StatusNotImplemented, b)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNotImplemented)
	_ = json.NewEncoder(w).Encode(body)
}

// AlwaysDisabled is the handler of an Enterprise route in a build without Enterprise code (Community source build): it answers exactly what
// RequireCapability answers for an unlicensed installation, and it does so whatever the licence check says - there is no code behind the route.
func AlwaysDisabled(id CapabilityID) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { writeCapabilityDisabled(w, id) }
}

// RequireCapabilityFunc wraps an http.HandlerFunc with capability enforcement.
func RequireCapabilityFunc(reg *Registry, id CapabilityID, fn http.HandlerFunc) http.HandlerFunc {
	return RequireCapability(reg, id)(fn).ServeHTTP
}

// HeaderCapabilityDisabled: in a response that passes read-only while the capability is closed, the ID of the closed capability (UI resources show it read-only and
// as "license required - paused").
const HeaderCapabilityDisabled = "X-QubeSight-Capability-Disabled"

// RequireCapabilityForWritesFunc is a gate that closes only writing: while the capability is closed GET/HEAD pass to the handler (HeaderCapabilityDisabled
// in the response), other methods get 501 capability_disabled like RequireCapability. For the list of Enterprise ingestion sources:
// when the trial/license ends the source pauses without loss; the defined sources must not look deleted or broken, they are listed read-only.
// The list handler must only read the saved configuration (it must not make an outside connection).
func RequireCapabilityForWritesFunc(reg *Registry, id CapabilityID, fn http.HandlerFunc) http.HandlerFunc {
	gated := RequireCapabilityFunc(reg, id, fn)
	return func(w http.ResponseWriter, r *http.Request) {
		if (r.Method == http.MethodGet || r.Method == http.MethodHead) && (reg == nil || !reg.IsEnabled(id)) {
			w.Header().Set(HeaderCapabilityDisabled, string(id))
			fn(w, r)
			return
		}
		gated(w, r)
	}
}

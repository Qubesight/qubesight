// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"
)

// Self-audit hooks at the authentication and request level. The auth package does not depend on the audit store;
// the upper layer (api) registers a Sink and events flow there.

// Event is an authentication / authorisation event.
type Event struct {
	Category   string
	Action     string
	Outcome    string // success | failure | denied
	Severity   string
	Actor      string
	ActorRole  string
	AuthMethod string
	IP         string
	UserAgent  string
	TargetType string
	TargetID   string
	RequestID  string
	Method     string
	Path       string
	Status     int
	Details    map[string]any
}

// Sink is the function that receives events (it must not block).
type Sink func(ctx context.Context, e Event)

// RequestHook reports the result (status code included) of an authenticated request.
type RequestHook func(r *http.Request, s *Session, status int)

var (
	hookMu      sync.RWMutex
	auditSink   Sink
	requestHook RequestHook
)

// SetAuditSink sets the Sink to which authentication events are sent.
func SetAuditSink(s Sink) {
	hookMu.Lock()
	defer hookMu.Unlock()
	auditSink = s
}

// SetRequestHook sets the request-level audit hook.
func SetRequestHook(h RequestHook) {
	hookMu.Lock()
	defer hookMu.Unlock()
	requestHook = h
}

func emit(ctx context.Context, e Event) {
	hookMu.RLock()
	s := auditSink
	hookMu.RUnlock()
	if s != nil {
		s(ctx, e)
	}
}

// Emit is an exported helper for sending events from the upper layers too.
func Emit(ctx context.Context, e Event) { emit(ctx, e) }

func callRequestHook(r *http.Request, s *Session, status int) {
	hookMu.RLock()
	h := requestHook
	hookMu.RUnlock()
	if h != nil {
		h(r, s, status)
	}
}

// auditMark carries whether the request's general self-audit record will be written. The middleware creates a new mark for every authenticated request
// and puts it in the context; the handler sees the same mark, and the hook reads it when the request ends. It does not depend on a value the client sends
// (e.g. X-Request-ID): another request cannot suppress this request's record.
type auditMark struct{ quiet atomic.Bool }

type auditMarkKey struct{}

// ContextWithAuditMark puts a new request mark in the context (middleware and tests).
func ContextWithAuditMark(ctx context.Context) context.Context {
	return context.WithValue(ctx, auditMarkKey{}, &auditMark{})
}

// SuppressRequestAudit turns off the general self-audit record of this request (the handler wrote the detailed record itself or the request is deliberately
// unrecorded). It returns false if the request has no mark; the general record is not written for that request anyway. A value sent by the client
// (X-Request-ID) must never be made a suppression key (SEC-02 #10).
func SuppressRequestAudit(r *http.Request) bool {
	m, ok := r.Context().Value(auditMarkKey{}).(*auditMark)
	if !ok || m == nil {
		return false
	}
	m.quiet.Store(true)
	return true
}

// RequestAuditSuppressed: whether the request's general self-audit record was turned off.
func RequestAuditSuppressed(r *http.Request) bool {
	m, ok := r.Context().Value(auditMarkKey{}).(*auditMark)
	return ok && m != nil && m.quiet.Load()
}

// statusRecorder captures the response status code; it is compatible with streaming (SSE, export) through Flush/Unwrap.
type statusRecorder struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (s *statusRecorder) WriteHeader(code int) {
	if !s.wrote {
		s.status = code
		s.wrote = true
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	if !s.wrote {
		s.status = http.StatusOK
		s.wrote = true
	}
	return s.ResponseWriter.Write(b)
}

func (s *statusRecorder) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

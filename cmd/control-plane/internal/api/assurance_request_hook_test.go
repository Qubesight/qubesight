// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/qubesight/control-plane/internal/auth"
)

func hookTestAssurance(t *testing.T) (*Assurance, func() []AuditEvent) {
	t.Helper()
	a := &Assurance{}
	a.Audit = NewAuditService(func() *sql.DB { return nil })
	events := make(chan AuditEvent, 256)
	a.Audit.queue = events
	return a, func() []AuditEvent {
		var out []AuditEvent
		for {
			select {
			case ev := <-events:
				out = append(out, ev)
			default:
				return out
			}
		}
	}
}

// SEC-02 #10: the X-Request-ID the client chooses is not the suppression key. In a request with no mark (a call that did not go through the middleware)
// even if the handler writes a detailed record, the general record of another changing request carrying the same id is not lost.
func TestRequestHook_ClientRequestIDCannotSuppressAnotherRequestsRecord(t *testing.T) {
	a, audited := hookTestAssurance(t)
	sess := &auth.Session{Username: "mallory", Role: auth.RoleAdmin}

	unmarked := httptest.NewRequest(http.MethodPost, "/api/v1/assurance/alerts/ack", nil)
	unmarked.Header.Set("X-Request-ID", "Z")
	unmarked = unmarked.WithContext(auth.ContextWithUser(unmarked.Context(), &auth.User{Username: "mallory", Role: auth.RoleAdmin}))
	a.auditReq(unmarked, AuditCatAlert, "alert_ack", "success", "alert", "1", nil)
	if got := audited(); len(got) != 1 || got[0].Action != "alert_ack" {
		t.Fatalf("the handler's own record: %+v", got)
	}

	victim := httptest.NewRequest(http.MethodPost, "/api/v1/system/vector-config", nil)
	victim.Header.Set("X-Request-ID", "Z")
	victim = victim.WithContext(auth.ContextWithAuditMark(victim.Context()))
	a.requestHook(victim, sess, http.StatusOK)
	got := audited()
	if len(got) != 1 || got[0].HTTPPath != "/api/v1/system/vector-config" || got[0].RequestID != "Z" {
		t.Fatalf("a mutation carrying another request's X-Request-ID must keep its own record: %+v", got)
	}

	// A handler writing a detailed record in its own request suppresses the general record of that request (only it).
	own := httptest.NewRequest(http.MethodPost, "/api/v1/assurance/alerts/ack", nil)
	own.Header.Set("X-Request-ID", "Z")
	own = own.WithContext(auth.ContextWithAuditMark(own.Context()))
	a.auditReq(own, AuditCatAlert, "alert_ack", "success", "alert", "2", nil)
	a.requestHook(own, sess, http.StatusOK)
	if got := audited(); len(got) != 1 || got[0].Action != "alert_ack" {
		t.Fatalf("the handler's request gets exactly its detailed record: %+v", got)
	}
}

// SEC-02 #15: a successful changing request to every configuration path only the administrator can change (ConfigMutationPath)
// passes to the self-audit; the read-only POST list (prefixes or exact paths) cannot swallow any of them.
// configPreviewPaths: admin-only configuration paths that are previews (readOnlyPostPaths), with the reason they write no record.
var configPreviewPaths = map[string]string{
	"/api/v1/assistant/org-instructions/preview": "answers a sample question with the draft instructions and saves nothing; the model call is recorded by the assistant",
}

func TestRequestHook_EveryConfigMutationPathIsAudited(t *testing.T) {
	a, audited := hookTestAssurance(t)
	sess := &auth.Session{Username: "admin", Role: auth.RoleAdmin}
	paths, prefixes := auth.ConfigMutationRoutes()
	if len(paths) == 0 || len(prefixes) == 0 {
		t.Fatal("no config mutation routes")
	}
	all := append([]string{}, paths...)
	for _, p := range prefixes {
		all = append(all, p, p+"/x")
	}
	for _, path := range all {
		if !auth.ConfigMutationPath(path) {
			t.Fatalf("%s is listed but not a config mutation path", path)
		}
		if readOnlyPost(path) {
			// An admin-only preview changes nothing: it is a read (2.0.139 rule: previews and dry runs are not configuration changes).
			// Every such path is named here with the reason; a refused call stays recorded.
			if configPreviewPaths[path] == "" {
				t.Errorf("%s: a configuration path exempt from the trail must be a listed preview (configPreviewPaths)", path)
			}
			req := httptest.NewRequest(http.MethodPost, path, nil)
			req = req.WithContext(auth.ContextWithAuditMark(req.Context()))
			a.requestHook(req, sess, http.StatusOK)
			if got := audited(); len(got) != 0 {
				t.Errorf("%s: a preview is not a configuration change: %+v", path, got)
			}
			a.requestHook(req, sess, http.StatusForbidden)
			if got := audited(); len(got) != 1 {
				t.Errorf("%s: a refused preview stays recorded: %+v", path, got)
			}
			continue
		}
		for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
			req := httptest.NewRequest(method, path, nil)
			req = req.WithContext(auth.ContextWithAuditMark(req.Context()))
			a.requestHook(req, sess, http.StatusOK)
			got := audited()
			if len(got) != 1 || got[0].HTTPPath != path || got[0].Outcome != "success" || got[0].Actor != "admin" {
				t.Errorf("%s %s: a configuration change must leave exactly one self-audit record, got %+v", method, path, got)
			}
		}
	}

	// A POST that is really read-only stays exempt by exact path; neighbouring changing paths are not exempt.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/guardium/health/refresh", nil)
	req = req.WithContext(auth.ContextWithAuditMark(req.Context()))
	a.requestHook(req, sess, http.StatusOK)
	if got := audited(); len(got) != 0 {
		t.Fatalf("the read-only health refresh is not a change: %+v", got)
	}
}

// A refused or failed request is never recorded under the code of the change it names: the trail must not read "deleted" for a
// DELETE the server answered 403 (or 4xx/5xx). The attempted code stays in the details; a success keeps the plain code.
func TestRequestHook_RefusedRequestIsNotRecordedAsTheAction(t *testing.T) {
	a, audited := hookTestAssurance(t)
	sess := &auth.Session{Username: "auditor1", Role: auth.RoleAuditor}
	for _, c := range []struct {
		method string
		status int
		want   string
		out    string
	}{
		{http.MethodDelete, http.StatusForbidden, AuditActionRequestRefused, "denied"},
		{http.MethodDelete, http.StatusUnauthorized, AuditActionRequestRefused, "failure"},
		{http.MethodPost, http.StatusBadRequest, AuditActionRequestFailed, "failure"},
		{http.MethodPut, http.StatusConflict, AuditActionRequestFailed, "failure"},
		{http.MethodPost, http.StatusInternalServerError, AuditActionRequestFailed, "failure"},
		{http.MethodGet, http.StatusForbidden, AuditActionRequestRefused, "denied"},
	} {
		req := httptest.NewRequest(c.method, "/api/v1/person-tickets/tck-12", nil)
		req = req.WithContext(auth.ContextWithAuditMark(req.Context()))
		a.requestHook(req, sess, c.status)
		got := audited()
		if len(got) != 1 {
			t.Fatalf("%s %d: want one record, got %+v", c.method, c.status, got)
		}
		ev := got[0]
		_, plain, _ := classifyRequest(c.method, "/api/v1/person-tickets/tck-12")
		if ev.Action != c.want || ev.Outcome != c.out || ev.Details["attempted_action"] != plain || ev.HTTPStatus != c.status {
			t.Errorf("%s %d: got action=%q outcome=%q attempted=%v status=%d", c.method, c.status, ev.Action, ev.Outcome, ev.Details["attempted_action"], ev.HTTPStatus)
		}
	}
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/person-tickets/tck-12", nil)
	req = req.WithContext(auth.ContextWithAuditMark(req.Context()))
	a.requestHook(req, &auth.Session{Username: "admin", Role: auth.RoleAdmin}, http.StatusOK)
	if got := audited(); len(got) != 1 || got[0].Action != "delete_person_tickets_tck_12" || got[0].Details["attempted_action"] != nil {
		t.Fatalf("a completed request keeps its own code: %+v", got)
	}
}

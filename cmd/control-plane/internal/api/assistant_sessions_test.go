// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"

	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/auth"
)

func TestAuditQuestionTextMasksValues(t *testing.T) {
	got := auditQuestionText(`Dün PRODDB1'de ahmet'in 'Gizli123' parolasıyla "x@y" ne yaptı? kart 4111111111111111, mail ali.veli@ornek.com, son 24 saat`)
	for _, bad := range []string{"Gizli123", "4111111111111111", "ali.veli@ornek.com"} {
		if strings.Contains(got, bad) {
			t.Fatalf("%q not masked: %s", bad, got)
		}
	}
	for _, keep := range []string{"PRODDB1'de ahmet'in", "ne yaptı", "son 24 saat", "'?'"} {
		if !strings.Contains(got, keep) {
			t.Fatalf("%q lost: %s", keep, got)
		}
	}
	// 2.0.139 D1: digit boundary and encoded e-mail: an ID number behind a \b and adjacent to a letter, an e-mail written as %40 / @.
	got = auditQuestionText(`regex \b10000000146\b kimlik10000000146 mail ali%40ornek.com veya ali\u0040ornek.com`)
	for _, bad := range []string{"10000000146", "ornek.com"} {
		if strings.Contains(got, bad) {
			t.Fatalf("%q not masked: %s", bad, got)
		}
	}
	if long := auditQuestionText(strings.Repeat("ş", 2000)); len(long) > assistantAuditQMax {
		t.Fatalf("not truncated: %d", len(long))
	}
}

func TestSessionHistoryAlternatesAndDropsUnanswered(t *testing.T) {
	msgs := []assistantStoredMessage{
		{Role: "user", Content: "s1"}, {Role: "assistant", Content: "c1"},
		{Role: "user", Content: "s2"}, {Role: "assistant", Content: ""}, // failed turn: the question is dropped too
		{Role: "user", Content: "s3"}, // unanswered (the connection dropped)
		{Role: "user", Content: "s4"}, {Role: "assistant", Content: "c4"},
	}
	h := sessionHistory(msgs)
	want := []string{"user:s1", "assistant:c1", "user:s4", "assistant:c4"}
	if len(h) != len(want) {
		t.Fatalf("history = %+v", h)
	}
	for i, m := range h {
		if m.Role+":"+m.Content != want[i] {
			t.Fatalf("history[%d] = %+v", i, m)
		}
	}
	var many []assistantStoredMessage
	for i := 0; i < 40; i++ {
		many = append(many, assistantStoredMessage{Role: "user", Content: "q"}, assistantStoredMessage{Role: "assistant", Content: "a"})
	}
	if h := sessionHistory(many); len(h) != assistantHistoryTurns || h[0].Role != "user" {
		t.Fatalf("bounded history = %d %s", len(h), h[0].Role)
	}
	if got := sessionTitle(strings.Repeat("soru ", 40)); len([]rune(got)) > assistantTitleMax || !strings.HasSuffix(got, "…") {
		t.Fatalf("title = %q", got)
	}
}

func TestAssistantSessionSelfServiceDecision(t *testing.T) {
	for _, role := range []auth.Role{auth.RoleAdmin, auth.RoleAnalyst, auth.RoleDBA, auth.RoleAuditor} {
		if d := auth.Decide(role, nil, http.MethodDelete, "/api/v1/assistant/sessions/abc", auth.SoDPolicy{}); !d.Allowed {
			t.Fatalf("%s cannot delete own session: %s", role, d.Message)
		}
	}
}

func sessDo(t *testing.T, mux http.Handler, u *auth.User, method, path, body string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req = req.WithContext(auth.ContextWithUser(req.Context(), u))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec, out
}

func auditActions(t *testing.T, a *Assurance, action string) []AuditEvent {
	t.Helper()
	_ = a.Audit.Flush(context.Background())
	evs, _, err := a.Audit.List(context.Background(), AuditFilter{Actions: []string{action}, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	return evs
}

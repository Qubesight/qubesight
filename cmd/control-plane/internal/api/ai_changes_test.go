// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"

	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/capabilities"
	"github.com/qubesight/control-plane/internal/llm"
	"github.com/qubesight/control-plane/internal/testutil"
)

// aiChangeEnv: real PostgreSQL (migration 071) + fakes of the target endpoints (the permission decision is still auth.Decide). writes counts the applied write requests.
type aiChangeEnv struct {
	a      *Assurance
	mux    *http.ServeMux
	pg     *sql.DB
	mu     sync.Mutex
	writes []string
	bodies []map[string]any
}

func newAIChangeEnv(t *testing.T) *aiChangeEnv {
	t.Helper()
	capabilities.SetLicenseCheck(func() bool { return true })
	t.Cleanup(func() { capabilities.SetLicenseCheck(nil) })
	pg := testutil.Postgres(t)
	gm := &GuardiumManager{}
	gm.SetDB(pg)
	env := &aiChangeEnv{pg: pg, mux: http.NewServeMux()}
	env.a = &Assurance{GM: gm, Audit: NewAuditService(func() *sql.DB { return pg }), Assistant: &AssistantService{}}
	rec := func(w http.ResponseWriter, r *http.Request, out map[string]any) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		env.mu.Lock()
		env.writes = append(env.writes, r.Method+" "+r.URL.Path)
		env.bodies = append(env.bodies, body)
		env.mu.Unlock()
		writeJSON(w, http.StatusCreated, out)
	}
	env.mux.HandleFunc("GET /api/v1/assurance/alert-rules", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"rules": []any{map[string]any{"id": "rule-1", "name": "Mevcut", "kind": "security_detection", "enabled": true,
			"severity": "high", "params": map[string]any{"detector": "sqli_data", "threshold": 1, "max_event_age_hours": 72}, "channel_ids": []any{"ch-a"}}}})
	})
	env.mux.HandleFunc("GET /api/v1/assurance/notifications/channels", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"channels": []any{map[string]any{"id": "ch-a", "name": "Mail", "type": "email"}, map[string]any{"id": "ch-b", "name": "Syslog", "type": "syslog"}}})
	})
	env.mux.HandleFunc("POST /api/v1/assurance/alert-rules", func(w http.ResponseWriter, r *http.Request) { rec(w, r, map[string]any{"id": "rule-new"}) })
	env.mux.HandleFunc("PUT /api/v1/assurance/alert-rules/{id}", func(w http.ResponseWriter, r *http.Request) { rec(w, r, map[string]any{"id": r.PathValue("id")}) })
	env.mux.HandleFunc("POST /api/v1/system/reports/create", func(w http.ResponseWriter, r *http.Request) {
		rec(w, r, map[string]any{"report": map[string]any{"name": "AI test – rapor"}})
	})
	env.mux.HandleFunc("POST /api/v1/reports/deliveries", func(w http.ResponseWriter, r *http.Request) {
		rec(w, r, map[string]any{"delivery": map[string]any{"id": 7}})
	})
	return env
}

func (env *aiChangeEnv) call(u *auth.User, sess *auth.Session) *mcpCall {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/analysis/chat", nil)
	ctx := auth.ContextWithUser(req.Context(), u)
	if sess != nil {
		ctx = auth.ContextWithSession(ctx, sess)
	}
	return &mcpCall{a: env.a, mux: env.mux, r: req.WithContext(ctx), user: u}
}

func (env *aiChangeEnv) tool(name string) *aiWriteTool {
	for _, t := range env.a.aiWriteTools() {
		if t.Name == name {
			tt := t
			return &tt
		}
	}
	return nil
}

func (env *aiChangeEnv) writeCount() int {
	env.mu.Lock()
	defer env.mu.Unlock()
	return len(env.writes)
}

var (
	aiAdmin   = &auth.User{ID: "u-admin", Username: "yonetici", Role: auth.RoleAdmin}
	aiAdmin2  = &auth.User{ID: "u-admin2", Username: "baska", Role: auth.RoleAdmin}
	aiAuditor = &auth.User{ID: "u-aud", Username: "denetci", Role: auth.RoleAuditor}
)

func TestAIChangeProposeConfirmReplayAndPayloadBinding(t *testing.T) {
	env := newAIChangeEnv(t)
	ctx := context.Background()
	c := env.call(aiAdmin, nil)
	p, err := env.a.proposeChange(ctx, c, env.tool("create_alert_rule"), map[string]any{"name": "AI test – SQLi", "kind": "security_detection",
		"params": map[string]any{"detector": "sqli_any", "threshold": 1}, "channel_ids": []any{"ch-b"}}, aiChangeViaChat, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(p.Token, "qsc_") || p.PayloadHash == "" || p.Summary.Action != "create" || env.writeCount() != 0 {
		t.Fatalf("proposal = %+v writes=%d", p, env.writeCount())
	}
	// Another user cannot approve.
	if _, err := env.a.decideChange(ctx, env.call(aiAdmin2, nil), p.Token, p.PayloadHash, aiChangeViaChat, "", true); err == nil || !strings.Contains(err.Error(), "another user") {
		t.Fatalf("foreign confirm = %v", err)
	}
	// If the displayed content differs (the digest does not match) it is not applied.
	if _, err := env.a.decideChange(ctx, c, p.Token, strings.Repeat("0", 64), aiChangeViaChat, "", true); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("changed payload = %v", err)
	}
	// The same token does not pass from the MCP channel.
	if _, err := env.a.decideChange(ctx, c, p.Token, p.PayloadHash, aiChangeViaMCP, "abc", true); err == nil {
		t.Fatal("chat proposal confirmed over MCP")
	}
	if env.writeCount() != 0 {
		t.Fatalf("nothing may be written before a valid confirm: %v", env.writes)
	}
	res, err := env.a.decideChange(ctx, c, p.Token, p.PayloadHash, aiChangeViaChat, "", true)
	if err != nil || res.Status != "applied" || res.ObjectID != "rule-new" || !strings.Contains(res.Link, "rule-new") {
		t.Fatalf("apply = %+v %v", res, err)
	}
	if env.writeCount() != 1 || env.writes[0] != "POST /api/v1/assurance/alert-rules" {
		t.Fatalf("writes = %v", env.writes)
	}
	b := env.bodies[0]
	if b["name"] != "AI test – SQLi" || b["kind"] != "security_detection" || b["params"].(map[string]any)["detector"] != "sqli_any" || len(b["channel_ids"].([]any)) != 1 {
		t.Fatalf("body = %v", b)
	}
	// Repeat: single use.
	if _, err := env.a.decideChange(ctx, c, p.Token, p.PayloadHash, aiChangeViaChat, "", true); err == nil || !strings.Contains(err.Error(), "already") {
		t.Fatalf("replay = %v", err)
	}
	if env.writeCount() != 1 {
		t.Fatal("replay wrote again")
	}
	// A proposal that has expired.
	p2, err := env.a.proposeChange(ctx, c, env.tool("create_saved_report"), map[string]any{"name": "AI test – rapor", "base_report": "SQL Aktivitesi (Tümü)",
		"params": map[string]any{"DB_USER": "QS_ATA_WEB"}, "time_range": "7d"}, aiChangeViaChat, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.pg.Exec(`UPDATE ai_change_proposals SET expires_at = NOW() - INTERVAL '1 minute' WHERE id = $1`, p2.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.a.decideChange(ctx, c, p2.Token, p2.PayloadHash, aiChangeViaChat, "", true); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("expired = %v", err)
	}
	// Cancel: not applied, cannot be approved afterwards.
	p3, _ := env.a.proposeChange(ctx, c, env.tool("create_saved_report"), map[string]any{"name": "AI test – rapor 2", "base_report": "SQL Aktivitesi (Tümü)"}, aiChangeViaChat, "")
	if r, err := env.a.decideChange(ctx, c, p3.Token, "", aiChangeViaChat, "", false); err != nil || r.Status != "cancelled" {
		t.Fatalf("cancel = %+v %v", r, err)
	}
	if _, err := env.a.decideChange(ctx, c, p3.Token, "", aiChangeViaChat, "", true); err == nil {
		t.Fatal("cancelled proposal applied")
	}
	if env.writeCount() != 1 {
		t.Fatalf("writes = %v", env.writes)
	}
	// The token is not stored, only its digest.
	var n int
	_ = env.pg.QueryRow(`SELECT count(*) FROM ai_change_proposals WHERE token_hash = $1 OR payload::text LIKE '%qsc_%'`, p.Token).Scan(&n)
	if n != 0 {
		t.Fatal("token stored in clear")
	}
}

func TestAIChangeRBACAuditorDenied(t *testing.T) {
	env := newAIChangeEnv(t)
	ctx := context.Background()
	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{"create_alert_rule", map[string]any{"name": "x", "kind": "security_detection", "params": map[string]any{"detector": "sqli_data"}}},
		{"update_alert_rule", map[string]any{"rule_id": "rule-1", "enabled": false}},
		{"create_saved_report", map[string]any{"name": "x", "base_report": "SQL Aktivitesi (Tümü)"}},
	} {
		_, err := env.a.proposeChange(ctx, env.call(aiAuditor, nil), env.tool(tc.tool), tc.args, aiChangeViaChat, "")
		if err == nil || !strings.Contains(err.Error(), "not allowed") {
			t.Fatalf("%s: auditor proposal = %v", tc.tool, err)
		}
	}
	if env.writeCount() != 0 {
		t.Fatal("auditor wrote")
	}
	var n int
	_ = env.pg.QueryRow(`SELECT count(*) FROM ai_change_proposals`).Scan(&n)
	if n != 0 {
		t.Fatalf("auditor proposals stored: %d", n)
	}
}

func TestAIChangeUpdateNeverRemovesAndNoDeleteReachable(t *testing.T) {
	env := newAIChangeEnv(t)
	ctx := context.Background()
	c := env.call(aiAdmin, nil)
	p, err := env.a.proposeChange(ctx, c, env.tool("update_alert_rule"), map[string]any{"rule_id": "rule-1", "params": map[string]any{"threshold": 3},
		"add_channel_ids": []any{"ch-b"}, "enabled": false}, aiChangeViaChat, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.a.decideChange(ctx, c, p.Token, p.PayloadHash, aiChangeViaChat, "", true); err != nil {
		t.Fatal(err)
	}
	b := env.bodies[0]
	params := b["params"].(map[string]any)
	if params["detector"] != "sqli_data" || params["threshold"].(float64) != 3 || params["max_event_age_hours"].(float64) != 72 {
		t.Fatalf("params must be merged, not replaced: %v", params)
	}
	if ch := b["channel_ids"].([]any); len(ch) != 2 || ch[0] != "ch-a" || ch[1] != "ch-b" {
		t.Fatalf("channels must be added, never dropped: %v", ch)
	}
	if _, ok := b["mail_recipients"]; ok {
		t.Fatal("recipients must not be touched")
	}
	if env.writes[0] != "PUT /api/v1/assurance/alert-rules/rule-1" || b["enabled"] != false {
		t.Fatalf("write = %v %v", env.writes, b)
	}
	// An unknown channel (no credential/channel creation) and an update without changes are rejected.
	if _, err := env.a.proposeChange(ctx, c, env.tool("update_alert_rule"), map[string]any{"rule_id": "rule-1", "add_channel_ids": []any{"new-smtp"}}, aiChangeViaChat, ""); err == nil {
		t.Fatal("unknown channel accepted")
	}
	if _, err := env.a.proposeChange(ctx, c, env.tool("update_alert_rule"), map[string]any{"rule_id": "rule-1", "enabled": true}, aiChangeViaChat, ""); err == nil {
		t.Fatal("no-op change accepted")
	}
	// No tool produces a DELETE or full-list-replacing endpoint.
	for _, wt := range env.a.aiWriteTools() {
		if strings.Contains(wt.Name, "delete") || strings.Contains(wt.Name, "remove") {
			t.Fatalf("delete tool %s", wt.Name)
		}
	}
	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{"create_alert_rule", map[string]any{"name": "x", "kind": "login_burst"}},
		{"update_alert_rule", map[string]any{"rule_id": "rule-1", "name": "y"}},
		{"create_saved_report", map[string]any{"name": "x", "base_report": "b"}},
		{"create_report_delivery", map[string]any{"name": "x", "report_name": "b", "window": "last_24h", "schedule": map[string]any{"kind": "daily", "hour": 7},
			"recipients": []any{"secops@lab.test"}}},
	} {
		ch, err := env.tool(tc.tool).plan(ctx, c, tc.args)
		if err != nil {
			t.Fatalf("%s: %v", tc.tool, err)
		}
		if ch.Method == http.MethodDelete || ch.Path == "/api/v1/system/reports" {
			t.Fatalf("%s reaches %s %s", tc.tool, ch.Method, ch.Path)
		}
		if tc.tool == "create_report_delivery" && ch.Body.(map[string]any)["enabled"] != false {
			t.Fatal("deliveries must be created disabled by default")
		}
	}
	for _, tl := range append(env.a.allReadTools(), env.a.mcpWriteTools()...) {
		if strings.Contains(tl.Name, "delete") {
			t.Fatalf("delete tool %s", tl.Name)
		}
	}
}

func TestAIChangeChatNeverSelfConfirms(t *testing.T) {
	env := newAIChangeEnv(t)
	prov := &fakeChatLLM{replies: []string{
		step("call_tools", [][2]string{{"create_alert_rule", `{"name":"AI test – SQLi","kind":"security_detection","params":{"detector":"sqli_any"}}`}}, ""),
		step("answer", nil, "Kural önerildi; onay kartından uygulayın."),
	}}
	chatAvailabilityHook = func() (chatAvailability, *llmProvider, llm.Provider) {
		return chatAvailability{Available: true, Enterprise: true, Provider: "Fake"}, &llmProvider{Name: "Fake", Kind: llm.Anthropic, Model: "fake"}, prov
	}
	t.Cleanup(func() { chatAvailabilityHook = nil })
	env.a.RegisterChatRoutes(env.mux, capabilities.DefaultRegistry())
	rec := chatDo(t, env.mux, aiAdmin, `{"messages":[{"role":"user","content":"SQLi için kural oluştur"}]}`, "text/event-stream")
	body := rec.Body.String()
	if !strings.Contains(body, "event: proposal") || !strings.Contains(body, `"confirmation_token":"qsc_`) {
		t.Fatalf("stream = %s", body)
	}
	if env.writeCount() != 0 {
		t.Fatal("chat applied without confirmation")
	}
	// The tool result sent to the model carries no token; there is also no approval tool the model could use.
	toolMsg := prov.reqs[1].Messages[2].Content
	if strings.Contains(toolMsg, "qsc_") || !strings.Contains(toolMsg, "proposed_waiting_for_user_confirmation") {
		t.Fatalf("tool result to model = %s", toolMsg)
	}
	if strings.Contains(string(chatStepSchema(nil)), "confirm") || strings.Contains(prov.reqs[0].System, "confirm_change") {
		t.Fatal("the model must not have a confirm tool")
	}
	i := strings.Index(body, `"confirmation_token":"`) + len(`"confirmation_token":"`)
	tok := body[i : i+strings.Index(body[i:], `"`)]
	j := strings.Index(body, `"payload_hash":"`) + len(`"payload_hash":"`)
	hash := body[j : j+strings.Index(body[j:], `"`)]
	confirm := func(u *auth.User, sess *auth.Session, b string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/analysis/chat/confirm", strings.NewReader(b))
		ctx := auth.ContextWithUser(req.Context(), u)
		if sess != nil {
			ctx = auth.ContextWithSession(ctx, sess)
		}
		rr := httptest.NewRecorder()
		env.mux.ServeHTTP(rr, req.WithContext(ctx))
		return rr
	}
	if rr := confirm(aiAdmin, &auth.Session{AuthMethod: "api_key", ID: "apikey-bbbbbbbbbbbb"}, `{"token":"`+tok+`","payload_hash":"`+hash+`","action":"apply"}`); rr.Code != http.StatusForbidden {
		t.Fatalf("api key confirm = %d", rr.Code)
	}
	if rr := confirm(aiAdmin, nil, `{"token":"`+tok+`","payload_hash":"`+hash+`","action":"apply"}`); rr.Code != 200 || !strings.Contains(rr.Body.String(), `"status":"applied"`) {
		t.Fatalf("confirm = %d %s", rr.Code, rr.Body.String())
	}
	if rr := confirm(aiAdmin, nil, `{"token":"`+tok+`","payload_hash":"`+hash+`","action":"apply"}`); rr.Code != http.StatusConflict {
		t.Fatalf("replay = %d", rr.Code)
	}
	if env.writeCount() != 1 {
		t.Fatalf("writes = %v", env.writes)
	}
	_ = uuid.New
	_ = time.Now
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/capabilities"
	"github.com/qubesight/control-plane/internal/testutil"
)

// explainModel: an OpenAI-compatible fake model server; returns a valid alarm explanation to every request and records the prompt bodies.
type explainModel struct {
	srv   *httptest.Server
	hits  atomic.Int32
	mu    sync.Mutex
	users []string // user message (the facts sent to the model)
}

func newExplainModel(t *testing.T) *explainModel {
	m := &explainModel{}
	m.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			w.WriteHeader(200)
			return
		}
		b, _ := io.ReadAll(r.Body)
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.Unmarshal(b, &req)
		m.mu.Lock()
		for _, msg := range req.Messages {
			if msg.Role == "user" {
				m.users = append(m.users, msg.Content)
			}
		}
		m.mu.Unlock()
		m.hits.Add(1)
		content, _ := json.Marshal(map[string]any{
			"summary":        "ali@example.com hesabı HR.SALARY tablosunda DELETE çalıştırdı.",
			"why_it_matters": "Hassas tablodan veri silinmesi denetim izini etkiler.",
			"next_steps":     []string{"Silmeyi yapan kişiye sorun.", "Değişiklik kaydını kontrol edin."},
		})
		out, _ := json.Marshal(map[string]any{"model": "m", "choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "content": string(content)},
			"finish_reason": "stop"}}, "usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 10}})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(out)
	}))
	t.Cleanup(m.srv.Close)
	return m
}

type prefillEnv struct {
	pg    *sql.DB
	a     *Assurance
	local *explainModel
	ext   *explainModel
	mux   *http.ServeMux
}

func newPrefillEnv(t *testing.T) *prefillEnv {
	t.Helper()
	t.Setenv("GUARDIUM_SECRET_KEY", "explain-prefill-test-secret")
	capabilities.SetLicenseCheck(func() bool { return true })
	t.Cleanup(func() { capabilities.SetLicenseCheck(nil) })
	pg := testutil.Postgres(t)
	gm := &GuardiumManager{}
	gm.SetDB(pg)
	a := &Assurance{GM: gm, Audit: NewAuditService(func() *sql.DB { return pg })}
	a.Alerts = NewAlertEngine(gm, nil, a.Audit, nil)
	a.Assistant = NewAssistantService(a)
	e := &prefillEnv{pg: pg, a: a, local: newExplainModel(t), ext: newExplainModel(t)}
	a.Assistant.envURL = e.local.srv.URL
	a.Assistant.watchEvery = time.Hour
	a.ExplainPrefill = newExplainPrefill(a)
	e.mux = http.NewServeMux()
	a.RegisterAlertExplainRoutes(e.mux, capabilities.DefaultRegistry())
	if _, err := pg.Exec(`INSERT INTO alert_rules (id, name, category, kind, severity) VALUES ('r-objop', 'DELETE on sensitive', 'data_activity', 'object_op', 'high'),
		('r-disk', 'Disk', 'platform', 'health_disk', 'high')`); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *prefillEnv) alert(t *testing.T, rule, fp, sev string, count int) int64 {
	t.Helper()
	ev, _ := json.Marshal(map[string]any{"user": "ali@example.com", "asset": "hrdb01", "object": "HR.SALARY", "operation": "DELETE",
		"sample_sql": "DELETE FROM hr.salary WHERE note = 'SECRET-LIT-42'"})
	var id int64
	if err := e.pg.QueryRow(`INSERT INTO alerts (rule_id, rule_name, category, fingerprint, severity, title, summary, evidence, event_count, status, first_seen, last_seen)
		VALUES ($1, 'DELETE on sensitive', 'data_activity', $2, $3, 'DELETE on HR.SALARY', 'ali@example.com deleted rows', $4::jsonb, $5, 'open', NOW(), NOW()) RETURNING id`,
		rule, fp, sev, string(ev), count).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func (e *prefillEnv) call(t *testing.T, method, path string, body any, role auth.Role) *httptest.ResponseRecorder {
	t.Helper()
	var rd io.Reader = bytes.NewReader(nil)
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, path, rd)
	req = req.WithContext(auth.ContextWithAuditMark(auth.ContextWithUser(req.Context(), &auth.User{Username: "alex", Role: role})))
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	return rec
}

func (e *prefillEnv) stored(t *testing.T) int {
	t.Helper()
	var n int
	if err := e.pg.QueryRow(`SELECT count(*) FROM system_settings WHERE key LIKE 'alert_explain/%'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (e *prefillEnv) put(t *testing.T, body map[string]any) {
	t.Helper()
	if rec := e.call(t, "PUT", "/api/v1/assurance/alerts/explain-prefill", body, auth.RoleAdmin); rec.Code != 200 {
		t.Fatalf("ayar: %d %s", rec.Code, rec.Body)
	}
}

func TestExplainPrefillOffByDefaultAndRoles(t *testing.T) {
	e := newPrefillEnv(t)
	ctx := context.Background()
	e.alert(t, "r-objop", "fp1", "high", 2)
	if st := e.a.ExplainPrefill.Settings(ctx); st.Enabled || st.Engine != "local" {
		t.Fatalf("varsayılan kapalı + yerel olmalı: %+v", st)
	}
	for i := 0; i < 3; i++ {
		if err := e.a.ExplainPrefill.Tick(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if e.local.hits.Load() != 0 || e.ext.hits.Load() != 0 || e.stored(t) != 0 {
		t.Fatalf("kapalıyken model çağrıldı ya da kayıt yazıldı: %d %d %d", e.local.hits.Load(), e.ext.hits.Load(), e.stored(t))
	}
	// Roles: readers see, only the administrator changes; an invalid value gives a bilingual 400.
	if rec := e.call(t, "GET", "/api/v1/assurance/alerts/explain-prefill", nil, auth.RoleAuditor); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"enabled":false`) {
		t.Fatalf("denetçi okuma: %d %s", rec.Code, rec.Body)
	}
	for _, r := range []auth.Role{auth.RoleAnalyst, auth.RoleDBA, auth.RoleAuditor} {
		if rec := e.call(t, "PUT", "/api/v1/assurance/alerts/explain-prefill", map[string]any{"enabled": true}, r); rec.Code != http.StatusForbidden {
			t.Fatalf("%s değiştiremez: %d", r, rec.Code)
		}
	}
	rec := e.call(t, "PUT", "/api/v1/assurance/alerts/explain-prefill", map[string]any{"enabled": true, "engine": "cloud", "max_per_hour": 5, "max_queue": 1, "regrow_pct": 50, "min_severity": "high"}, auth.RoleAdmin)
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "engine must be") || !strings.Contains(rec.Body.String(), "motor") {
		t.Fatalf("geçersiz motor: %d %s", rec.Code, rec.Body)
	}
}

func TestExplainStaleRule(t *testing.T) {
	cases := []struct {
		basis, now int64
		pct        int
		want       bool
	}{{2, 2, 50, false}, {2, 6, 50, false}, {2, 7, 50, true}, {100, 149, 50, false}, {100, 150, 50, true}, {100, 90, 50, false}}
	for _, c := range cases {
		if got := explainStale(c.basis, c.now, c.pct); got != c.want {
			t.Errorf("stale(%d,%d,%d)=%v", c.basis, c.now, c.pct, got)
		}
	}
	p := defaultExplainPrefill()
	if !p.matches("object_op", "medium") || p.matches("object_op", "low") || p.matches("health_disk", "critical") {
		t.Fatal("varsayılan eşleşme")
	}
	p.Kinds = []string{"health_disk"}
	if !p.matches("health_disk", "high") || p.matches("object_op", "high") {
		t.Fatal("seçili tür eşleşmesi")
	}
}

// Prefill runs at background priority: a running preparation is cut for an incoming user request (the user gets an answer within 1 s).
func TestExplainPrefillYieldsToUser(t *testing.T) {
	e := newPrefillEnv(t)
	ctx := context.Background()
	slow := newSlowBgLlama(t)
	e.a.Assistant.envURL = slow.srv.URL
	ev, _ := json.Marshal(map[string]any{"user": "u1", "object": "HR.SALARY", "operation": "DELETE"})
	if _, err := e.pg.Exec(`INSERT INTO alerts (rule_id, rule_name, category, fingerprint, severity, title, summary, evidence, event_count, status)
		VALUES ('r-objop', 'x', 'data_activity', 'fp-bg', 'high', 'BG-JOB delete', 's', $1::jsonb, 1, 'open')`, string(ev)); err != nil {
		t.Fatal(err)
	}
	e.put(t, map[string]any{"enabled": true, "engine": "local", "min_severity": "medium", "max_per_hour": 5, "max_queue": 1, "regrow_pct": 50, "langs": []string{"tr"}})
	done := make(chan struct{})
	go func() { _ = e.a.ExplainPrefill.Tick(ctx); close(done) }()
	waitCond(t, func() bool { return slow.bgSeen.Load() == 1 })
	start := time.Now()
	if _, _, err := e.a.Assistant.completeWith(ctx, reqWith("user question"), nil, true); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("kullanıcı ön hazırlığın arkasında %v bekledi", d)
	}
	<-done
	if e.a.Assistant.lq.preemptCount() != 1 {
		t.Fatalf("ön hazırlık kesilmedi: %d", e.a.Assistant.lq.preemptCount())
	}
}

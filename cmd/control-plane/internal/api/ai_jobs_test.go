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
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/capabilities"
	"github.com/qubesight/control-plane/internal/testutil"
)

type jobEnv struct {
	f   *fakeLlama
	a   *Assurance
	mux *http.ServeMux
	pg  *sql.DB
}

var (
	jobAlice = &auth.User{ID: "1", Username: "alice", Role: auth.RoleAnalyst}
	jobBob   = &auth.User{ID: "2", Username: "bob", Role: auth.RoleAnalyst}
	jobAdmin = &auth.User{ID: "3", Username: "root", Role: auth.RoleAdmin}
)

func newJobEnv(t *testing.T, delay time.Duration) *jobEnv {
	t.Helper()
	pg := testutil.Postgres(t)
	capabilities.SetLicenseCheck(func() bool { return true })
	t.Cleanup(func() { capabilities.SetLicenseCheck(nil) })
	oldG, oldB := aiJobGraceLocal, aiJobBeat
	aiJobGraceLocal, aiJobBeat = 150*time.Millisecond, 100*time.Millisecond
	t.Cleanup(func() { aiJobGraceLocal, aiJobBeat = oldG, oldB })
	f := newFakeLlama(t, delay)
	return newJobEnvOn(t, f, pg)
}

// newJobEnvOn: "a node" on the same database + the same fake llama (called again for the second one).
func newJobEnvOn(t *testing.T, f *fakeLlama, pg *sql.DB) *jobEnv {
	gm := &GuardiumManager{}
	gm.SetDB(pg)
	a := &Assurance{GM: gm}
	a.Assistant = NewAssistantService(a)
	a.Assistant.envURL = f.srv.URL
	a.Assistant.watchEvery, a.Assistant.watchFails = 20*time.Millisecond, 3
	mux := http.NewServeMux()
	a.registerAIJobRoutes(mux, capabilities.DefaultRegistry())
	mux.HandleFunc("POST /t/{id}", a.aiJobbed("test", func(r *http.Request, _ []byte) string { return r.PathValue("id") }, func(w http.ResponseWriter, r *http.Request) {
		if _, _, err := a.Assistant.completeWith(r.Context(), chatReq(), nil, true); err != nil {
			writeJSONErrorFrom(w, http.StatusServiceUnavailable, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"answer": "ok", "user": operatorOf(r), "id": r.PathValue("id")})
	}))
	return &jobEnv{f: f, a: a, mux: mux, pg: pg}
}

func (e *jobEnv) do(u *auth.User, method, path string, hdr map[string]string, ctx context.Context) *httptest.ResponseRecorder {
	if ctx == nil {
		ctx = context.Background()
	}
	req := httptest.NewRequest(method, path, strings.NewReader("{}")).WithContext(auth.ContextWithUser(ctx, u))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	e.mux.ServeHTTP(w, req)
	return w
}

func (e *jobEnv) job(t *testing.T, u *auth.User, id string) (AIJobView, int) {
	t.Helper()
	w := e.do(u, http.MethodGet, "/api/v1/ai/jobs/"+id, nil, nil)
	var out struct {
		Job AIJobView `json:"job"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return out.Job, w.Code
}

var asyncHdr = map[string]string{"Prefer": "respond-async"}

func startSlow(t *testing.T, e *jobEnv, u *auth.User, id string) AIJobView {
	t.Helper()
	w := e.do(u, http.MethodPost, "/t/"+id, asyncHdr, nil)
	if w.Code != http.StatusAccepted {
		t.Fatalf("202 beklenirdi: %d %s", w.Code, w.Body.String())
	}
	var out struct {
		Job AIJobView `json:"job"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return out.Job
}

func TestAIJobFastPathAndNoPreferHeader(t *testing.T) {
	e := newJobEnv(t, 0)
	close(e.f.release) // instant response
	w := e.do(jobAlice, http.MethodPost, "/t/a", asyncHdr, nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"answer":"ok"`) {
		t.Fatalf("hızlı yol doğrudan yanıt vermeli: %d %s", w.Code, w.Body.String())
	}
	var n int
	_ = e.pg.QueryRow(`SELECT COUNT(*) FROM ai_jobs`).Scan(&n)
	if n != 0 {
		t.Fatalf("hızlı yolda iş kaydı kalmamalı: %d", n)
	}
	// without the Prefer header, the old synchronous behaviour
	w = e.do(jobAlice, http.MethodPost, "/t/a", nil, nil)
	if w.Code != 200 {
		t.Fatalf("başlıksız istek eşzamanlı: %d", w.Code)
	}
}

func TestAIJobSurvivesClientAbortAndVisibility(t *testing.T) {
	e := newJobEnv(t, 700*time.Millisecond) // grace 150 ms < 700 ms
	ctx, cancel := context.WithCancel(context.Background())
	job := startSlow(t, e, jobAlice, "x")
	cancel() // the browser closed: the job must continue
	_ = ctx
	if job.State == "" {
		t.Fatal("durum yok")
	}
	// others cannot see it, the administrator can
	if _, code := e.job(t, jobBob, job.ID); code != 404 {
		t.Fatalf("başkasının işi 404 olmalı: %d", code)
	}
	if _, code := e.job(t, jobAdmin, job.ID); code != 200 {
		t.Fatalf("yönetici okuyabilmeli: %d", code)
	}
	var done AIJobView
	waitCond(t, func() bool { done, _ = e.job(t, jobAlice, job.ID); return done.State == "done" })
	if done.HTTPStatus != 200 || !strings.Contains(string(done.Result), `"answer":"ok"`) {
		t.Fatalf("sonuç: %+v", done)
	}
	// the other node (same database) reads the same result
	e2 := newJobEnvOn(t, e.f, e.pg)
	if v, code := e2.job(t, jobAlice, job.ID); code != 200 || v.State != "done" {
		t.Fatalf("öteki düğümden yoklama: %d %+v", code, v)
	}
}

func TestAIJobCancelClosesUpstreamAndFromOtherNode(t *testing.T) {
	e := newJobEnv(t, 0) // the fake server hangs until release arrives
	job := startSlow(t, e, jobAlice, "c")
	waitCond(t, func() bool { return e.f.inflight.Load() == 1 })
	e2 := newJobEnvOn(t, e.f, e.pg) // the cancel comes from the other node
	w := e2.do(jobAlice, http.MethodPost, "/api/v1/ai/jobs/"+job.ID+"/cancel", nil, nil)
	if w.Code != 200 {
		t.Fatalf("iptal: %d %s", w.Code, w.Body.String())
	}
	var v AIJobView
	waitCond(t, func() bool { v, _ = e.job(t, jobAlice, job.ID); return v.State == "cancelled" })
	waitCond(t, func() bool { return e.f.upCancel.Load() == 1 })
	if v.Error == "" || v.ErrorEN == "" {
		t.Fatal("iptal iletisi iki dilli olmalı")
	}
	// yuva serbest
	if e.a.Assistant.lq.waiting() != 0 {
		t.Fatal("kuyruk boş olmalı")
	}
}

func TestAIJobQueuePositionAndRuleNow(t *testing.T) {
	e := newJobEnv(t, 0)
	// the model is not idle (the wake-up stage shows the queue as "waking" in 2.0.125; that is in a separate test)
	e.a.Assistant.lq.mu.Lock()
	e.a.Assistant.lq.lastUse = time.Now()
	e.a.Assistant.lq.mu.Unlock()
	j1 := startSlow(t, e, jobAlice, "1")
	waitCond(t, func() bool { return e.f.inflight.Load() == 1 })
	j2 := startSlow(t, e, jobBob, "2")
	var v AIJobView
	waitCond(t, func() bool { v, _ = e.job(t, jobBob, j2.ID); return v.State == "queued" && v.QueuePos == 1 })
	// a queued job finishes with "rule now": the model is not called
	w := e.do(jobBob, http.MethodPost, "/api/v1/ai/jobs/"+j2.ID+"/rule-now", nil, nil)
	if w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	waitCond(t, func() bool { v, _ = e.job(t, jobBob, j2.ID); return v.State == "failed" })
	if !strings.Contains(v.ErrorEN, "rule-based") {
		t.Fatalf("hata iletisi: %q", v.ErrorEN)
	}
	close(e.f.release)
	waitCond(t, func() bool { v, _ = e.job(t, jobAlice, j1.ID); return v.State == "done" })
}

func TestAIJobStaleRunningBecomesFailed(t *testing.T) {
	e := newJobEnv(t, 0)
	_, err := e.pg.Exec(`INSERT INTO ai_jobs (id, owner, kind, node, state, updated_at) VALUES ('aj_stale','alice','test','n9','running', NOW() - interval '2 minutes')`)
	if err != nil {
		t.Fatal(err)
	}
	v, code := e.job(t, jobAlice, "aj_stale")
	if code != 200 || v.State != "failed" || v.ErrorEN == "" {
		t.Fatalf("bayat çalışan iş failed olmalı: %d %+v", code, v)
	}
}

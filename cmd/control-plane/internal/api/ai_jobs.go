// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

// AI jobs (2.0.124): on a local model an answer can take long (minutes on a CPU) and this time must not depend on the lifetime of an HTTP request
// (server write time, UI proxy, browser). aiJobbed WRAPS an existing endpoint handler: the request body is
// read, the job runs in a context independent of the request (not cancelled); if it finishes within a short time the response returns directly as before
// (the behaviour is the same with an external provider), if it does not it returns 202 + job id and the UI polls the status. The job state and result are in PostgreSQL
// (ai_jobs, migration 082): in a two-node cluster the poll may land on the other node; a cancel/"rule-based now" request is written to the row, and the node
// running the job reads it within ~2 s. Only clients that send `Prefer: respond-async` (the UI) switch to job mode; other clients
// (scripts, MCP) see the old synchronous behaviour.

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/capabilities"
)

const (
	aiJobStale        = 45 * time.Second
	aiJobMaxResultLen = 8 << 20
)

// Changes in tests.
var (
	aiJobBeat        = 2 * time.Second
	aiJobGraceLocal  = 6 * time.Second
	aiJobGraceExtern = 100 * time.Second
	aiJobGraceWarm   = 50 * time.Millisecond // the model is warming up: no answer can be ready, hand the job over at once
)

type aiJobsMgr struct {
	mu      sync.Mutex
	running map[string]*aiRunning
	once    sync.Once
}

type aiRunning struct {
	cancel    context.CancelFunc
	ctl       *jobCtl
	cancelled bool
}

// AIJobView is the API view of a job.
type AIJobView struct {
	ID         string          `json:"id"`
	Kind       string          `json:"kind"`
	Ref        string          `json:"ref,omitempty"`
	State      string          `json:"state"` // queued | waking | warming | rule | running | done | failed | cancelled
	Local      bool            `json:"local"` // yerel model devrede
	QueuePos   int             `json:"queue_position,omitempty"`
	CreatedAt  time.Time       `json:"created_at"`
	ElapsedSec int             `json:"elapsed_seconds"`
	RunSec     int             `json:"running_seconds,omitempty"`
	HTTPStatus int             `json:"http_status,omitempty"`
	Result     json.RawMessage `json:"result,omitempty"`
	Error      string          `json:"error,omitempty"`
	ErrorEN    string          `json:"error_en,omitempty"`
}

func aiJobActive(state string) bool {
	return state == "queued" || state == "waking" || state == "warming" || state == "rule" || state == "running"
}

// jobRecorder keeps the response written by the wrapped handler.
type jobRecorder struct {
	h      http.Header
	status int
	buf    bytes.Buffer
}

func (r *jobRecorder) Header() http.Header { return r.h }
func (r *jobRecorder) WriteHeader(s int) {
	if r.status == 0 {
		r.status = s
	}
}
func (r *jobRecorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	if r.buf.Len()+len(b) > aiJobMaxResultLen {
		return len(b), nil
	}
	return r.buf.Write(b)
}

func (a *Assurance) aiJobsM() *aiJobsMgr {
	a.jobsMgr.once.Do(func() { a.aiJobsStartup() })
	return &a.jobsMgr
}

// aiJobsStartup: closes the jobs left half-done on this node (the node restarted; the slot is already empty in the new process) and deletes the old ones.
func (a *Assurance) aiJobsStartup() {
	db := a.pg()
	if db == nil {
		return
	}
	log.Printf("[ai-job] job manager started (node %s)", assistantSelfNode())
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, _ = db.ExecContext(ctx, `UPDATE ai_jobs SET state = 'failed', finished_at = NOW(), updated_at = NOW(),
		error = 'düğüm yeniden başlatıldı; işlem yarıda kaldı, yeniden başlatın', error_en = 'the node restarted; the operation was interrupted, start it again'
		WHERE node = $1 AND state IN ('queued','waking','warming','rule','running')`, assistantSelfNode())
	_, _ = db.ExecContext(ctx, `DELETE FROM ai_jobs WHERE created_at < NOW() - $1::interval`, "24 hours")
}

// aiJobbed wraps the handler with the job mechanism. kind: the job type; ref: a free key derived from the request (the UI finds "the job running for this ticket/alarm").
func (a *Assurance) aiJobbed(kind string, refOf func(r *http.Request, body []byte) string, inner http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		m := a.aiJobsM()
		db := a.pg()
		if db == nil || !strings.Contains(strings.ToLower(r.Header.Get("Prefer")), "respond-async") {
			inner(w, r)
			return
		}
		u, ok := auth.UserFromContext(r.Context())
		if !ok || u == nil {
			inner(w, r)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
		if err != nil {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("istek gövdesi okunamadı", "the request body could not be read"))
			return
		}
		ref := ""
		if refOf != nil {
			ref = refOf(r, body)
		}
		if a.Assistant != nil && a.Assistant.lq.full() {
			w.Header().Set("Retry-After", "60")
			writeJSONErrorLoc(w, http.StatusTooManyRequests, errQueueFull.Loc2())
			return
		}
		id := "aj_" + randHex(12)
		jc := newJobCtl()
		jctx, cancel := context.WithCancel(withJobMeta(withLocalHolder(withJobCtl(context.WithoutCancel(r.Context()), jc), kind),
			localJobMeta{Kind: kind, User: u.Username, Label: jobLabelOf(kind, ref, body)}))
		run := &aiRunning{cancel: cancel, ctl: jc}
		m.mu.Lock()
		if m.running == nil {
			m.running = map[string]*aiRunning{}
		}
		m.running[id] = run
		m.mu.Unlock()
		// R11-2: while the local model's prompt warm-up runs the question will wait for it; the job says so from its first poll, and the caller
		// gets the job at once (an answer cannot be ready within the grace time), instead of "running" for the first seconds.
		startState, warmWait := "running", false
		if a.Assistant != nil && a.Assistant.warmupActive() && !a.Assistant.externalLikely(r.Context()) {
			startState, warmWait = "warming", true
			jc.markPreWarm(a.Assistant.warmupActive)
		}
		_, err = db.ExecContext(r.Context(), `INSERT INTO ai_jobs (id, owner, kind, ref, node, state, local) VALUES ($1,$2,$3,$4,$5,$6,$7)`,
			id, u.Username, kind, trunc(ref, 200), assistantSelfNode(), startState, warmWait)
		if err != nil {
			cancel()
			m.mu.Lock()
			delete(m.running, id)
			m.mu.Unlock()
			inner(w, r.WithContext(r.Context()))
			return
		}
		done := make(chan *jobRecorder, 1)
		clone := r.Clone(jctx)
		clone.Body = io.NopCloser(bytes.NewReader(body))
		clone.Header = r.Header.Clone()
		clone.Header.Del("Prefer")
		go a.aiJobRun(id, run, clone, inner, done)
		go a.aiJobBeat(id, run)

		grace := aiJobGraceLocal
		if a.Assistant != nil && a.Assistant.externalLikely(r.Context()) {
			grace = aiJobGraceExtern
		} else if warmWait {
			grace = aiJobGraceWarm
		}
		select {
		case rec := <-done:
			// fast path: the response returns directly as before; the job record is deleted.
			_, _ = db.ExecContext(context.WithoutCancel(r.Context()), `DELETE FROM ai_jobs WHERE id = $1`, id)
			for k, v := range rec.h {
				w.Header()[k] = v
			}
			if rec.status == 0 {
				rec.status = http.StatusOK
			}
			w.WriteHeader(rec.status)
			_, _ = w.Write(rec.buf.Bytes())
		case <-time.After(grace):
			if v, ok := a.aiJobLoad(r.Context(), id); ok {
				writeJSON(w, http.StatusAccepted, map[string]any{"job": v})
			} else {
				writeJSON(w, http.StatusAccepted, map[string]any{"job": AIJobView{ID: id, Kind: kind, State: "running"}})
			}
			// The done channel is buffered: if the job finishes the sender does not get stuck.
		case <-r.Context().Done():
			// the client left: the job continues (the result is fetched later)
		}
	}
}

func (a *Assurance) aiJobRun(id string, run *aiRunning, req *http.Request, inner http.HandlerFunc, done chan<- *jobRecorder) {
	rec := &jobRecorder{h: http.Header{}}
	func() {
		defer func() {
			if p := recover(); p != nil {
				log.Printf("[ai-job] %s panic: %v", id, p)
				rec = &jobRecorder{h: http.Header{}}
				writeJSONErrorLoc(rec, http.StatusInternalServerError, L("işlem beklenmedik bir hatayla durdu", "the operation stopped with an unexpected error"))
			}
		}()
		inner(rec, req)
	}()
	run.cancel()
	m := a.aiJobsM()
	m.mu.Lock()
	cancelled := run.cancelled
	delete(m.running, id)
	m.mu.Unlock()
	state, errTR, errEN := "done", "", ""
	if cancelled {
		state, errTR, errEN = "cancelled", "işlemden vazgeçildi", "the operation was cancelled"
	} else if rec.status >= 400 {
		state = "failed"
		var e struct {
			Error   string `json:"error"`
			ErrorEN string `json:"error_en"`
		}
		_ = json.Unmarshal(rec.buf.Bytes(), &e)
		errTR, errEN = e.Error, orStr(e.ErrorEN, e.Error)
	}
	var res any
	if !cancelled && json.Valid(rec.buf.Bytes()) && rec.buf.Len() > 0 {
		res = rec.buf.String()
	}
	if db := a.pg(); db != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		_, err := db.ExecContext(ctx, `UPDATE ai_jobs SET state=$2, http_status=$3, result=$4::jsonb, error=$5, error_en=$6, finished_at=NOW(), updated_at=NOW()
			WHERE id=$1`, id, state, rec.status, res, errTR, errEN)
		cancel()
		if err != nil {
			log.Printf("[ai-job] %s could not write the result: %v", id, err)
		}
	}
	done <- rec
}

// aiJobBeat: writes the state (stage, queue position, liveness) and reads a cancel / rule-now request coming from another node.
func (a *Assurance) aiJobBeat(id string, run *aiRunning) {
	tk := time.NewTicker(aiJobBeat)
	defer tk.Stop()
	for range tk.C {
		m := a.aiJobsM()
		m.mu.Lock()
		_, alive := m.running[id]
		m.mu.Unlock()
		if !alive {
			return
		}
		db := a.pg()
		if db == nil {
			continue
		}
		sn := run.ctl.snapshot()
		state := "running"
		if sn.Phase != "" {
			state = sn.Phase
		}
		var cancelReq, ruleReq bool
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		// A requested rule-based result keeps the state "rule" (the request is written by the click, possibly from another node).
		err := db.QueryRowContext(ctx, `UPDATE ai_jobs SET state = CASE WHEN state IN ('queued','waking','warming','rule','running')
			THEN (CASE WHEN rule_requested AND (local OR $3) THEN 'rule' ELSE $2 END) ELSE state END,
			local = local OR $3, queue_pos = $4, updated_at = NOW(),
			started_at = COALESCE(started_at, CASE WHEN $2 IN ('waking','running') THEN NOW() END)
			WHERE id = $1 RETURNING cancel_requested, rule_requested`, id, state, sn.Local, sn.Position).Scan(&cancelReq, &ruleReq)
		cancel()
		if err != nil {
			continue
		}
		if ruleReq {
			run.ctl.ruleNow()
		}
		if cancelReq {
			a.aiJobCancelLocal(id)
		}
	}
}

func (a *Assurance) aiJobCancelLocal(id string) bool {
	m := a.aiJobsM()
	m.mu.Lock()
	run := m.running[id]
	if run != nil {
		run.cancelled = true
	}
	m.mu.Unlock()
	if run == nil {
		return false
	}
	run.cancel() // the upstream request of local inference is also closed (context cancellation)
	return true
}

const aiJobCols = `id, owner, kind, ref, state, local, queue_pos, created_at, COALESCE(started_at, created_at), updated_at, finished_at, http_status,
	COALESCE(result::text,''), error, error_en`

type aiJobRow struct {
	v       AIJobView
	owner   string
	started time.Time
	updated time.Time
	fin     *time.Time
}

func (a *Assurance) aiJobLoad(ctx context.Context, id string) (AIJobView, bool) {
	row, ok := a.aiJobRowOf(ctx, id)
	if !ok {
		return AIJobView{}, false
	}
	return row.v, true
}

func (a *Assurance) aiJobRowOf(ctx context.Context, id string) (aiJobRow, bool) {
	db := a.pg()
	if db == nil {
		return aiJobRow{}, false
	}
	var row aiJobRow
	var res string
	err := db.QueryRowContext(ctx, `SELECT `+aiJobCols+` FROM ai_jobs WHERE id = $1`, id).Scan(&row.v.ID, &row.owner, &row.v.Kind, &row.v.Ref, &row.v.State, &row.v.Local,
		&row.v.QueuePos, &row.v.CreatedAt, &row.started, &row.updated, &row.fin, &row.v.HTTPStatus, &res, &row.v.Error, &row.v.ErrorEN)
	if err != nil {
		return aiJobRow{}, false
	}
	if res != "" {
		row.v.Result = json.RawMessage(res)
	}
	row.finish(time.Now())
	return row, true
}

// finish: computes the durations and the stale running job ("node lost").
func (row *aiJobRow) finish(now time.Time) {
	v := &row.v
	v.ElapsedSec = int(now.Sub(v.CreatedAt).Seconds())
	if row.fin != nil {
		v.ElapsedSec = int(row.fin.Sub(v.CreatedAt).Seconds())
	}
	if aiJobActive(v.State) {
		if now.Sub(row.updated) > aiJobStale {
			v.State = "failed"
			v.Error = "işi yürüten düğümden haber alınamıyor; işlem yarıda kaldı, yeniden başlatın"
			v.ErrorEN = "the node running this operation is not responding; it was interrupted, start it again"
		} else if v.State == "running" || v.State == "waking" || v.State == "rule" {
			v.RunSec = int(now.Sub(row.started).Seconds())
		}
	}
	if v.State != "queued" {
		v.QueuePos = 0
	}
	if v.State != "done" && v.State != "failed" {
		v.Result = nil
	}
}

func jobAllowed(u *auth.User, owner string) bool {
	return u != nil && (u.Username == owner || auth.NormalizeRole(u.Role) == auth.RoleAdmin)
}

// externalLikely: whether the large model is likely to answer the request (enabled, Enterprise, not in cooldown) - selects the fast path wait time.
func (s *AssistantService) externalLikely(ctx context.Context) bool {
	act, prov := s.activeLLM(ctx)
	if act == nil || prov == nil || !enterpriseOn() {
		return false
	}
	s.llm.mu.Lock()
	defer s.llm.mu.Unlock()
	return !time.Now().Before(s.llm.coolUntil)
}

// Loc2 is the bilingual text of the error (for constant errors such as errQueueFull).
func (e *locErr) Loc2() Loc { return Loc{TR: e.tr, EN: e.en} }

func (a *Assurance) registerAIJobRoutes(mux *http.ServeMux, reg *capabilities.Registry) {
	analytics := func(h http.HandlerFunc) http.HandlerFunc {
		return capabilities.RequireCapabilityFunc(reg, capabilities.CapAnalytics, h)
	}
	load := func(w http.ResponseWriter, r *http.Request) (*auth.User, aiJobRow, bool) {
		u, ok := auth.UserFromContext(r.Context())
		if !ok || u == nil {
			writeJSONErrorLoc(w, http.StatusUnauthorized, L("kimlik doğrulaması gerekli", "authentication required"))
			return nil, aiJobRow{}, false
		}
		row, found := a.aiJobRowOf(r.Context(), r.PathValue("id"))
		if !found || !jobAllowed(u, row.owner) { // someone else's job looks as if it does not exist
			writeJSONErrorLoc(w, http.StatusNotFound, L("iş bulunamadı (süresi dolmuş olabilir)", "job not found (it may have expired)"))
			return nil, aiJobRow{}, false
		}
		return u, row, true
	}
	mux.HandleFunc("GET /api/v1/ai/jobs/{id}", analytics(func(w http.ResponseWriter, r *http.Request) {
		if _, row, ok := load(w, r); ok {
			writeJSON(w, http.StatusOK, map[string]any{"job": row.v})
		}
	}))
	mux.HandleFunc("GET /api/v1/ai/jobs", analytics(func(w http.ResponseWriter, r *http.Request) {
		u, ok := auth.UserFromContext(r.Context())
		db := a.pg()
		if !ok || u == nil || db == nil {
			writeJSONErrorLoc(w, http.StatusUnauthorized, L("kimlik doğrulaması gerekli", "authentication required"))
			return
		}
		q := `SELECT ` + aiJobCols + ` FROM ai_jobs WHERE owner = $1`
		args := []any{u.Username}
		if k := r.URL.Query().Get("kind"); k != "" {
			args = append(args, k)
			q += ` AND kind = $2`
		}
		rows, err := db.QueryContext(r.Context(), q+` ORDER BY created_at DESC LIMIT 20`, args...)
		if err != nil {
			writeJSONErrorFrom(w, http.StatusInternalServerError, err)
			return
		}
		defer rows.Close()
		out := []AIJobView{}
		for rows.Next() {
			var row aiJobRow
			var res string
			if err := rows.Scan(&row.v.ID, &row.owner, &row.v.Kind, &row.v.Ref, &row.v.State, &row.v.Local, &row.v.QueuePos, &row.v.CreatedAt, &row.started,
				&row.updated, &row.fin, &row.v.HTTPStatus, &res, &row.v.Error, &row.v.ErrorEN); err != nil {
				continue
			}
			row.finish(time.Now())
			row.v.Result = nil // the list is state only: the result is in a single job
			out = append(out, row.v)
		}
		writeJSON(w, http.StatusOK, map[string]any{"jobs": out})
	}))
	// act returns the assignment written to the row and, optionally, what to do on this node AFTER the row says so: the row is written first, so a job that ends
	// at once (the rule-based click ends the model wait in milliseconds) can never have its final state overwritten by the request, and the answer shows the state
	// the request set.
	post := func(path string, act func(a *Assurance, row aiJobRow, w http.ResponseWriter) (string, func())) {
		mux.HandleFunc("POST /api/v1/ai/jobs/{id}/"+path, analytics(func(w http.ResponseWriter, r *http.Request) {
			_, row, ok := load(w, r)
			if !ok {
				return
			}
			if !aiJobActive(row.v.State) {
				writeJSON(w, http.StatusOK, map[string]any{"job": row.v})
				return
			}
			col, then := act(a, row, w)
			if db := a.pg(); db != nil && col != "" {
				_, _ = db.ExecContext(r.Context(), `UPDATE ai_jobs SET `+col+` WHERE id = $1 AND state IN ('queued','waking','warming','rule','running')`, row.v.ID)
			}
			v, loaded := a.aiJobLoad(r.Context(), row.v.ID)
			if then != nil {
				then()
			}
			if loaded {
				writeJSON(w, http.StatusOK, map[string]any{"job": v})
			}
		}))
	}
	post("cancel", func(a *Assurance, row aiJobRow, _ http.ResponseWriter) (string, func()) {
		// immediately if the job is on this node; otherwise the node that owns the row reads the flag within about 2 s
		return "cancel_requested = TRUE", func() { a.aiJobCancelLocal(row.v.ID) }
	})
	post("rule-now", func(a *Assurance, row aiJobRow, _ http.ResponseWriter) (string, func()) {
		m := a.aiJobsM()
		m.mu.Lock()
		run := m.running[row.v.ID]
		m.mu.Unlock()
		// The state leaves "warming" / "queued" in the same statement (R11-1): the answer of this request and the next poll already say the
		// rule-based result is being prepared. A job that never used the local model (external provider) keeps its state.
		return "rule_requested = TRUE, state = CASE WHEN local THEN 'rule' ELSE state END", func() {
			if run != nil {
				run.ctl.ruleNow()
			}
		}
	})
}

// jobLabelOf: the subject of an AI job for the registry list (ai_local_jobs.go): the alarm or ticket the job is about, or the person / address of an Investigate summary. Never a prompt or a question.
func jobLabelOf(kind, ref string, body []byte) string {
	if kind == "investigate" {
		var in struct {
			User string `json:"user"`
			IP   string `json:"ip"`
		}
		if json.Unmarshal(body, &in) == nil {
			return trunc(orStr(in.User, in.IP), 60)
		}
		return ""
	}
	return trunc(ref, 60)
}

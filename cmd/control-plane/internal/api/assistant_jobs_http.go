// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

// The administrator screen "Running AI jobs" (2.0.141): what holds and waits for the local model's slot, on this node or on every node of the cluster, and a stop for each job
// (ai_local_jobs.go has the registry and says what a stop does to every kind of job).
//
//	GET  /api/v1/admin/assistant/jobs[?cluster=1]        the jobs of this node; with cluster=1 every full node's, each fetched through the node-to-node path with its own 3 s timeout
//	POST /api/v1/admin/assistant/jobs/{id}/stop          body {"node": "<node>"} (empty = this node); the stop is sent to the node that holds the job
//
// Both are administrator-only (everything under /api/v1/admin/ is, in auth.Decide too; requireRole is the second lock). Every stop is written to the audit log with who stopped it, the kind of job,
// whose job it was, on which node and how long it had run. The node-to-node side is GET/POST <peer prefix>/jobs and /jobs/{id}/stop (assistant_endpoint_shared.go, identity = the assistant key).
//
// Privacy: the list carries the user name and a short label (an alarm number, a person of an Investigate summary) of every job. The text of a question is added only for chat turns of a session, only to
// an administrator, and only in the masked, shortened form the audit log keeps for the same question (auditQuestionText, 60 characters); the text of a request that came from another node is never sent.

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/capabilities"
)

// assistantJobsPeerTimeout bounds the call to one other node (a variable for tests).
var assistantJobsPeerTimeout = 3 * time.Second

// jobsPeer is another full node of the cluster (assistant_cluster_ee.go gives them; a Community install has none).
type jobsPeer struct{ Name, Base string }

// AssistantJobsNode is one node's part of the answer.
type AssistantJobsNode struct {
	Node      string         `json:"node"`
	Self      bool           `json:"self"`
	Reachable bool           `json:"reachable"`
	Error     string         `json:"error,omitempty"`
	ErrorEN   string         `json:"error_en,omitempty"`
	Jobs      []LocalJobView `json:"jobs"`
}

// AssistantJobsResponse is GET /api/v1/admin/assistant/jobs.
type AssistantJobsResponse struct {
	Engine      string              `json:"engine"`      // local | external: where an ordinary question goes on this node (external: the large model; the local slot is then used by the fallback and the background jobs)
	LocalModel  bool                `json:"local_model"` // this node has a local model file
	Cluster     bool                `json:"cluster"`     // the answer covers every node
	QueueMax    int                 `json:"queue_max"`
	Nodes       []AssistantJobsNode `json:"nodes"`
	GeneratedAt time.Time           `json:"generated_at"`
}

func (s *AssistantService) jobsPeerList(ctx context.Context) []jobsPeer {
	if s.jobsPeersHook != nil {
		return s.jobsPeersHook(ctx)
	}
	return s.jobsPeers(ctx)
}

func (s *AssistantService) selfJobs(withText bool) []LocalJobView {
	return s.lq.snapshotJobs(assistantSelfNode(), withText)
}

// stopLocalJob stops a job of this node's queue; by is the administrator.
func (s *AssistantService) stopLocalJob(id, by string) (stopResult, LocalJobView) {
	return s.lq.stopJob(id, by, assistantSelfNode())
}

func (s *AssistantService) jobsAnswer(ctx context.Context, cluster bool) AssistantJobsResponse {
	out := AssistantJobsResponse{Engine: "local", Cluster: cluster, QueueMax: localQueueMax, GeneratedAt: time.Now().UTC()}
	if act, prov := s.activeLLM(ctx); act != nil && prov != nil && enterpriseOn() {
		out.Engine = "external"
	}
	_, out.LocalModel = s.model()
	out.Nodes = []AssistantJobsNode{{Node: assistantSelfNode(), Self: true, Reachable: true, Jobs: s.selfJobs(true)}}
	if !cluster {
		return out
	}
	peers := s.jobsPeerList(ctx)
	rows := make([]AssistantJobsNode, len(peers))
	var wg sync.WaitGroup
	for i, p := range peers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rows[i] = s.fetchPeerJobs(ctx, p)
		}()
	}
	wg.Wait()
	out.Nodes = append(out.Nodes, rows...)
	return out
}

// peerJobsRequest: one call to another node's job list or stop, with the assistant key and its own timeout.
func (s *AssistantService) peerJobsCall(ctx context.Context, method, rawURL string, body []byte) (int, []byte, error) {
	cctx, cancel := context.WithTimeout(ctx, assistantJobsPeerTimeout)
	defer cancel()
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(cctx, method, rawURL, rd)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if key := s.loadSettings(ctx).Key; key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	c := s.jobsHTTP
	if c == nil {
		c = s.jobsPeerClient(ctx)
	}
	resp, err := c.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	return resp.StatusCode, raw, err
}

func (s *AssistantService) fetchPeerJobs(ctx context.Context, p jobsPeer) AssistantJobsNode {
	row := AssistantJobsNode{Node: p.Name, Jobs: []LocalJobView{}}
	unreachable := func() AssistantJobsNode {
		row.Error, row.ErrorEN = "düğüme ulaşılamadı; işleri görülemiyor", "the node could not be reached; its jobs cannot be shown"
		return row
	}
	code, raw, err := s.peerJobsCall(ctx, http.MethodGet, p.Base+"/jobs", nil)
	if err != nil || code != http.StatusOK {
		return unreachable()
	}
	var in struct {
		Jobs []LocalJobView `json:"jobs"`
	}
	if json.Unmarshal(raw, &in) != nil {
		return unreachable()
	}
	row.Reachable = true
	for _, j := range in.Jobs {
		j.Node = p.Name
		row.Jobs = append(row.Jobs, j)
	}
	return row
}

// stopPeerJob sends the stop to the node that holds the job and returns what it did.
func (s *AssistantService) stopPeerJob(ctx context.Context, p jobsPeer, id, by string) (stopResult, LocalJobView, error) {
	body, _ := json.Marshal(map[string]string{"by": by})
	code, raw, err := s.peerJobsCall(ctx, http.MethodPost, p.Base+"/jobs/"+url.PathEscape(id)+"/stop", body)
	if err != nil {
		return stopNotFound, LocalJobView{}, err
	}
	var out struct {
		Result string       `json:"result"`
		Job    LocalJobView `json:"job"`
	}
	if code != http.StatusOK || json.Unmarshal(raw, &out) != nil {
		return stopNotFound, LocalJobView{}, errPeerJobsAnswer
	}
	out.Job.Node = p.Name
	return stopResultOf(out.Result), out.Job, nil
}

var errPeerJobsAnswer = errL("düğüm beklenmeyen bir yanıt verdi", "the node gave an unexpected answer")

func stopResultName(r stopResult) string {
	switch r {
	case stopWaiting:
		return "waiting"
	case stopRunning:
		return "running"
	case stopNotAllowed:
		return "not_allowed"
	}
	return "not_found"
}

func stopResultOf(s string) stopResult {
	switch s {
	case "waiting":
		return stopWaiting
	case "running":
		return stopRunning
	case "not_allowed":
		return stopNotAllowed
	}
	return stopNotFound
}

// ---- the node-to-node side (assistant_endpoint_shared.go handlePeer) ----

func (s *AssistantService) servePeerJobs(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"node": assistantSelfNode(), "jobs": s.selfJobs(true)})
}

func (s *AssistantService) servePeerJobStop(w http.ResponseWriter, r *http.Request, id string) {
	var in struct {
		By string `json:"by"`
	}
	if raw, err := io.ReadAll(io.LimitReader(r.Body, 4096)); err == nil {
		_ = json.Unmarshal(raw, &in)
	}
	res, v := s.stopLocalJob(id, hdrSafe(in.By, 64))
	writeJSON(w, http.StatusOK, map[string]any{"result": stopResultName(res), "job": v})
}

// ---- the administrator API ----

func (a *Assurance) registerAssistantJobRoutes(mux *http.ServeMux, reg *capabilities.Registry) {
	s := a.Assistant
	analytics := func(h http.HandlerFunc) http.HandlerFunc {
		return capabilities.RequireCapabilityFunc(reg, capabilities.CapAnalytics, h)
	}
	mux.HandleFunc("GET /api/v1/admin/assistant/jobs", analytics(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireRole(w, r, auth.RoleAdmin); !ok {
			return
		}
		cluster := r.URL.Query().Get("cluster") == "1"
		writeJSON(w, http.StatusOK, s.jobsAnswer(r.Context(), cluster))
	}))
	mux.HandleFunc("POST /api/v1/admin/assistant/jobs/{id}/stop", analytics(func(w http.ResponseWriter, r *http.Request) {
		u, ok := requireRole(w, r, auth.RoleAdmin)
		if !ok {
			return
		}
		var in struct {
			Node string `json:"node"`
		}
		if raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096)); err == nil && len(bytes.TrimSpace(raw)) > 0 {
			if json.Unmarshal(raw, &in) != nil {
				writeJSONErrorLoc(w, http.StatusBadRequest, L("istek gövdesi geçersiz", "invalid request body"))
				return
			}
		}
		id := r.PathValue("id")
		node := strings.TrimSpace(in.Node)
		self := assistantSelfNode()
		var res stopResult
		var view LocalJobView
		if node == "" || node == self {
			res, view = s.stopLocalJob(id, u.Username)
			if view.Node == "" {
				view.Node = self
			}
		} else {
			var peer *jobsPeer
			for _, p := range s.jobsPeerList(r.Context()) {
				if p.Name == node {
					p := p
					peer = &p
					break
				}
			}
			if peer == nil {
				writeJSONErrorLoc(w, http.StatusNotFound, L("düğüm bulunamadı", "node not found"))
				return
			}
			var err error
			if res, view, err = s.stopPeerJob(r.Context(), *peer, id, u.Username); err != nil {
				writeJSONErrorLoc(w, http.StatusBadGateway, L("düğüme ulaşılamadı; iş durdurulamadı", "the node could not be reached; the job was not stopped"))
				return
			}
		}
		switch res {
		case stopNotFound:
			writeJSONErrorLoc(w, http.StatusNotFound, L("iş bulunamadı; bitmiş ya da sıradan çıkmış olabilir", "job not found; it may have finished already"))
		case stopNotAllowed:
			writeJSONErrorLoc(w, http.StatusConflict, L("bu iş durdurulamaz (modelin kendi bakım adımı; kısa sürede biter)", "this job cannot be stopped (the model's own upkeep step; it ends shortly)"))
		default:
			a.auditReq(r, AuditCatConfig, "assistant_job_stopped", "success", "assistant_job", id, map[string]any{
				"job_id": id, "kind": view.Kind, "via": view.Via, "job_user": view.User, "from_node": view.FromNode, "node": orStr(view.Node, self), "state": stopResultName(res),
				"label": view.Label, "waited_seconds": view.WaitedSec, "running_seconds": view.RunSec, "background": view.Background})
			writeJSON(w, http.StatusOK, map[string]any{"stopped": true, "result": stopResultName(res), "job": view})
		}
	}))
}

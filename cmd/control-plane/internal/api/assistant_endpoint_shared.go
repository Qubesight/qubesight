// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/llm"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// AssistantPeerPrefix is the path to the peer node's assistant (without a session; identity with the assistant key, auth.IsPublicEndpoint).
const AssistantPeerPrefix = auth.AssistantPeerPrefix

// assistantPeerPaths: the llama-server paths forwarded to the peer (method + path).
var assistantPeerPaths = map[string]string{
	"/health":              http.MethodGet,
	"/v1/models":           http.MethodGet,
	"/props":               http.MethodGet,
	"/v1/chat/completions": http.MethodPost,
}

// assistantEndpoint is the assistant server a request will go to.
type assistantEndpoint struct {
	Base   string // llama-server base (local: http://assistant:8080; peer: https://peer:port/api/v1/assistant/peer)
	Client *http.Client
	Via    string // settings | env | local | peer
	Node   string // the name of the peer node (Via=peer) or this node
}

// AssistantNodeStatus is the "Assistant on nodes" row on the Analysis engine screen.
type AssistantNodeStatus struct {
	Node    string `json:"node"`
	Self    bool   `json:"self"`
	Service bool   `json:"service"`        // the node has an assistant service (compose)
	Gate    string `json:"gate,omitempty"` // running | waiting_model | disabled_resources (written by the service itself)
	// Definition (2.0.141): the start script of the node's assistant service: current | outdated (2.0.140 or older: it does not load an uploaded model; the node's
	// model copy is paused) | unknown (just started) | "" (a node still on an older version, or no service). See assistant_wrapper.go.
	Definition string `json:"definition,omitempty"`
	// Wrapper: the generation the node's start script reported (3 = reads the context size setting); ContextTokens: the context the node's server runs with
	// (0 = unknown). The context size is one cluster-wide setting that every node applies to its own server (assistant_context.go).
	Wrapper       int `json:"wrapper,omitempty"`
	ContextTokens int `json:"context_tokens,omitempty"`
	// The cluster-wide context setting seen from THIS node (2.0.141): what it was asked for, the state (ok | restarting | fallback | needs_update), the number of
	// local requests a pending change waits for, this node's own memory limit and its own estimates for the allowed values (the limit is per node).
	ContextAsked     int               `json:"context_asked,omitempty"`
	ContextPhase     string            `json:"context_phase,omitempty"`
	ContextWaiting   int               `json:"context_waiting_requests,omitempty"`
	ContextReason    string            `json:"context_reason,omitempty"` // fallback only: oom | start (assistant_context.go AssistantContext.Reason)
	MemoryLimitBytes int64             `json:"memory_limit_bytes,omitempty"`
	ContextEstimates []ContextEstimate `json:"context_estimates,omitempty"`
	MemGiB           float64           `json:"mem_gib,omitempty"`
	CPUs             int               `json:"cpus,omitempty"`
	ModelFile        bool              `json:"model_file"`
	Healthy          bool              `json:"healthy"`              // this node's control-plane can reach its own assistant
	Sync             string            `json:"model_sync,omitempty"` // the model copy from the peer: running | failed | ""
	SyncError        string            `json:"model_sync_error,omitempty"`
	// SyncErrorEN: its English (2.0.108).
	SyncErrorEN string `json:"model_sync_error_en,omitempty"`
	UsesNode    string `json:"uses_node,omitempty"` // which node's assistant this node's requests go to
	UsesVia     string `json:"uses_via,omitempty"`  // local | peer | settings | env
	// UsesReason (2.0.141): "model_slow" = the requests go to a peer although this node's assistant is healthy, because this node's model does not fit its memory limit (the file is at least 85 %
	// of it, or the estimate for the saved context does not fit; no measurement needed); "slow" = the same because this node's own model is too slow (GenTPS below the floor, a
	// peer at least 3 times faster; assistant_route_speed.go). GenTPS / PromptTPS: this node's measured generation / prompt speed in tokens per second (0 = not measured).
	UsesReason string  `json:"uses_reason,omitempty"`
	GenTPS     float64 `json:"gen_tps,omitempty"`
	PromptTPS  float64 `json:"prompt_tps,omitempty"`
	// ModelSlow: the model file alone is at least 85 % of this node's memory limit: it runs very slowly here even when it is not killed (its weights are evicted from memory).
	ModelSlow bool `json:"model_slow,omitempty"`
	// The model on this node (2.0.141), as the node's own tick published it. ModelCurrent is filled when the list is read: whether the SHA-256 equals the
	// cluster's current model (assistant_model_current).
	ModelSHA256    string     `json:"model_sha256,omitempty"`
	ModelName      string     `json:"model_name,omitempty"`
	ModelCurrent   bool       `json:"model_current"`
	ModelVerdict   string     `json:"model_check_verdict,omitempty"` // fitness check of the node's model: ok | weak | failed | unknown | busy | running | "" (none yet)
	ModelVerdictAt *time.Time `json:"model_check_at,omitempty"`
	// ModelVerdictBusyAt (2.0.141): a newer check could not run because the assistant was busy answering questions; the verdict and its time above are the last real ones.
	ModelVerdictBusyAt *time.Time `json:"model_check_busy_at,omitempty"`
	CheckedAt          time.Time  `json:"checked_at"`
	Stale              bool       `json:"stale,omitempty"` // not updated for 2 minutes (the node is down or control-plane is not running)
}

func assistantSelfNode() string { return strings.TrimSpace(os.Getenv("QUBESIGHT_NODE_NAME")) }

// localBase: this node's assistant (the address in the environment or the compose service name).
func (s *AssistantService) localBase() string {
	if s.envURL != "" {
		return s.envURL
	}
	return assistantDefault
}

// endpoint is the server the request will go to: a manually given address > the environment > (in a cluster) healthy local > healthy peer > local.
func (s *AssistantService) endpoint(ctx context.Context) assistantEndpoint {
	st := s.loadSettings(ctx)
	if st.URL != "" {
		return assistantEndpoint{Base: strings.TrimRight(st.URL, "/"), Client: s.client, Via: "settings"}
	}
	if s.envURL != "" || !assistantClusterMode() {
		via := "local"
		if s.envURL != "" {
			via = "env"
		}
		return assistantEndpoint{Base: s.localBase(), Client: s.client, Via: via, Node: assistantSelfNode()}
	}
	return s.clusterEndpoint(ctx, st)
}

// peerAuth: Bearer = the assistant key in the cluster (constant-time comparison).
func (s *AssistantService) peerAuth(r *http.Request) bool {
	key := s.loadSettings(r.Context()).Key
	got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || key == "" || len(got) != len(key) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(key)) == 1
}

func (s *AssistantService) handlePeer(w http.ResponseWriter, r *http.Request) {
	if !s.peerAuth(r) {
		writeJSONErrorLoc(w, http.StatusUnauthorized, L("geçerli asistan anahtarı gerekli", "a valid assistant key is required"))
		return
	}
	rest := "/" + strings.TrimPrefix(r.URL.Path, AssistantPeerPrefix)
	if rest == "/model" {
		s.servePeerModel(w, r)
		return
	}
	// The jobs of this node's local model slot, for the administrator screen of another node (assistant_jobs_http.go).
	if rest == "/jobs" && r.Method == http.MethodGet {
		s.servePeerJobs(w, r)
		return
	}
	if id, ok := strings.CutSuffix(strings.TrimPrefix(rest, "/jobs/"), "/stop"); ok && strings.HasPrefix(rest, "/jobs/") && r.Method == http.MethodPost && id != "" && !strings.Contains(id, "/") {
		s.servePeerJobStop(w, r, id)
		return
	}
	method, ok := assistantPeerPaths[rest]
	if !ok || r.Method != method {
		http.NotFound(w, r)
		return
	}
	var body io.Reader
	var raw []byte
	if r.Method == http.MethodPost {
		// An inference request for another node: a pending context change on this node waits for it (assistant_context.go runningLocalRequests).
		s.lc.peerBusy.Add(1)
		defer s.lc.peerBusy.Add(-1)
		b, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
		if err != nil {
			writeJSONErrorFrom(w, http.StatusBadRequest, err)
			return
		}
		raw, body = b, bytes.NewReader(b)
	}
	if r.Method == http.MethodPost && rest == "/v1/chat/completions" {
		s.servePeerInfer(w, r, raw, rest) // an inference request takes its place in this node's queue (assistant_peer_queue.go)
		return
	}
	s.forwardPeer(r.Context(), w, r, body, rest, false)
}

// forwardPeer sends the request to this node's llama-server and copies the answer. committed: the response head was already written (a queued streamed request), so the answer's status and
// content type are not sent again; a failure then ends the stream (the caller sees a broken connection, never a half answer that looks complete).
func (s *AssistantService) forwardPeer(ctx context.Context, w http.ResponseWriter, r *http.Request, body io.Reader, rest string, committed bool) {
	req, err := http.NewRequestWithContext(ctx, r.Method, s.localBase()+rest, body)
	if err != nil {
		if committed {
			panic(http.ErrAbortHandler)
		}
		writeJSONErrorFrom(w, http.StatusBadRequest, err)
		return
	}
	if r.Method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", r.Header.Get("Authorization"))
	resp, err := s.client.Do(req)
	if err != nil {
		if st := stopCauseOf(ctx); st != nil { // an administrator stopped the request (ai_local_jobs.go): the asking node is told, not left with a broken stream
			writePeerStopped(w, st.By, committed)
			return
		}
		if committed {
			panic(http.ErrAbortHandler)
		}
		writeJSONErrorLoc(w, http.StatusBadGateway, L("bu düğümün asistanına ulaşılamadı", "this node's assistant is unreachable"))
		return
	}
	defer resp.Body.Close()
	if committed {
		if resp.StatusCode < 200 || resp.StatusCode > 299 {
			panic(http.ErrAbortHandler)
		}
	} else {
		if ct := resp.Header.Get("Content-Type"); ct != "" {
			w.Header().Set("Content-Type", ct)
		}
		w.WriteHeader(resp.StatusCode)
	}
	fl := http.NewResponseController(w)
	buf := make([]byte, 32<<10)
	for left := int64(16 << 20); left > 0; {
		n, rerr := resp.Body.Read(buf[:min(int64(len(buf)), left)])
		if n > 0 {
			_, _ = w.Write(buf[:n])
			_ = fl.Flush()
			left -= int64(n)
		}
		if rerr != nil {
			break
		}
	}
	if st := stopCauseOf(ctx); st != nil {
		writePeerStopped(w, st.By, true) // the answer was cut by an administrator's stop: the stream says so
	}
}

// peerStopPrefix starts the message of the 409 answer a node gives when its administrator stopped a request that came from another node (the same text in both languages: it is machine-read by peerStopOf).
const peerStopPrefix = "qs-stopped-by-admin: "

// writePeerStopped tells the asking node that this node's administrator stopped its request: as a comment line in a stream whose head is already written, otherwise as a 409 answer.
func writePeerStopped(w http.ResponseWriter, by string, headWritten bool) {
	if headWritten {
		fmt.Fprintf(w, "\n%s stopped %s\n\n", llm.QueueMarker, url.PathEscape(by))
		_ = http.NewResponseController(w).Flush()
		return
	}
	writeJSONErrorLoc(w, http.StatusConflict, L(peerStopPrefix+by, peerStopPrefix+by))
}

// peerStopOf turns what the asking side of a peer request got - the stream's stop line or the 409 answer - into the administrator's stop error; any other error stays as it is.
func peerStopOf(err error) error {
	if err == nil {
		return nil
	}
	var se *llm.StoppedError
	if errors.As(err, &se) {
		return newAdminStop(se.By)
	}
	var he *llm.HTTPError
	if errors.As(err, &he) && he.Status == http.StatusConflict && strings.HasPrefix(he.Body, peerStopPrefix) {
		return newAdminStop(strings.TrimSpace(strings.TrimPrefix(he.Body, peerStopPrefix)))
	}
	return err
}

// servePeerModel: the active model file with its manifest in the headers (only if present, complete and hashed); Range supported (a cut copy continues
// where it stopped). The receiver checks size and SHA-256 against these headers before it activates the copy.
func (s *AssistantService) servePeerModel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.NotFound(w, r)
		return
	}
	m, ok := s.model()
	if !ok || m.SHA256 == "" {
		http.NotFound(w, r)
		return
	}
	f, err := os.Open(s.modelPath())
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || fi.Size() != m.Size {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("X-Model-SHA256", m.SHA256)
	h.Set("X-Model-Size", strconv.FormatInt(m.Size, 10))
	h.Set("X-Model-Name", url.PathEscape(m.Name))
	h.Set("X-Model-File-Name", url.PathEscape(m.FileName))
	h.Set("X-Model-Added-At", m.AddedAt)
	http.ServeContent(w, r, assistantModelFile, fi.ModTime(), f)
}

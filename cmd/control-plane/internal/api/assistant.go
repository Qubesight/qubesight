// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/capabilities"
)

// Q&A assistant: a local language model (llama.cpp server; the customer supplies the GGUF file, assistant_model.go) turns a question such as "when did ahmet do DROP DATABASE?"
// into a small JSON query plan; this code produces the SQL, the name matching and the answer sentence (assistant_query.go). The model
// does not write SQL and does not see the data: it receives only the question and today's date.
//
// The server is a separate service (the compose "assistant" profile): it runs the llama-server in the control-plane image from the models volume
// (/var/lib/qubesight/models). The product ships no model: the administrator uploads a GGUF file on the screen (assistant_model_upload.go), activates one placed
// in incoming/, or the installer puts one there. The server requires an API key: the key is kept in the models volume (.assistant-key) and in PostgreSQL (encrypted); so
// in a cluster the nodes that do not run the assistant also connect with the same key to the server at the configured address.

const (
	assistantKeyFile = ".assistant-key"
	assistantDefault = "http://assistant:8080"
)

// AssistantService is the Q&A assistant.
type AssistantService struct {
	a      *Assurance
	dir    string // modeller birimi
	envURL string
	client *http.Client
	// svcProbe replaces the DNS lookup of the "assistant" service name (tests; nil in production, assistant_wrapper.go).
	svcProbe func(context.Context) bool
	// jobsHTTP / jobsPeersHook replace the node-to-node client and the list of other nodes of the Running AI jobs screen (tests; nil in production, assistant_jobs_http.go).
	jobsHTTP      *http.Client
	jobsPeersHook func(context.Context) []jobsPeer

	vocabCache askVocabCache

	mu       sync.Mutex
	settings assistantSettings
	loadedAt time.Time

	// modelMu serialises changes of the active model (activation, deletion, manifest completion); up: the browser upload slot; mc: the fitness check.
	modelMu sync.Mutex
	up      modelUploads
	mc      modelCheckState
	act     modelActivationState // the background activation of an incoming/ file

	// warmMu/warmDay: the day the prompt cache was warmed (in the display time zone; empty: not yet).
	warmMu  sync.Mutex
	warmDay string
	warming bool

	// askSlots/askBusy: at most askMaxConcurrent questions at the same time (each is a language model call and a few long ClickHouse scans), one question
	// per person. So that someone sending questions one after another with a script cannot saturate ClickHouse.
	askSlots chan struct{}
	askMu    sync.Mutex
	askBusy  map[string]bool
	// askWait: for jobs answered with the local model, the same person's waiting questions (in order; at most askUserWaitMax).
	askWait map[string][]*askTicket

	// llm: the enabled large model provider (Enterprise) and the last call state (assistant_llm.go).
	llm llmRuntime

	// cl: local/peer assistant selection in the cluster, node state and the model's copy from the peer (assistant_cluster.go).
	cl assistantCluster

	// lq/lw/watch*: the local inference priority queue, the wait limit setting and the health watcher (ai_local_infer.go). watch* changes in tests.
	lq         localQueue
	lw         localWaitState
	link       func(oldname, newname string) error // hard-link call; nil: os.Link (tests replace it)
	lc         localContextState                   // the local server's context size setting and the node's file (assistant_context.go)
	tk         localTokenState                     // counted token totals of the local server's own tokenizer (assistant_tokens.go)
	cw         localWarmState                      // the chat prefix cache, the measured speeds (assistant_chat_warm.go)
	rs         routeSpeed                          // this node's own generation speed and the "too slow, prefer a peer" decision (assistant_route_speed.go)
	watchEvery time.Duration
	watchFails int
	waitUnit   time.Duration // unit of the wait limit (minutes by default; short in tests)
	watchProbe func(ctx context.Context, base string, c *http.Client, key string) bool
}

type assistantSettings struct {
	URL       string
	Key       string
	UpdatedAt time.Time
	UpdatedBy string
}

// AssistantDownload is the retired download state (2.0.141: the product no longer downloads a model); it stays in the status response as a constant
// {"state":"idle"} so that an older UI does not break.
type AssistantDownload struct {
	State      string     `json:"state"` // idle | running | done | failed
	Bytes      int64      `json:"bytes"`
	Total      int64      `json:"total"`
	StartedAt  *time.Time `json:"started_at,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	Error      string     `json:"error,omitempty"`
	ErrorEN    string     `json:"error_en,omitempty"` // 2.0.108: for the English UI
}

func NewAssistantService(a *Assurance) *AssistantService {
	dir := strings.TrimSpace(os.Getenv("QUBESIGHT_MODELS_DIR"))
	if dir == "" {
		dir = "/var/lib/qubesight/models"
	}
	return &AssistantService{a: a, dir: dir, envURL: strings.TrimRight(strings.TrimSpace(os.Getenv("QUBESIGHT_ASSISTANT_URL")), "/"),
		client: &http.Client{Timeout: assistantHTTPTimeout}}
}

// assistantHTTPTimeout: there is NO total time limit for a local model request (2.0.124): a model running on CPU can be slow. The request stops only
// by context cancellation (the user gave up, the health watcher saw the server die, the administrator's limit was reached): ai_local_infer.go.
const assistantHTTPTimeout time.Duration = 0

var errAssistantNoCH = errL("ClickHouse bağlantısı yok", "no ClickHouse connection")

func (s *AssistantService) chErr() error {
	if s.a == nil || s.a.GM == nil || s.a.GM.Repo == nil || s.a.GM.Repo.Conn == nil {
		return errAssistantNoCH
	}
	return nil
}

// ---- ayarlar ve anahtar ----

func (s *AssistantService) db() *sql.DB {
	if s.a == nil || s.a.GM == nil {
		return nil
	}
	return s.a.GM.getDB()
}

func (s *AssistantService) loadSettings(ctx context.Context) assistantSettings {
	s.mu.Lock()
	if time.Since(s.loadedAt) < 15*time.Second {
		st := s.settings
		s.mu.Unlock()
		return st
	}
	s.mu.Unlock()
	var st assistantSettings
	if db := s.db(); db != nil {
		var enc string
		err := db.QueryRowContext(ctx, `SELECT url, api_key, updated_at, updated_by FROM assistant_settings WHERE id = 0`).Scan(&st.URL, &enc, &st.UpdatedAt, &st.UpdatedBy)
		if err == nil && enc != "" {
			if k, derr := decryptPassword(enc); derr == nil {
				st.Key = k
			}
		}
	}
	s.mu.Lock()
	s.settings, s.loadedAt = st, time.Now()
	s.mu.Unlock()
	return st
}

func (s *AssistantService) forget() {
	s.mu.Lock()
	s.loadedAt = time.Time{}
	s.mu.Unlock()
}

// url: ayarlanan adres > ortam (QUBESIGHT_ASSISTANT_URL) > yerel servis.
func (s *AssistantService) url(st assistantSettings) string {
	switch {
	case st.URL != "":
		return strings.TrimRight(st.URL, "/")
	case s.envURL != "":
		return s.envURL
	}
	return assistantDefault
}

func (s *AssistantService) localDir() bool {
	fi, err := os.Stat(s.dir)
	return err == nil && fi.IsDir()
}

// ensureKey: if the models volume is on this node, the server's key file and the key in PostgreSQL become the same. There is a single key in the cluster:
// if there is no key in PostgreSQL the one in the file (or a newly generated one) is written; if there is, the file is made equal to it. The server reads the file at startup.
func (s *AssistantService) ensureKey(ctx context.Context) error {
	if !s.localDir() {
		return nil
	}
	db := s.db()
	if db == nil {
		return errNoDB
	}
	st := s.loadSettings(ctx)
	path := filepath.Join(s.dir, assistantKeyFile)
	fileKey := ""
	if b, err := os.ReadFile(path); err == nil {
		fileKey = strings.TrimSpace(string(b))
	}
	key := st.Key
	if key == "" {
		key = fileKey
		if key == "" {
			buf := make([]byte, 32)
			if _, err := rand.Read(buf); err != nil {
				return err
			}
			key = hex.EncodeToString(buf)
		}
		enc, err := encryptPassword(key)
		if err != nil {
			return err
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO assistant_settings (id, api_key, updated_by) VALUES (0, $1, 'system')
			ON CONFLICT (id) DO UPDATE SET api_key = EXCLUDED.api_key, updated_at = NOW()`, enc); err != nil {
			return err
		}
		s.forget()
	}
	if fileKey != key {
		tmp := path + ".tmp"
		if err := os.WriteFile(tmp, []byte(key+"\n"), 0o600); err != nil {
			return err
		}
		if err := os.Rename(tmp, path); err != nil {
			return err
		}
		if fileKey != "" {
			log.Printf("[assistant] the server key was aligned with the cluster key; it takes effect when the assistant service restarts")
		}
	}
	return nil
}

// Start prepares the key (if the models volume is on this node); in a cluster it publishes the node state and copies the model from the peer.
func (s *AssistantService) Start(ctx context.Context) {
	if s.localDir() {
		_ = os.MkdirAll(s.incomingPath(), 0o755)
		s.recoverModelSwap()
		s.adoptLegacy()
		go s.completeManifest(ctx)
		s.up.start(s)
		s.startUploadSweeper(ctx)
		s.startContextSync(ctx)
	}
	s.startCluster(ctx)
	go s.warmAtStart(ctx) // bounded warm-up of the local model's prompt cache (assistant_warm.go)
	go func() {
		for i := 0; i < 20; i++ {
			err := s.ensureKey(ctx)
			if err == nil {
				return
			}
			if i == 0 {
				log.Printf("[assistant] could not prepare the key (will retry): %v", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(30 * time.Second):
			}
		}
	}()
}

// ---- server ----

func (s *AssistantService) request(ctx context.Context, method, path string, body any) (*http.Response, error) {
	st := s.loadSettings(ctx)
	ep := s.endpoint(ctx)
	if ep.Client == nil { // a service without a configured endpoint (a bare value in tests)
		return nil, errors.New("assistant endpoint is not configured")
	}
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, ep.Base+path, rd)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if st.Key != "" {
		req.Header.Set("Authorization", "Bearer "+st.Key)
	}
	resp, err := ep.Client.Do(req)
	if err != nil && ctx.Err() == nil {
		s.invalidateEndpoint()
	}
	return resp, err
}

// AssistantStatus is the data of the assistant card on the Threat Analytics > Analysis engine screen.
type AssistantStatus struct {
	URL       string `json:"url"`
	URLSource string `json:"url_source"` // settings | env | default
	// LocalWaitMinutes: the local model wait limit (min; 0 = unlimited, default; 2.0.124). LocalWaitChoices: the allowed values.
	LocalWaitMinutes int   `json:"local_wait_minutes"`
	LocalWaitChoices []int `json:"local_wait_choices"`
	Reachable        bool  `json:"reachable"`
	Sleeping         bool  `json:"sleeping"` // the model was dropped from memory because it was idle; it is reloaded on the first question
	// PlainRemote: the address is on another machine and http - the API key, the questions and the answers (user/object names) go unencrypted over the network.
	PlainRemote bool              `json:"plain_remote,omitempty"`
	Problem     string            `json:"problem,omitempty"`
	Model       string            `json:"model,omitempty"`
	KeySet      bool              `json:"key_set"`
	LocalDir    bool              `json:"local_models_dir"` // this node has the models volume (the download is made here)
	ModelFile   bool              `json:"model_file"`       // on this node model.gguf exists with the size the manifest states
	ModelName   string            `json:"model_name"`       // the manifest's name ("" when there is no model)
	ModelSize   int64             `json:"model_size"`       // bytes of the active model (0 when there is none)
	Download    AssistantDownload `json:"download"`         // retired: always {"state":"idle"}
	// ActiveModel (2.0.141): the manifest of the active model; nil when this node has none. ModelCheck: the last fitness check. ModelUpload: the browser
	// upload in flight or paused on this node (so a UI can offer to resume). ModelLimits: what an upload may be.
	ActiveModel *ModelManifest   `json:"active_model,omitempty"`
	ModelCheck  *ModelCheck      `json:"model_check,omitempty"`
	ModelUpload *ModelUploadView `json:"model_upload,omitempty"`
	// ModelActivation: the activation of an incoming/ file that runs (or ended in the last 10 minutes) on this node.
	ModelActivation *ModelActivation  `json:"model_activation,omitempty"`
	ModelLimits     ModelUploadLimits `json:"model_limits"`
	// Definition (2.0.141): the start script of this node's assistant service. "outdated" = created by 2.0.140 or older: it does not load an uploaded model and the model
	// routes refuse (409 assistant_update_required) until the service is updated (assistant_wrapper.go).
	Definition AssistantDefinition `json:"definition"`
	// Context (2.0.141): the context size of the local server (setting, what this node's server runs with, memory estimates) (assistant_context.go).
	Context    AssistantContext `json:"context"`
	UpdatedAt  *time.Time       `json:"updated_at,omitempty"`
	UpdatedBy  string           `json:"updated_by,omitempty"`
	ModelNotes string           `json:"model_notes"`
	// LLM: the enabled large model (Enterprise). When enabled, Ask works without a local model too.
	LLM AssistantLLMStatus `json:"llm"`
	// In the cluster (2.0.100): the node and path the request currently goes to (local | peer | settings | env), the assistant state of the nodes.
	Cluster   bool                  `json:"cluster,omitempty"`
	ActiveVia string                `json:"active_via,omitempty"`
	ActiveOn  string                `json:"active_node,omitempty"`
	Nodes     []AssistantNodeStatus `json:"nodes,omitempty"`
}

func (s *AssistantService) status(ctx context.Context) AssistantStatus {
	st := s.loadSettings(ctx)
	out := AssistantStatus{URL: s.url(st), URLSource: "default", KeySet: st.Key != "", LocalDir: s.localDir(), Download: AssistantDownload{State: "idle"}, ModelLimits: s.up.limits()}
	ep := s.endpoint(ctx)
	if ep.Via == "local" || ep.Via == "peer" {
		out.URL = ep.Base
	}
	out.PlainRemote = assistantPlainRemote(out.URL)
	out.LocalWaitMinutes, out.LocalWaitChoices = s.localWaitMinutes(ctx), localWaitChoices
	out.LLM = s.llmStatus(ctx)
	if assistantClusterMode() {
		out.Cluster, out.ActiveVia, out.ActiveOn, out.Nodes = true, ep.Via, ep.Node, s.withLiveSelf(ctx, s.nodeStatuses(ctx), ep)
		if ep.Via == "settings" {
			out.ActiveOn = ""
		}
	}
	switch {
	case st.URL != "":
		out.URLSource = "settings"
	case s.envURL != "":
		out.URLSource = "env"
	}
	if !st.UpdatedAt.IsZero() && st.UpdatedBy != "system" {
		t := st.UpdatedAt.UTC()
		out.UpdatedAt, out.UpdatedBy = &t, st.UpdatedBy
	}
	if m, ok := s.model(); ok {
		out.ModelFile, out.ModelName, out.ModelSize = true, m.Name, m.Size
		out.ActiveModel = &m
		if out.ModelName == "" {
			out.ModelName = assistantModelFallback
		}
	}
	out.ModelCheck = s.modelCheck(ctx)
	out.ModelUpload = s.up.current()
	out.ModelActivation = s.act.view()
	out.Definition = s.definition(ctx)
	out.Context = s.contextStatus(ctx)
	cctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	resp, err := s.request(cctx, http.MethodGet, "/v1/models", nil)
	if err != nil {
		out.Problem = err.Error()
		return out
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		out.Problem = fmt.Sprintf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
		return out
	}
	var m struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if json.NewDecoder(resp.Body).Decode(&m) == nil && len(m.Data) > 0 {
		out.Model = filepath.Base(m.Data[0].ID)
	}
	out.Reachable = true
	out.Sleeping, _ = s.sleeping(ctx)
	return out
}

// ---- HTTP ----

func (a *Assurance) RegisterAssistantRoutes(mux *http.ServeMux, reg *capabilities.Registry) {
	s := a.Assistant
	analytics := func(h http.HandlerFunc) http.HandlerFunc {
		return capabilities.RequireCapabilityFunc(reg, capabilities.CapAnalytics, h)
	}
	reports := func(h http.HandlerFunc) http.HandlerFunc {
		return capabilities.RequireCapabilityFunc(reg, capabilities.CapReports, h)
	}
	mux.HandleFunc("GET /api/v1/analysis/assistant", analytics(func(w http.ResponseWriter, r *http.Request) {
		u, ok := requireRole(w, r, analysisReaderRoles...)
		if !ok {
			return
		}
		st := s.status(r.Context())
		// The detail (the other server's error body, the address) only to the administrator: so that the response of an administrator-defined address is not reflected to lower roles.
		if auth.NormalizeRole(u.Role) != auth.RoleAdmin {
			if st.Problem != "" {
				st.Problem = "unavailable"
			}
			st.URL = ""
			st.LLM.LastError, st.LLM.LastErrorAt = "", nil
			st.ModelUpload = nil
			if st.ActiveModel != nil {
				am := *st.ActiveModel
				am.AddedBy = ""
				st.ActiveModel = &am
			}
			for i := range st.Nodes {
				st.Nodes[i].SyncError, st.Nodes[i].SyncErrorEN = "", ""
			}
		}
		writeJSON(w, http.StatusOK, st)
	}))
	// The path to the peer node's assistant (assistant_cluster.go): without a session, the identity is the assistant key in the cluster (auth.IsPublicEndpoint).
	mux.HandleFunc("/api/v1/assistant/peer/", s.handlePeer) // = AssistantPeerPrefix (dize: belge testi yolu kaynaktan okur)
	mux.HandleFunc("PUT /api/v1/analysis/assistant", analytics(func(w http.ResponseWriter, r *http.Request) {
		u, ok := requireRole(w, r, auth.RoleAdmin)
		if !ok {
			return
		}
		var in struct {
			URL string `json:"url"`
		}
		if !decodeJSON(w, r, &in) {
			return
		}
		in.URL = strings.TrimRight(strings.TrimSpace(in.URL), "/")
		if in.URL != "" && !(strings.HasPrefix(in.URL, "http://") || strings.HasPrefix(in.URL, "https://")) || len(in.URL) > 300 {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("adres http:// ya da https:// ile başlamalı (boş: yerel asistan servisi)", "the address must start with http:// or https:// (empty: the local assistant service)"))
			return
		}
		db := a.GM.getDB()
		if db == nil {
			writeJSONErrorFrom(w, http.StatusServiceUnavailable, errNoDB)
			return
		}
		if _, err := db.ExecContext(r.Context(), `INSERT INTO assistant_settings (id, url, updated_by) VALUES (0, $1, $2)
			ON CONFLICT (id) DO UPDATE SET url = EXCLUDED.url, updated_at = NOW(), updated_by = EXCLUDED.updated_by`, in.URL, u.Username); err != nil {
			writeJSONErrorFrom(w, http.StatusInternalServerError, err)
			return
		}
		s.forget()
		a.auditReq(r, AuditCatConfig, "assistant_settings_changed", "success", "assistant_settings", "url", map[string]any{"url": in.URL})
		writeJSON(w, http.StatusOK, s.status(r.Context()))
	}))
	mux.HandleFunc("PUT /api/v1/analysis/assistant/local-wait", analytics(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireRole(w, r, auth.RoleAdmin); !ok {
			return
		}
		var in struct {
			Minutes int `json:"minutes"`
		}
		if !decodeJSON(w, r, &in) {
			return
		}
		if !validLocalWait(in.Minutes) {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("geçersiz değer (0 = sınırsız, 10, 30 ya da 60 dakika)", "invalid value (0 = unlimited, 10, 30 or 60 minutes)"))
			return
		}
		if err := s.setLocalWaitMinutes(r.Context(), in.Minutes); err != nil {
			writeJSONErrorFrom(w, http.StatusInternalServerError, err)
			return
		}
		a.auditReq(r, AuditCatConfig, "assistant_local_wait_changed", "success", "assistant_settings", "local_wait", map[string]any{"minutes": in.Minutes})
		writeJSON(w, http.StatusOK, s.status(r.Context()))
	}))
	// Retired in 2.0.141: the product no longer downloads a model. The route stays so that an older UI gets a clear answer instead of a silent 404.
	mux.HandleFunc("POST /api/v1/analysis/assistant/model/download", analytics(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireRole(w, r, auth.RoleAdmin); !ok {
			return
		}
		modelError(w, http.StatusGone, "download_removed", L("model artık indirilmiyor: kendi GGUF dosyanızı Analiz motoru ekranından yükleyin", "the model is no longer downloaded: upload your own GGUF file on the Analysis engine screen"), nil)
	}))
	a.registerAssistantJobRoutes(mux, reg) // the administrator's list of running AI jobs and its stop (assistant_jobs_http.go)
	a.registerAssistantModelRoutes(mux, analytics)
	a.registerAssistantContextRoutes(mux, analytics)
	mux.HandleFunc("POST /api/v1/analysis/ask", reports(a.aiJobbed("ask", nil, func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireRole(w, r, analysisReaderRoles...); !ok {
			return
		}
		var in struct {
			Question string   `json:"question"`
			Ignore   []string `json:"ignore"`
			Limit    int      `json:"limit"`
			// From/To (RFC 3339, optional): an explicit window that narrows the time of the question (MCP ask_activity); To is ignored if From is not given.
			From string `json:"from"`
			To   string `json:"to"`
			// RuleFallback (2.0.119, Create with AI): if no model answers, a plan from the question rules instead of 503; the answer is marked rule_based.
			RuleFallback bool `json:"rule_fallback"`
		}
		if !decodeJSON(w, r, &in) {
			return
		}
		ctx := r.Context()
		if in.RuleFallback {
			ctx = context.WithValue(ctx, askRuleFallbackKey{}, true)
		}
		if strings.TrimSpace(in.From) != "" {
			from, okF := parseDashTime(in.From)
			to, okT := parseDashTime(in.To)
			if !okT {
				to, okT = time.Now().UTC(), strings.TrimSpace(in.To) == ""
			}
			if !okF || !okT || !to.After(from) {
				writeJSONErrorLoc(w, http.StatusBadRequest, L("from/to geçersiz (RFC 3339, from < to)", "invalid from/to (RFC 3339, from < to)"))
				return
			}
			ctx = context.WithValue(ctx, askWindowKey{}, askWindow{From: from, To: to})
		}
		in.Question = strings.TrimSpace(in.Question)
		if in.Question == "" || len([]rune(in.Question)) > 500 {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("soru gerekli (en çok 500 karakter)", "a question is required (at most 500 characters)"))
			return
		}
		ignore := map[string]bool{}
		for _, k := range in.Ignore {
			ignore[strings.TrimSpace(k)] = true
		}
		limit := 200
		if in.Limit > 0 {
			limit = min(in.Limit, 1000)
		}
		release, busy := s.acquireAskCtx(ctx, operatorOf(r))
		if busy != nil {
			w.Header().Set("Retry-After", "5")
			writeJSONErrorLoc(w, http.StatusTooManyRequests, *busy)
			return
		}
		defer release()
		res, err := s.ask(ctx, in.Question, ignore, limit)
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, errAssistantUnavailable) {
				status = http.StatusServiceUnavailable
			} else if reportBudgetExceeded(ctx, err) {
				// 2.0.141 (F-26-1): the memory/time limit of ClickHouse ended the question's statement: an explained 422, not the raw ClickHouse text.
				writeReportBudgetBody(w, http.StatusUnprocessableEntity, "ask_range_too_wide", askBudgetLoc())
				return
			}
			writeJSONErrorFrom(w, status, err)
			return
		}
		writeJSON(w, http.StatusOK, res)
	})))
	a.registerLLMProviderRoutes(mux, reg)
	mux.HandleFunc("GET /api/v1/analysis/ask/warm", reports(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireRole(w, r, analysisReaderRoles...); !ok {
			return
		}
		s.warmVocab() // the tab was opened: the name dictionary is prepared in the background
		go s.warmPrompt(context.WithoutCancel(r.Context()))
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}))
}

const askMaxConcurrent = 3

// acquireAsk reserves a place for the question: if the person has a running question or the general limit is full it rejects immediately (no queue is kept).
func (s *AssistantService) acquireAsk(user string) (func(), *Loc) {
	s.askMu.Lock()
	if s.askSlots == nil {
		s.askSlots = make(chan struct{}, askMaxConcurrent)
		s.askBusy = map[string]bool{}
	}
	if s.askBusy[user] {
		s.askMu.Unlock()
		lt := L("önceki sorunuz hâlâ yanıtlanıyor; bitince yeniden deneyin", "your previous question is still being answered; try again when it finishes")
		return nil, &lt
	}
	select {
	case s.askSlots <- struct{}{}:
	default:
		s.askMu.Unlock()
		lt := L("asistan şu anda başka soruları yanıtlıyor; birkaç saniye sonra yeniden deneyin", "the assistant is answering other questions right now; try again in a few seconds")
		return nil, &lt
	}
	s.askBusy[user] = true
	s.askMu.Unlock()
	return func() {
		s.askMu.Lock()
		delete(s.askBusy, user)
		s.askMu.Unlock()
		<-s.askSlots
	}, nil
}

// askUserWaitMax: the maximum number of requests one person can wait in the queue on the local model (beyond that a clear 429).
const askUserWaitMax = 3

type askTicket struct{ _ byte }

// askJoin joins the person's waiting queue; returns nil if the queue is full.
func (s *AssistantService) askJoin(user string) *askTicket {
	s.askMu.Lock()
	defer s.askMu.Unlock()
	if s.askWait == nil {
		s.askWait = map[string][]*askTicket{}
	}
	if len(s.askWait[user]) >= askUserWaitMax {
		return nil
	}
	t := &askTicket{}
	s.askWait[user] = append(s.askWait[user], t)
	return t
}

func (s *AssistantService) askLeave(user string, t *askTicket) {
	s.askMu.Lock()
	defer s.askMu.Unlock()
	q := s.askWait[user]
	for i, o := range q {
		if o == t {
			q = append(q[:i:i], q[i+1:]...)
			break
		}
	}
	if len(q) == 0 {
		delete(s.askWait, user)
	} else {
		s.askWait[user] = q
	}
}

// askPos: the person's place in the waiting queue (1 = next); 0 if not in the queue.
func (s *AssistantService) askPos(user string, t *askTicket) int {
	s.askMu.Lock()
	defer s.askMu.Unlock()
	for i, o := range s.askWait[user] {
		if o == t {
			return i + 1
		}
	}
	return 0
}

func (s *AssistantService) askWaiters(user string) int {
	s.askMu.Lock()
	defer s.askMu.Unlock()
	return len(s.askWait[user])
}

// acquireAskCtx: in job mode (ai_jobs.go), if the general limit is full it waits in the queue ("waiting for turn") instead of rejecting. If the same person has a
// running question: if the request will be answered with the local model it waits in the person's own queue (at most askUserWaitMax, FIFO) and its position is shown;
// with an external provider or when there is no job it rejects immediately like acquireAsk.
func (s *AssistantService) acquireAskCtx(ctx context.Context, user string) (func(), *Loc) {
	jc := jobCtlOf(ctx)
	if jc == nil || s.externalLikely(ctx) {
		return s.acquireAsk(user)
	}
	var tk *askTicket
	defer func() {
		if tk != nil {
			s.askLeave(user, tk)
		}
	}()
	join := func() bool {
		tk = s.askJoin(user)
		if tk == nil {
			return false
		}
		mine := tk
		jc.setWaitPos(func() int { return s.askPos(user, mine) })
		return true
	}
	for {
		if tk == nil && s.askWaiters(user) > 0 { // there are waiters whose turn has not come: do not jump ahead
			if !join() {
				lt := L("önceki sorularınız hâlâ yanıtlanıyor; bitince yeniden deneyin", "your previous questions are still being answered; try again when they finish")
				return nil, &lt
			}
		}
		if tk == nil || s.askPos(user, tk) == 1 {
			rel, busy := s.acquireAsk(user)
			if busy == nil {
				return rel, nil
			}
			s.askMu.Lock()
			mine := s.askBusy[user]
			s.askMu.Unlock()
			if mine && tk == nil && !join() {
				return nil, busy
			}
		}
		jc.setPhase("queued")
		select {
		case <-ctx.Done():
			lt := L("istekten vazgeçildi", "the request was cancelled")
			return nil, &lt
		case <-jc.ruleCh:
			// R11-1: "Show the rule-based result now" while this question waits behind the person's own earlier one. The rule-based result needs no model,
			// so it goes on at once without a place of its own (one query per deliberate click); the old code failed the job with this very sentence.
			return func() {}, nil
		case <-time.After(400 * time.Millisecond):
		}
	}
}

// assistantPlainRemote: whether the address is http and not the same machine or a service in the same stack ("assistant").
func assistantPlainRemote(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "http" {
		return false
	}
	h := strings.ToLower(u.Hostname())
	if h == "localhost" || h == "assistant" || strings.HasSuffix(h, ".localhost") {
		return false
	}
	if ip := net.ParseIP(h); ip != nil && ip.IsLoopback() {
		return false
	}
	return h != ""
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
)

// Context size of the local model server (2.0.141). llama-server runs with a fixed context (-c). Until 2.0.141 it was 4096 in the compose file; Ask AI with tools needs 16k or more.
// The administrator chooses it in Settings -> Assistant and it takes effect without touching any compose file:
//
//  1. the value is stored cluster-wide in system_settings (assistant_local_context_tokens), like the local wait limit;
//  2. every node's control plane writes it into its own models volume as .assistant-context (4096 = no file) and keeps the file equal to the setting (this loop; the
//     models volume is per node, the setting is shared, so every node gets the value by the same path as the wait limit);
//  3. the assistant start script (wrapper 3) reads the file, passes one of the four allowed values to llama-server and restarts the server when the value changes.
//
// A start script older than wrapper 3 ignores the file: that node keeps running at 4096 and the status says so (supported=false). The script validates the value itself
// (assistant docker-compose block, ctxval), so a hand-written file cannot put anything else on the command line.
const (
	assistantContextFile = ".assistant-context"
	// assistantStepAuditedFile: the step-down time that was audited last (written by the control plane, never read by the start script).
	assistantStepAuditedFile = ".assistant-stepdown-audited"
	localContextSettingKey   = "assistant_local_context_tokens"
	localContextDefault      = 4096
	// assistantWrapperContext: the start script generation that reads .assistant-context and reports ctx / memlimit in its state line.
	assistantWrapperContext = 3
	// assistantWrapperOOM: the start script generation that records server deaths and steps the context down after two kills (state line reason= / stepat=).
	assistantWrapperOOM = 4
)

// localContextChoices: the allowed values (tokens). The start script has the same list.
var localContextChoices = []int{4096, 8192, 16384, 32768}

func validLocalContext(n int) bool {
	for _, c := range localContextChoices {
		if c == n {
			return true
		}
	}
	return false
}

// Memory estimate of a context size for the loaded model (an ESTIMATE, stated as such everywhere it is shown):
//
//	need = model file + key/value cache(context) + ctxFlatOverhead (1 GiB)
//
//	model file        the size of model.gguf (the weights; llama-server maps the file, its pages count against the container limit while they are resident)
//	key/value cache   tokens x kvBytesPerToken (assistant_gguf.go: sum over the layers of kv_heads x (key_length + value_length) x 2 bytes, f16; an upper bound for
//	                  sliding-window and recurrent layers)
//	flat overhead     1 GiB: compute buffers, tokenizer, the process itself and the prompt cache that llama-server fills as prompts repeat (--cache-ram 1024)
//
// CALIBRATION SOURCE: measured on the lab, 2026-12-17, build 16 (cgroup memory peak; node 1 at 12 GiB; KV bytes per token: Bilge 147,456, Gemma 139,264; files: Bilge 9B
// 5,531,038,912 B = 5.15 GiB, Gemma 4B 2,489,757,856 B = 2.32 GiB):
//
//	model      ctx    measured peak GiB (anon / file)   estimate before   estimate now
//	Bilge 9B   4096   4.46 (4.44 / 0)                   8.49              6.71
//	Bilge 9B   8192   5.06 (5.00 / 0)                   9.38              7.27
//	Bilge 9B   16384  6.18 (6.12 / 0)                   11.17             8.40
//	Bilge 9B   32768  8.44 (8.37 / 0.01)                14.74             10.65
//	Gemma 4B   4096   4.92 (2.60 / 2.31)                5.13              3.85
//	Gemma 4B   8192   5.01 (2.68 / 2.31)                5.78              4.38
//	Gemma 4B   16384  5.16 (2.83 / 2.31)                7.09              5.44
//	Gemma 4B   32768  5.52 (3.20 / 2.31)                9.70              7.57
//
// The key/value term is exact (Bilge grows by 147,456 B x tokens); the earlier compute-buffer term (by attention heads), the separate 768 MiB and prompt-cache terms and the 10 %
// margin were 1.75-1.9x the Bilge peak and warned about settings that run fine. The measurements under-report Bilge by up to ~0.7 GiB on node 1 (part of the weights is charged
// elsewhere) and Gemma's cache is not allocated up front (anon grows as the context fills), so the estimate is deliberately above the peaks. On a 6 GiB node (6,442,450,944 B) the
// result is what happened: Bilge does not fit at any context (the file alone is 85.8 % of the limit: starved at 8192, killed at 16384), Gemma fits up to 16384 and not at 32768 (it fell back).
// It is also never the last word: a node whose server was killed at a context (state line reason=oom) is marked as not fitting there whatever the formula says (ContextEstimate.Measured).
//
// A model whose metadata cannot be read gets the same formula with the cache assumed at file/ctxRoughCacheDiv per token (the sample 4B and 9B models are at 1/18000 to 1/37000
// of their file size, so this is on the high side); the estimate says so (Rough).
//
// To change the numbers (a new calibration) change the constants below and the table in TestContextEstimateTable / TestContextVerdictsOnTheLabNodes.
const (
	ctxFlatOverhead  = 1 << 30
	ctxRoughCacheDiv = 16384 // metadata unreadable: the cache is assumed at file/ctxRoughCacheDiv per token
	// ctxSlowFilePercent: when the model file alone is at least this share of the memory limit the weights cannot stay in memory (page cache is evicted): very slow, though not killed.
	ctxSlowFilePercent = 85
)

// modelTooBigForLimit: the "slow" verdict (see ctxSlowFilePercent); false when the limit or the file size is unknown.
func modelTooBigForLimit(fileBytes, limitBytes int64) bool {
	return fileBytes > 0 && limitBytes > 0 && fileBytes*100 >= limitBytes*ctxSlowFilePercent
}

// contextNeedBytes is the estimate above for one context size; ok=false when the model's metadata does not allow it.
func contextNeedBytes(meta ggufMeta, fileBytes int64, tokens int) (need int64, kv int64, ok bool) {
	per := meta.kvBytesPerToken()
	if per <= 0 || fileBytes <= 0 {
		return 0, 0, false
	}
	kv = per * int64(tokens)
	return fileBytes + kv + ctxFlatOverhead, kv, true
}

// contextRoughNeedBytes is the same estimate for a model whose metadata cannot be read (see above): the cache is assumed at file/ctxRoughCacheDiv per token.
func contextRoughNeedBytes(fileBytes int64, tokens int) (need int64, kv int64, ok bool) {
	if fileBytes <= 0 {
		return 0, 0, false
	}
	kv = fileBytes / ctxRoughCacheDiv * int64(tokens)
	return fileBytes + kv + ctxFlatOverhead, kv, true
}

// ---- the setting ----

type localContextState struct {
	mu     sync.Mutex
	tokens int
	at     time.Time
	meta   ggufMetaCache
	// peerBusy: inference requests of other nodes that this node's assistant is serving right now (handlePeer); with the local queue they make the
	// "N running requests" a pending context change waits for.
	peerBusy atomic.Int64
	// steppedAudited: the step-down (state line stepat=) that has been recorded already; the same value is kept in assistantStepAuditedFile so a restart of the control plane
	// does not record it again.
	steppedAudited atomic.Int64
	// audit replaces the audit service (tests); nil = s.a.Audit.Enqueue.
	audit func(AuditEvent)
	// nodes replaces the cluster's node rows (tests); nil = nodeStatuses.
	nodes func(ctx context.Context) []AssistantNodeStatus
	// load / store replace the database access (tests); nil = system_settings.
	load  func(ctx context.Context) (int, bool)
	store func(ctx context.Context, n int) error
}

// loadLocalContext reads the stored value. ok=false when it could not be read (no database, a query error): callers must not act on a 4096 that is only a default
// for "could not read" (the sync loop would otherwise remove the file during a database outage and restart the server). No row or an invalid value is a real 4096.
func (s *AssistantService) loadLocalContext(ctx context.Context) (int, bool) {
	if s.lc.load != nil {
		return s.lc.load(ctx)
	}
	db := s.db()
	if db == nil {
		return localContextDefault, false
	}
	var raw string
	err := db.QueryRowContext(ctx, `SELECT value::text FROM system_settings WHERE key = $1`, localContextSettingKey).Scan(&raw)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return localContextDefault, true
	case err != nil:
		return localContextDefault, false
	}
	if v, perr := strconv.Atoi(trimQuotes(raw)); perr == nil && validLocalContext(v) {
		return v, true
	}
	return localContextDefault, true
}

// localContextTokens is the configured context (cluster-wide), 15 s cached; the previous value is kept when the database cannot be read.
func (s *AssistantService) localContextTokens(ctx context.Context) int {
	s.lc.mu.Lock()
	if s.lc.tokens != 0 && time.Since(s.lc.at) < 15*time.Second {
		n := s.lc.tokens
		s.lc.mu.Unlock()
		return n
	}
	prev := s.lc.tokens
	s.lc.mu.Unlock()
	n, ok := s.loadLocalContext(ctx)
	if !ok && prev != 0 {
		n = prev
	}
	s.lc.mu.Lock()
	s.lc.tokens, s.lc.at = n, time.Now()
	s.lc.mu.Unlock()
	return n
}

func (s *AssistantService) setLocalContext(ctx context.Context, n int) error {
	if !validLocalContext(n) {
		return fmt.Errorf("invalid context size %d", n)
	}
	if s.lc.store != nil {
		if err := s.lc.store(ctx, n); err != nil {
			return err
		}
	} else {
		db := s.db()
		if db == nil {
			return errNoDB
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, to_jsonb($2::int), NOW())
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, localContextSettingKey, n); err != nil {
			return err
		}
	}
	s.lc.mu.Lock()
	s.lc.tokens, s.lc.at = n, time.Now()
	s.lc.mu.Unlock()
	return nil
}

// ---- the file in the models volume ----

func (s *AssistantService) contextFilePath() string {
	return filepath.Join(s.dir, assistantContextFile)
}

// contextFileValue is the value the start script would take from the file now (it applies the same list: anything else is 4096).
func (s *AssistantService) contextFileValue() int {
	b, err := os.ReadFile(s.contextFilePath())
	if err != nil {
		return localContextDefault
	}
	if len(b) > 16 {
		b = b[:16]
	}
	if v, perr := strconv.Atoi(strings.TrimSpace(string(b))); perr == nil && validLocalContext(v) && strconv.Itoa(v) == strings.TrimSpace(string(b)) {
		return v
	}
	return localContextDefault
}

// syncContextFile makes this node's .assistant-context equal to the setting: 4096 means no file (the state of every install before this setting existed), any other
// allowed value is written atomically. It reports whether the value the script will use changed.
func (s *AssistantService) syncContextFile(tokens int) (changed bool, err error) {
	if s == nil || !s.localDir() || !validLocalContext(tokens) {
		return false, nil
	}
	cur := s.contextFileValue()
	_, statErr := os.Stat(s.contextFilePath())
	exists := statErr == nil
	switch {
	case tokens == localContextDefault && !exists:
		return false, nil
	case tokens == localContextDefault:
		if err := os.Remove(s.contextFilePath()); err != nil && !os.IsNotExist(err) {
			return false, err
		}
		return cur != tokens, nil
	case exists && cur == tokens:
		if b, _ := os.ReadFile(s.contextFilePath()); strings.TrimSpace(string(b)) == strconv.Itoa(tokens) {
			return false, nil
		}
	}
	if err := writeFileAtomic(s.contextFilePath(), []byte(strconv.Itoa(tokens)+"\n"), 0o644); err != nil {
		return false, err
	}
	return cur != tokens, nil
}

// contextSyncOnce: one round of the loop below.
func (s *AssistantService) contextSyncOnce(ctx context.Context) {
	n, ok := s.loadLocalContext(ctx)
	if !ok {
		return // the setting could not be read: leave the file alone
	}
	s.lc.mu.Lock()
	s.lc.tokens, s.lc.at = n, time.Now()
	s.lc.mu.Unlock()
	s.noteContextStepDown()
	changed, err := s.syncContextFile(n)
	if err != nil {
		log.Printf("[assistant] could not write %s: %v", assistantContextFile, err)
		return
	}
	if changed {
		log.Printf("[assistant] context size of this node's server is now %d tokens (the start script restarts the server)", n)
		// The server restarts on its own; the fitness check runs again afterwards and shows the real context and memory verdict (after model changes it does the same).
		if s.modelPresent() && s.contextSupported() {
			s.startModelCheck("system")
		}
	}
}

// noteContextStepDown records a step-down of the start script (wrapper 4, state line reason=oom stepat=<epoch>): one log line and one audit record per step, however
// often the state line is read and across restarts of the control plane (the last recorded time is kept next to the state file).
func (s *AssistantService) noteContextStepDown() {
	if s == nil || !s.localDir() {
		return
	}
	g, ok := readAssistantGate(s.dir)
	if !ok || g.Wrapper < assistantWrapperOOM || g.Reason != "oom" || g.StepAt <= 0 {
		return
	}
	last := s.lc.steppedAudited.Load()
	if last == 0 {
		if b, err := os.ReadFile(filepath.Join(s.dir, assistantStepAuditedFile)); err == nil {
			last, _ = strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
		}
	}
	if g.StepAt <= last {
		s.lc.steppedAudited.Store(last)
		return
	}
	s.lc.steppedAudited.Store(g.StepAt)
	if err := writeFileAtomic(filepath.Join(s.dir, assistantStepAuditedFile), []byte(strconv.FormatInt(g.StepAt, 10)+"\n"), 0o644); err != nil {
		log.Printf("[assistant] could not write %s: %v", assistantStepAuditedFile, err)
	}
	node := assistantSelfNode()
	log.Printf("[assistant] context stepped down: the server was killed twice at the same context within 30 minutes (most likely out of memory at the limit of %d bytes); asked %d, running with %d tokens on node %q", g.MemLimit, g.CtxWant, g.Ctx, node)
	emit := s.lc.audit
	if emit == nil && s.a != nil && s.a.Audit != nil {
		emit = s.a.Audit.Enqueue
	}
	if emit != nil {
		name := ""
		if m, ok := s.model(); ok {
			name = m.Name
		}
		emit(AuditEvent{Category: AuditCatConfig, Action: "assistant_context_stepped_down", Outcome: "success", Severity: "warning", Actor: "system", ActorRole: "system", AuthMethod: "system",
			TargetType: "assistant_settings", TargetID: "local_context", Details: map[string]any{"node": node, "asked_tokens": g.CtxWant, "applied_tokens": g.Ctx, "memory_limit_bytes": g.MemLimit, "model": name, "reason": "oom", "step_at": g.StepAt}})
	}
}

// startContextSync keeps the file equal to the setting for as long as the control plane runs (every node does it for its own models volume).
func (s *AssistantService) startContextSync(ctx context.Context) {
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[assistant] context sync panic: %v", r)
			}
		}()
		t := time.NewTicker(15 * time.Second)
		defer t.Stop()
		for {
			s.contextSyncOnce(ctx)
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
}

// ---- what the start script reports ----

// contextSupported: does this node's start script read .assistant-context (wrapper 3 or later).
func (s *AssistantService) contextSupported() bool {
	g, ok := readAssistantGate(s.dir)
	return ok && g.Wrapper >= assistantWrapperContext
}

// serverContext is the context the node's server was started with, from the start script's state line: 4096 for an older script (it has the value built in), 0 when
// unknown (no state yet, waiting for a model, no service).
func (s *AssistantService) serverContext() int {
	g, ok := readAssistantGate(s.dir)
	if !ok || g.State != "running" {
		return 0
	}
	if g.Wrapper >= assistantWrapperContext {
		return g.Ctx
	}
	return localContextDefault
}

// effectiveLocalContext is the context to size prompts for. Requests that go to a peer node's assistant or to an address in the settings are sized for 4096 (the other
// server's context is not known here); a request served by this node's own server is sized for what that server was started with.
func (s *AssistantService) effectiveLocalContext(ctx context.Context) int {
	if ep := s.endpoint(ctx); ep.Via != "local" {
		return localContextDefault
	}
	if n := s.serverContext(); n >= localContextDefault {
		return n
	}
	return localContextDefault
}

// assistantMemoryLimit is the memory limit of this node's assistant container: what the start script read from its own cgroup (wrapper 3), else the value the
// compose file passes to the control plane (QUBESIGHT_ASSISTANT_MEMORY). source: container | env | "" (unknown).
func (s *AssistantService) assistantMemoryLimit() (bytes int64, source string) {
	if g, ok := readAssistantGate(s.dir); ok && g.Wrapper >= assistantWrapperContext && g.MemLimit > 0 {
		return g.MemLimit, "container"
	}
	if n := parseMemBytes(os.Getenv("QUBESIGHT_ASSISTANT_MEMORY")); n > 0 {
		return n, "env"
	}
	return 0, ""
}

// ---- the status block and the route ----

// ContextEstimate is the memory estimate of one allowed context size for the active model.
type ContextEstimate struct {
	Tokens    int   `json:"tokens"`
	KVBytes   int64 `json:"kv_bytes"`
	NeedBytes int64 `json:"need_bytes"`
	// Fits: need <= the assistant's memory limit; absent when the limit is unknown.
	Fits *bool `json:"fits,omitempty"`
	// AboveModel: more than the context the model was trained for (answers may get worse).
	AboveModel bool `json:"above_model_context,omitempty"`
	// OverheadBytes: everything of the estimate that is neither the model file nor the key/value cache (the flat 1 GiB: compute buffers, runtime, prompt cache).
	OverheadBytes int64 `json:"overhead_bytes,omitempty"`
	// Rough: the model's metadata could not be read, the cache size is assumed (file/16384 per token).
	Rough bool `json:"rough,omitempty"`
	// Measured: "oom" = this node's server was killed at this size (or a larger one that the start script stepped down from) at the current memory limit; Fits is false then,
	// whatever the formula says.
	Measured string `json:"measured,omitempty"`
}

// AssistantContext is the "context size" block of the assistant status.
type AssistantContext struct {
	Tokens  int   `json:"tokens"`  // the setting (cluster-wide)
	Choices []int `json:"choices"` // the allowed values
	// Server: the context this node's server was started with (0 = unknown); Wanted: the value the start script was asked for (differs from Server when it fell back).
	Server int `json:"server_tokens"`
	Wanted int `json:"wanted_tokens,omitempty"`
	// Supported: this node's start script reads the setting (wrapper 3). False: the node keeps running at 4096 until its assistant service is updated.
	Supported bool `json:"supported"`
	// Phase: none (no local server on this node) | needs_update | restarting (the server has not been started with the setting yet) | fallback (the server could not start
	// with the setting and runs 4096) | ok.
	Phase string `json:"phase"`
	// Reason: with phase fallback, why the server runs below the asked value: "oom" (killed twice at the same context within 30 minutes: the start script stepped the context
	// down and stays there until the setting, the model or the memory limit changes) | "start" (it died right after its start and the script went on with 4096). StepAt: unix
	// time of the step-down (oom).
	Reason string `json:"reason,omitempty"`
	StepAt int64  `json:"step_at,omitempty"`
	// WaitingRequests: while the server has not restarted with the new value yet, the number of local requests (running here, including those served for other
	// nodes) the restart waits for. They are not stopped. 0/absent: nothing is holding the restart.
	WaitingRequests   int    `json:"waiting_requests,omitempty"`
	MemoryLimitBytes  int64  `json:"memory_limit_bytes,omitempty"`
	MemoryLimitSource string `json:"memory_limit_source,omitempty"` // container | env
	ModelBytes        int64  `json:"model_bytes,omitempty"`
	// ModelSlow: the model file alone is at least ctxSlowFilePercent of the memory limit: the weights do not stay in memory, the model runs very slowly on this node even if the server is never killed.
	ModelSlow       bool              `json:"model_slow,omitempty"`
	KVBytesPerToken int64             `json:"kv_bytes_per_token,omitempty"` // 0: the model's metadata could not be read, no estimate
	ModelContext    int               `json:"model_context_tokens,omitempty"`
	OverheadBytes   int64             `json:"overhead_bytes,omitempty"` // the flat part of every estimate (ctxFlatOverhead)
	Estimates       []ContextEstimate `json:"estimates,omitempty"`
}

func (s *AssistantService) contextStatus(ctx context.Context) AssistantContext {
	out := AssistantContext{Tokens: s.localContextTokens(ctx), Choices: localContextChoices, Phase: "none"}
	if s.dir == "" || s.envURL != "" || !s.localDir() {
		return out
	}
	g, have := readAssistantGate(s.dir)
	if !s.serviceHere(ctx) {
		return out
	}
	out.Supported = have && g.Wrapper >= assistantWrapperContext
	out.Server = s.serverContext()
	if out.Supported {
		out.Wanted = g.CtxWant
	}
	if out.Supported && g.Wrapper >= assistantWrapperOOM {
		out.Reason, out.StepAt = g.Reason, g.StepAt
	}
	switch {
	case !have || g.State == "":
		out.Phase = "restarting"
	case !out.Supported:
		out.Phase = "needs_update"
	case g.State == "running" && out.Server != out.Tokens && out.Wanted == out.Tokens:
		out.Phase = "fallback"
	case g.State == "running" && out.Server != out.Tokens:
		out.Phase = "restarting"
	default:
		out.Phase = "ok"
	}
	if out.Phase == "restarting" && have && g.State == "running" {
		out.WaitingRequests = s.runningLocalRequests()
	}
	out.MemoryLimitBytes, out.MemoryLimitSource = s.assistantMemoryLimit()
	m, ok := s.model()
	if !ok {
		return out
	}
	out.ModelBytes, out.OverheadBytes = m.Size, ctxFlatOverhead
	out.ModelSlow = modelTooBigForLimit(m.Size, out.MemoryLimitBytes)
	meta, err := s.lc.meta.get(s.modelPath())
	readable := err == nil && meta.kvBytesPerToken() > 0
	if readable {
		out.KVBytesPerToken, out.ModelContext = meta.kvBytesPerToken(), meta.ContextLength
	}
	for _, n := range localContextChoices {
		var need, kv int64
		var ok bool
		if readable {
			need, kv, ok = contextNeedBytes(meta, m.Size, n)
		} else {
			need, kv, ok = contextRoughNeedBytes(m.Size, n)
		}
		if !ok {
			return out
		}
		e := ContextEstimate{Tokens: n, KVBytes: kv, NeedBytes: need, OverheadBytes: need - m.Size - kv, Rough: !readable, AboveModel: readable && meta.ContextLength > 0 && n > meta.ContextLength}
		if out.MemoryLimitBytes > 0 {
			fits := need <= out.MemoryLimitBytes
			e.Fits = &fits
		}
		// A measurement beats the formula: the start script stepped the context down because the server was killed at the sizes above the applied one.
		if out.Reason == "oom" && out.Server > 0 && n > out.Server && n <= out.Wanted {
			fits := false
			e.Fits, e.Measured = &fits, "oom"
		}
		out.Estimates = append(out.Estimates, e)
	}
	return out
}

func ctxGiB(b int64) float64 { return float64(b) / (1 << 30) }

// raiseMemoryHint is the one sentence that tells how to raise the assistant's memory limit, for the layouts the product has. The commands are the ones in docs/INSTALL.md.
func raiseMemoryHint(needBytes int64) Loc {
	g := int(math.Ceil(ctxGiB(needBytes)))
	return Lf("Bellek sınırını sunucuda yükseltin: tek sunucuda ya da kurulum betiğiyle kurulmuş düğümde kurulum dizinindeki .env dosyasına ASSISTANT_MEMORY=%dG yazın (ya da ./install.sh --assistant-memory %dG çalıştırın) ve asistanı yeniden oluşturun: docker compose up -d --no-deps --force-recreate assistant; "+
		"sihirbazla eklenmiş küme düğümünde düğümün dizinindeki (/opt/qubesight-node) .env dosyasına ASSISTANT_MEMORY=%dG yazın ve aynı komutu o dizinde çalıştırın",
		"Raise the memory limit on the server: on a single server or a node installed with the setup script put ASSISTANT_MEMORY=%dG in the .env file of the install directory (or run ./install.sh --assistant-memory %dG) and re-create the assistant: docker compose up -d --no-deps --force-recreate assistant; "+
			"on a cluster node added with the wizard put ASSISTANT_MEMORY=%dG in the .env file of the node directory (/opt/qubesight-node) and run the same command in that directory",
		g, g, g)
}

// runningLocalRequests: the local model requests running on this node's assistant now (the slot holder of the local queue, plus requests served for other nodes).
func (s *AssistantService) runningLocalRequests() int {
	n := int(s.lc.peerBusy.Load())
	s.lq.mu.Lock()
	if s.lq.busy {
		n++
	}
	s.lq.mu.Unlock()
	return n
}

// fillNodeContext adds this node's side of the cluster-wide context setting to its heartbeat row: what it was asked for, the state, its own memory limit and
// its own estimates (the limit is per node, the setting is shared), so every node's page can say which node cannot hold the value.
func (s *AssistantService) fillNodeContext(ctx context.Context, st *AssistantNodeStatus) {
	cs := s.contextStatus(ctx)
	if cs.Phase == "none" {
		return
	}
	st.ContextAsked, st.ContextPhase, st.ContextWaiting, st.ContextReason = cs.Tokens, cs.Phase, cs.WaitingRequests, cs.Reason
	st.MemoryLimitBytes, st.ContextEstimates, st.ModelSlow = cs.MemoryLimitBytes, cs.Estimates, cs.ModelSlow
}

// ctxMisfit: a node whose own memory limit cannot hold the context (need: its estimate for its model).
type ctxMisfit struct {
	Node             string
	NeedBytes, Limit int64
}

// otherNodeMisfits: the OTHER cluster nodes whose published estimate for this context size exceeds their own memory limit (empty in Community and on a single server).
func (s *AssistantService) otherNodeMisfits(ctx context.Context, tokens int) []ctxMisfit {
	var out []ctxMisfit
	rows := s.nodeStatuses
	if s.lc.nodes != nil {
		rows = s.lc.nodes
	}
	for _, n := range rows(ctx) {
		if n.Self || !n.Service || n.MemoryLimitBytes <= 0 {
			continue
		}
		for _, e := range n.ContextEstimates {
			if e.Tokens == tokens && e.Fits != nil && !*e.Fits {
				out = append(out, ctxMisfit{Node: n.Node, NeedBytes: e.NeedBytes, Limit: n.MemoryLimitBytes})
			}
		}
	}
	return out
}

// slowNote: "the model will run very slowly on that node even if it is not killed" for this node and for the other nodes whose published row says so (modelTooBigForLimit); empty when none.
func (s *AssistantService) slowNote(ctx context.Context, st AssistantContext) Loc {
	var names []string
	if st.ModelSlow {
		n := assistantSelfNode()
		if n == "" {
			n = "this node"
		}
		names = append(names, fmt.Sprintf("%s (model %.1f GiB, limit %.1f GiB)", n, ctxGiB(st.ModelBytes), ctxGiB(st.MemoryLimitBytes)))
	}
	rows := s.nodeStatuses
	if s.lc.nodes != nil {
		rows = s.lc.nodes
	}
	for _, n := range rows(ctx) {
		if !n.Self && n.Service && !n.Stale && n.ModelSlow {
			names = append(names, n.Node)
		}
	}
	if len(names) == 0 {
		return Loc{}
	}
	list := strings.Join(names, ", ")
	return Lf("Model dosyası tek başına bellek sınırının en az %%%d'ini dolduruyor (%s): ağırlıklar bellekte kalamaz, sunucu öldürülmese bile model bu düğümlerde çok yavaş çalışır. ",
		"The model file alone fills at least %d %% of the memory limit (%s): the weights cannot stay in memory, so the model runs very slowly on these nodes even if the server is not killed. ", ctxSlowFilePercent, list)
}

// contextWarning is the pre-save warning for a context size: the memory it needs against the limit of THIS node and of every other node (the setting is cluster-wide,
// the limits are per node), and a context above what the model was trained for. ok=false: nothing to warn. It is a confirmation, never a block. Applies to every size in
// localContextChoices, the baseline included.
func (s *AssistantService) contextWarning(ctx context.Context, tokens int) (msg Loc, need, limit int64, warn bool) {
	// Every allowed size is checked, the smallest (4096) and the one already saved included (2.0.141, lab: on a 6 GiB node the 4096 estimate of a 5.15 GiB model is 6.71 GiB, yet 4096 was
	// saved without the warning because the baseline was skipped). It stays a confirmation, never a block: lowering the context is still allowed after the admin confirms, and the UI's
	// "does not fit" label (the same estimates, ContextEstimate.Fits) and this answer now agree for all four sizes.
	st := s.contextStatus(ctx)
	var own *ContextEstimate
	for i := range st.Estimates {
		if st.Estimates[i].Tokens == tokens {
			own = &st.Estimates[i]
		}
	}
	ownMiss := own != nil && own.Fits != nil && !*own.Fits
	others := s.otherNodeMisfits(ctx, tokens)
	slow := s.slowNote(ctx, st)
	if ownMiss || len(others) > 0 {
		if ownMiss {
			nodeTR, nodeEN := "bu düğümdeki", "on this node"
			if n := assistantSelfNode(); n != "" {
				nodeTR, nodeEN = n+" düğümündeki", "on "+nodeWordEN(n)
			}
			msg = Lf("%[1]d jetonluk bağlam yaklaşık %[2]s GiB bellek ister (model %[3]s GiB, bağlam önbelleği %[4]s GiB, hesaplama belleği, çalışma payı ve istem önbelleği %[5]s GiB) ama %[7]s asistan %[6]s GiB ile sınırlı. Yine de kaydederseniz sunucu bellek sınırı yüzünden öldürülebilir; başlatma betiği aynı bağlamda iki kez öldürüldüğünde bağlamı bir basamak düşürür (32768, 16384, 8192, 4096) ve kart bunu gösterir. ",
				"A context of %[1]d tokens needs about %[2]s GiB of memory (model %[3]s GiB, context cache %[4]s GiB, compute buffers, runtime and prompt cache %[5]s GiB) but the assistant %[8]s is limited to %[6]s GiB. If you save it anyway the server may be killed by the memory limit; when it has been killed twice at the same context the start script lowers the context one step (32768, 16384, 8192, 4096) and the card shows it. ",
				tokens, fmt.Sprintf("%.1f", ctxGiB(own.NeedBytes)), fmt.Sprintf("%.1f", ctxGiB(st.ModelBytes)), fmt.Sprintf("%.1f", ctxGiB(own.KVBytes)), fmt.Sprintf("%.1f", ctxGiB(own.OverheadBytes)), fmt.Sprintf("%.1f", ctxGiB(st.MemoryLimitBytes)), nodeTR, nodeEN)
			if own.Measured == "oom" {
				m := L("Bu düğümün sunucusu bu boyutta zaten bellek sınırı yüzünden öldürüldü (ölçüldü, tahmin değil). ", "This node's server was already killed by the memory limit at this size (measured, not an estimate). ")
				msg.TR += m.TR
				msg.EN += m.EN
			}
			need, limit = own.NeedBytes, st.MemoryLimitBytes
		}
		if len(others) > 0 {
			var list []string
			for _, o := range others {
				list = append(list, fmt.Sprintf("%s (%.1f GiB > %.1f GiB)", o.Node, ctxGiB(o.NeedBytes), ctxGiB(o.Limit))) // node (estimate > its limit): language-neutral
				if o.NeedBytes > need {
					need, limit = o.NeedBytes, o.Limit
				}
			}
			names := strings.Join(list, ", ")
			var m Loc
			if ownMiss {
				m = Lf("Ayrıca %d jetonluk bağlam şu düğümlerin bellek sınırına sığmıyor: %s. Bağlam ayarı bütün küme için tektir ama bellek sınırı düğüme özeldir; yine de kaydederseniz o düğümlerin sunucusu öldürülebilir; başlatma betiği iki ölümden sonra bağlamı bir basamak düşürür (düğüm tablosu bunu gösterir). ",
					"Also, a context of %d tokens does not fit the memory limit of these nodes: %s. The context setting is one for the whole cluster but the memory limit belongs to each node; if you save it anyway the server on those nodes may be killed; after two kills the start script lowers the context one step (the nodes table shows it). ", tokens, names)
			} else {
				m = Lf("%d jetonluk bağlam şu düğümlerin bellek sınırına sığmıyor: %s. Bağlam ayarı bütün küme için tektir ama bellek sınırı düğüme özeldir; yine de kaydederseniz o düğümlerin sunucusu öldürülebilir; başlatma betiği iki ölümden sonra bağlamı bir basamak düşürür (düğüm tablosu bunu gösterir). ",
					"A context of %d tokens does not fit the memory limit of these nodes: %s. The context setting is one for the whole cluster but the memory limit belongs to each node; if you save it anyway the server on those nodes may be killed; after two kills the start script lowers the context one step (the nodes table shows it). ", tokens, names)
			}
			msg.TR += m.TR
			msg.EN += m.EN
		}
		msg.TR += slow.TR
		msg.EN += slow.EN
		h := raiseMemoryHint(need)
		msg.TR += h.TR
		msg.EN += h.EN
		return msg, need, limit, true
	}
	if slow.TR != "" {
		// Not killed, but starved: the model file alone nearly fills the limit (ctxSlowFilePercent).
		need = st.ModelBytes*100/ctxSlowFilePercent + 1<<30
		if own != nil && own.NeedBytes > need {
			need = own.NeedBytes
		}
		h := raiseMemoryHint(need)
		return Loc{TR: slow.TR + h.TR, EN: slow.EN + h.EN}, need, st.MemoryLimitBytes, true
	}
	if own != nil && own.AboveModel {
		msg = Lf("Bu model en çok %d jeton bağlam için eğitilmiş; %d jeton daha kötü yanıtlara yol açabilir.", "This model was trained for at most %d tokens of context; %d tokens may give worse answers.", st.ModelContext, tokens)
		return msg, own.NeedBytes, st.MemoryLimitBytes, true
	}
	return Loc{}, 0, 0, false
}

func (a *Assurance) registerAssistantContextRoutes(mux *http.ServeMux, analytics func(http.HandlerFunc) http.HandlerFunc) {
	s := a.Assistant
	mux.HandleFunc("PUT /api/v1/analysis/assistant/local-context", analytics(func(w http.ResponseWriter, r *http.Request) {
		u, ok := requireRole(w, r, auth.RoleAdmin)
		if !ok {
			return
		}
		var in struct {
			Tokens int `json:"tokens"`
			// Confirm: save although the estimate says the memory limit is too small (or the model's trained context is exceeded).
			Confirm bool `json:"confirm"`
		}
		if !decodeJSON(w, r, &in) {
			return
		}
		if !validLocalContext(in.Tokens) {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("geçersiz değer (4096, 8192, 16384 ya da 32768 jeton)", "invalid value (4096, 8192, 16384 or 32768 tokens)"))
			return
		}
		prev := s.localContextTokens(r.Context())
		msg, need, limit, warn := s.contextWarning(r.Context(), in.Tokens)
		if warn && !in.Confirm {
			modelError(w, http.StatusConflict, "assistant_context_memory", msg, map[string]any{"need_bytes": need, "limit_bytes": limit, "tokens": in.Tokens})
			return
		}
		if err := s.setLocalContext(r.Context(), in.Tokens); err != nil {
			writeJSONErrorFrom(w, http.StatusInternalServerError, err)
			return
		}
		if _, err := s.syncContextFile(in.Tokens); err != nil {
			log.Printf("[assistant] could not write %s: %v", assistantContextFile, err)
		}
		det := map[string]any{"tokens": in.Tokens, "previous": prev, "memory_warning_confirmed": warn && in.Confirm}
		if warn {
			det["need_bytes"], det["limit_bytes"] = need, limit
		}
		a.auditReq(r, AuditCatConfig, "assistant_local_context_changed", "success", "assistant_settings", "local_context", det)
		// The start script restarts the server within a few seconds; the check that follows shows the real context and the memory verdict.
		if in.Tokens != prev && s.modelPresent() && s.contextSupported() {
			s.startModelCheck(u.Username)
		}
		writeJSON(w, http.StatusOK, s.status(r.Context()))
	}))
}

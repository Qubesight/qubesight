// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

// Ask AI (the tool-using chat) on the built-in local model (2.0.141). With no external provider active and a model loaded, the chat loop runs on the local
// llama-server: every step is one JSON object that the server enforces as a grammar (response_format json_schema), so no native tool calling is needed.
//
// What is different from the external engine:
//   - no total turn timeout (chatTurnTimeout): a local answer on a CPU can take many minutes; the turn ends by the user's cancel, the local health watch
//     or the administrator's wait limit (ai_local_infer.go);
//   - the SSE stream carries keep-alive comments and the server's write deadline is lifted, so the stream (and the UI proxy, which cuts an idle
//     connection at 600 s) stays open for as long as the answer takes;
//   - nothing leaves the installation: no masking and no outside-data policy (policy open); role checks, the audit record and the write-tool confirmation
//     cards stay exactly as they are;
//   - a context gate (below): a doomed request is not sent to a server whose context is too small;
//   - the volatile part of the system prompt (current time, Investigate evidence) is placed after the stable tool catalog so llama-server's prompt cache
//     keeps the long, unchanging prefix between steps and between questions.

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/llm"
)

const (
	chatEngineLocal    = "local"
	chatEngineExternal = "external"
	// chatLocalProviderName names the built-in local model in run records, audit records and labels.
	chatLocalProviderName = "QubeSight local model"
	// chatCharsPerToken: the repo has no tokenizer; characters / 3 is the conservative estimate used by the context gate (JSON schemas, Turkish text and
	// SQL tokenise densely: the 25,000-character first prompt is about 8,300 tokens).
	chatCharsPerToken = 3
	// chatLocalToolResultMax: the largest tool result the chat's local engine sends back to the model (characters). The large model gets 14,000; on a CPU every result token is
	// evaluated at ~9 tokens/s, so 14,000 characters are ~6 minutes of waiting and ~4,700 tokens of a small context. The gate reserves exactly this much.
	chatLocalToolResultMax = 8000
)

// chatLocalKeepAlive: an SSE comment is written this often while a local turn runs (the UI proxy's idle limit is 600 s). A variable for tests.
var chatLocalKeepAlive = 15 * time.Second

// localModelRow is the synthetic provider row that names the built-in local model (the assistant container) in run records and labels.
func localModelRow(a *Assurance) *llmProvider {
	return &llmProvider{Name: chatLocalProviderName, Model: assistantLabelOf(a)}
}

// localModelProvider sends one request to the built-in local model through the assistant's local queue (the same path the other local AI
// features use: single-flight, preemption, one retry for a truncated schema answer). hook replaces the call in tests.
type localModelProvider struct {
	a    *Assurance
	svc  *AssistantService // set where only the service is at hand (the chat availability); a is used otherwise
	hook func(ctx context.Context, req llm.Request) (llm.Response, error)
}

func (p localModelProvider) service() *AssistantService {
	if p.svc != nil {
		return p.svc
	}
	if p.a != nil {
		return p.a.Assistant
	}
	return nil
}

func (p localModelProvider) Chat(ctx context.Context, req llm.Request) (llm.Response, error) {
	if p.hook != nil {
		return p.hook(ctx, req)
	}
	svc := p.service()
	if svc == nil {
		return llm.Response{}, errors.New("the built-in local model is not available")
	}
	resp, _, err := svc.completeWith(ctx, req, nil, true)
	return resp, err
}

func (p localModelProvider) Models(context.Context) ([]string, error) {
	return []string{p.service().modelLabel()}, nil
}

// ---- what the running server reports ----

// localCtxSeen remembers the last context the local server reported (per service): a sleeping llama-server (idle unload) does not report it.
var localCtxSeen sync.Map // *AssistantService -> int

// localServerContext is the context size (tokens) of the local model server that will answer: the live /props of that server, else the last value
// it reported, else the one the stored fitness check measured. 0 = unknown (then the gate does not refuse; the server's own refusal is shown).
// The assistant runs one slot, so n_ctx is the context one request gets.
func (s *AssistantService) localServerContext(ctx context.Context) int {
	if s == nil {
		return 0
	}
	cctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	if resp, err := s.request(cctx, http.MethodGet, "/props", nil); err == nil {
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			var p struct {
				Default struct {
					NCtx int `json:"n_ctx"`
				} `json:"default_generation_settings"`
			}
			if json.Unmarshal(b, &p) == nil && p.Default.NCtx > 0 {
				localCtxSeen.Store(s, p.Default.NCtx)
				return p.Default.NCtx
			}
		}
	}
	if v, ok := localCtxSeen.Load(s); ok {
		return v.(int)
	}
	if mc := s.modelCheck(ctx); mc != nil && mc.ContextTokens > 0 {
		return mc.ContextTokens
	}
	return 0
}

// servedPublishedSpeed: when requests are routed to a peer (this node's model is too slow or does not fit), the generation speed that peer publishes in its heartbeat row and true; 0 when it publishes none.
// false: this node's own assistant serves the turn.
func (s *AssistantService) servedPublishedSpeed(ctx context.Context) (gen float64, peer bool) {
	ep := s.endpoint(ctx)
	if ep.Via != "peer" || ep.Node == "" {
		return 0, false
	}
	_, gen = s.peerPublishedSpeeds(ctx, ep.Node)
	return gen, true
}

// localChatAvailability fills the status of Ask AI on the local model: the model name, the speed and the context the fitness check / the server report.
func (s *AssistantService) localChatAvailability(ctx context.Context, out chatAvailability) (chatAvailability, *llmProvider, llm.Provider) {
	out.Available, out.Engine, out.Model = true, chatEngineLocal, s.modelLabel()
	if tps, peer := s.servedPublishedSpeed(ctx); peer {
		out.TokensPerSecond = tps // a turn routed to a peer runs there: the footer shows that node's speed (0 = it publishes none: no figure), never this node's own check
	} else if mc := s.modelCheck(ctx); mc != nil && !mc.Running {
		out.TokensPerSecond = mc.TokensPerSecond
	}
	out.ContextTokens = s.localServerContext(ctx)
	return out, &llmProvider{Name: chatLocalProviderName, Model: out.Model}, localModelProvider{svc: s}
}

// ---- the context gate ----

// chatEstimateTokens: characters / chatCharsPerToken (rounded up), counted in characters, not bytes.
func chatEstimateTokens(s string) int {
	return (utf8.RuneCountInString(s) + chatCharsPerToken - 1) / chatCharsPerToken
}

func chatRequestTokens(req llm.Request) int {
	n := utf8.RuneCountInString(req.System)
	for _, m := range req.Messages {
		n += utf8.RuneCountInString(m.Content)
	}
	return (n + chatCharsPerToken - 1) / chatCharsPerToken
}

// localContextMsg is the ONE place of the wording shown when the local server's context is too small. The pointer at the end names the setting without
// a menu path that could be wrong: the assistant's context size is raised either in the assistant settings or on the server that runs the model.
// measured: the prompt was counted by the model server's own tokenizer; otherwise it is the characters / 3 estimate and the text says so.
func localContextMsg(have, need int, measured bool) Loc {
	if measured {
		return Lf("Bu sunucudaki yerel model %d jetonluk bağlamla çalışıyor; bu soru yaklaşık %d jeton gerektiriyor (istem ve araç kataloğu modelin kendi sayacıyla sayıldı; bir araç sonucu ve cevap için pay eklendi). Asistanın bağlam boyutunu artırın (asistan ayarlarında ya da yerel modeli çalıştıran sunucuda) ve soruyu yeniden sorun.",
			"The local model on this server runs with a context of %d tokens; this question needs about %d (the prompt and the tool catalog were counted by the model's own tokenizer; room for one tool result and the answer is added). Raise the assistant's context size (in the assistant settings or on the server that runs the local model) and ask again.",
			have, need)
	}
	return Lf("Bu sunucudaki yerel model %d jetonluk bağlamla çalışıyor; bu soru yaklaşık %d jeton gerektiriyor (istem, araç kataloğu, bir araç sonucu ve cevap için pay; tahmin: jeton başına %d karakter). Asistanın bağlam boyutunu artırın (asistan ayarlarında ya da yerel modeli çalıştıran sunucuda) ve soruyu yeniden sorun.",
		"The local model on this server runs with a context of %d tokens; this question needs about %d (the prompt, the tool catalog, room for one tool result and the answer; estimated at %d characters per token). Raise the assistant's context size (in the assistant settings or on the server that runs the local model) and ask again.",
		have, need, chatCharsPerToken)
}

// errLocalContext is the typed error of the gate (the loop returns it unchanged; it carries both texts).
type errLocalContext struct {
	have, need int
	measured   bool // the prompt was counted by the server's tokenizer (false: characters / 3)
}

func (e *errLocalContext) Error() string { return localContextMsg(e.have, e.need, e.measured).TR }
func (e *errLocalContext) Text() Loc     { return localContextMsg(e.have, e.need, e.measured) }
func (e *errLocalContext) Loc() auth.LocText {
	m := localContextMsg(e.have, e.need, e.measured)
	return auth.LocText{TR: m.TR, EN: m.EN}
}

// localNeedFrom is what a request needs from the server's context given its prompt size: the prompt, the answer budget and, on the first call of a turn,
// room for one tool result (an estimate: it does not exist yet and JSON tokenises densely). The gate and the status (the minimum it announces before the user
// types) both end here.
func localNeedFrom(promptTokens, maxTokens, reserveChars int) int {
	need := promptTokens + maxTokens
	if reserveChars > 0 {
		need += (reserveChars + chatCharsPerToken - 1) / chatCharsPerToken
	}
	return need
}

// toolResultReserve is the tool-result room (characters) the first call reserves: the large chat limit, 0 when no room is reserved.
func toolResultReserve(reserve bool, chars int) int {
	if !reserve {
		return 0
	}
	return chars
}

// localNeedTokens is localNeedFrom with the characters / 3 estimate of the prompt (no model server at hand).
func localNeedTokens(req llm.Request, reserveToolResult bool) int {
	return localNeedFrom(chatRequestTokens(req), req.MaxTokens, toolResultReserve(reserveToolResult, chatToolResultMax))
}

// localContextCheck compares the context the server reports with what the request needs (estimated prompt). nil = fits, or the context is unknown (have <= 0).
func localContextCheck(have int, req llm.Request, reserveToolResult bool) *errLocalContext {
	return localContextCheckN(have, chatRequestTokens(req), false, req.MaxTokens, toolResultReserve(reserveToolResult, chatToolResultMax))
}

// localContextCheckN is the gate with an already counted prompt (measured: by the server's tokenizer).
func localContextCheckN(have, promptTokens int, measured bool, maxTokens, reserveChars int) *errLocalContext {
	if have <= 0 {
		return nil
	}
	if need := localNeedFrom(promptTokens, maxTokens, reserveChars); need > have {
		return &errLocalContext{have: have, need: need, measured: measured}
	}
	return nil
}

// chatMinQuestionChars is the length of the question the announced minimum allows for (a short ordinary question).
const chatMinQuestionChars = 200

// chatLocalMinimum is what the gate will decide for a fresh conversation on this build: the real first prompt (instructions, the organisation block, the
// tool catalog as the chat builds it, the time line) with a short question, one tool call and the answer budget. withEvidence adds the largest Investigate evidence block.
// The longer of the two languages counts. The stable prefix (instructions + organisation block + catalog) is counted by the model server's own tokenizer when it
// answers (measured=true; cached per model, see assistant_tokens.go); the variable rest is the characters / 3 estimate, the evidence block at its largest. Without
// an answering server the whole prompt is the old estimate (measured=false).
func (a *Assurance) chatLocalMinimum(ctx context.Context, withEvidence bool) (need int, measured bool) {
	question := strings.Repeat("x", chatMinQuestionChars)
	best, bestMeasured := 0, true
	for _, lang := range []string{"tr", "en"} {
		prefix, tail := a.localPromptParts(ctx, lang, withEvidence)
		prompt, ok := chatEstimateTokens(prefix+tail+question), false
		if a.Assistant != nil {
			if pn, pok := a.Assistant.stableTokens(ctx, prefix); pok {
				prompt, ok = pn+chatEstimateTokens(tail+question)+chatTemplateBase+chatTemplatePerMessage, true
			}
		}
		if n := localNeedFrom(prompt, chatAnswerTokens, chatLocalToolResultMax); n > best {
			best = n
		}
		bestMeasured = bestMeasured && ok
	}
	return best, bestMeasured
}

// localPromptParts builds the stable prefix (instructions + organisation block + tool catalog) and the volatile tail of the local chat prompt for the user in ctx (the tools the role may
// use) and a language, exactly as the chat handler does; withEvidence adds the largest Investigate evidence block to the tail. The minimum, the warm-up and the estimate all read it.
func (a *Assurance) localPromptParts(ctx context.Context, lang string, withEvidence bool) (prefix, tail string) {
	tools := a.chatTools(nil)
	for _, wt := range a.aiWriteTools() {
		tools = append(tools, chatTool{Name: wt.Name, Description: wt.Description, Schema: wt.Schema})
	}
	if u, ok := auth.UserFromContext(ctx); ok { // the same tools the chat sends this user: the announced minimum is what the gate will decide
		tools = a.chatToolsForRole(u, tools)
	}
	loc := time.UTC
	if a.Assistant != nil {
		loc = a.Assistant.displayLoc(ctx) // the display zone the real turn names in its prompt
	}
	ag := &chatAgent{local: true, compactLocal: true, tools: tools, lang: lang, now: time.Now().UTC(), zone: loc.String(), loc: loc, org: a.orgText(ctx, "chat")}
	if withEvidence {
		ag.evidence = strings.Repeat("x", chatEvidenceBudget)
	}
	sys, tail := ag.buildSystem()
	return sys + chatToolCatalogLocal(tools), tail
}

// withLocalContext answers GET /analysis/chat/status?local=1: the agent and flow pickers ask whether the LOCAL model could run a tool loop even while an
// external provider answers the chat. The context_* fields then describe the local model (engine stays "external"); with no local model loaded, or when the
// local engine answers anyway, the status is returned unchanged.
func (a *Assurance) withLocalContext(ctx context.Context, av chatAvailability) chatAvailability {
	if av.Engine != chatEngineExternal || a.Assistant == nil || !a.Assistant.localModelUsable(ctx) {
		return av
	}
	av.ContextTokens = a.Assistant.localServerContext(ctx)
	a.fillLocalContext(ctx, &av)
	return av
}

// fillLocalContext adds to the status of the local engine what the gate will decide before the user types: the minimum this installation needs, whether
// the server's context meets it (an unknown context counts as ok: the gate does not refuse then) and the exact refusal text, for plain chat and for the
// Investigate chat (which carries evidence).
func (a *Assurance) fillLocalContext(ctx context.Context, av *chatAvailability) {
	have := av.ContextTokens
	fill := func(need int, measured bool) (int, *bool, *Loc) {
		ok := have <= 0 || have >= need
		if ok {
			return need, &ok, nil
		}
		m := localContextMsg(have, need, measured)
		return need, &ok, &m
	}
	need, measured := a.chatLocalMinimum(ctx, false)
	av.ContextNeeded, av.ContextOK, av.ContextMessage = fill(need, measured)
	needInv, measuredInv := a.chatLocalMinimum(ctx, true)
	av.ContextNeededInvestigate, av.ContextOKInvestigate, av.ContextMessageInvestigate = fill(needInv, measuredInv)
	av.ContextMeasured = measured && measuredInv
}

// chatLocalGuard stops a model call that cannot fit the server's context (the first call is checked with room for one tool result; later calls with
// the tool results already in the prompt).
type chatLocalGuard struct {
	llm.Provider
	ctxTokens int
	mu        *sync.Mutex
	calls     *int
	// svc/prefix: when set, the prompt is counted by the model server's own tokenizer (the stable prefix cached, assistant_tokens.go); otherwise it is the
	// characters / 3 estimate.
	svc    *AssistantService
	prefix string
	// toolResultChars: the room the first call reserves for one tool result (characters); the chat's local engine caps tool results lower than the large model's.
	toolResultChars int
}

func newChatLocalGuard(p llm.Provider, ctxTokens int) chatLocalGuard {
	return chatLocalGuard{Provider: p, ctxTokens: ctxTokens, mu: &sync.Mutex{}, calls: new(int), toolResultChars: chatToolResultMax}
}

// withCounter makes the guard count prompts with the model server's tokenizer; prefix is the stable start of every system prompt of the turn.
func (g chatLocalGuard) withCounter(svc *AssistantService, prefix string) chatLocalGuard {
	g.svc, g.prefix = svc, prefix
	return g
}

// withToolResultChars sets the tool-result room of the first call (the chat's local engine caps tool results at chatLocalToolResultMax).
func (g chatLocalGuard) withToolResultChars(n int) chatLocalGuard {
	g.toolResultChars = n
	return g
}

func (g chatLocalGuard) Chat(ctx context.Context, req llm.Request) (llm.Response, error) {
	g.mu.Lock()
	first := *g.calls == 0
	*g.calls++
	g.mu.Unlock()
	reserve := first && len(req.JSONSchema) > 0 && req.AcceptToolCalls
	var e *errLocalContext
	if g.svc != nil && g.ctxTokens > 0 {
		n, measured := g.svc.promptTokens(ctx, g.prefix, req)
		e = localContextCheckN(g.ctxTokens, n, measured, req.MaxTokens, toolResultReserve(reserve, g.toolResultChars))
	} else if g.toolResultChars != chatToolResultMax && reserve {
		e = localContextCheckN(g.ctxTokens, chatRequestTokens(req), false, req.MaxTokens, g.toolResultChars)
	} else {
		e = localContextCheck(g.ctxTokens, req, reserve)
	}
	if e != nil {
		return llm.Response{}, e
	}
	return g.Provider.Chat(ctx, req)
}

func chatToLLM(in []chatMessage) []llm.Message {
	out := make([]llm.Message, 0, len(in))
	for _, m := range in {
		out = append(out, llm.Message{Role: m.Role, Content: m.Content})
	}
	return out
}

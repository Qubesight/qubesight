// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/llm"
)

// Fitness check of the active model (2.0.141). After a model is activated (and on demand) a small fixed set of prompts runs through the normal local
// completion path: a JSON query plan like the Ask planner produces, a Turkish and an English sentence task. The result is a verdict ok | weak | failed |
// unknown with bilingual reasons and the measured numbers; it is stored in system_settings and shown in the assistant status. A weak or failed model stays
// usable and nothing waits for the check.
//
// BUSY IS NOT FAILED (2.0.141, lab: both nodes read "Failed" while they were busy answering questions: the check's prompts waited behind the users' requests, ran out of their budget and
// counted as "no test request was answered"). A check that meets a busy assistant (a request holds or waits for the local slot, the health probe goes unanswered while one runs, a prompt
// is preempted / refused for the queue / times out while others are served) produces no verdict: the result is "busy" (modelVerdictBusy). startModelCheck then KEEPS the last real verdict of
// the same model (its CheckedAt says when it was taken; BusyAt says that a later check could not run) and tries again every modelCheckBusyRetry, at most modelCheckBusyMax times. Only
// when there is no earlier verdict is "busy" itself stored (shown as "not checked: busy").

const (
	modelCheckKey      = "assistant_model_check"
	modelVerdictOK     = "ok"
	modelVerdictWeak   = "weak"
	modelVerdictFailed = "failed"
	modelVerdictUnk    = "unknown"
	// modelVerdictBusy: the check could not run now because the assistant was busy answering questions (not a verdict about the model).
	modelVerdictBusy = "busy"
	// modelMinTokensPerSecond: below this the answers take too long to be useful (a question needs a few hundred tokens).
	modelMinTokensPerSecond = 3.0
)

// Timing of the check; variables so that tests can shorten them.
var (
	// modelCheckSettle: after an activation the wrapper needs a few seconds to notice the new generation and stop the old server; the check must not talk to it.
	modelCheckSettle   = 10 * time.Second
	modelCheckLoadWait = 10 * time.Minute
	modelCheckPoll     = 3 * time.Second
	modelPromptBudget  = 10 * time.Minute
	// modelCheckBusyRetry / modelCheckBusyMax: a check that met a busy assistant is started again after this long, at most this many times (1 hour in all).
	modelCheckBusyRetry = 5 * time.Minute
	modelCheckBusyMax   = 12
)

// ModelCheckPrompt is the outcome of one fixed prompt.
type ModelCheckPrompt struct {
	Name         string  `json:"name"` // json_plan | turkish | english
	OK           bool    `json:"ok"`
	Error        string  `json:"error,omitempty"`
	Seconds      float64 `json:"seconds"`
	OutputTokens int     `json:"output_tokens"`
}

// ModelCheck is the stored result.
type ModelCheck struct {
	Running          bool   `json:"running"`
	Verdict          string `json:"verdict,omitempty"` // ok | weak | failed | unknown
	Reasons          []Loc  `json:"reasons,omitempty"`
	ModelName        string `json:"model_name,omitempty"`
	ModelSHA256      string `json:"model_sha256,omitempty"`
	FileBytes        int64  `json:"file_bytes,omitempty"`
	MemoryLimitBytes int64  `json:"memory_limit_bytes,omitempty"` // 0: unknown (neither the start script nor the compose file told the control plane)
	// MemoryNeedBytes: the estimate (model + context cache + overhead, assistant_context.go) for the context the server runs with; 0 when it could not be estimated.
	MemoryNeedBytes int64   `json:"memory_need_bytes,omitempty"`
	LoadSeconds     float64 `json:"load_seconds,omitempty"`
	ContextTokens   int     `json:"context_tokens,omitempty"`
	Params          int64   `json:"n_params,omitempty"`
	TokensPerSecond float64 `json:"tokens_per_second,omitempty"`
	// PromptTokensPerSecond / GenTokensPerSecond: the server's own timings of the fixed prompts (prompt evaluation and generation, separately); the Ask AI estimate uses them.
	PromptTokensPerSecond float64            `json:"prompt_tokens_per_second,omitempty"`
	GenTokensPerSecond    float64            `json:"gen_tokens_per_second,omitempty"`
	Prompts               []ModelCheckPrompt `json:"prompts,omitempty"`
	CheckedAt             *time.Time         `json:"checked_at,omitempty"`
	CheckedBy             string             `json:"checked_by,omitempty"`
	// BusyAt: the last time a newer check could not run because the assistant was busy answering questions; the verdict above is the last real one (CheckedAt says when it was taken).
	BusyAt *time.Time `json:"busy_at,omitempty"`
}

type modelCheckState struct {
	mu       sync.Mutex
	running  bool
	cur      *ModelCheck
	loadedAt time.Time
	noAuto   bool // tests: an activation does not start a check
}

func (s *AssistantService) modelCheckSettingKey() string {
	if n := assistantSelfNode(); n != "" {
		return modelCheckKey + "/" + n
	}
	return modelCheckKey
}

// modelCheck is what the status shows: the running marker, or the last stored result of the model that is active now.
func (s *AssistantService) modelCheck(ctx context.Context) *ModelCheck {
	m, ok := s.model()
	if !ok {
		return nil
	}
	c := &s.mc
	c.mu.Lock()
	if c.running {
		c.mu.Unlock()
		return &ModelCheck{Running: true, ModelName: m.Name, ModelSHA256: m.SHA256}
	}
	if c.cur != nil && time.Since(c.loadedAt) < 30*time.Second {
		out := *c.cur
		c.mu.Unlock()
		return s.sameModel(&out, m)
	}
	c.mu.Unlock()
	var out *ModelCheck
	if db := s.db(); db != nil {
		var raw []byte
		if db.QueryRowContext(ctx, `SELECT value::text FROM system_settings WHERE key = $1`, s.modelCheckSettingKey()).Scan(&raw) == nil {
			var mc ModelCheck
			if json.Unmarshal(raw, &mc) == nil {
				out = &mc
			}
		}
		c.mu.Lock()
		c.cur, c.loadedAt = out, time.Now()
		c.mu.Unlock()
	} else {
		c.mu.Lock()
		if c.cur != nil {
			cp := *c.cur
			out = &cp
		}
		c.mu.Unlock()
	}
	if out == nil {
		return nil
	}
	return s.sameModel(out, m)
}

// sameModel hides a stored result that belongs to another model than the active one.
func (s *AssistantService) sameModel(c *ModelCheck, m ModelManifest) *ModelCheck {
	if c.ModelSHA256 != "" && m.SHA256 != "" && c.ModelSHA256 != m.SHA256 {
		return nil
	}
	c.Running = false
	return c
}

// forgetCheck drops the stored result (the model was deleted).
func (s *AssistantService) forgetCheck(ctx context.Context) {
	s.mc.mu.Lock()
	s.mc.cur, s.mc.loadedAt = nil, time.Time{}
	s.mc.mu.Unlock()
	if db := s.db(); db != nil {
		_, _ = db.ExecContext(ctx, `DELETE FROM system_settings WHERE key = $1`, s.modelCheckSettingKey())
	}
}

// modelPublished runs after the active model changed (activation or deletion): the cluster learns of it and a fitness check starts.
func (s *AssistantService) modelPublished(ctx context.Context, m ModelManifest, deleted, publish bool) {
	if publish {
		s.clusterModelPublish(ctx, m, deleted)
	}
	if deleted {
		return
	}
	s.mc.mu.Lock()
	s.mc.cur, s.mc.loadedAt = nil, time.Time{}
	auto := !s.mc.noAuto
	s.mc.mu.Unlock()
	if auto {
		s.startModelCheck("system")
	}
}

// startModelCheck starts the check in the background; false when one is already running.
func (s *AssistantService) startModelCheck(actor string) bool {
	return s.startModelCheckAttempt(actor, 0)
}

// localBusy: a request holds or waits for this node's local slot (including those served for other nodes).
func (s *AssistantService) localBusy() bool {
	return s.runningLocalRequests() > 0 || s.localQueueBusy()
}

// lastRealCheck is the stored result of the active model when it is a real verdict (ok | weak | failed), nil otherwise (no result, another model, unknown, busy).
func (s *AssistantService) lastRealCheck(ctx context.Context, sha string) *ModelCheck {
	c := &s.mc
	c.mu.Lock()
	var cur *ModelCheck
	if c.cur != nil {
		cp := *c.cur
		cur = &cp
	}
	c.mu.Unlock()
	if cur == nil {
		if db := s.db(); db != nil {
			var raw []byte
			if db.QueryRowContext(ctx, `SELECT value::text FROM system_settings WHERE key = $1`, s.modelCheckSettingKey()).Scan(&raw) == nil {
				var mc ModelCheck
				if json.Unmarshal(raw, &mc) == nil {
					cur = &mc
				}
			}
		}
	}
	if cur == nil || (sha != "" && cur.ModelSHA256 != "" && !strings.EqualFold(cur.ModelSHA256, sha)) {
		return nil
	}
	switch cur.Verdict {
	case modelVerdictOK, modelVerdictWeak, modelVerdictFailed:
		return cur
	}
	return nil
}

func (s *AssistantService) startModelCheckAttempt(actor string, attempt int) bool {
	c := &s.mc
	c.mu.Lock()
	if c.running {
		c.mu.Unlock()
		return false
	}
	c.running = true
	c.mu.Unlock()
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[assistant] model check panic: %v", r)
				c.mu.Lock()
				c.running = false
				c.mu.Unlock()
			}
		}()
		res := s.runModelCheck(actor)
		t := time.Now().UTC()
		busy := res.Verdict == modelVerdictBusy
		kept := ""
		if busy {
			// No verdict about the model: the last real one of the same model stays (CheckedAt = when it was taken), marked with the time of this attempt.
			if prev := s.lastRealCheck(context.Background(), res.ModelSHA256); prev != nil {
				prev.BusyAt = &t
				res, kept = *prev, prev.Verdict
			} else {
				res.CheckedAt, res.CheckedBy, res.BusyAt = &t, actor, &t
			}
		} else {
			res.CheckedAt, res.CheckedBy = &t, actor
		}
		if db := s.db(); db != nil {
			if b, err := json.Marshal(res); err == nil {
				_, _ = db.ExecContext(context.Background(), `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())
					ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, s.modelCheckSettingKey(), string(b))
			}
		}
		c.mu.Lock()
		c.running, c.cur, c.loadedAt = false, &res, time.Now()
		c.mu.Unlock()
		details := map[string]any{"verdict": res.Verdict, "tokens_per_second": res.TokensPerSecond, "by": actor}
		if busy {
			details["busy"], details["kept_verdict"], details["attempt"] = true, kept, attempt+1
		}
		s.a.auditModelSystem("assistant_model_check_done", "success", res.ModelName, details)
		if busy && attempt < modelCheckBusyMax {
			sha := res.ModelSHA256
			time.AfterFunc(modelCheckBusyRetry, func() {
				if m, ok := s.model(); ok && strings.EqualFold(m.SHA256, sha) {
					s.startModelCheckAttempt(actor, attempt+1)
				}
			})
		}
	}()
	return true
}

// parseMemBytes reads a compose-style memory value (6G, 6GiB, 6144m, 6442450944).
func parseMemBytes(v string) int64 {
	v = strings.ToLower(strings.TrimSpace(v))
	if v == "" {
		return 0
	}
	mult := int64(1)
	for _, u := range []struct {
		suf string
		m   int64
	}{{"gib", 1 << 30}, {"mib", 1 << 20}, {"kib", 1 << 10}, {"gb", 1 << 30}, {"mb", 1 << 20}, {"kb", 1 << 10}, {"g", 1 << 30}, {"m", 1 << 20}, {"k", 1 << 10}, {"b", 1}} {
		if strings.HasSuffix(v, u.suf) {
			v, mult = strings.TrimSpace(strings.TrimSuffix(v, u.suf)), u.m
			break
		}
	}
	n, err := strconv.ParseFloat(v, 64)
	if err != nil || n <= 0 {
		return 0
	}
	return int64(n * float64(mult))
}

// localGET reads a path of THIS node's llama-server (not the cluster-selected endpoint: the check is about this node's model).
func (s *AssistantService) localGET(ctx context.Context, path string) ([]byte, int, error) {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, s.localBase()+path, nil)
	if err != nil {
		return nil, 0, err
	}
	if k := s.loadSettings(ctx).Key; k != "" {
		req.Header.Set("Authorization", "Bearer "+k)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return b, resp.StatusCode, nil
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// busyCheck: the check met a busy assistant (see the header): no verdict, the numbers measured so far are dropped.
func busyCheck(res ModelCheck) ModelCheck {
	return ModelCheck{ModelName: res.ModelName, ModelSHA256: res.ModelSHA256, FileBytes: res.FileBytes, MemoryLimitBytes: res.MemoryLimitBytes, Verdict: modelVerdictBusy,
		Reasons: []Loc{L("asistan şu an sorulara yanıt veriyor; denetim şimdi yapılmadı, boşaldığında yinelenir (son gerçek sonuç korunur)",
			"the assistant is busy answering questions; the check was not run now and is repeated when it is idle (the last real result is kept)")}}
}

func (s *AssistantService) runModelCheck(actor string) ModelCheck {
	ctx, cancel := context.WithTimeout(withBackgroundJob(context.Background(), jobKindModelCheck), modelCheckLoadWait+3*modelPromptBudget+modelCheckSettle+time.Minute)
	defer cancel()
	var res ModelCheck
	m, ok := s.model()
	if !ok {
		res.Verdict, res.Reasons = modelVerdictUnk, []Loc{L("bu düğümde etkin model yok", "this node has no active model")}
		return res
	}
	res.ModelName, res.ModelSHA256, res.FileBytes = m.Name, m.SHA256, m.Size
	if st := s.loadSettings(ctx); st.URL != "" {
		res.Verdict = modelVerdictUnk
		res.Reasons = []Loc{L("asistan adresi başka bir sunucuya ayarlı; kontrol yalnızca bu düğümün modelini sınar", "the assistant address points to another server; the check only tests this node's model")}
		return res
	}
	res.MemoryLimitBytes, _ = s.assistantMemoryLimit()

	// Wait for the server to load the model (bounded).
	if !sleepCtx(ctx, modelCheckSettle) {
		res.Verdict, res.Reasons = modelVerdictUnk, []Loc{L("kontrol yarıda kesildi", "the check was interrupted")}
		return res
	}
	started := time.Now()
	loaded, sawBusy := false, false
	for time.Since(started) < modelCheckLoadWait {
		if _, code, err := s.localGET(ctx, "/health"); err == nil && code == http.StatusOK {
			loaded = true
			break
		}
		if s.localBusy() { // a request is being served: an unanswered probe says nothing about the model
			sawBusy = true
			break
		}
		if !sleepCtx(ctx, modelCheckPoll) {
			break
		}
	}
	res.LoadSeconds = float64(time.Since(started).Milliseconds()) / 1000
	if !loaded && sawBusy {
		return busyCheck(res)
	}
	if !loaded {
		res.Verdict = modelVerdictFailed
		res.Reasons = []Loc{Lf("sunucu modeli %d dakika içinde yükleyemedi (dosya bozuk, desteklenmeyen bir mimari ya da bellek yetersiz olabilir)",
			"the server did not load the model within %d minutes (the file may be damaged, an unsupported architecture, or memory is too small)", int(modelCheckLoadWait/time.Minute))}
		return res
	}
	// What the server reports about the loaded model.
	if b, code, err := s.localGET(ctx, "/v1/models"); err == nil && code == http.StatusOK {
		var mm struct {
			Data []struct {
				Meta struct {
					NParams int64 `json:"n_params"`
				} `json:"meta"`
			} `json:"data"`
		}
		if json.Unmarshal(b, &mm) == nil && len(mm.Data) > 0 {
			res.Params = mm.Data[0].Meta.NParams
		}
	} else {
		res.Verdict = modelVerdictFailed
		res.Reasons = []Loc{L("sunucu /v1/models isteğine yanıt vermedi", "the server did not answer /v1/models")}
		return res
	}
	if b, code, err := s.localGET(ctx, "/props"); err == nil && code == http.StatusOK {
		var p struct {
			Default struct {
				NCtx int `json:"n_ctx"`
			} `json:"default_generation_settings"`
		}
		if json.Unmarshal(b, &p) == nil {
			res.ContextTokens = p.Default.NCtx
		}
	}

	// The fixed prompts. They are background jobs behind the users' requests: with the slot held they would only wait and then run out of their budget.
	if s.localBusy() {
		return busyCheck(res)
	}
	type prompt struct {
		name   string
		system string
		user   string
		schema json.RawMessage
		pass   func(text string) bool
	}
	prompts := []prompt{
		{"json_plan", "You turn a question about database activity into a JSON query plan. Reply with one JSON object only.",
			`Question: when did ahmet run DROP DATABASE last week? Return {"user": "...", "command": "...", "period": "..."}.`,
			json.RawMessage(`{"type":"object","properties":{"user":{"type":"string"},"command":{"type":"string"},"period":{"type":"string"}},"required":["user","command","period"]}`),
			func(t string) bool {
				var o struct{ User, Command string }
				if json.Unmarshal([]byte(strings.TrimSpace(t)), &o) != nil {
					return false
				}
				return strings.Contains(strings.ToLower(o.User), "ahmet") && strings.Contains(strings.ToUpper(o.Command), "DROP")
			}},
		{"turkish", "You are a careful translator.", "Şu cümleyi İngilizceye çevir, yalnızca çeviriyi yaz: \"Kullanıcı tabloyu sildi.\"", nil,
			func(t string) bool {
				l := strings.ToLower(t)
				return strings.Contains(l, "table") && (strings.Contains(l, "delet") || strings.Contains(l, "drop") || strings.Contains(l, "remov") || strings.Contains(l, "erase"))
			}},
		{"english", "You are a careful editor.", "Rewrite this sentence in the past tense and answer with the sentence only: \"The administrator deletes the table.\"", nil,
			func(t string) bool { return strings.Contains(strings.ToLower(t), "deleted") }},
	}
	var totalOut int
	var totalDur time.Duration
	var promptN, genN int
	var promptSec, genSec float64
	errCount := 0
	busyErrs := 0
	for _, p := range prompts {
		pctx, pcancel := context.WithTimeout(ctx, modelPromptBudget)
		seed := 7
		req := llm.Request{System: p.system, Messages: []llm.Message{{Role: "user", Content: p.user}}, JSONSchema: p.schema, SchemaName: "model_check", MaxTokens: 120, Seed: &seed}
		t0 := time.Now()
		resp, _, err := s.completeWith(pctx, req, nil, true)
		budgetOut := errors.Is(pctx.Err(), context.DeadlineExceeded)
		pcancel()
		took := time.Since(t0)
		pr := ModelCheckPrompt{Name: p.name, Seconds: float64(took.Milliseconds()) / 1000, OutputTokens: resp.OutputTokens}
		if err != nil {
			pr.Error = errTextEN(err)
			errCount++
			// Cut for a user's request, refused for a full queue, or out of budget while others were served: the assistant was busy, the model was not tested.
			if errors.Is(err, errPreempted) || errors.Is(err, errQueueFull) || (budgetOut && s.localBusy()) {
				busyErrs++
			}
		} else {
			pr.OK = p.pass(resp.Text)
			totalOut += resp.OutputTokens
			totalDur += took
			if t := resp.Timings; t != nil {
				if t.PromptN > 0 && t.PromptPerSecond > 0 {
					promptN += t.PromptN
					promptSec += float64(t.PromptN) / t.PromptPerSecond
				}
				if t.PredictedN > 0 && t.PredictedPerSecond > 0 {
					genN += t.PredictedN
					genSec += float64(t.PredictedN) / t.PredictedPerSecond
				}
			}
		}
		res.Prompts = append(res.Prompts, pr)
	}
	if promptN >= 20 && promptSec > 0 {
		res.PromptTokensPerSecond = float64(int(float64(promptN)/promptSec*10+0.5)) / 10
	}
	if genN >= 8 && genSec > 0 {
		res.GenTokensPerSecond = float64(int(float64(genN)/genSec*10+0.5)) / 10
	}
	if totalDur > 0 && totalOut >= 8 {
		res.TokensPerSecond = float64(int(float64(totalOut)/totalDur.Seconds()*10+0.5)) / 10
	}

	// Verdict.
	if busyErrs > 0 {
		return busyCheck(res)
	}
	if errCount == len(prompts) {
		res.Verdict = modelVerdictFailed
		res.Reasons = []Loc{L("model yüklendi ama hiçbir deneme isteği yanıtlanmadı", "the model loaded but none of the test requests was answered")}
		return res
	}
	var weak []Loc
	for _, p := range res.Prompts {
		switch {
		case p.Name == "json_plan" && !p.OK:
			weak = append(weak, L("model soru planı için güvenilir JSON üretemiyor; sorular kural tabanlı yanıta düşebilir", "the model cannot reliably produce a JSON query plan; questions may fall back to the rule-based answer"))
		case p.Name == "turkish" && !p.OK:
			weak = append(weak, L("Türkçe görev örneği geçilemedi", "the Turkish sample task was not passed"))
		case p.Name == "english" && !p.OK:
			weak = append(weak, L("İngilizce görev örneği geçilemedi", "the English sample task was not passed"))
		}
	}
	if res.TokensPerSecond > 0 && res.TokensPerSecond < modelMinTokensPerSecond {
		weak = append(weak, Lf("model çok yavaş (%.1f token/sn): yanıtlar uzun sürer", "the model is very slow (%.1f tokens/s): answers take long", res.TokensPerSecond))
	}
	// The context the server was asked to run with is not always the one it runs with: the start script goes on with 4096 when a larger one could not start.
	if want, got := s.localContextTokens(ctx), s.serverContext(); s.contextSupported() && got > 0 && got != want {
		weak = append(weak, Lf("yapılandırılan bağlam %d jeton, sunucu %d jetonla çalışıyor (büyük bağlamla başlayamadı; çoğunlukla bellek sınırı yetmez)", "the configured context is %d tokens but the server runs with %d (it could not start with the larger one; most often the memory limit is too small)", want, got))
	}
	if lim := res.MemoryLimitBytes; lim > 0 {
		// An estimate, not a measurement (assistant_context.go): the upper-bound formula for the context the server runs with; a model whose metadata cannot be read
		// gets the same formula with an assumed cache size.
		tokens := res.ContextTokens
		if tokens <= 0 {
			tokens = localContextDefault
		}
		need, known := int64(0), false
		if meta, err := s.lc.meta.get(s.modelPath()); err == nil {
			need, _, known = contextNeedBytes(meta, res.FileBytes, tokens)
		}
		if known {
			res.MemoryNeedBytes = need
			if need > lim {
				weak = append(weak, Lf("model (%.1f GiB) %d jetonluk bağlamla yaklaşık %.1f GiB bellek ister ama asistanın bellek sınırı %.1f GiB (tahmin; bağlamı küçültün ya da sınırı yükseltin)",
					"the model (%.1f GiB) with a %d-token context needs about %.1f GiB of memory but the assistant's memory limit is %.1f GiB (an estimate; lower the context or raise the limit)",
					ctxGiB(res.FileBytes), tokens, ctxGiB(need), ctxGiB(lim)))
			}
		} else if need, _, _ = contextRoughNeedBytes(res.FileBytes, tokens); need > lim {
			res.MemoryNeedBytes = need
			weak = append(weak, Lf("model dosyası (%.1f GiB) asistanın bellek sınırına (%.1f GiB) sığmayabilir", "the model file (%.1f GiB) may not fit the assistant's memory limit (%.1f GiB)",
				ctxGiB(res.FileBytes), ctxGiB(lim)))
		}
	}
	switch {
	case len(weak) > 0:
		res.Verdict, res.Reasons = modelVerdictWeak, weak
	default:
		res.Verdict = modelVerdictOK
		res.Reasons = []Loc{L("model yüklendi ve örnek görevleri geçti", "the model loaded and passed the sample tasks")}
		if res.MemoryLimitBytes == 0 {
			res.Reasons = append(res.Reasons, L("bellek sınırı bilinmiyor; bellek payı denetlenmedi", "the memory limit is unknown; memory headroom was not checked"))
		}
	}
	return res
}

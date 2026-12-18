// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// modelFakeLlama emulates the parts of llama-server the fitness check talks to. planText is what the model answers to the JSON-plan prompt.
type modelFakeLlama struct {
	srv     *httptest.Server
	healthy atomic.Bool
	gate    chan struct{} // when set, /health waits for it to be closed
	plan    string
	chats   atomic.Int32
}

func newModelFakeLlama(t *testing.T, plan string) *modelFakeLlama {
	t.Helper()
	f := &modelFakeLlama{plan: plan}
	f.healthy.Store(true)
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			if f.gate != nil {
				<-f.gate
			}
			if !f.healthy.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_, _ = io.WriteString(w, `{"status":"ok"}`)
		case "/v1/models":
			_, _ = io.WriteString(w, `{"data":[{"id":"/var/lib/qubesight/models/model.gguf","meta":{"n_params":3000000000}}]}`)
		case "/props":
			_, _ = io.WriteString(w, `{"default_generation_settings":{"n_ctx":4096}}`)
		case "/v1/chat/completions":
			f.chats.Add(1)
			b, _ := io.ReadAll(r.Body)
			text := "The administrator deleted the table."
			switch {
			case strings.Contains(string(b), "ahmet"):
				text = f.plan
			case strings.Contains(string(b), "Kullanıcı"):
				text = "The user deleted the table."
			}
			out, _ := json.Marshal(map[string]any{"model": "x", "choices": []any{map[string]any{"message": map[string]any{"content": text}, "finish_reason": "stop"}},
				"usage": map[string]any{"prompt_tokens": 30, "completion_tokens": 40}})
			_, _ = w.Write(out)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

const goodPlan = `{"user":"ahmet","command":"DROP DATABASE","period":"last week"}`

func checkService(t *testing.T, f *modelFakeLlama) *AssistantService {
	t.Helper()
	oldS, oldL, oldP := modelCheckSettle, modelCheckLoadWait, modelCheckPoll
	modelCheckSettle, modelCheckLoadWait, modelCheckPoll = 0, 400*time.Millisecond, 10*time.Millisecond
	t.Cleanup(func() { modelCheckSettle, modelCheckLoadWait, modelCheckPoll = oldS, oldL, oldP })
	s := testModelService(t, testModelName)
	s.envURL = f.srv.URL
	s.settings, s.loadedAt = assistantSettings{Key: "k"}, time.Now().Add(time.Hour)
	return s
}

func reasonsEN(c ModelCheck) string {
	var out []string
	for _, r := range c.Reasons {
		out = append(out, r.EN)
	}
	return strings.Join(out, " | ")
}

func TestModelCheckOK(t *testing.T) {
	t.Setenv("QUBESIGHT_ASSISTANT_MEMORY", "")
	f := newModelFakeLlama(t, goodPlan)
	s := checkService(t, f)
	res := s.runModelCheck("tester")
	if res.Verdict != modelVerdictOK || len(res.Prompts) != 3 || res.ContextTokens != 4096 || res.Params != 3000000000 || res.ModelName != testModelName || res.FileBytes == 0 {
		t.Fatalf("%+v reasons=%s", res, reasonsEN(res))
	}
	for _, p := range res.Prompts {
		if !p.OK || p.OutputTokens != 40 {
			t.Fatalf("prompt %+v", p)
		}
	}
	if res.TokensPerSecond <= 0 {
		t.Fatalf("tokens per second must be measured from the usage numbers: %v", res.TokensPerSecond)
	}
	if res.MemoryLimitBytes != 0 || !strings.Contains(reasonsEN(res), "memory limit is unknown") {
		t.Fatalf("an unknown memory limit must be said, not guessed: %+v / %s", res, reasonsEN(res))
	}
	for _, r := range res.Reasons {
		if r.TR == "" || r.EN == "" {
			t.Fatalf("reasons are bilingual: %+v", r)
		}
	}
}

func TestModelCheckWeakWhenThePlanIsNotJSON(t *testing.T) {
	f := newModelFakeLlama(t, "I am sorry, I cannot do that.")
	s := checkService(t, f)
	res := s.runModelCheck("tester")
	if res.Verdict != modelVerdictWeak || !strings.Contains(reasonsEN(res), "JSON query plan") {
		t.Fatalf("%s %s", res.Verdict, reasonsEN(res))
	}
	if res.Prompts[0].Name != "json_plan" || res.Prompts[0].OK {
		t.Fatalf("%+v", res.Prompts)
	}
}

func TestModelCheckWeakWhenTheFileDoesNotFitTheMemoryLimit(t *testing.T) {
	f := newModelFakeLlama(t, goodPlan)
	s := checkService(t, f)
	t.Setenv("QUBESIGHT_ASSISTANT_MEMORY", "1M")
	res := s.runModelCheck("tester")
	if res.Verdict != modelVerdictWeak || res.MemoryLimitBytes != 1<<20 || !strings.Contains(reasonsEN(res), "memory limit") {
		t.Fatalf("%+v %s", res, reasonsEN(res))
	}
	t.Setenv("QUBESIGHT_ASSISTANT_MEMORY", "6G")
	res = s.runModelCheck("tester")
	if res.Verdict != modelVerdictOK || res.MemoryLimitBytes != 6<<30 || strings.Contains(reasonsEN(res), "unknown") {
		t.Fatalf("a tiny file fits 6G: %+v %s", res, reasonsEN(res))
	}
}

func TestModelCheckFailedWhenTheServerNeverLoadsTheModel(t *testing.T) {
	f := newModelFakeLlama(t, goodPlan)
	f.healthy.Store(false)
	s := checkService(t, f)
	res := s.runModelCheck("tester")
	if res.Verdict != modelVerdictFailed || len(res.Prompts) != 0 || f.chats.Load() != 0 {
		t.Fatalf("%+v", res)
	}
}

func TestModelCheckUnknownWithoutAModelOrWithAnotherServer(t *testing.T) {
	f := newModelFakeLlama(t, goodPlan)
	s := checkService(t, f)
	s.settings = assistantSettings{URL: "http://some-other-host:8080", Key: "k"}
	if res := s.runModelCheck("t"); res.Verdict != modelVerdictUnk || f.chats.Load() != 0 {
		t.Fatalf("a configured foreign address: %+v", res)
	}
	empty := newModelDirService(t)
	if res := empty.runModelCheck("t"); res.Verdict != modelVerdictUnk {
		t.Fatalf("no model: %+v", res)
	}
	if empty.modelCheck(context.Background()) != nil {
		t.Fatal("nothing to show without a model")
	}
}

// startModelCheck runs in the background, one at a time; the result is what status() shows and belongs to the model that was checked.
func TestModelCheckRunsInTheBackgroundOnceAndIsShownInStatus(t *testing.T) {
	f := newModelFakeLlama(t, goodPlan)
	f.gate = make(chan struct{})
	s := checkService(t, f)
	if !s.startModelCheck("tester") {
		t.Fatal("first start")
	}
	if s.startModelCheck("tester") {
		t.Fatal("a check is already running")
	}
	if c := s.modelCheck(context.Background()); c == nil || !c.Running {
		t.Fatalf("running marker: %+v", c)
	}
	close(f.gate)
	var c *ModelCheck
	for i := 0; i < 200; i++ {
		if c = s.modelCheck(context.Background()); c != nil && !c.Running {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if c == nil || c.Running || c.Verdict != modelVerdictOK || c.CheckedAt == nil || c.CheckedBy != "tester" {
		t.Fatalf("result: %+v", c)
	}
	st := s.status(context.Background())
	if st.ModelCheck == nil || st.ModelCheck.Verdict != modelVerdictOK {
		t.Fatalf("status must carry the check: %+v", st.ModelCheck)
	}
	// A result of another model is not shown for the active one.
	m, _ := readManifestFile(s.manifestPath())
	c.ModelSHA256 = strings.Repeat("a", 64)
	s.mc.mu.Lock()
	s.mc.cur, s.mc.loadedAt = c, time.Now()
	s.mc.mu.Unlock()
	m.SHA256 = strings.Repeat("b", 64)
	if err := s.writeManifest(m); err != nil {
		t.Fatal(err)
	}
	if s.modelCheck(context.Background()) != nil {
		t.Fatal("a result of an older model must not be shown")
	}
}

// ---- D6: a busy assistant is not a failed model ----

func setLocalSlotBusy(s *AssistantService, busy bool) {
	s.lq.mu.Lock()
	s.lq.busy = busy
	s.lq.mu.Unlock()
}

func waitCheck(t *testing.T, s *AssistantService, done func(*ModelCheck) bool) *ModelCheck {
	t.Helper()
	var c *ModelCheck
	for i := 0; i < 300; i++ {
		if c = s.modelCheck(context.Background()); c != nil && !c.Running && done(c) {
			return c
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("the check did not reach the expected state: %+v", c)
	return nil
}

// Lab (2026-12-17): both nodes read "Failed" while they were busy answering. The check meets a busy local slot: no prompt is sent, the stored real verdict stays (with the time it was taken)
// and says that a newer check could not run; with no earlier verdict the result is "busy", never "failed".
func TestModelCheckOnABusyAssistantKeepsTheLastVerdictAndIsNeverFailed(t *testing.T) {
	f := newModelFakeLlama(t, goodPlan)
	s := checkService(t, f)
	old := modelCheckBusyRetry
	modelCheckBusyRetry = time.Hour
	defer func() { modelCheckBusyRetry = old }()
	m, _ := s.model()
	took := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	s.mc.mu.Lock()
	s.mc.cur, s.mc.loadedAt = &ModelCheck{Verdict: modelVerdictWeak, Reasons: []Loc{L("yavaş", "slow")}, ModelName: m.Name, ModelSHA256: m.SHA256, CheckedAt: &took, CheckedBy: "admin"}, time.Now()
	s.mc.mu.Unlock()

	setLocalSlotBusy(s, true) // a user's question holds the slot
	if !s.startModelCheck("system") {
		t.Fatal("start")
	}
	c := waitCheck(t, s, func(c *ModelCheck) bool { return c.BusyAt != nil })
	if c.Verdict != modelVerdictWeak || c.CheckedAt == nil || !c.CheckedAt.Equal(took) || c.CheckedBy != "admin" || len(c.Reasons) != 1 || c.Reasons[0].EN != "slow" {
		t.Fatalf("the last real verdict must stay, with the time it was taken: %+v", c)
	}
	if f.chats.Load() != 0 {
		t.Fatalf("no test prompt may queue behind the user's request: %d", f.chats.Load())
	}

	// No earlier verdict: busy, not failed (and the heartbeat row says so).
	s.mc.mu.Lock()
	s.mc.cur, s.mc.loadedAt = nil, time.Time{}
	s.mc.mu.Unlock()
	if !s.startModelCheck("system") {
		t.Fatal("start 2")
	}
	c = waitCheck(t, s, func(c *ModelCheck) bool { return c.Verdict != "" })
	if c.Verdict != modelVerdictBusy || c.BusyAt == nil || len(c.Reasons) == 0 || c.Reasons[0].TR == "" || c.Reasons[0].EN == "" {
		t.Fatalf("%+v", c)
	}
	var row AssistantNodeStatus
	row.ModelVerdict, row.ModelVerdictBusyAt = c.Verdict, c.BusyAt
	if b, _ := json.Marshal(row); !strings.Contains(string(b), `"model_check_verdict":"busy"`) || !strings.Contains(string(b), `"model_check_busy_at"`) {
		t.Fatalf("%s", b)
	}
}

// A server that does not answer its health probe WHILE a request is served is busy, not "did not load the model"; the same server idle is still a real failure (TestModelCheckFailedWhenTheServerNeverLoadsTheModel).
func TestModelCheckUnansweredHealthProbeWhileBusyIsBusyNotFailed(t *testing.T) {
	f := newModelFakeLlama(t, goodPlan)
	f.healthy.Store(false)
	s := checkService(t, f)
	setLocalSlotBusy(s, true)
	res := s.runModelCheck("tester")
	if res.Verdict != modelVerdictBusy || f.chats.Load() != 0 {
		t.Fatalf("%+v", res)
	}
}

// A busy check is repeated when the assistant is idle again and then yields the real verdict.
func TestBusyModelCheckIsRepeatedWhenIdle(t *testing.T) {
	f := newModelFakeLlama(t, goodPlan)
	s := checkService(t, f)
	old := modelCheckBusyRetry
	modelCheckBusyRetry = 80 * time.Millisecond
	defer func() { modelCheckBusyRetry = old }()
	setLocalSlotBusy(s, true)
	if !s.startModelCheck("system") {
		t.Fatal("start")
	}
	waitCheck(t, s, func(c *ModelCheck) bool { return c.Verdict == modelVerdictBusy })
	setLocalSlotBusy(s, false)
	c := waitCheck(t, s, func(c *ModelCheck) bool { return c.Verdict == modelVerdictOK })
	if c.CheckedAt == nil || c.BusyAt != nil || len(c.Prompts) != 3 {
		t.Fatalf("%+v", c)
	}
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func withStartWarmDelays(t *testing.T, d ...time.Duration) {
	old := startWarmDelays
	startWarmDelays = d
	t.Cleanup(func() { startWarmDelays = old })
}

func waitWarm(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for i := 0; i < 100; i++ {
		if ok() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal(what)
}

// Old code: nothing warmed the local model at a control-plane start (the first question paid the cold prompt, 70 s on the lab). Now Start sends the one
// bounded warm-up request to the scripted model server by itself, without being asked by a tab or a provider switch.
func TestAssistantStartWarmsTheLocalModelOnce(t *testing.T) {
	gm, _ := testGM(t)
	llm := &fakeLLM{plans: map[string]assistantPlan{assistantWarmQuestion: emptyPlan()}}
	t.Setenv("QUBESIGHT_ASSISTANT_URL", llm.server(t).URL)
	t.Setenv("QUBESIGHT_MODELS_DIR", filepath.Join(t.TempDir(), "none")) // no models volume on this node: only the server's answer counts
	withStartWarmDelays(t, 10*time.Millisecond, 10*time.Millisecond, 10*time.Millisecond)
	s := NewAssistantService(&Assurance{GM: gm})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.Start(ctx)
	waitWarm(t, "the local model was not warmed at start", func() bool {
		llm.mu.Lock()
		defer llm.mu.Unlock()
		return llm.lastBody != nil
	})
	waitWarm(t, "warm day not recorded", func() bool { s.warmMu.Lock(); defer s.warmMu.Unlock(); return s.warmDay != "" })
	// Once: a second start-up routine in the same process and day sends nothing.
	llm.mu.Lock()
	llm.lastBody = nil
	llm.mu.Unlock()
	s.warmAtStart(ctx)
	llm.mu.Lock()
	again := llm.lastBody != nil
	llm.mu.Unlock()
	if again {
		t.Fatal("the same day must not be warmed twice")
	}
}

// An install without a local model never sends the request: the models volume is here but the model file is missing; or the server does not answer.
func TestAssistantStartNeverWarmsWithoutALocalModel(t *testing.T) {
	gm, _ := testGM(t)
	llm := &fakeLLM{plans: map[string]assistantPlan{assistantWarmQuestion: emptyPlan()}}
	srv := llm.server(t)
	t.Setenv("QUBESIGHT_ASSISTANT_URL", srv.URL)
	dir := t.TempDir() // models volume exists, the model file does not
	t.Setenv("QUBESIGHT_MODELS_DIR", dir)
	withStartWarmDelays(t, 10*time.Millisecond, 10*time.Millisecond)
	s := NewAssistantService(&Assurance{GM: gm})
	s.warmAtStart(context.Background())
	llm.mu.Lock()
	got := llm.lastBody != nil
	llm.mu.Unlock()
	if got {
		t.Fatal("warm-up sent although the model file is missing on the node that hosts the server")
	}
	// no server at all: bounded attempts, nothing sent, returns
	srv.Close()
	t.Setenv("QUBESIGHT_MODELS_DIR", filepath.Join(dir, "none"))
	s2 := NewAssistantService(&Assurance{GM: gm})
	done := make(chan struct{})
	go func() { s2.warmAtStart(context.Background()); close(done) }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("the start-up warm-up did not give up after its bounded attempts")
	}
	_ = os.Remove(dir)
}

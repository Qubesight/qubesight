// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// truncLlama: returns half JSON (finish_reason=length) to the first n calls and full JSON to the later ones; records the requests.
type truncLlama struct {
	srv   *httptest.Server
	mu    sync.Mutex
	reqs  []map[string]any
	trunc int
}

func newTruncLlama(t *testing.T, truncCalls int) *truncLlama {
	f := &truncLlama{trunc: truncCalls}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			w.WriteHeader(200)
			return
		}
		b, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		f.mu.Lock()
		f.reqs = append(f.reqs, m)
		n := len(f.reqs)
		f.mu.Unlock()
		content, fin := `{\"verdict\":\"suspicious\",\"confidence\":\"low\",\"summary\":\"kısa\",\"findings\":[{\"text\":\"x\",\"evidence\":[\"E1\"]}],\"next_steps\":[\"y\"]}`, "stop"
		if n <= f.trunc {
			content, fin = `{\"verdict\":\"suspicious\",\"confidence\":\"low\",\"summary\":\"çok uzun bir özet ki yarı`, "length"
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"m","choices":[{"message":{"role":"assistant","content":"` + content + `"},"finish_reason":"` + fin + `"}],"usage":{"prompt_tokens":1700,"completion_tokens":320}}`))
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func truncSvc(f *truncLlama) *AssistantService {
	s := NewAssistantService(nil)
	s.envURL = f.srv.URL
	return s
}

// L2: a truncated schema-bound local answer is tried once more, with a larger answer budget and a "write short" instruction.
func TestLocalTruncatedAnswerRetriedOnceShorter(t *testing.T) {
	f := newTruncLlama(t, 1)
	s := truncSvc(f)
	req := chatReq()
	req.JSONSchema = invSchema()
	req.MaxTokens = 320
	resp, _, err := s.completeWith(context.Background(), req, nil, true)
	if err != nil || resp.Truncated {
		t.Fatalf("ikinci deneme başarılı olmalı: %v %+v", err, resp)
	}
	if len(f.reqs) != 2 {
		t.Fatalf("2 istek bekleniyordu, %d", len(f.reqs))
	}
	if a, b := f.reqs[0]["max_tokens"].(float64), f.reqs[1]["max_tokens"].(float64); b <= a {
		t.Fatalf("ikinci istekte cevap payı büyümeli: %v -> %v", a, b)
	}
	if !strings.Contains(fmt.Sprint(f.reqs[1]["messages"]), "BE BRIEF") {
		t.Fatal("kısa yazma talimatı yok")
	}
}

// If it is truncated in both attempts a typed error is returned (not a raw decoding error).
func TestLocalTruncatedTwiceTypedError(t *testing.T) {
	f := newTruncLlama(t, 5)
	s := truncSvc(f)
	req := chatReq()
	req.JSONSchema = invSchema()
	req.MaxTokens = 320
	_, _, err := s.completeWith(context.Background(), req, nil, true)
	if !errors.Is(err, errLocalTruncated) {
		t.Fatalf("errLocalTruncated bekleniyordu: %v", err)
	}
	if len(f.reqs) != 2 {
		t.Fatalf("tam 2 deneme bekleniyordu, %d", len(f.reqs))
	}
}

// Investigate evaluation: a truncated answer does not give a "could not be decoded" error; a labelled rule-based evaluation is returned.
func TestInvestigateAssessFallsBackToRuleOnTruncation(t *testing.T) {
	f := newTruncLlama(t, 5)
	a := &Assurance{Assistant: truncSvc(f)}
	ev := invEvidence{Stats: invStats{WindowEvents: 12, WindowFailed: 3}}
	for _, lang := range []string{"tr", "en"} {
		as, use, err := a.assess(context.Background(), ev, lang)
		if err != nil {
			t.Fatalf("%s: hata dönmemeli: %v", lang, err)
		}
		if use.Source != "rule" || use.Fallback == nil || use.Fallback.TR == "" || use.Fallback.EN == "" {
			t.Fatalf("%s: kural kaynağı ve açıklama bekleniyordu: %+v", lang, use)
		}
		if as.Verdict == "" || as.Summary == "" || !strings.Contains(as.Summary, "12") {
			t.Fatalf("%s: değerlendirme boş: %+v", lang, as)
		}
		if strings.Contains(strings.ToLower(use.Fallback.TR+use.Fallback.EN), "unexpected end") {
			t.Fatal("ham çözme hatası sızmamalı")
		}
	}
}

// L9: while the model is being woken (warm-up call after idle sleep) a job waiting in the queue shows "waking", its position is not shown.
func TestQueuedJobShowsWakingWhileWarmUpRuns(t *testing.T) {
	f := newFakeLlama(t, 0)
	s := newLocalSvc(f)
	// warm-up call (no job context): marked waking because the model is idle
	warmDone := make(chan struct{})
	go func() {
		_, _, _ = s.completeWith(context.Background(), chatReq(), nil, true)
		close(warmDone)
	}()
	waitCond(t, func() bool { return f.inflight.Load() == 1 })
	jc := newJobCtl()
	ctx := withJobCtl(context.Background(), jc)
	go func() { _, _, _ = s.completeWith(ctx, chatReq(), nil, true) }()
	waitCond(t, func() bool { return s.lq.waiting() == 1 })
	if sn := jc.snapshot(); sn.Phase != "waking" || sn.Position != 0 {
		t.Fatalf("beklenen waking, gelen %+v", sn)
	}
	close(f.release)
	<-warmDone
}

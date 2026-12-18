// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"errors"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/llm"
)

func TestLLMVendorMessageIsTrimmedAndSanitised(t *testing.T) {
	key := "sk-ant-" + "api03-AbCdEfGhIjKlMnOpQrStUvWxYz0123456789"
	body := `{"type":"error","error":{"type":"invalid_request_error","message":"You have reached your specified workspace API usage limits. Key ` + key +
		` Authorization: Bearer abcdef123456 see https://api.example.com/v1?api_key=SECRETVALUE"}}`
	got := llmVendorMessage(&llm.HTTPError{Status: 400, Body: body})
	for _, bad := range []string{key, "AbCdEfGhIjKl", "abcdef123456", "SECRETVALUE"} {
		if strings.Contains(got, bad) {
			t.Fatalf("vendor message leaks %q: %s", bad, got)
		}
	}
	if !strings.HasPrefix(got, "HTTP 400: You have reached your specified workspace API usage limits.") {
		t.Fatalf("the vendor's reason must stay readable: %s", got)
	}
	long := llmVendorMessage(&llm.HTTPError{Status: 500, Body: strings.Repeat("slow down ", 80)})
	if r := []rune(long); len(r) > llmVendorTextMax {
		t.Fatalf("not trimmed: %d runes", len(r))
	}
	if strings.ContainsAny(llmSafeText("a\nb\t\tc"), "\n\t") {
		t.Fatal("one line only")
	}
}

func TestLLMFailureReasonClasses(t *testing.T) {
	cases := []struct {
		err    error
		tr, en string
	}{
		{&llm.HTTPError{Status: 400, Body: `{"error":{"message":"You have reached your specified workspace API usage limits"}}`}, "kota", "quota"},
		{&llm.HTTPError{Status: 429, Body: ""}, "kota", "quota"},
		{&llm.HTTPError{Status: 401, Body: "bad key"}, "kimlik", "authentication"},
		{&llm.HTTPError{Status: 503, Body: ""}, "HTTP 503", "HTTP 503"},
		{&llm.HTTPError{Status: 400, Body: "bad field"}, "reddedildi (HTTP 400)", "refused (HTTP 400)"},
		{errors.New("something else"), "yanıt alınamadı", "no usable answer"},
	}
	for _, c := range cases {
		r := llmFailureReason(c.err)
		if !strings.Contains(r.TR, c.tr) || !strings.Contains(r.EN, c.en) {
			t.Errorf("%v -> %+v, want %q / %q", c.err, r, c.tr, c.en)
		}
	}
	n := llmFallbackNotice(L("kota ya da kullanım sınırı", "quota or usage limit"))
	if n.EN != "External provider did not answer (quota or usage limit); answered by the built-in model." || !strings.HasPrefix(n.TR, "Dış sağlayıcı yanıt vermedi (kota") {
		t.Fatalf("notice = %+v", n)
	}
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/llm"
)

// 2.0.137: in a chat error, Go's internal text of network errors (address, "context deadline exceeded") is not shown to the user; the provider's own message is shown.
func TestChatErrorLocHidesGoInternals(t *testing.T) {
	timeout := &url.Error{Op: "Post", URL: "http://llm.internal:8000/v1/chat/completions", Err: fmt.Errorf("%w (Client.Timeout exceeded while awaiting headers)", context.DeadlineExceeded)}
	for name, err := range map[string]error{
		"timeout": timeout,
		"refused": &url.Error{Op: "Post", URL: "http://llm.internal:8000/v1", Err: errors.New("dial tcp 10.0.0.5:8000: connect: connection refused")},
		"dns":     &url.Error{Op: "Post", URL: "http://nohost.invalid/v1", Err: errors.New("dial tcp: lookup nohost.invalid: no such host")},
	} {
		m := chatErrorLoc(err, llm.Custom, false)
		for _, s := range []string{m.TR, m.EN} {
			if strings.Contains(s, "http://") || strings.Contains(s, "context deadline") || strings.Contains(s, "dial tcp") {
				t.Fatalf("%s: Go iç metni sızdı: %q", name, s)
			}
		}
		if m.TR == "" || m.EN == "" {
			t.Fatalf("%s: iki dilde ileti gerekli: %+v", name, m)
		}
	}
	// The provider's own message (HTTP body) stays as the detail.
	m := chatErrorLoc(&llm.HTTPError{Status: 500, Body: "upstream exploded"}, llm.Custom, false)
	if !strings.Contains(m.EN, "HTTP 500") || !strings.Contains(m.EN, "upstream exploded") || !strings.Contains(m.TR, "upstream exploded") {
		t.Fatalf("sağlayıcı ayrıntısı kayboldu: %+v", m)
	}
	// Whole-turn time limit: no detail.
	m = chatErrorLoc(timeout, llm.Custom, true)
	if strings.Contains(m.EN, "context deadline") || !strings.Contains(m.EN, "time limit") || !strings.Contains(m.TR, "süre sınırına") {
		t.Fatalf("tur süre sınırı: %+v", m)
	}
}

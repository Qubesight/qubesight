// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

func gatewayAnswer(status int, ctype, body string) *http.Response {
	h := http.Header{}
	h.Set("Content-Type", ctype)
	return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body))}
}

// 2.0.141 (F-CP1): the source node's gateway answers upstream_unavailable while its control plane is down; the node the administrator opened must say that clearly, in both languages,
// naming the source node, instead of relaying the bare gateway text.
func TestSourceNodeGatewayUnavailableBecomesAClearBilingualText(t *testing.T) {
	resp := gatewayAnswer(503, "application/json", `{"error":"upstream_unavailable","message":"Servis kısa süreliğine kullanılamıyor / Service temporarily unavailable"}`)
	if err := sourceUnavailableAnswer(resp, "192.0.2.11:3000"); err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	got := string(b)
	for _, w := range []string{"192.0.2.11:3000", `"error_en"`, "kaynak düğümünde", "source node", "source_node_unavailable"} {
		if !strings.Contains(got, w) {
			t.Errorf("missing %q in %s", w, got)
		}
	}
	if strings.Contains(got, "upstream_unavailable") || resp.StatusCode != 503 || resp.ContentLength != int64(len(b)) {
		t.Fatalf("status %d len %d/%d %s", resp.StatusCode, resp.ContentLength, len(b), got)
	}
}

func TestOtherSourceNodeAnswersAreRelayedUnchanged(t *testing.T) {
	for _, c := range []struct {
		name string
		resp *http.Response
		body string
	}{
		{"an updater error of the source node", gatewayAnswer(503, "application/json", `{"code":"updater_unavailable","message":"x"}`), `{"code":"updater_unavailable","message":"x"}`},
		{"a 200", gatewayAnswer(200, "application/json", `{"ok":true}`), `{"ok":true}`},
		{"the maintenance page", gatewayAnswer(503, "text/html; charset=utf-8", "<html>upstream_unavailable</html>"), "<html>upstream_unavailable</html>"},
	} {
		code := c.resp.StatusCode
		if err := sourceUnavailableAnswer(c.resp, "n1"); err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(c.resp.Body)
		if string(b) != c.body || c.resp.StatusCode != code {
			t.Errorf("%s: changed to %d %q", c.name, c.resp.StatusCode, b)
		}
	}
}

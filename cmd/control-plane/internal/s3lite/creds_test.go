// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package s3lite

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// With cloud credentials (Creds) every request is signed with the current temporary key and the session token takes part in the signature (x-amz-security-token).
func TestCredsSourceSignsWithSessionToken(t *testing.T) {
	var gotAuth, gotTok string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotTok = r.Header.Get("Authorization"), r.Header.Get("x-amz-security-token")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	n := 0
	c := &Client{Endpoint: srv.URL, PathStyle: true, Creds: func(ctx context.Context) (string, string, string, error) {
		n++
		return "ASIAROLE", "sek", "sess-tok", nil
	}}
	if err := c.Put(context.Background(), "b", "k", strings.NewReader("x"), 1, "2d711642b726b04401627ca9fbac32f5c8530fb1903cc4db02258717921a4881"); err != nil {
		t.Fatal(err)
	}
	if n != 1 || gotTok != "sess-tok" || !strings.Contains(gotAuth, "Credential=ASIAROLE/") || !strings.Contains(gotAuth, "x-amz-security-token") {
		t.Fatalf("auth=%q token=%q calls=%d", gotAuth, gotTok, n)
	}
	if c.AccessKey != "" || c.sessionToken != "" {
		t.Fatal("istemcinin kendisi değişmemeli (eşzamanlı istekler)")
	}
}

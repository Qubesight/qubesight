// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package cloudregion

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func fakeIMDS(t *testing.T, region string) (*httptest.Server, *int) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		switch {
		case r.Method == http.MethodPut && r.URL.Path == "/latest/api/token":
			w.Write([]byte("tok"))
		case r.Method == http.MethodGet && r.URL.Path == "/latest/meta-data/placement/region" && r.Header.Get("X-aws-ec2-metadata-token") == "tok":
			w.Write([]byte(region))
		default:
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func clearEnv(t *testing.T) {
	for _, k := range []string{"QUBESIGHT_AWS_REGION", "AWS_REGION", "AWS_DEFAULT_REGION"} {
		t.Setenv(k, "")
	}
}

// An AWS install in us-east-1 must propose us-east-1, not the old static eu-central-1 (2.0.111 F7).
func TestDefaultRegionFromIMDS(t *testing.T) {
	clearEnv(t)
	srv, calls := fakeIMDS(t, "us-east-1")
	old := imdsBase
	imdsBase = srv.URL
	t.Cleanup(func() { imdsBase = old; reset() })
	reset()
	if got := Default(context.Background(), "eu-west-1"); got != "us-east-1" {
		t.Fatalf("Default = %q, want the instance region us-east-1", got)
	}
	n := *calls
	if got := Default(context.Background(), ""); got != "us-east-1" || *calls != n {
		t.Fatalf("second call must use the cached region without IMDS calls: %q calls %d→%d", got, n, *calls)
	}
}

func TestDefaultRegionEnvWins(t *testing.T) {
	clearEnv(t)
	reset()
	t.Setenv("QUBESIGHT_AWS_REGION", "ap-southeast-2")
	if got := Default(context.Background(), "eu-west-1"); got != "ap-southeast-2" {
		t.Fatalf("Default = %q", got)
	}
}

// Off AWS (no IMDS): the last used region, else empty - never a made-up region.
func TestDefaultRegionOffAWS(t *testing.T) {
	clearEnv(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNotFound) }))
	defer srv.Close()
	old := imdsBase
	imdsBase = srv.URL
	t.Cleanup(func() { imdsBase = old; reset() })
	reset()
	if got := Default(context.Background(), "eu-west-1"); got != "eu-west-1" {
		t.Fatalf("Default = %q, want last used eu-west-1", got)
	}
	if got := Default(context.Background(), "not a region"); got != "" {
		t.Fatalf("Default = %q, want empty", got)
	}
}

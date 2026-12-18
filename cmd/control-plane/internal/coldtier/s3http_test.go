// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package coldtier_test

import (
	"context"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/coldtier"
	"github.com/qubesight/control-plane/internal/s3lite/s3litetest"
)

// 2.0.140 (F1): the ClickHouse backup check read the witness archive with an s3lite client that only knew the system roots, so it failed with
// "x509: certificate signed by unknown authority" although the store's certificate is signed by the cluster CA recorded in the setting. The shared
// constructor gives the client that CA; without it the same call must still fail (no verification bypass), and a wrong CA must not help.
func TestS3HTTPClientTrustsTheStoreCAOnly(t *testing.T) {
	srv := s3litetest.StartTLS(t)
	ctx := context.Background()

	// The old shape: the client built from the endpoint alone.
	if _, err := srv.Client.List(ctx, "b", ""); err == nil || !strings.Contains(err.Error(), "x509") {
		t.Fatalf("a client without the CA must fail certificate verification: %v", err)
	}

	hc, err := coldtier.S3HTTPClient(srv.Client.Endpoint, srv.CAPEM)
	if err != nil || hc == nil {
		t.Fatalf("client with the store CA: %v %v", hc, err)
	}
	cl := *srv.Client
	cl.HTTP = hc
	if err := cl.Put(ctx, "b", "k", strings.NewReader("x"), 1, "2d711642b726b04401627ca9fbac32f5c8530fb1903cc4db02258717921a4881"); err != nil {
		t.Fatalf("put with the store CA: %v", err)
	}
	if objs, err := cl.List(ctx, "b", ""); err != nil || len(objs) != 1 {
		t.Fatalf("list with the store CA: %v %v", objs, err)
	}

	// Another CA does not make the store trusted.
	other := s3litetest.StartTLS(t)
	hc2, err := coldtier.S3HTTPClient(srv.Client.Endpoint, other.CAPEM)
	if err != nil {
		t.Fatal(err)
	}
	cl2 := *srv.Client
	cl2.HTTP = hc2
	if _, err := cl2.List(ctx, "b", ""); err == nil || !strings.Contains(err.Error(), "x509") {
		t.Fatalf("a different CA must not verify the store: %v", err)
	}

	// No CA or a plain http endpoint: the default client; a private key or garbage in the CA field is refused.
	if hc, err := coldtier.S3HTTPClient(srv.Client.Endpoint, ""); hc != nil || err != nil {
		t.Fatalf("no CA: %v %v", hc, err)
	}
	if hc, err := coldtier.S3HTTPClient("http://127.0.0.1:9", srv.CAPEM); hc != nil || err != nil {
		t.Fatalf("plain http endpoint: %v %v", hc, err)
	}
	if _, err := coldtier.S3HTTPClient(srv.Client.Endpoint, "-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----"); err == nil {
		t.Fatal("a private key in the CA field must be refused")
	}
}

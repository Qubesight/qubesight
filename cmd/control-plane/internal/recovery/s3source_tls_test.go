// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package recovery

import (
	"context"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/s3lite/s3litetest"
)

// Disaster recovery reads the backups from the archive store. With the archive on the witness the store is https with a certificate signed by the
// cluster CA: a source without the CA must fail certificate verification (and never skip it), a source carrying the CA must read the backups.
func TestS3SourceReadsAPrivateCAStoreOnlyWithItsCA(t *testing.T) {
	srv := s3litetest.StartTLS(t)
	ctx := context.Background()
	src := S3Source{Endpoint: srv.Client.Endpoint, Region: "us-east-1", Bucket: "b", Prefix: "qubesight", AccessKey: "AK", SecretKey: "SK"}
	if _, err := LatestPostgres(ctx, src); err == nil || !strings.Contains(err.Error(), "x509") {
		t.Fatalf("without the CA: %v", err)
	}
	if _, err := LatestClickHouse(ctx, src); err == nil || !strings.Contains(err.Error(), "x509") {
		t.Fatalf("without the CA (clickhouse): %v", err)
	}
	src.CAPEM = srv.CAPEM
	// The store is empty: reaching it and finding no backup is the proof that the TLS handshake passed.
	if _, err := LatestPostgres(ctx, src); err == nil || strings.Contains(err.Error(), "x509") || !strings.Contains(err.Error(), "yedeği yok") {
		t.Fatalf("with the CA the store must be reachable (no backup found): %v", err)
	}
	if _, err := LatestClickHouse(ctx, src); err == nil || strings.Contains(err.Error(), "x509") {
		t.Fatalf("with the CA (clickhouse): %v", err)
	}
	src.CAPEM = "not a certificate"
	if _, err := LatestPostgres(ctx, src); err == nil || strings.Contains(err.Error(), "x509:") {
		t.Fatalf("an invalid CA text must be reported as such: %v", err)
	}
}

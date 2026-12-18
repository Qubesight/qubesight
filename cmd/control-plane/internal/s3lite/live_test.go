// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package s3lite

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

// End-to-end test against a real S3-compatible store (e.g. MinIO). Skipped if QUBESIGHT_TEST_S3_ENDPOINT, _ACCESS_KEY, _SECRET_KEY, _BUCKET are not defined.
func TestLiveS3RoundTrip(t *testing.T) {
	ep := os.Getenv("QUBESIGHT_TEST_S3_ENDPOINT")
	if ep == "" {
		t.Skip("QUBESIGHT_TEST_S3_ENDPOINT tanımlı değil")
	}
	c := &Client{Endpoint: ep, AccessKey: os.Getenv("QUBESIGHT_TEST_S3_ACCESS_KEY"), SecretKey: os.Getenv("QUBESIGHT_TEST_S3_SECRET_KEY"), PathStyle: true}
	bucket := os.Getenv("QUBESIGHT_TEST_S3_BUCKET")
	if bucket == "" {
		bucket = "qubesight-backups"
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := c.EnsureBucket(ctx, bucket); err != nil {
		t.Fatalf("kova: %v", err)
	}
	key := fmt.Sprintf("selftest/%d/ö ğ ü.bin", time.Now().UnixNano())
	body := []byte(strings.Repeat("qubesight-yedek-", 1000))
	sum := sha256.Sum256(body)
	if err := c.Put(ctx, bucket, key, strings.NewReader(string(body)), int64(len(body)), hex.EncodeToString(sum[:])); err != nil {
		t.Fatalf("put: %v", err)
	}
	t.Cleanup(func() { _ = c.Delete(context.Background(), bucket, key) })
	list, err := c.List(ctx, bucket, "selftest/")
	found := false
	for _, o := range list {
		if o.Key == key && o.Size == int64(len(body)) {
			found = true
		}
	}
	if err != nil || !found {
		t.Fatalf("liste: %v %v", err, list)
	}
	rc, err := c.Get(ctx, bucket, key)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if string(got) != string(body) {
		t.Fatal("içerik uyuşmuyor")
	}
	if o, err := c.Head(ctx, bucket, key); err != nil || o.Size != int64(len(body)) {
		t.Fatalf("head: %+v %v", o, err)
	}
}

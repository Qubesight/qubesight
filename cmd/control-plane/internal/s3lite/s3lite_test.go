// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package s3lite_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/s3lite"
	"github.com/qubesight/control-plane/internal/s3lite/s3litetest"
)

// The SigV4 "GET Object" example from the AWS documentation: verifies our implementation with the known signature value.
func TestSigV4MatchesAWSDocumentationVector(t *testing.T) {
	c := &s3lite.Client{AccessKey: "AKIAIOSFODNN7EXAMPLE", SecretKey: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", Region: "us-east-1"}
	req, _ := http.NewRequest("GET", "https://examplebucket.s3.amazonaws.com/test.txt", nil)
	req.Header.Set("Range", "bytes=0-9")
	c.Sign(req, s3lite.EmptyPayloadHash, time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC))
	want := "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20130524/us-east-1/s3/aws4_request, SignedHeaders=host;range;x-amz-content-sha256;x-amz-date, Signature=f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41"
	if got := req.Header.Get("Authorization"); got != want {
		t.Fatalf("imza uyuşmuyor:\n got %s\nwant %s", got, want)
	}
}

func TestClientPutGetListDeleteWithSignedRequests(t *testing.T) {
	f := s3litetest.Start(t)
	ctx := context.Background()
	c := f.Client
	body := []byte("yedek içeriği çok önemli")
	sum := sha256.Sum256(body)
	if err := c.EnsureBucket(ctx, "bkt"); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"qubesight/pg/a b.qsb", "qubesight/pg/b.qsb", "other/c"} {
		if err := c.Put(ctx, "bkt", key, strings.NewReader(string(body)), int64(len(body)), hex.EncodeToString(sum[:])); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
	}
	list, err := c.List(ctx, "bkt", "qubesight/pg/")
	if err != nil || len(list) != 2 || list[0].Key != "qubesight/pg/a b.qsb" || list[0].Size != int64(len(body)) {
		t.Fatalf("liste: %+v %v", list, err)
	}
	rc, err := c.Get(ctx, "bkt", "qubesight/pg/a b.qsb")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if string(got) != string(body) {
		t.Fatalf("içerik: %q", got)
	}
	if o, err := c.Head(ctx, "bkt", "qubesight/pg/b.qsb"); err != nil || o.Size != int64(len(body)) {
		t.Fatalf("head: %+v %v", o, err)
	}
	if err := c.Delete(ctx, "bkt", "qubesight/pg/b.qsb"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Head(ctx, "bkt", "qubesight/pg/b.qsb"); err == nil {
		t.Fatal("silinen nesne bulunmamalı")
	}
	if err := c.Delete(ctx, "bkt", "yok"); err != nil {
		t.Fatalf("olmayan nesneyi silmek hata vermemeli: %v", err)
	}
	if _, err := c.Get(ctx, "bkt", "yok"); err == nil || !strings.Contains(err.Error(), "NoSuchKey") {
		t.Fatalf("olmayan nesne: %v", err)
	}
	// A wrong body digest is rejected on the server.
	if err := c.Put(ctx, "bkt", "bad", strings.NewReader("x"), 1, hex.EncodeToString(sum[:])); err == nil {
		t.Fatal("özet uyuşmazlığı reddedilmeli")
	}
	if f.BadSignatures() != 0 {
		t.Fatalf("sunucu geçersiz imza gördü: %d", f.BadSignatures())
	}
	// Wrong secret key -> signature rejection.
	bad := *c
	bad.SecretKey = "yanlış"
	if err := bad.Put(ctx, "bkt", "z", strings.NewReader("x"), 1, hex.EncodeToString(sum[:])); err == nil || !strings.Contains(err.Error(), "SignatureDoesNotMatch") {
		t.Fatalf("yanlış anahtar: %v", err)
	}
}

// In the lab a single connection to the locked store occasionally could not be established at all and the return from disaster waited 30 s and failed with "dial tcp ...: i/o timeout".
// When the connection cannot be established a request without a body (Get/Head/List) is retried with a new connection; a request with a body (Put) is not resent.
func TestDialFailureIsRetriedOnlyForBodylessRequests(t *testing.T) {
	defer s3lite.SetDialRetryWaitsForTest([]time.Duration{time.Millisecond, time.Millisecond, time.Millisecond})()
	f := s3litetest.Start(t)
	ctx := context.Background()
	body := []byte("x")
	sum := sha256.Sum256(body)
	if err := f.Client.EnsureBucket(ctx, "bkt"); err != nil {
		t.Fatal(err)
	}
	if err := f.Client.Put(ctx, "bkt", "k", strings.NewReader("x"), 1, hex.EncodeToString(sum[:])); err != nil {
		t.Fatal(err)
	}
	dials, failFirst := 0, 2
	var d net.Dialer
	c := *f.Client
	c.HTTP = &http.Client{Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		dials++
		if dials <= failFirst {
			return nil, &net.OpError{Op: "dial", Net: network, Err: errors.New("i/o timeout")}
		}
		return d.DialContext(ctx, network, addr)
	}}}
	rc, err := c.Get(ctx, "bkt", "k")
	if err != nil {
		t.Fatalf("iki kez kurulamayan bağlantı yeniden denenmeliydi: %v", err)
	}
	rc.Close()
	if dials != 3 {
		t.Fatalf("3 bağlantı denemesi beklenirdi, %d", dials)
	}
	dials, failFirst = 0, 100
	if _, err := c.List(ctx, "bkt", ""); err == nil || dials != 4 {
		t.Fatalf("hep kurulamayan bağlantı sınırlı sayıda denenmeli: %d deneme, hata %v", dials, err)
	}
	dials = 0
	if err := c.Put(ctx, "bkt", "k2", strings.NewReader("x"), 1, hex.EncodeToString(sum[:])); err == nil || dials != 1 {
		t.Fatalf("gövdeli istek yeniden gönderilmemeli: %d deneme, hata %v", dials, err)
	}
}

// In the lab, on an established connection, no response ever came to a list request and the return from disaster waited 10 min and failed. A read
// request (Get/List) whose response header does not arrive is retried with a new connection; a request with a body (Put) is not resent.
func TestNoResponseIsRetriedOnlyForReads(t *testing.T) {
	defer s3lite.SetDialRetryWaitsForTest([]time.Duration{time.Millisecond, time.Millisecond, time.Millisecond})()
	f := s3litetest.Start(t)
	ctx := context.Background()
	body := []byte("x")
	sum := sha256.Sum256(body)
	if err := f.Client.EnsureBucket(ctx, "bkt"); err != nil {
		t.Fatal(err)
	}
	if err := f.Client.Put(ctx, "bkt", "k", strings.NewReader("x"), 1, hex.EncodeToString(sum[:])); err != nil {
		t.Fatal(err)
	}
	// Black hole: accepts the connection, reads the request, but never responds.
	hole, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer hole.Close()
	go func() {
		for {
			conn, err := hole.Accept()
			if err != nil {
				return
			}
			go func() { _, _ = io.Copy(io.Discard, conn) }()
		}
	}()
	dials, stuckFirst := 0, 2
	var d net.Dialer
	c := *f.Client
	c.HTTP = &http.Client{Transport: &http.Transport{DisableKeepAlives: true, ResponseHeaderTimeout: 100 * time.Millisecond,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			dials++
			if dials <= stuckFirst {
				return d.DialContext(ctx, network, hole.Addr().String())
			}
			return d.DialContext(ctx, network, addr)
		}}}
	rc, err := c.Get(ctx, "bkt", "k")
	if err != nil {
		t.Fatalf("yanıtsız kalan okuma yeniden denenmeliydi: %v", err)
	}
	rc.Close()
	if dials != 3 {
		t.Fatalf("3 deneme beklenirdi, %d", dials)
	}
	dials, stuckFirst = 0, 100
	if _, err := c.List(ctx, "bkt", ""); err == nil || dials != 4 {
		t.Fatalf("hep yanıtsız kalan liste sınırlı sayıda denenmeli: %d deneme, hata %v", dials, err)
	}
	dials = 0
	if err := c.Put(ctx, "bkt", "k2", strings.NewReader("x"), 1, hex.EncodeToString(sum[:])); err == nil || dials != 1 {
		t.Fatalf("gövdeli istek yeniden gönderilmemeli: %d deneme, hata %v", dials, err)
	}
}

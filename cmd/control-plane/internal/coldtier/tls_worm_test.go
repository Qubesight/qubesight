// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package coldtier

import (
	"context"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// Real Object Lock MinIO BEHIND a TLS endpoint with a private CA (CI service, QUBESIGHT_TEST_WORM_S3_*): a TLS-terminating reverse proxy listens on 127.0.0.1 with a certificate
// signed by a private CA generated in Go; from the client's point of view this is a MinIO speaking TLS. When the CA is given, bucket lock, writing, rejection of deletion and the health probe work; without the CA
// (with the system roots) the same endpoint cannot be verified. With the old code (no CA option) the first step does not compile/run. The same test was also run against a real TLS-speaking MinIO (docker):
// if QUBESIGHT_TEST_WORM_TLS_ENDPOINT + QUBESIGHT_TEST_WORM_TLS_CA_FILE are given, that endpoint is used instead of the proxy.
func TestStoreTLSPrivateCAAgainstWormMinIO(t *testing.T) {
	ep := os.Getenv("QUBESIGHT_TEST_WORM_S3_ENDPOINT")
	if ep == "" {
		if os.Getenv("QUBESIGHT_REQUIRE_WORM_TESTS") == "1" {
			t.Fatal("QUBESIGHT_REQUIRE_WORM_TESTS=1 but QUBESIGHT_TEST_WORM_S3_ENDPOINT is not set: the WORM TLS test did NOT run")
		}
		t.Skip("QUBESIGHT_TEST_WORM_S3_ENDPOINT yok")
	}
	ak, sk := os.Getenv("QUBESIGHT_TEST_WORM_S3_ACCESS_KEY"), os.Getenv("QUBESIGHT_TEST_WORM_S3_SECRET_KEY")
	var tlsHost, caPEM string
	if te := os.Getenv("QUBESIGHT_TEST_WORM_TLS_ENDPOINT"); te != "" {
		b, err := os.ReadFile(os.Getenv("QUBESIGHT_TEST_WORM_TLS_CA_FILE"))
		if err != nil {
			t.Fatal(err)
		}
		tlsHost, caPEM = te, string(b)
	} else {
		ca := newTestCA(t, "127.0.0.1")
		target, _ := url.Parse("http://" + ep)
		rp := httputil.NewSingleHostReverseProxy(target)
		d := rp.Director
		rp.Director = func(r *http.Request) { // the signature covers the Host header: the Host sent by the client stays exactly as is
			h := r.Host
			d(r)
			r.Host = h
		}
		tlsHost = tlsServer(t, ca, rp)
		caPEM = ca.caPEM
	}
	mk := func(ca string) *Store {
		st, err := Open(Config{Mode: ModeExternal, HotDays: 7, ColdYears: 1, Endpoint: tlsHost, Secure: true, Bucket: "qs-tls-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12],
			AccessKey: ak, SecretKey: sk, CAPEM: ca, LockDaysForTest: 1}.Normalize())
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	st := mk(caPEM)
	li, err := st.Ensure(ctx)
	if err != nil || !li.LockEnabled || li.Mode != "COMPLIANCE" {
		t.Fatalf("CA ile kilitli bucket kurulmalı: %+v %v", li, err)
	}
	if err := st.PutJSON(ctx, "tls/v1/x.json", map[string]any{"a": 1}); err != nil {
		t.Fatal(err)
	}
	var back map[string]any
	if ok, err := st.GetJSON(ctx, "tls/v1/x.json", &back); !ok || err != nil || back["a"] == nil {
		t.Fatalf("okuma: %v %v", ok, err)
	}
	if _, err := st.ProbeImmutable(ctx, time.Now()); err != nil {
		t.Fatalf("kilit TLS üzerinden de çalışmalı (silme reddedilir): %v", err)
	}
	hctx, hc := ProbeCtx(ctx)
	defer hc()
	if h := st.Health(hctx); !h.OK || h.CertSHA256 == "" {
		t.Fatalf("CA ile sağlık: %+v", h)
	}
	// No CA: the same endpoint cannot be verified.
	noCA := mk("")
	hctx2, hc2 := ProbeCtx(ctx)
	defer hc2()
	if h := noCA.Health(hctx2); h.OK || h.Reason != ReasonTLS {
		t.Fatalf("CA'sız sağlık TLS hatası vermeli: %+v", h)
	}
	ictx, ic := context.WithTimeout(ctx, 3*time.Second)
	defer ic()
	if _, err := noCA.Inspect(ictx); err == nil {
		t.Fatal("CA'sız istemci kilitli bucket'a erişememeli")
	}
	_ = net.IPv4zero
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package main

import (
	"crypto/tls"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/worker"
)

// If the target is unreachable the burst mode does not loop forever: each writer gives up after 5 consecutive fully failed batches.
func TestBurstGivesUpWhenNothingCanBeSent(t *testing.T) {
	var calls atomic.Int64
	done := make(chan result, 1)
	go func() {
		done <- run("syslog", 0, 2, time.Minute, 100000, "t", "", func(_ int, _ *worker.BenchGenerator, n int) (int, int, time.Duration) {
			calls.Add(1)
			return 0, n, time.Millisecond
		})
	}()
	select {
	case res := <-done:
		if res.Sent != 0 || res.Errors == 0 {
			t.Fatalf("hiçbir şey gönderilememeliydi, hatalar sayılmalıydı: %+v", res)
		}
		if c := calls.Load(); c != 10 { // 2 writers x 5 batches
			t.Fatalf("her yazıcı 5 başarısız partiden sonra bırakmalıydı, çağrı sayısı %d", c)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("ulaşılamayan hedefte patlama kipi dönüp duruyor")
	}
}

func TestBurstKeepsGoingAfterATransientFailure(t *testing.T) {
	var calls atomic.Int64
	res := run("syslog", 0, 1, time.Minute, 1000, "t", "", func(_ int, _ *worker.BenchGenerator, n int) (int, int, time.Duration) {
		if c := calls.Add(1); c <= 3 { // three batches fail, then it recovers: the counter must be reset
			return 0, n, time.Millisecond
		}
		return n, 0, time.Millisecond
	})
	if res.Sent != 1000 || res.Errors != 1500 {
		t.Fatalf("geçici hatadan sonra hedefe ulaşılmalıydı: %+v", res)
	}
}

func TestClientTLSAndDialSyslog(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	addr := srv.Listener.Addr().String()
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}

	// -tls-ca: verified against the server's certificate
	cfg, err := clientTLS(false, caFile)
	if err != nil {
		t.Fatal(err)
	}
	c, err := dialSyslog(addr, cfg)
	if err != nil {
		t.Fatalf("sertifikasını bildiğimiz sunucuya bağlanmalıydı: %v", err)
	}
	if _, ok := c.(*tls.Conn); !ok {
		t.Fatalf("TLS bağlantısı beklenirdi: %T", c)
	}
	c.Close()

	// No CA given, verification on: the server's certificate is not trusted
	cfg, err = clientTLS(false, "")
	if err != nil {
		t.Fatal(err)
	}
	if c, err := dialSyslog(addr, cfg); err == nil {
		c.Close()
		t.Fatal("bilinmeyen sertifika doğrulanmamalıydı")
	}

	// -tls-insecure: no verification
	cfg, err = clientTLS(true, "")
	if err != nil {
		t.Fatal(err)
	}
	c, err = dialSyslog(addr, cfg)
	if err != nil {
		t.Fatalf("-tls-insecure ile bağlanmalıydı: %v", err)
	}
	c.Close()

	// plain connection: no configuration -> plain TCP to an address that does not speak TLS
	if c, err := dialSyslog(addr, nil); err != nil {
		t.Fatalf("düz TCP bağlantısı kurulmalıydı: %v", err)
	} else {
		if _, isTLS := c.(*tls.Conn); isTLS {
			t.Fatal("-tls verilmediyse düz TCP beklenirdi")
		}
		c.Close()
	}

	// corrupt CA files
	if _, err := clientTLS(false, filepath.Join(t.TempDir(), "yok.pem")); err == nil {
		t.Error("olmayan CA dosyası hata vermeli")
	}
	bad := filepath.Join(t.TempDir(), "bad.pem")
	_ = os.WriteFile(bad, []byte("sertifika değil"), 0o600)
	if _, err := clientTLS(false, bad); err == nil {
		t.Error("PEM olmayan CA dosyası hata vermeli")
	}
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package tlsmgr

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRedirectRefusesHostsThatCouldChangeItsMeaning(t *testing.T) {
	for host, want := range map[string]int{
		"example.com":            307,
		"192.0.2.1:8080":         307,
		"[::1]:8443":             307,
		"host_name.local":        307,
		"user@evil.example":      400,
		"evil.example/x":         400,
		"a b":                    400,
		"evil.example\\x":        400,
		"":                       400,
		strings.Repeat("a", 300): 400,
	} {
		req := httptest.NewRequest(http.MethodGet, "/p?q=1", nil)
		req.Host = host
		rec := httptest.NewRecorder()
		RedirectToHTTPS(rec, req)
		if rec.Code != want {
			t.Errorf("Host %q: %d, want %d (Location %q)", host, rec.Code, want, rec.Header().Get("Location"))
		}
		if rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("Host %q: a redirect that may be reverted must not be cached", host)
		}
		if want == 307 {
			if loc := rec.Header().Get("Location"); loc != "https://"+host+"/p?q=1" {
				t.Errorf("Host %q: Location %q", host, loc)
			}
		}
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestHandshakeNoiseIsFilteredButRealProblemsAreLogged(t *testing.T) {
	var buf syncBuffer
	l := HTTPErrorLog(log.New(&buf, "", 0).Printf)
	l.Println("http: TLS handshake error from 10.0.0.9:5000: EOF")
	l.Println("http: TLS handshake error from 10.0.0.9:5001: read tcp 1.2.3.4:8080->10.0.0.9:5001: read: connection reset by peer")
	l.Println("http: TLS handshake error from 10.0.0.9:5002: remote error: tls: unknown certificate")
	l.Println("http: some other\nforged line [gateway] pretend")
	out := buf.String()
	if strings.Contains(out, "5000") || strings.Contains(out, "5001") {
		t.Fatalf("EOF/reset noise must be dropped:\n%s", out)
	}
	if !strings.Contains(out, "unknown certificate") {
		t.Fatalf("a browser rejecting the certificate is worth a line:\n%s", out)
	}
	if strings.Count(out, "\n") != 2 {
		t.Fatalf("each message is exactly one log line (no forging):\n%q", out)
	}
}

// One port, two protocols: a TLS client gets the application, a plain client the redirect.
func TestSniffListenerServesHTTPSAndHandsPlainHTTPToTheRedirect(t *testing.T) {
	m, err := New(Config{Logf: func(string, ...any) {}})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil {
			RedirectToHTTPS(w, r)
			return
		}
		_, _ = io.WriteString(w, "secure")
	})}
	go func() { _ = srv.Serve(NewSniffListener(ln, m.TLSConfig())) }()
	t.Cleanup(func() { _ = srv.Close() })
	addr := ln.Addr().String()

	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(m.CertificatePEM())
	secure := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := secure.Get("https://" + addr + "/x")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "secure" || resp.TLS == nil {
		t.Fatalf("https: %d %q", resp.StatusCode, body)
	}
	plain := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err = plain.Get("http://" + addr + "/x?y=1")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusTemporaryRedirect || resp.Header.Get("Location") != "https://"+addr+"/x?y=1" {
		t.Fatalf("plain http: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
}

func TestSniffListenerClosesSilentConnectionsAndStopsOnClose(t *testing.T) {
	old := SniffTimeout
	SniffTimeout = 200 * time.Millisecond
	t.Cleanup(func() { SniffTimeout = old })
	m, _ := New(Config{Logf: func(string, ...any) {}})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	sl := NewSniffListener(ln, m.TLSConfig())
	accepted := make(chan net.Conn, 1)
	go func() {
		for {
			c, err := sl.Accept()
			if err != nil {
				close(accepted)
				return
			}
			accepted <- c
		}
	}()
	silent, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	_ = silent.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := silent.Read(make([]byte, 1)); err == nil {
		t.Fatal("a silent connection must be closed by the listener")
	} else if ne, ok := err.(net.Error); ok && ne.Timeout() {
		t.Fatal("the silent connection was left open")
	}
	select {
	case c := <-accepted:
		t.Fatalf("a connection that never spoke must not be handed to the server: %v", c.RemoteAddr())
	default:
	}
	if err := sl.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case _, open := <-accepted:
		if open {
			t.Fatal("Accept must fail after Close")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Accept did not return after Close")
	}
}

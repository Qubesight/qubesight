// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package notifytest provides test servers for exercising notification channels over real network sockets:
// an SMTP receiver (STARTTLS/AUTH PLAIN/implicit TLS), syslog UDP/TCP listeners and a self-signed certificate generator.
// Not used in production code.
package notifytest

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// SelfSigned produces a self-signed certificate for localhost/127.0.0.1 and a PEM CA file.
func SelfSigned(t testing.TB) (tls.Certificate, string) {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: "localhost"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames: []string{"localhost"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, IsCA: true, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, caFile
}

// PrivateCA produces a private (in-house) CA and returns a localhost/127.0.0.1 server certificate signed by it; caPEM is the CA's PEM text
// (not a file: the "CA certificate (PEM)" field in the channel settings). The CA is not in the system trust store.
func PrivateCA(t testing.TB) (leaf tls.Certificate, caPEM string) {
	t.Helper()
	caKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	caTpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: "QubeSight test private CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature, IsCA: true, BasicConstraintsValid: true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTpl, caTpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, _ := x509.ParseCertificate(caDER)
	leafKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	leafTpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano() + 1), Subject: pkix.Name{CommonName: "localhost"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames: []string{"localhost"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTpl, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{leafDER}, PrivateKey: leafKey}, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}))
}

// Mail is a message accepted by the SMTP server.
type Mail struct {
	From string
	To   []string
	Data string
	TLS  bool
	Auth bool
}

// SMTPServer, test SMTP sunucusu.
type SMTPServer struct {
	ln       net.Listener
	tlsCfg   *tls.Config
	implicit bool
	user     string
	pass     string
	mu       sync.Mutex
	mails    []Mail
	// While FailAll is true, all RCPT commands are rejected with 4xx (temporary).
	FailAll bool
	// RejectRcpt lists addresses to be rejected with 5xx (permanent).
	RejectRcpt map[string]bool
}

// StartSMTP starts an SMTP server on a random port on 127.0.0.1.
func StartSMTP(t testing.TB, cert *tls.Certificate, implicitTLS bool, user, pass string) *SMTPServer {
	t.Helper()
	s := &SMTPServer{implicit: implicitTLS, user: user, pass: pass, RejectRcpt: map[string]bool{}}
	if cert != nil {
		s.tlsCfg = &tls.Config{Certificates: []tls.Certificate{*cert}, MinVersion: tls.VersionTLS12}
	}
	var err error
	if implicitTLS {
		s.ln, err = tls.Listen("tcp", "127.0.0.1:0", s.tlsCfg)
	} else {
		s.ln, err = net.Listen("tcp", "127.0.0.1:0")
	}
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := s.ln.Accept()
			if err != nil {
				return
			}
			go s.serve(c)
		}
	}()
	t.Cleanup(func() { s.ln.Close() })
	return s
}

// Addr returns (host, port).
func (s *SMTPServer) Addr() (string, int) {
	return "127.0.0.1", s.ln.Addr().(*net.TCPAddr).Port
}

// Mails is a copy of the received messages.
func (s *SMTPServer) Mails() []Mail {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Mail(nil), s.mails...)
}

func (s *SMTPServer) serve(c net.Conn) {
	defer func() { c.Close() }()
	isTLS := s.implicit
	r := bufio.NewReader(c)
	w := func(line string) { c.Write([]byte(line + "\r\n")) }
	w("220 notifytest ESMTP")
	cur := Mail{}
	authed := false
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		up := strings.ToUpper(line)
		switch {
		case strings.HasPrefix(up, "EHLO"), strings.HasPrefix(up, "HELO"):
			w("250-notifytest")
			if s.tlsCfg != nil && !isTLS {
				w("250-STARTTLS")
			}
			if s.user != "" {
				w("250-AUTH PLAIN")
			}
			w("250 8BITMIME")
		case up == "STARTTLS":
			w("220 ready")
			tc := tls.Server(c, s.tlsCfg)
			if err := tc.Handshake(); err != nil {
				return
			}
			c = tc
			r = bufio.NewReader(tc)
			w = func(line string) { tc.Write([]byte(line + "\r\n")) }
			isTLS = true
		case strings.HasPrefix(up, "AUTH PLAIN"):
			parts := strings.Fields(line)
			if len(parts) < 3 {
				w("501 syntax")
				continue
			}
			raw, _ := base64.StdEncoding.DecodeString(parts[2])
			f := strings.Split(string(raw), "\x00")
			if len(f) == 3 && f[1] == s.user && f[2] == s.pass {
				authed = true
				w("235 ok")
			} else {
				w("535 bad credentials")
			}
		case strings.HasPrefix(up, "MAIL FROM:"):
			if s.user != "" && !authed {
				w("530 auth required")
				continue
			}
			cur = Mail{From: strings.Trim(strings.SplitN(line[10:], ">", 2)[0], " <>"), TLS: isTLS, Auth: authed}
			w("250 ok")
		case strings.HasPrefix(up, "RCPT TO:"):
			addr := strings.Trim(strings.SplitN(line[8:], ">", 2)[0], " <>")
			s.mu.Lock()
			fail, rej := s.FailAll, s.RejectRcpt[addr]
			s.mu.Unlock()
			if fail {
				w("451 try again later")
				continue
			}
			if rej {
				w("550 no such user")
				continue
			}
			cur.To = append(cur.To, addr)
			w("250 ok")
		case up == "DATA":
			w("354 go")
			var sb strings.Builder
			for {
				l, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if l == ".\r\n" {
					break
				}
				sb.WriteString(l)
			}
			cur.Data = sb.String()
			s.mu.Lock()
			s.mails = append(s.mails, cur)
			s.mu.Unlock()
			w("250 queued")
		case up == "QUIT":
			w("221 bye")
			return
		default:
			w("250 ok")
		}
	}
}

// SyslogSink is a UDP or TCP syslog listener; it collects incoming lines.
type SyslogSink struct {
	Addr  string
	mu    sync.Mutex
	lines []string
	ln    net.Listener
	pc    net.PacketConn
}

// StartSyslogUDP starts a UDP syslog listener.
func StartSyslogUDP(t testing.TB) *SyslogSink {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &SyslogSink{Addr: pc.LocalAddr().String(), pc: pc}
	go func() {
		buf := make([]byte, 70000)
		for {
			n, _, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			s.mu.Lock()
			s.lines = append(s.lines, string(buf[:n]))
			s.mu.Unlock()
		}
	}()
	t.Cleanup(func() { pc.Close() })
	return s
}

// StartSyslogTCP starts a TCP syslog listener (decodes octet-counting framing).
func StartSyslogTCP(t testing.TB) *SyslogSink {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &SyslogSink{Addr: ln.Addr().String(), ln: ln}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				br := bufio.NewReader(c)
				for {
					// "<len> <msg>"
					lenStr, err := br.ReadString(' ')
					if err != nil {
						return
					}
					n := 0
					for _, ch := range strings.TrimSpace(lenStr) {
						if ch < '0' || ch > '9' {
							return
						}
						n = n*10 + int(ch-'0')
					}
					msg := make([]byte, n)
					if _, err := io.ReadFull(br, msg); err != nil {
						return
					}
					s.mu.Lock()
					s.lines = append(s.lines, string(msg))
					s.mu.Unlock()
				}
			}(c)
		}
	}()
	t.Cleanup(func() { ln.Close() })
	return s
}

// Lines is a copy of the received lines.
func (s *SyslogSink) Lines() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.lines...)
}

// Wait waits until at least n lines have arrived (or until the timeout).
func (s *SyslogSink) Wait(n int, d time.Duration) []string {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if l := s.Lines(); len(l) >= n {
			return l
		}
		time.Sleep(20 * time.Millisecond)
	}
	return s.Lines()
}

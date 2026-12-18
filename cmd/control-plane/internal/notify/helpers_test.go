// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package notify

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
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// selfSigned produces a self-signed certificate + CA file for the test.
func selfSigned(t *testing.T) (tls.Certificate, string) {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "localhost"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames: []string{"localhost"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, IsCA: true, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(caFile, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, caFile
}

// miniSMTP is a minimal SMTP server for the test (STARTTLS, AUTH PLAIN, MAIL/RCPT/DATA).
type miniSMTP struct {
	ln       net.Listener
	tlsCfg   *tls.Config
	implicit bool
	user     string
	pass     string
	mu       sync.Mutex
	Mails    []smtpMail
	Rejects  map[string]bool // reddedilecek RCPT adresleri
}

type smtpMail struct {
	From string
	To   []string
	Data string
	TLS  bool
	Auth bool
}

func startMiniSMTP(t *testing.T, cert *tls.Certificate, implicitTLS bool, user, pass string) *miniSMTP {
	t.Helper()
	s := &miniSMTP{implicit: implicitTLS, user: user, pass: pass, Rejects: map[string]bool{}}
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

func (s *miniSMTP) Addr() (string, int) {
	a := s.ln.Addr().(*net.TCPAddr)
	return "127.0.0.1", a.Port
}

func (s *miniSMTP) serve(c net.Conn) {
	defer c.Close()
	isTLS := s.implicit
	r := bufio.NewReader(c)
	w := func(line string) { c.Write([]byte(line + "\r\n")) }
	w("220 mini ESMTP")
	cur := smtpMail{}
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
			w("250-mini")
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
			cur = smtpMail{From: strings.Trim(strings.SplitN(line[10:], ">", 2)[0], " <>"), TLS: isTLS, Auth: authed}
			w("250 ok")
		case strings.HasPrefix(up, "RCPT TO:"):
			addr := strings.Trim(strings.SplitN(line[8:], ">", 2)[0], " <>")
			if s.Rejects[addr] {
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
			s.Mails = append(s.Mails, cur)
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

func (s *miniSMTP) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.Mails)
}

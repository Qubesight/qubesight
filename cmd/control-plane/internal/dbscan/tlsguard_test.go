// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package dbscan

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// SEC-02 R2 (+ review): on a target with a password entered no mode falls back to a plain (non-TLS) connection; prefer/require work with the usual authentication in unverified TLS
// (old targets do not break, shown as "unprotected"); verify connects to servers with an in-house / self-signed CA using the target's CA PEM. The tests imitate the server
// (or the man in the middle) and record whether the password (or the Login7 packet) reached it.

const mitmSecret = "S3cretScanPw"

// selfSignedTLS is the self-signed certificate the man in the middle would present.
func selfSignedTLS(t *testing.T) *tls.Config {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "mitm"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, MinVersion: tls.VersionTLS12}
}

// testCA is a test CA (PEM) and a server certificate signed with this CA for 127.0.0.1 (imitates a database server with an in-house CA).
func testCA(t *testing.T) (string, *tls.Config) {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTpl := &x509.Certificate{SerialNumber: big.NewInt(10), Subject: pkix.Name{CommonName: "qs-test-ca"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	caDER, err := x509.CreateCertificate(rand.Reader, caTpl, caTpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, _ := x509.ParseCertificate(caDER)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(11), Subject: pkix.Name{CommonName: "db"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, KeyUsage: x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, tpl, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}))
	return caPEM, &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, MinVersion: tls.VersionTLS12}
}

// mitmServer is a listener that handles each connection with serve and looks for the password in the incoming bytes.
type mitmServer struct {
	ln   net.Listener
	mu   sync.Mutex
	got  bytes.Buffer // the client bytes the man in the middle sees (TLS decrypted)
	logs []string
}

func newMITM(t *testing.T, serve func(m *mitmServer, c net.Conn)) *mitmServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	m := &mitmServer{ln: ln}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(10 * time.Second))
				serve(m, c)
			}()
		}
	}()
	return m
}

func (m *mitmServer) record(b []byte) {
	m.mu.Lock()
	m.got.Write(b)
	m.mu.Unlock()
}

func (m *mitmServer) note(s string) {
	m.mu.Lock()
	m.logs = append(m.logs, s)
	m.mu.Unlock()
}

func (m *mitmServer) sawSecret() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return bytes.Contains(m.got.Bytes(), []byte(mitmSecret))
}

func (m *mitmServer) saw(s string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, l := range m.logs {
		if l == s {
			return true
		}
	}
	return false
}

func (m *mitmServer) hostPort(t *testing.T) (string, int) {
	h, p, _ := net.SplitHostPort(m.ln.Addr().String())
	port, _ := strconv.Atoi(p)
	return h, port
}

// recordingConn writes every byte read to the man in the middle's record.
type recordingConn struct {
	net.Conn
	m *mitmServer
}

func (r recordingConn) Read(p []byte) (int, error) {
	n, err := r.Conn.Read(p)
	r.m.record(p[:n])
	return n, err
}

// ---- PostgreSQL ----

// pgMITM: if tlsOK it says 'S' to SSLRequest and sets up TLS with the cfg certificate, otherwise it says 'N'; then it asks for the password with authCode (3: clear text, 5: MD5;
// 0: no authentication), records the incoming password message, accepts it and answers every query with an empty response.
func pgMITM(t *testing.T, cfg *tls.Config, tlsOK bool, authCode uint32) *mitmServer {
	return newMITM(t, func(m *mitmServer, c net.Conn) {
		var conn net.Conn = recordingConn{c, m}
		readMsg := func(startup bool) (byte, []byte, bool) {
			var typ byte
			if !startup {
				var b [1]byte
				if _, err := io.ReadFull(conn, b[:]); err != nil {
					return 0, nil, false
				}
				typ = b[0]
			}
			var l [4]byte
			if _, err := io.ReadFull(conn, l[:]); err != nil {
				return 0, nil, false
			}
			body := make([]byte, int(binary.BigEndian.Uint32(l[:]))-4)
			if _, err := io.ReadFull(conn, body); err != nil {
				return 0, nil, false
			}
			return typ, body, true
		}
		send := func(typ byte, body []byte) {
			var l [4]byte
			binary.BigEndian.PutUint32(l[:], uint32(len(body)+4))
			_, _ = conn.Write(append(append([]byte{typ}, l[:]...), body...))
		}
		_, body, ok := readMsg(true)
		if !ok {
			return
		}
		if len(body) == 4 && binary.BigEndian.Uint32(body) == 80877103 { // SSLRequest
			if !tlsOK {
				_, _ = conn.Write([]byte{'N'})
			} else {
				_, _ = conn.Write([]byte{'S'})
				tc := tls.Server(c, cfg)
				if tc.Handshake() != nil {
					return
				}
				m.note("tls")
				conn = recordingConn{tc, m}
			}
			if _, _, ok = readMsg(true); !ok { // StartupMessage
				return
			}
		}
		m.note("startup")
		code := make([]byte, 4)
		binary.BigEndian.PutUint32(code, authCode)
		if authCode == 5 {
			code = append(code, 1, 2, 3, 4) // tuz
		}
		send('R', code)
		if authCode != 0 {
			typ, _, ok := readMsg(false)
			if !ok || typ != 'p' {
				return
			}
			m.note("password")
			send('R', []byte{0, 0, 0, 0}) // AuthenticationOk
		}
		send('Z', []byte{'I'})
		for {
			typ, _, ok := readMsg(false)
			if !ok || typ == 'X' {
				return
			}
			send('I', nil)
			send('Z', []byte{'I'})
		}
	})
}

func pgParams(m *mitmServer, t *testing.T, mode, ca string) Params {
	host, port := m.hostPort(t)
	return Params{Engine: PostgreSQL, Host: host, Port: port, Username: "scan", Password: mitmSecret, TLS: mode, CAPEM: ca, Timeout: 5 * time.Second}
}

// When there is a password no mode falls back to a plain connection to a server without TLS: not even the startup message (user name) is sent.
func TestPostgresNeverFallsBackToPlaintextWithAPassword(t *testing.T) {
	_, srv := testCA(t)
	for _, mode := range []string{TLSPrefer, TLSRequire, TLSVerify} {
		t.Run(mode, func(t *testing.T) {
			m := pgMITM(t, srv, false, 3)
			_, err := Open(context.Background(), pgParams(m, t, mode, ""))
			if err == nil {
				t.Fatal("TLS'siz sunucuya bağlanılmamalı")
			}
			if m.saw("startup") || m.saw("password") || m.sawSecret() {
				t.Fatalf("düz bağlantıya dönüldü (parola araya girene gitti): %v", err)
			}
			if KindOf(err) != KindTLS {
				t.Fatalf("hata TLS sınıfında olmalı: %v (%s)", err, KindOf(err))
			}
		})
	}
}

// Old prefer/require targets continue to work with the usual authentication (clear text / MD5, pg_hba md5|password) inside unverified TLS;
// the connection is encrypted but open to the man in the middle (the UI shows "unprotected").
func TestPostgresUnverifiedTLSKeepsLegacyAuthWorking(t *testing.T) {
	_, srv := testCA(t)
	for _, tc := range []struct {
		mode string
		code uint32
	}{{TLSPrefer, 3}, {TLSPrefer, 5}, {TLSRequire, 3}, {TLSRequire, 5}, {TLSRequire, 0}} {
		t.Run(fmt.Sprintf("%s/%d", tc.mode, tc.code), func(t *testing.T) {
			m := pgMITM(t, srv, true, tc.code)
			sess, err := Open(context.Background(), pgParams(m, t, tc.mode, ""))
			if err != nil {
				t.Fatalf("eski hedef doğrulanmamış TLS'te bağlanabilmeli: %v", err)
			}
			sess.Close()
			if !m.saw("tls") || !m.saw("startup") {
				t.Fatalf("kimlik doğrulama TLS içinde yapılmalı: %v", m.logs)
			}
			if tc.code != 0 && !m.saw("password") {
				t.Fatalf("parola iletisi TLS içinde gitmeliydi: %v", m.logs)
			}
		})
	}
}

// verify: a server with a self-signed / in-house CA is verified when the target's CA PEM is entered; if there is no CA or another CA was entered it is rejected without sending the password.
func TestPostgresVerifyUsesTheTargetCA(t *testing.T) {
	ca, srv := testCA(t)
	otherCA, _ := testCA(t)
	m := pgMITM(t, srv, true, 3)
	sess, err := Open(context.Background(), pgParams(m, t, TLSVerify, ca))
	if err != nil {
		t.Fatalf("hedefin CA'sıyla doğrulanan sunucuya bağlanılmalı: %v", err)
	}
	sess.Close()
	for name, pemText := range map[string]string{"CA yok (sistem güven deposu)": "", "başka CA": otherCA} {
		m := pgMITM(t, srv, true, 3)
		_, err := Open(context.Background(), pgParams(m, t, TLSVerify, pemText))
		if err == nil || KindOf(err) != KindTLS {
			t.Fatalf("%s: sertifika doğrulaması TLS hatasıyla başarısız olmalı: %v (%s)", name, err, KindOf(err))
		}
		if m.saw("startup") || m.saw("password") || m.sawSecret() {
			t.Fatalf("%s: doğrulanamayan sunucuya kimlik bilgisi gitmemeli", name)
		}
	}
	// A corrupt PEM becomes a configuration error without trying the connection.
	if _, err := Open(context.Background(), pgParams(m, t, TLSVerify, "-----BEGIN CERTIFICATE-----\nbozuk\n-----END CERTIFICATE-----\n")); err == nil || KindOf(err) != KindConfig {
		t.Fatalf("bozuk CA PEM yapılandırma hatası olmalı: %v (%s)", err, KindOf(err))
	}
}

// ---- SQL Server ----

// mssqlMITM: to a client that asks for encryption in PRELOGIN it says "on" and breaks the TLS handshake (TLS class error); to one that does not ask for encryption it says "not supported"
// and records the incoming Login7 packet (the password is only scrambled, easily decoded).
func mssqlMITM(t *testing.T) *mitmServer {
	return newMITM(t, func(m *mitmServer, c net.Conn) {
		hdr := make([]byte, 8)
		if _, err := io.ReadFull(c, hdr); err != nil || hdr[0] != 0x12 {
			return
		}
		body := make([]byte, int(binary.BigEndian.Uint16(hdr[2:4]))-8)
		if _, err := io.ReadFull(c, body); err != nil {
			return
		}
		enc := byte(0xff)
		for i := 0; i+5 <= len(body) && body[i] != 0xff; i += 5 {
			if body[i] == 0x01 {
				enc = body[int(binary.BigEndian.Uint16(body[i+1:]))]
			}
		}
		m.note("prelogin-encrypt-" + strconv.Itoa(int(enc)))
		reply := byte(2) // ENCRYPT_NOT_SUP
		if enc == 1 || enc == 3 {
			reply = 1 // ENCRYPT_ON: then the TLS handshake is broken
		}
		resp := []byte{0x00, 0x00, 0x0b, 0x00, 0x06, 0x01, 0x00, 0x11, 0x00, 0x01, 0xff, 16, 0, 0, 0, 0, 0, reply}
		pk := []byte{0x04, 0x01, 0, 0, 0, 0, 1, 0}
		binary.BigEndian.PutUint16(pk[2:], uint16(8+len(resp)))
		_, _ = c.Write(append(pk, resp...))
		if reply == 1 {
			return // close the connection: "TLS Handshake failed: EOF"
		}
		if _, err := io.ReadFull(c, hdr); err == nil && hdr[0] == 0x10 {
			m.note("login7")
		}
	})
}

func TestSQLServerPreferNeverRetriesWithoutEncryptionWhenAPasswordIsSet(t *testing.T) {
	m := mssqlMITM(t)
	host, port := m.hostPort(t)
	_, err := Open(context.Background(), Params{Engine: SQLServer, Host: host, Port: port, Username: "scan", Password: mitmSecret, TLS: TLSPrefer, Timeout: 5 * time.Second})
	if err == nil {
		t.Fatal("bağlantı reddedilmeliydi")
	}
	if !m.saw("prelogin-encrypt-1") {
		t.Fatalf("önce TLS denenmeliydi: %v", m.logs)
	}
	if m.saw("login7") || m.saw("prelogin-encrypt-2") || m.saw("prelogin-encrypt-0") {
		t.Fatalf("parola varken encrypt=disable ile yeniden denenmemeli (Login7 araya girene gitti): %v", m.logs)
	}
}

// tlsHandshakeOK says whether the handshake to a TLS server with the srv certificate succeeds with cfg (tests that the driver setting really verifies).
func tlsHandshakeOK(t *testing.T, cfg *tls.Config, srv *tls.Config) bool {
	t.Helper()
	ln, err := tls.Listen("tcp", "127.0.0.1:0", srv)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err == nil {
			_ = c.(*tls.Conn).Handshake()
			c.Close()
		}
	}()
	c := cfg.Clone()
	if c.ServerName == "" {
		c.ServerName = "127.0.0.1" // the driver writes the server address when connecting
	}
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", ln.Addr().String(), c)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

// SQL Server verify: the target's CA goes into the driver's verifying TLS setting; require/prefer do not verify (Login7 is open to the man in the middle inside TLS, "unprotected").
func TestSQLServerVerifyUsesTheTargetCA(t *testing.T) {
	ca, srv := testCA(t)
	p := Params{Engine: SQLServer, Host: "127.0.0.1", Port: 1433, Username: "scan", Password: mitmSecret, TLS: TLSVerify, CAPEM: ca}
	cfg, err := mssqlConfig(p, "master", "true")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.TLSConfig == nil || cfg.TLSConfig.InsecureSkipVerify || !tlsHandshakeOK(t, cfg.TLSConfig, srv) {
		t.Fatal("verify + CA: sürücü TLS ayarı hedefin CA'sıyla doğrulamalı")
	}
	p.CAPEM = ""
	if cfg, err = mssqlConfig(p, "master", "true"); err != nil || tlsHandshakeOK(t, cfg.TLSConfig, srv) {
		t.Fatalf("verify, CA yok: kurum içi CA'lı sertifika reddedilmeli (%v)", err)
	}
	p.CAPEM = "bozuk"
	if _, err := mssqlConfig(p, "master", "true"); err == nil || KindOf(err) != KindConfig {
		t.Fatalf("bozuk CA PEM yapılandırma hatası olmalı: %v", err)
	}
	p.TLS, p.CAPEM = TLSRequire, ca
	if cfg, err = mssqlConfig(p, "master", "true"); err != nil || !cfg.TLSConfig.InsecureSkipVerify {
		t.Fatalf("require sertifikayı doğrulamaz (belgelenmiş, korumasız): %v", err)
	}
}

// Common TLS setting: the CA PEM is applied only in verify; the check accepts an empty text and rejects a corrupt or too long one.
func TestClientTLSAndCAPEMCheck(t *testing.T) {
	ca, srv := testCA(t)
	if err := CheckCAPEM(""); err != nil {
		t.Fatal(err)
	}
	if err := CheckCAPEM(ca); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"bozuk", "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n", ca + strings.Repeat("x", maxCAPEM)} {
		if err := CheckCAPEM(bad); err == nil || KindOf(err) != KindConfig {
			t.Fatalf("geçersiz CA PEM reddedilmeli: %v", err)
		}
	}
	v, err := Params{Host: "127.0.0.1", TLS: TLSVerify, CAPEM: ca}.clientTLS()
	if err != nil || v.InsecureSkipVerify || v.ServerName != "127.0.0.1" || !tlsHandshakeOK(t, v, srv) {
		t.Fatalf("verify + CA doğrulamalı ve bağlanmalı: %v", err)
	}
	if v, _ := (Params{Host: "127.0.0.1", TLS: TLSVerify}).clientTLS(); tlsHandshakeOK(t, v, srv) {
		t.Fatal("verify, CA yok: kurum içi CA'lı sertifika reddedilmeli")
	}
	for _, mode := range []string{TLSPrefer, TLSRequire} {
		if u, _ := (Params{Host: "127.0.0.1", TLS: mode, CAPEM: ca}).clientTLS(); !u.InsecureSkipVerify {
			t.Fatalf("%s sertifikayı doğrulamaz (belgelenmiş, korumasız)", mode)
		}
	}
	// MongoDB: the TLS setting comes from the same source.
	o, err := mongoClientOptions(Params{Host: "127.0.0.1", Port: 27017, TLS: TLSVerify, CAPEM: ca}, true, time.Second)
	if err != nil || o.TLSConfig == nil || o.TLSConfig.RootCAs == nil || o.TLSConfig.InsecureSkipVerify {
		t.Fatalf("MongoDB verify + CA: %v", err)
	}
}

// ---- MySQL ----

func myPacket(seq byte, payload []byte) []byte {
	h := []byte{byte(len(payload)), byte(len(payload) >> 8), byte(len(payload) >> 16), seq}
	return append(h, payload...)
}

func readMyPacket(r io.Reader) (byte, []byte, bool) {
	var h [4]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return 0, nil, false
	}
	b := make([]byte, int(h[0])|int(h[1])<<8|int(h[2])<<16)
	if _, err := io.ReadFull(r, b); err != nil {
		return 0, nil, false
	}
	return h[3], b, true
}

// mysqlGreeting is a server greeting with caching_sha2_password (withSSL: the CLIENT_SSL capability).
func mysqlGreeting(withSSL bool) []byte {
	caps := uint32(0x0000_0200 | 0x0000_8000 | 0x0008_0000 | 0x0000_0001 | 0x0000_0008 | 0x0001_0000 | 0x0002_0000) // PROTOCOL_41, SECURE_CONN, PLUGIN_AUTH, LONG_PASSWORD, CONNECT_WITH_DB, MULTI_*
	if withSSL {
		caps |= 0x0000_0800
	}
	salt := []byte("abcdefghijklmnopqrst")
	g := []byte{10}
	g = append(g, []byte("8.4.0-mitm")...)
	g = append(g, 0, 1, 0, 0, 0)
	g = append(g, salt[:8]...)
	g = append(g, 0, byte(caps), byte(caps>>8), 0x2d, 0x02, 0x00, byte(caps>>16), byte(caps>>24), 21)
	g = append(g, make([]byte, 10)...)
	g = append(g, salt[8:]...)
	g = append(g, 0)
	g = append(g, []byte("caching_sha2_password")...)
	return append(g, 0)
}

// mysqlMITM: if withSSL, after the client's SSLRequest it sets up TLS with the cfg certificate; after the handshake response it asks for "full authentication" (fullAuth:
// records the password the client sends) or sends fast authentication success; then it accepts with OK and answers the queries with OK.
func mysqlMITM(t *testing.T, cfg *tls.Config, withSSL, fullAuth bool) *mitmServer {
	return newMITM(t, func(m *mitmServer, c net.Conn) {
		var conn net.Conn = recordingConn{c, m}
		_, _ = c.Write(myPacket(0, mysqlGreeting(withSSL)))
		seq, resp, ok := readMyPacket(conn)
		if !ok {
			return
		}
		m.note("client-response")
		if withSSL && len(resp) == 32 && binary.LittleEndian.Uint32(resp)&0x800 != 0 { // SSLRequest
			tc := tls.Server(c, cfg)
			if tc.Handshake() != nil {
				return
			}
			conn = recordingConn{tc, m}
			if seq, _, ok = readMyPacket(conn); !ok {
				return
			}
			m.note("tls-handshake-response")
		}
		if fullAuth {
			_, _ = conn.Write(myPacket(seq+1, []byte{0x01, 0x04}))
			var b []byte
			if seq, b, ok = readMyPacket(conn); !ok {
				return
			}
			m.record(b)
			m.note("after-full-auth")
			_, _ = conn.Write(myPacket(seq+1, []byte{0x00, 0x00, 0x00, 0x02, 0x00, 0x00, 0x00}))
		} else {
			_, _ = conn.Write(myPacket(seq+1, []byte{0x01, 0x03}))
			_, _ = conn.Write(myPacket(seq+2, []byte{0x00, 0x00, 0x00, 0x02, 0x00, 0x00, 0x00}))
		}
		for {
			_, b, ok := readMyPacket(conn)
			if !ok || (len(b) > 0 && b[0] == 0x01) { // COM_QUIT
				return
			}
			_, _ = conn.Write(myPacket(1, []byte{0x00, 0x00, 0x00, 0x02, 0x00, 0x00, 0x00}))
		}
	})
}

func myParams(m *mitmServer, t *testing.T, mode, ca string) Params {
	host, port := m.hostPort(t)
	return Params{Engine: MySQL, Host: host, Port: port, Username: "scan", Password: mitmSecret, TLS: mode, CAPEM: ca, Timeout: 5 * time.Second}
}

// When there is a password no mode falls back to a plain connection to a server without TLS: not even the handshake response (user name, password scramble) is sent.
func TestMySQLNeverFallsBackToPlaintextWithAPassword(t *testing.T) {
	_, srv := testCA(t)
	for _, mode := range []string{TLSPrefer, TLSRequire, TLSVerify} {
		t.Run(mode, func(t *testing.T) {
			m := mysqlMITM(t, srv, false, true)
			_, err := Open(context.Background(), myParams(m, t, mode, ""))
			if err == nil || KindOf(err) != KindTLS {
				t.Fatalf("TLS'siz sunucu TLS hatasıyla reddedilmeli: %v (%s)", err, KindOf(err))
			}
			if m.saw("client-response") || m.sawSecret() {
				t.Fatal("TLS'siz sunucuya hiçbir kimlik doğrulama verisi gönderilmemeli")
			}
		})
	}
}

// Old prefer/require targets continue to work inside unverified TLS with caching_sha2 full authentication (when the cache is empty after the server restarts) and with the fast path;
// the connection is encrypted but open to the man in the middle (the UI shows "unprotected").
func TestMySQLUnverifiedTLSKeepsLegacyAuthWorking(t *testing.T) {
	_, srv := testCA(t)
	for _, mode := range []string{TLSPrefer, TLSRequire} {
		for _, full := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/tam=%v", mode, full), func(t *testing.T) {
				m := mysqlMITM(t, srv, true, full)
				sess, err := Open(context.Background(), myParams(m, t, mode, ""))
				if err != nil {
					t.Fatalf("eski hedef doğrulanmamış TLS'te bağlanabilmeli: %v", err)
				}
				sess.Close()
				if !m.saw("tls-handshake-response") {
					t.Fatalf("el sıkışma yanıtı TLS üstünden gitmeliydi: %v", m.logs)
				}
				if full && !m.saw("after-full-auth") {
					t.Fatalf("tam doğrulama TLS içinde tamamlanmalı: %v", m.logs)
				}
			})
		}
	}
}

// verify: a server with an in-house CA is verified when the target's CA PEM is entered; if no CA is entered it is rejected without sending the password.
func TestMySQLVerifyUsesTheTargetCA(t *testing.T) {
	ca, srv := testCA(t)
	m := mysqlMITM(t, srv, true, true)
	sess, err := Open(context.Background(), myParams(m, t, TLSVerify, ca))
	if err != nil {
		t.Fatalf("hedefin CA'sıyla doğrulanan sunucuya bağlanılmalı: %v", err)
	}
	sess.Close()
	m = mysqlMITM(t, srv, true, true)
	_, err = Open(context.Background(), myParams(m, t, TLSVerify, ""))
	if err == nil || KindOf(err) != KindTLS {
		t.Fatalf("CA'sız verify kendinden imzalı CA'yı reddetmeli: %v (%s)", err, KindOf(err))
	}
	if m.saw("tls-handshake-response") || m.sawSecret() {
		t.Fatal("doğrulanamayan sunucuya kimlik bilgisi gitmemeli")
	}
}

func TestNewTargetsDefaultToVerifyAndOnlyVerifyIsProtected(t *testing.T) {
	if DefaultTLS != TLSVerify {
		t.Fatalf("yeni hedeflerin kipi verify olmalı: %s", DefaultTLS)
	}
	for mode, want := range map[string]bool{TLSVerify: false, TLSPrefer: true, TLSRequire: true, TLSDisable: true, "": true} {
		if Unprotected(mode) != want {
			t.Fatalf("Unprotected(%q) = %v", mode, !want)
		}
	}
}

// A multi-region CA bundle such as AWS RDS global-bundle.pem (100+ certificates, larger than 64 KiB) is accepted and verify trusts any CA in it.
func TestCAPEMLargeBundleAccepted(t *testing.T) {
	ca, srv := testCA(t)
	var b strings.Builder
	for i := 0; i < 110; i++ {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		tpl := &x509.Certificate{SerialNumber: big.NewInt(int64(i + 2)), Subject: pkix.Name{CommonName: fmt.Sprintf("Amazon RDS test-region-%d Root CA RSA2048 G1 padding padding padding", i)},
			NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
		der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	}
	b.WriteString(ca) // the target's CA somewhere in the middle of a big bundle
	for b.Len() < 160<<10 {
		b.WriteString("# padding comment line, as in a bundle with headers\n")
	}
	bundle := b.String()
	if len(bundle) <= 64<<10 {
		t.Fatalf("bundle only %d bytes", len(bundle))
	}
	if err := CheckCAPEM(bundle); err != nil {
		t.Fatalf("%d-byte bundle rejected: %v", len(bundle), err)
	}
	v, err := Params{Host: "127.0.0.1", TLS: TLSVerify, CAPEM: bundle}.clientTLS()
	if err != nil || !tlsHandshakeOK(t, v, srv) {
		t.Fatalf("verify with the bundle: %v", err)
	}
}

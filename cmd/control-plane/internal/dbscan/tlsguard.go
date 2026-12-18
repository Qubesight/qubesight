// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package dbscan

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"strings"
	"time"
)

// Connection TLS settings (SEC-02). Only verify protects against a man in the middle (MITM) on the network: the server certificate is verified only with the target's CA PEM if one was entered,
// with the system trust store if not, and must match the address. prefer/require encrypt the connection but do not verify the certificate: someone
// in the middle can terminate TLS with their own certificate and see the authentication; depending on the engine this is the password itself (PostgreSQL clear text/MD5, MySQL
// caching_sha2/sha256 full authentication, SQL Server Login7, Couchbase HTTP Basic; SCRAM does not send the password but the session can still be read). The only guarantee left in these modes
// is this: on a target with a password entered it never falls back to a connection without TLS (plain), that is, the password at least does not go open to passive eavesdropping.

// maxCAPEM is the upper limit of the CA PEM text per target. It must be possible to paste AWS RDS / Aurora's global-bundle.pem that covers all regions (more than 100 root and intermediate
// certificates, larger than 64 KiB) (2.0.111; it used to be 64 KiB and the bundle was rejected). The request body limit is 1 MiB.
const maxCAPEM = 512 << 10

// CheckCAPEM checks the target's TLS CA certificate (PEM). An empty text is valid: verify uses the system trust store.
func CheckCAPEM(pem string) error {
	if strings.TrimSpace(pem) == "" {
		return nil
	}
	if len(pem) > maxCAPEM {
		return &Error{Kind: KindConfig, Msg: "CA sertifikası (PEM) çok uzun (en çok 512 KiB)"}
	}
	if !x509.NewCertPool().AppendCertsFromPEM([]byte(pem)) {
		return &Error{Kind: KindConfig, Msg: "CA sertifikası PEM biçiminde değil ya da geçerli sertifika içermiyor"}
	}
	return nil
}

var errNoServerTLS = &Error{Kind: KindTLS, Msg: "sunucu TLS desteklemiyor: parola düz (şifresiz) bağlantıyla gönderilmez; sunucuda TLS'i etkinleştirin"}

// unverifiedTLS is the client TLS setting whose certificate is not verified (prefer/require: the connection is encrypted but open to someone in the middle).
func unverifiedTLS() *tls.Config {
	return &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12} //nolint:gosec // prefer/require: sertifika doğrulanmaz (belgelenmiş; arayüz "korumasız" gösterir)
}

// clientTLS is the client TLS setting by mode: in verify the certificate and name are verified (if there is a CA PEM only that CA is trusted), in other modes it is not verified.
func (p Params) clientTLS() (*tls.Config, error) {
	if p.tlsMode() != TLSVerify {
		return unverifiedTLS(), nil
	}
	c := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: p.Host}
	if strings.TrimSpace(p.CAPEM) != "" {
		if err := CheckCAPEM(p.CAPEM); err != nil {
			return nil, err
		}
		pool := x509.NewCertPool()
		pool.AppendCertsFromPEM([]byte(p.CAPEM))
		c.RootCAs = pool
	}
	return c, nil
}

// ---- PostgreSQL ----

// pgSSLRequest, PostgreSQL SSLRequest iletisidir (uzunluk 8, kod 80877103).
var pgSSLRequest = []byte{0, 0, 0, 8, 0x04, 0xd2, 0x16, 0x2f}

// pgTLSDialer gives lib/pq a connection with TLS already established (the driver works with sslmode=disable): the TLS setting (the target's CA included) is applied here and if the server does not
// support TLS ('N') it does not fall back to a plain connection.
type pgTLSDialer struct {
	timeout time.Duration
	cfg     *tls.Config
}

func (d pgTLSDialer) Dial(network, addr string) (net.Conn, error) {
	return d.DialTimeout(network, addr, d.timeout)
}

func (d pgTLSDialer) DialTimeout(network, addr string, timeout time.Duration) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return d.DialContext(ctx, network, addr)
}

func (d pgTLSDialer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	var nd net.Dialer
	c, err := nd.DialContext(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(d.timeout)
	if dl, ok := ctx.Deadline(); ok {
		deadline = dl
	}
	_ = c.SetDeadline(deadline)
	if _, err := c.Write(pgSSLRequest); err != nil {
		c.Close()
		return nil, err
	}
	var b [1]byte
	if _, err := io.ReadFull(c, b[:]); err != nil {
		c.Close()
		return nil, err
	}
	if b[0] != 'S' {
		c.Close()
		return nil, errNoServerTLS
	}
	tc := tls.Client(c, d.cfg.Clone())
	if err := tc.HandshakeContext(ctx); err != nil {
		c.Close()
		return nil, err
	}
	_ = c.SetDeadline(time.Time{}) // the driver sets its own time limit
	return tc, nil
}

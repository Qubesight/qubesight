// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package coldtier

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"syscall"
	"time"

	"github.com/minio/minio-go/v7"
)

// Store health probe (2.0.140): from each node's process, without sending any statement to ClickHouse, a quick answer to "is the store reachable right now".
// ClickHouse 24.3's S3 client enters its own retry loop on a dead store and no setting shortens it (docs/testing/2.0.140/witness-archive-wp0.md);
// the protection is this probe: when the store is down, the archive statement is never sent.

// Hata nedenleri (Health.Reason).
const (
	ReasonTimeout = "timeout" // could not connect / no response (packets are being dropped)
	ReasonRefused = "refused" // closed port
	ReasonDNS     = "dns"     // name could not be resolved
	ReasonTLS     = "tls"     // certificate could not be verified (unknown CA, name/IP mismatch, expired)
	ReasonHTTP    = "http"    // store returned 5xx
	ReasonOther   = "other"
)

// Probe timeouts: 1 s for connecting, 2 s total.
const (
	HealthConnectTimeout = time.Second
	HealthTimeout        = 2 * time.Second
	// CertWarnDays: a warning is raised when this many days remain until the server certificate expires.
	CertWarnDays = 60
)

// Health is the result of a probe.
type Health struct {
	OK     bool          `json:"ok"`
	Reason string        `json:"reason,omitempty"` // Reason* (if failed)
	Detail string        `json:"detail,omitempty"` // raw error (truncated)
	Took   time.Duration `json:"took_ns"`
	// ServerDate: the Date header of the store's response (clock skew check; 1 s resolution). Zero: absent.
	ServerDate time.Time `json:"server_date,omitempty"`
	// TLS: the leaf certificate the server presents over https. Go has verified it with NORMAL verification (system roots + CA, including name/IP); ClickHouse 24.3 only
	// verifies the chain and does not check the name/IP: this single probe of the same endpoint takes over name verification for both clients.
	CertSHA256   string    `json:"cert_sha256,omitempty"`
	CertNotAfter time.Time `json:"cert_not_after,omitempty"`
	CertSubject  string    `json:"cert_subject,omitempty"`
}

// CertDaysLeft is the whole days remaining until the certificate expires (-1 if there is no certificate).
func (h Health) CertDaysLeft(now time.Time) int {
	if h.CertNotAfter.IsZero() {
		return -1
	}
	return int(h.CertNotAfter.Sub(now).Hours() / 24)
}

// Health probes the store's health endpoint (MinIO: /minio/health/live) with TLS verification. For S3-compatible stores without a health endpoint (404/403/400
// response) it falls back to a short signed HEAD bucket request: if the store responded (including an authorization error) it is reachable. The context timeout must be kept short
// (ProbeCtx gives 2 s).
func (s *Store) Health(ctx context.Context) Health {
	t0 := time.Now()
	h := s.health(ctx)
	h.Took = time.Since(t0)
	return h
}

// ProbeCtx produces a context with the HealthTimeout duration.
func ProbeCtx(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, HealthTimeout)
}

func (s *Store) health(ctx context.Context) Health {
	scheme := "http"
	if s.cfg.Secure {
		scheme = "https"
	}
	var h Health
	tcfg, err := TLSConfig(s.cfg.CAPEM)
	if err != nil {
		return Health{Reason: ReasonTLS, Detail: err.Error()}
	}
	if tcfg == nil && s.cfg.Secure {
		tcfg = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	tr := &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		DialContext:         (&net.Dialer{Timeout: HealthConnectTimeout}).DialContext,
		TLSClientConfig:     tcfg,
		TLSHandshakeTimeout: HealthTimeout,
		DisableKeepAlives:   true,
	}
	defer tr.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, scheme+"://"+HostForClient(s.cfg.Endpoint, s.cfg.Secure)+"/minio/health/live", nil)
	if err != nil {
		return Health{Reason: ReasonOther, Detail: err.Error()}
	}
	resp, err := (&http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
	if err != nil {
		return failHealth(err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if d, perr := http.ParseTime(resp.Header.Get("Date")); perr == nil {
		h.ServerDate = d.UTC()
	}
	if resp.TLS != nil && len(resp.TLS.PeerCertificates) > 0 {
		c := resp.TLS.PeerCertificates[0]
		sum := sha256.Sum256(c.Raw)
		h.CertSHA256, h.CertNotAfter, h.CertSubject = hex.EncodeToString(sum[:]), c.NotAfter.UTC(), c.Subject.CommonName
	}
	switch {
	case resp.StatusCode == http.StatusOK:
		h.OK = true
		return h
	case resp.StatusCode >= 500:
		h.Reason, h.Detail = ReasonHTTP, resp.Status
		return h
	}
	// No health endpoint (AWS S3, other S3-compatible stores): signed HEAD bucket. If the store returned an S3 error, it is responding.
	_, berr := s.c.BucketExists(ctx, s.cfg.Bucket)
	if berr == nil {
		h.OK = true
		return h
	}
	if minio.ToErrorResponse(berr).Code != "" {
		h.OK = true // store responded with an S3 error (e.g. AccessDenied): the network path is open
		return h
	}
	f := failHealth(berr)
	f.ServerDate, f.CertSHA256, f.CertNotAfter, f.CertSubject = h.ServerDate, h.CertSHA256, h.CertNotAfter, h.CertSubject
	return f
}

// failHealth converts a network error into a reason code.
func failHealth(err error) Health {
	h := Health{Reason: ReasonOther, Detail: shortErr(err)}
	var de *net.DNSError
	var ua x509.UnknownAuthorityError
	var ci x509.CertificateInvalidError
	var he x509.HostnameError
	var rh tls.RecordHeaderError
	var cve *tls.CertificateVerificationError
	switch {
	case errors.As(err, &ua), errors.As(err, &ci), errors.As(err, &he), errors.As(err, &cve), errors.As(err, &rh),
		strings.Contains(err.Error(), "tls:") || strings.Contains(err.Error(), "x509:") || strings.Contains(err.Error(), "server gave HTTP response to HTTPS client"):
		h.Reason = ReasonTLS
	case errors.As(err, &de):
		h.Reason = ReasonDNS
		if de.IsTimeout {
			h.Reason = ReasonTimeout
		}
	case errors.Is(err, syscall.ECONNREFUSED):
		h.Reason = ReasonRefused
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled):
		h.Reason = ReasonTimeout
	default:
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			h.Reason = ReasonTimeout
		}
	}
	return h
}

func shortErr(err error) string {
	m := err.Error()
	if len(m) > 300 {
		m = m[:300]
	}
	return m
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package coldtier

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net"
	"net/http"
	"strings"
	"time"
)

// ValidateCAPEM checks the CA certificate field: it may be empty; if filled it must contain only public certificates (CERTIFICATE blocks), a private key
// is absolutely not accepted (the field is stored in plain text in PostgreSQL and returned to the UI).
func ValidateCAPEM(p string) error {
	p = strings.TrimSpace(p)
	if p == "" {
		return nil
	}
	if len(p) > maxCAPEMBytes {
		return errors.New("CA sertifikası çok büyük (en çok 64 KB)")
	}
	n := 0
	rest := []byte(p)
	for {
		var b *pem.Block
		b, rest = pem.Decode(rest)
		if b == nil {
			break
		}
		if b.Type != "CERTIFICATE" {
			return errors.New("CA alanına yalnız genel sertifika (CERTIFICATE) konabilir; özel anahtar kabul edilmez")
		}
		if _, err := x509.ParseCertificate(b.Bytes); err != nil {
			return errors.New("CA sertifikası okunamadı")
		}
		n++
	}
	if n == 0 || len(strings.TrimSpace(string(rest))) > 0 {
		return errors.New("CA sertifikası PEM biçiminde olmalı (-----BEGIN CERTIFICATE-----)")
	}
	return nil
}

// TLSConfig is the client setting that does normal verification (including name/IP) with the system roots + the CA in the setting. nil if there is no CA (default behavior).
func TLSConfig(caPEM string) (*tls.Config, error) {
	caPEM = strings.TrimSpace(caPEM)
	if caPEM == "" {
		return nil, nil
	}
	if err := ValidateCAPEM(caPEM); err != nil {
		return nil, err
	}
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	if !pool.AppendCertsFromPEM([]byte(caPEM)) {
		return nil, errors.New("CA sertifikası havuza eklenemedi")
	}
	return &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}, nil
}

// TransportWithCA is the transport layer for minio-go: on a secure connection with a CA given, the system roots + the CA; otherwise nil (minio-go's default,
// old behavior unchanged).
func TransportWithCA(secure bool, caPEM string) (http.RoundTripper, error) {
	if !secure {
		return nil, nil
	}
	cfg, err := TLSConfig(caPEM)
	if err != nil || cfg == nil {
		return nil, err
	}
	return &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          256,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 5 * time.Second,
		TLSClientConfig:       cfg,
	}, nil
}

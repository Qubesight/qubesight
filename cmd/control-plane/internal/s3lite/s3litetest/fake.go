// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package s3litetest provides an in-memory S3-compatible server for tests: it recomputes and verifies the SigV4 signature of every request,
// checks the body SHA-256 digest and supports PUT/GET/HEAD/DELETE/ListObjectsV2 operations.
package s3litetest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"encoding/xml"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/s3lite"
)

// Server: an in-memory S3 server that verifies the SigV4 signature by recomputing it.
type Server struct {
	mu      sync.Mutex
	objects map[string][]byte
	times   map[string]time.Time
	Client  *s3lite.Client
	badSigs int
	// CAPEM is set by StartTLS: the private CA that signed the server certificate. Client does NOT trust it (default transport), so a test
	// shows the failure of a client without the CA and the success of one built with it.
	CAPEM string
}

func Start(t testing.TB) *Server {
	f := &Server{objects: map[string][]byte{}, times: map[string]time.Time{}}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	f.Client = &s3lite.Client{Endpoint: srv.URL, AccessKey: "AK", SecretKey: "SK", Region: "us-east-1", PathStyle: true}
	return f
}

// StartTLS is Start over https with a certificate signed by a freshly made private CA (the shape of the witness archive: the cluster CA signs
// the store's certificate; the certificate names 127.0.0.1). Server.CAPEM holds the CA; Server.Client has no CA configured.
func StartTLS(t testing.TB) *Server {
	t.Helper()
	caPEM, leaf := privateCAAndLeaf(t)
	f := &Server{objects: map[string][]byte{}, times: map[string]time.Time{}, CAPEM: caPEM}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(f.serve))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{leaf}, MinVersion: tls.VersionTLS12}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	f.Client = &s3lite.Client{Endpoint: srv.URL, AccessKey: "AK", SecretKey: "SK", Region: "us-east-1", PathStyle: true}
	return f
}

// privateCAAndLeaf makes a CA and a server certificate for 127.0.0.1 / localhost signed by it.
func privateCAAndLeaf(t testing.TB) (string, tls.Certificate) {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "qs-test-private-ca"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature}
	caDER, err := x509.CreateCertificate(rand.Reader, caTpl, caTpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, _ := x509.ParseCertificate(caDER)
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leafTpl := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "archive"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, DNSNames: []string{"localhost"}}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTpl, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})), tls.Certificate{Certificate: [][]byte{leafDER}, PrivateKey: leafKey}
}

func (f *Server) serve(w http.ResponseWriter, r *http.Request) {
	// Verify the signature: regenerate the signature from the same request.
	got := r.Header.Get("Authorization")
	clone, _ := http.NewRequest(r.Method, "http://"+r.Host+r.URL.RequestURI(), nil)
	if ct := r.Header.Get("Content-Type"); ct != "" {
		clone.Header.Set("Content-Type", ct)
	}
	ts, _ := time.Parse("20060102T150405Z", r.Header.Get("x-amz-date"))
	f.Client.Sign(clone, r.Header.Get("x-amz-content-sha256"), ts)
	if clone.Header.Get("Authorization") != got {
		f.mu.Lock()
		f.badSigs++
		f.mu.Unlock()
		w.WriteHeader(403)
		fmt.Fprint(w, `<Error><Code>SignatureDoesNotMatch</Code><Message>bad</Message></Error>`)
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/")
	bucket, key, _ := strings.Cut(path, "/")
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.Method {
	case "PUT":
		if key == "" {
			w.WriteHeader(200)
			return
		}
		b, _ := io.ReadAll(r.Body)
		sum := sha256.Sum256(b)
		if hex.EncodeToString(sum[:]) != r.Header.Get("x-amz-content-sha256") {
			w.WriteHeader(400)
			fmt.Fprint(w, `<Error><Code>XAmzContentSHA256Mismatch</Code><Message>hash</Message></Error>`)
			return
		}
		f.objects[bucket+"/"+key] = b
		f.times[bucket+"/"+key] = time.Now().UTC()
		w.Header().Set("ETag", `"`+hex.EncodeToString(sum[:8])+`"`)
	case "GET":
		if key == "" { // ListObjectsV2
			prefix := r.URL.Query().Get("prefix")
			var keys []string
			for k := range f.objects {
				if strings.HasPrefix(k, bucket+"/"+prefix) {
					keys = append(keys, k)
				}
			}
			sort.Strings(keys)
			type content struct {
				Key          string `xml:"Key"`
				Size         int    `xml:"Size"`
				ETag         string `xml:"ETag"`
				LastModified string `xml:"LastModified"`
			}
			out := struct {
				XMLName     xml.Name  `xml:"ListBucketResult"`
				IsTruncated bool      `xml:"IsTruncated"`
				Contents    []content `xml:"Contents"`
			}{}
			for _, k := range keys {
				out.Contents = append(out.Contents, content{Key: strings.TrimPrefix(k, bucket+"/"), Size: len(f.objects[k]), ETag: `"x"`, LastModified: f.times[k].Format(time.RFC3339)})
			}
			_ = xml.NewEncoder(w).Encode(out)
			return
		}
		b, ok := f.objects[bucket+"/"+key]
		if !ok {
			w.WriteHeader(404)
			fmt.Fprint(w, `<Error><Code>NoSuchKey</Code><Message>yok</Message></Error>`)
			return
		}
		_, _ = w.Write(b)
	case "HEAD":
		b, ok := f.objects[bucket+"/"+key]
		if key == "" || !ok {
			if key == "" {
				w.WriteHeader(200)
				return
			}
			w.WriteHeader(404)
			return
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(b)))
		w.Header().Set("ETag", `"abc"`)
	case "DELETE":
		delete(f.objects, bucket+"/"+key)
		w.WriteHeader(204)
	}
}

// Objects returns a copy of the objects in the bucket ("bucket/key" -> content).
func (f *Server) Objects() map[string][]byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[string][]byte, len(f.objects))
	for k, v := range f.objects {
		out[k] = append([]byte(nil), v...)
	}
	return out
}

// Put places an object directly (test setup).
func (f *Server) Put(bucketKey string, body []byte) {
	f.mu.Lock()
	f.objects[bucketKey] = body
	f.times[bucketKey] = time.Now().UTC()
	f.mu.Unlock()
}

// BadSignatures is the number of requests that arrived with an invalid signature.
func (f *Server) BadSignatures() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.badSigs
}

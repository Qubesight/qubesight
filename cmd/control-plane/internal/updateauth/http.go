// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updateauth

import (
	"bytes"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Handler is the POST /v1/authorize endpoint. logf writes every decision (who, which package, result): abuse (a shared license file, the same
// instance document used from many places) is tracked from these records. The proof itself is not logged.
func Handler(cfg *Config, logf func(string, ...any)) http.Handler {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	// The endpoint works under whatever prefix it is published at in the distribution (e.g. /v1/authorize, /test/v1/authorize for the test channel).
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/v1/authorize") {
			writeErr(w, &Error{Status: 404, Code: "not_found", Msg: "not found"})
			return
		}
		var req Request
		dec := json.NewDecoder(io.LimitReader(r.Body, 128<<10))
		if err := dec.Decode(&req); err != nil {
			writeErr(w, &Error{Status: 400, Code: "bad_request", Msg: "geçersiz JSON"})
			return
		}
		ip := ClientIP(r, cfg.TrustedProxyHops)
		g, sub, err := cfg.AuthorizeFrom(r.Context(), req, ip)
		if err != nil {
			var e *Error
			if !errors.As(err, &e) {
				e = &Error{Status: 500, Code: "internal", Msg: "iç hata"}
			}
			logf("authorize DENY code=%s kind=%s license=%s customer=%s account=%s instance=%s path=%s ip=%s xff_entries=%d", e.Code, sub.Kind, sub.LicenseID, sub.CustomerID, sub.Account, sub.Instance, req.Path, ip, xffCount(r))
			writeErr(w, e)
			return
		}
		logf("authorize OK kind=%s license=%s customer=%s account=%s instance=%s channel=%s path=%s installed=%s ip=%s xff_entries=%d", sub.Kind, sub.LicenseID, sub.CustomerID, sub.Account, sub.Instance, req.Channel, req.Path, req.Installed, ip, xffCount(r))
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(g)
	})
}

// ClientIP is the viewer address. X-Forwarded-For is client-controlled at its START (anything the caller sends stays in front) and
// appended to at its END by each proxy: CloudFront appends the viewer address, and the Lambda function URL appends the CloudFront edge. So
// the trustworthy entry is hops from the end (hops 1 = the entry before the last; a single entry is used as is). Without the header the
// socket address is used.
func ClientIP(r *http.Request, hops int) string {
	v := r.Header.Get("X-Forwarded-For")
	if v == "" {
		return r.RemoteAddr
	}
	parts := strings.Split(v, ",")
	if hops < 0 {
		hops = 0
	}
	i := len(parts) - 1 - hops
	if i < 0 {
		i = 0
	}
	return strings.TrimSpace(parts[i])
}

func xffCount(r *http.Request) int {
	v := r.Header.Get("X-Forwarded-For")
	if v == "" {
		return 0
	}
	return strings.Count(v, ",") + 1
}

func writeErr(w http.ResponseWriter, e *Error) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if e.Status == http.StatusTooManyRequests && e.RetryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(e.RetryAfter.Seconds())+1))
	}
	w.WriteHeader(e.Status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": e.Code, "message": e.Msg})
}

// MockEdge is a test/E2E imitation of the CloudFront distribution: it serves the files under root as-is, hands /v1/authorize to Handler, and
// for /patches/* demands a signed URL as CloudFront does (403 otherwise). publicBase is the external address compared with the pattern in the policy
// (e.g. https://192.0.2.128:18443). Range requests are supported through http.ServeContent.
func MockEdge(root, publicBase string, cfg *Config, pub *rsa.PublicKey, logf func(string, ...any)) http.Handler {
	auth := Handler(cfg, logf)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/v1/authorize") {
			auth.ServeHTTP(w, r)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		clean := filepath.Clean("/" + r.URL.Path)
		if strings.HasPrefix(clean, "/patches/") {
			if err := VerifySignedURL(strings.TrimRight(publicBase, "/")+clean, r.URL.Query(), pub, cfg.KeyPairID, time.Now()); err != nil {
				if logf != nil {
					logf("edge DENY %s: %v", clean, err)
				}
				http.Error(w, "Access denied", http.StatusForbidden)
				return
			}
		}
		f, err := os.Open(filepath.Join(root, filepath.FromSlash(clean)))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil || st.IsDir() {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeContent(w, r, st.Name(), st.ModTime(), f)
	})
}

// ---- AWS Lambda (function URL, event format 2.0) ----

// functionURLEvent holds the used fields of a Lambda function URL event.
type functionURLEvent struct {
	RawPath         string            `json:"rawPath"`
	RawQueryString  string            `json:"rawQueryString"`
	Headers         map[string]string `json:"headers"`
	Body            string            `json:"body"`
	IsBase64Encoded bool              `json:"isBase64Encoded"`
	RequestContext  struct {
		HTTP struct {
			Method   string `json:"method"`
			SourceIP string `json:"sourceIp"`
		} `json:"http"`
	} `json:"requestContext"`
}

type functionURLResponse struct {
	StatusCode      int               `json:"statusCode"`
	Headers         map[string]string `json:"headers"`
	Body            string            `json:"body"`
	IsBase64Encoded bool              `json:"isBase64Encoded"`
}

// InvokeEvent passes a function URL event through the http.Handler and returns the Lambda response.
func InvokeEvent(h http.Handler, payload []byte) ([]byte, error) {
	var ev functionURLEvent
	if err := json.Unmarshal(payload, &ev); err != nil {
		return nil, fmt.Errorf("olay okunamadı: %w", err)
	}
	body := []byte(ev.Body)
	if ev.IsBase64Encoded {
		b, err := base64.StdEncoding.DecodeString(ev.Body)
		if err != nil {
			return nil, err
		}
		body = b
	}
	method := ev.RequestContext.HTTP.Method
	if method == "" {
		method = http.MethodPost
	}
	req := httptest.NewRequest(method, "https://lambda.local"+(&url.URL{Path: ev.RawPath}).EscapedPath(), bytes.NewReader(body))
	req.URL.RawQuery = ev.RawQueryString
	for k, v := range ev.Headers {
		req.Header.Set(k, v)
	}
	if ev.RequestContext.HTTP.SourceIP != "" && req.Header.Get("X-Forwarded-For") == "" {
		req.Header.Set("X-Forwarded-For", ev.RequestContext.HTTP.SourceIP)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	out := functionURLResponse{StatusCode: rec.Code, Headers: map[string]string{}, Body: rec.Body.String()}
	for k := range rec.Header() {
		out.Headers[strings.ToLower(k)] = rec.Header().Get(k)
	}
	return json.Marshal(out)
}

// RunLambda runs the event loop against the Lambda runtime API (provided.al2023); it has no external dependencies.
func RunLambda(api string, h http.Handler) error {
	base := "http://" + api + "/2018-06-01/runtime/invocation/"
	client := &http.Client{} // the "next" call waits until an event arrives: no timeout
	for {
		resp, err := client.Get(base + "next")
		if err != nil {
			return err
		}
		id := resp.Header.Get("Lambda-Runtime-Aws-Request-Id")
		payload, err := io.ReadAll(io.LimitReader(resp.Body, 6<<20))
		resp.Body.Close()
		if err != nil {
			return err
		}
		out, ierr := InvokeEvent(h, payload)
		path, ctype := base+id+"/response", "application/json"
		if ierr != nil {
			path = base + id + "/error"
			out, _ = json.Marshal(map[string]string{"errorMessage": ierr.Error(), "errorType": "InvokeError"})
		}
		r2, err := client.Post(path, ctype, bytes.NewReader(out))
		if err != nil {
			return err
		}
		r2.Body.Close()
	}
}

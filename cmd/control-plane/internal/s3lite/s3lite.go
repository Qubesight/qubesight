// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package s3lite is a small SigV4 client for S3-compatible object stores (MinIO, AWS S3, Ceph). It is enough to upload, list, download
// and delete backup copies; it needs no SDK dependency.
package s3lite

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// Client connects to an S3 endpoint.
type Client struct {
	Endpoint  string // http(s)://host:port
	Region    string
	AccessKey string
	SecretKey string
	PathStyle bool // true: /bucket/key (MinIO); false: bucket.host
	HTTP      *http.Client
	// Creds: if given, the identity is taken from here on every request (cloud identity: the temporary key of the AWS instance role + session token);
	// AccessKey/SecretKey are ignored.
	Creds func(ctx context.Context) (accessKey, secretKey, sessionToken string, err error)

	sessionToken string
}

// Object, listelenen bir nesnedir.
type Object struct {
	Key          string
	Size         int64
	ETag         string
	LastModified time.Time
}

// defaultHTTP: connection establishment time is 10 s instead of Go's default 30 s. In the lab (Oct 24) a single connection to the locked store occasionally could not be
// established at all (an unanswered SYN) and the return from disaster waited 30 s and failed; a new connection opened at the same moment worked. A short time + retry
// (do) gets past this break without failing the job. On an established connection the response may also never arrive (Oct 24: a list request waited
// 10 min and failed): the response header is awaited for at most headerTimeout, read requests without a body are retried with a new connection.
var defaultHTTP = HTTPClient(nil)

// HTTPClient returns the client the S3 calls use. tc is the TLS setting for https endpoints (nil: Go's default, i.e. the system roots); every
// caller that talks to the archive store goes through coldtier.S3HTTPClient, which supplies the store's CA here.
func HTTPClient(tc *tls.Config) *http.Client {
	return &http.Client{
		Timeout: 10 * time.Minute,
		Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          32,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: headerTimeout,
			ExpectContinueTimeout: time.Second,
			TLSClientConfig:       tc,
		},
	}
}

// headerTimeout: MinIO/S3 returns the header immediately for a GET/HEAD/list page (the body streams after it); two minutes is a generous limit.
const headerTimeout = 2 * time.Minute

func (c *Client) httpc() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return defaultHTTP
}

// dialRetryWaits: when a connection cannot be established at all (before the request is sent) a request without a body is retried with a new connection at these intervals.
var dialRetryWaits = []time.Duration{time.Second, 3 * time.Second, 7 * time.Second}

// dialFailed is the error where the request never reached the server (the connection could not be established): resending is safe for every method.
func dialFailed(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial"
}

// noResponse is the error where the request was sent and the response header never came: resending is safe only for read requests (GET/HEAD).
func noResponse(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "timeout awaiting response headers") || strings.Contains(msg, "while awaiting headers")
}

func retryable(method string, body io.Reader, err error) bool {
	if err == nil || body != nil {
		return false
	}
	return dialFailed(err) || ((method == http.MethodGet || method == http.MethodHead) && noResponse(err))
}

// EmptyPayloadHash is the SHA-256 value of an empty body (in GET/HEAD/DELETE signatures).
const EmptyPayloadHash = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

func hmacSHA256(key []byte, data string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(data))
	return m.Sum(nil)
}

func uriEncode(s string, encodeSlash bool) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case ch >= 'A' && ch <= 'Z', ch >= 'a' && ch <= 'z', ch >= '0' && ch <= '9', ch == '-', ch == '_', ch == '.', ch == '~':
			b.WriteByte(ch)
		case ch == '/' && !encodeSlash:
			b.WriteByte(ch)
		default:
			fmt.Fprintf(&b, "%%%02X", ch)
		}
	}
	return b.String()
}

// signer is the client that signs for this request: if Creds is given, a copy with the current temporary identity.
func (c *Client) signer(ctx context.Context) (*Client, error) {
	if c.Creds == nil {
		return c, nil
	}
	ak, sk, tok, err := c.Creds(ctx)
	if err != nil {
		return nil, err
	}
	cp := *c
	cp.Creds, cp.AccessKey, cp.SecretKey, cp.sessionToken = nil, ak, sk, tok
	return &cp, nil
}

// Sign adds a SigV4 signature to the request (Authorization, x-amz-date, x-amz-content-sha256). It is exported; for testing.
func (c *Client) Sign(req *http.Request, payloadHash string, now time.Time) {
	now = now.UTC()
	amzDate := now.Format("20060102T150405Z")
	date := now.Format("20060102")
	req.Header.Set("x-amz-date", amzDate)
	req.Header.Set("x-amz-content-sha256", payloadHash)
	if c.sessionToken != "" {
		req.Header.Set("x-amz-security-token", c.sessionToken)
	}
	host := req.URL.Host
	if req.Host != "" {
		host = req.Host
	}

	// Canonical headers: host + x-amz-* + (if present) range / content-type.
	hdr := map[string]string{"host": host}
	for k, v := range req.Header {
		lk := strings.ToLower(k)
		if strings.HasPrefix(lk, "x-amz-") || lk == "range" || lk == "content-type" || lk == "content-md5" {
			hdr[lk] = strings.TrimSpace(strings.Join(v, ","))
		}
	}
	names := make([]string, 0, len(hdr))
	for k := range hdr {
		names = append(names, k)
	}
	sort.Strings(names)
	var canonHdr strings.Builder
	for _, n := range names {
		canonHdr.WriteString(n + ":" + hdr[n] + "\n")
	}
	signed := strings.Join(names, ";")

	q := req.URL.Query()
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var cq []string
	for _, k := range keys {
		vals := q[k]
		sort.Strings(vals)
		for _, v := range vals {
			cq = append(cq, uriEncode(k, true)+"="+uriEncode(v, true))
		}
	}
	canonURI := req.URL.EscapedPath()
	if canonURI == "" {
		canonURI = "/"
	}
	canonical := strings.Join([]string{req.Method, canonURI, strings.Join(cq, "&"), canonHdr.String(), signed, payloadHash}, "\n")
	scope := strings.Join([]string{date, c.region(), "s3", "aws4_request"}, "/")
	sum := sha256.Sum256([]byte(canonical))
	toSign := strings.Join([]string{"AWS4-HMAC-SHA256", amzDate, scope, hex.EncodeToString(sum[:])}, "\n")
	k := hmacSHA256([]byte("AWS4"+c.SecretKey), date)
	k = hmacSHA256(k, c.region())
	k = hmacSHA256(k, "s3")
	k = hmacSHA256(k, "aws4_request")
	sig := hex.EncodeToString(hmacSHA256(k, toSign))
	req.Header.Set("Authorization", fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s", c.AccessKey, scope, signed, sig))
}

func (c *Client) region() string {
	if c.Region == "" {
		return "us-east-1"
	}
	return c.Region
}

func (c *Client) objectURL(bucket, key string, q url.Values) (*url.URL, error) {
	base, err := url.Parse(strings.TrimRight(c.Endpoint, "/"))
	if err != nil || base.Host == "" {
		return nil, fmt.Errorf("geçersiz S3 uç noktası: %q", c.Endpoint)
	}
	u := *base
	if c.PathStyle || net_isIPHost(base.Hostname()) {
		u.Path = "/" + bucket
		if key != "" {
			u.Path += "/" + key
		}
	} else {
		u.Host = bucket + "." + base.Host
		u.Path = "/" + key
	}
	u.RawPath = ""
	if key != "" {
		// Encode the key parts (slashes are preserved).
		p := "/" + uriEncode(key, false)
		if c.PathStyle || net_isIPHost(base.Hostname()) {
			p = "/" + bucket + p
		}
		u.RawPath = p
	}
	if q != nil {
		u.RawQuery = q.Encode()
	}
	return &u, nil
}

func net_isIPHost(h string) bool {
	if h == "localhost" {
		return true
	}
	for _, r := range h {
		if (r < '0' || r > '9') && r != '.' && r != ':' {
			return false
		}
	}
	return h != ""
}

// Error is the error response returned from S3.
type Error struct {
	Status  int
	Code    string
	Message string
}

func (e *Error) Error() string { return fmt.Sprintf("s3: %d %s: %s", e.Status, e.Code, e.Message) }

func readError(resp *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
	e := &Error{Status: resp.StatusCode}
	var x struct {
		Code    string `xml:"Code"`
		Message string `xml:"Message"`
	}
	if xml.Unmarshal(b, &x) == nil {
		e.Code, e.Message = x.Code, x.Message
	}
	if e.Code == "" {
		e.Code, e.Message = http.StatusText(resp.StatusCode), strings.TrimSpace(string(b))
	}
	return e
}

func (c *Client) do(ctx context.Context, method string, u *url.URL, body io.Reader, size int64, payloadHash string, contentType string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.ContentLength = size
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	sc, err := c.signer(ctx)
	if err != nil {
		return nil, fmt.Errorf("S3 kimliği alınamadı: %w", err)
	}
	sc.Sign(req, payloadHash, time.Now())
	resp, err := c.httpc().Do(req)
	// On a request with a body (Put) the body may have been read: only requests without a body are retried.
	for i := 0; retryable(method, body, err) && i < len(dialRetryWaits); i++ {
		select {
		case <-ctx.Done():
			return nil, err
		case <-time.After(dialRetryWaits[i]):
		}
		req = req.Clone(ctx)
		sc.Sign(req, payloadHash, time.Now())
		resp, err = c.httpc().Do(req)
	}
	return resp, err
}

// Put uploads an object. body must be exactly size bytes; payloadSHA256 is the hex SHA-256 value of the body (for the signature).
func (c *Client) Put(ctx context.Context, bucket, key string, body io.Reader, size int64, payloadSHA256 string) error {
	u, err := c.objectURL(bucket, key, nil)
	if err != nil {
		return err
	}
	resp, err := c.do(ctx, http.MethodPut, u, body, size, payloadSHA256, "application/octet-stream")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return readError(resp)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return nil
}

// Get downloads an object (the caller closes it).
func (c *Client) Get(ctx context.Context, bucket, key string) (io.ReadCloser, error) {
	u, err := c.objectURL(bucket, key, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.do(ctx, http.MethodGet, u, nil, 0, EmptyPayloadHash, "")
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		defer resp.Body.Close()
		return nil, readError(resp)
	}
	return resp.Body, nil
}

// Head returns the object's size and ETag; if it does not exist (nil, error) *Error 404.
func (c *Client) Head(ctx context.Context, bucket, key string) (*Object, error) {
	u, err := c.objectURL(bucket, key, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.do(ctx, http.MethodHead, u, nil, 0, EmptyPayloadHash, "")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return nil, &Error{Status: resp.StatusCode, Code: http.StatusText(resp.StatusCode)}
	}
	o := &Object{Key: key, Size: resp.ContentLength, ETag: strings.Trim(resp.Header.Get("ETag"), `"`)}
	if t, err := http.ParseTime(resp.Header.Get("Last-Modified")); err == nil {
		o.LastModified = t
	}
	return o, nil
}

// Delete deletes an object (no error if it does not exist).
func (c *Client) Delete(ctx context.Context, bucket, key string) error {
	u, err := c.objectURL(bucket, key, nil)
	if err != nil {
		return err
	}
	resp, err := c.do(ctx, http.MethodDelete, u, nil, 0, EmptyPayloadHash, "")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 && resp.StatusCode != http.StatusNotFound {
		return readError(resp)
	}
	return nil
}

// List lists the objects by prefix (all pages).
func (c *Client) List(ctx context.Context, bucket, prefix string) ([]Object, error) {
	var out []Object
	token := ""
	for {
		q := url.Values{"list-type": {"2"}, "prefix": {prefix}}
		if token != "" {
			q.Set("continuation-token", token)
		}
		u, err := c.objectURL(bucket, "", q)
		if err != nil {
			return nil, err
		}
		resp, err := c.do(ctx, http.MethodGet, u, nil, 0, EmptyPayloadHash, "")
		if err != nil {
			return nil, err
		}
		if resp.StatusCode/100 != 2 {
			defer resp.Body.Close()
			return nil, readError(resp)
		}
		var page struct {
			IsTruncated bool   `xml:"IsTruncated"`
			NextToken   string `xml:"NextContinuationToken"`
			Contents    []struct {
				Key          string `xml:"Key"`
				Size         int64  `xml:"Size"`
				ETag         string `xml:"ETag"`
				LastModified string `xml:"LastModified"`
			} `xml:"Contents"`
		}
		err = xml.NewDecoder(resp.Body).Decode(&page)
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		for _, c := range page.Contents {
			o := Object{Key: c.Key, Size: c.Size, ETag: strings.Trim(c.ETag, `"`)}
			if t, err := time.Parse(time.RFC3339, c.LastModified); err == nil {
				o.LastModified = t
			}
			out = append(out, o)
		}
		if !page.IsTruncated || page.NextToken == "" {
			return out, nil
		}
		token = page.NextToken
	}
}

// EnsureBucket creates the bucket if it does not exist.
func (c *Client) EnsureBucket(ctx context.Context, bucket string) error {
	u, err := c.objectURL(bucket, "", nil)
	if err != nil {
		return err
	}
	resp, err := c.do(ctx, http.MethodHead, u, nil, 0, EmptyPayloadHash, "")
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode/100 == 2 {
		return nil
	}
	resp, err = c.do(ctx, http.MethodPut, u, nil, 0, EmptyPayloadHash, "")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 && resp.StatusCode != http.StatusConflict {
		return readError(resp)
	}
	return nil
}

// ErrNotFound: nesne yok.
var ErrNotFound = errors.New("s3: nesne bulunamadı")

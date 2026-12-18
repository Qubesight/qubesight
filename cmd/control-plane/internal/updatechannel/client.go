// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updatechannel

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// ClientConfig describes how to connect to the channel. All requests go to the BaseURL server (the customer allows a single FQDN:443).
type ClientConfig struct {
	BaseURL string
	// If ProxyURL is empty, the HTTPS_PROXY/NO_PROXY environment variables are used. If a username/password is given, the proxy is authenticated with Basic credentials.
	ProxyURL      string
	ProxyUser     string
	ProxyPassword string
	// CAPEM: extra root certificates for corporate TLS inspection (an intercepting proxy); they are ADDED to the system roots. The trust root is the signature, not TLS.
	CAPEM     string
	UserAgent string
	// Idle: if no bytes arrive for this long during a download, the connection is cut (there is no total time limit; a large package still downloads on a slow link).
	Idle time.Duration
	// ManifestTimeout: total download time for the manifest + signature.
	ManifestTimeout time.Duration
	// Transport is for tests only (nil: the real network).
	Transport http.RoundTripper
}

// Client talks to the channel server.
type Client struct {
	base      *url.URL
	hc        *http.Client
	ua        string
	idle      time.Duration
	manifestT time.Duration
}

// ValidateBaseURL: https only, no userinfo/query/fragment. A path is allowed (e.g. an internal corporate mirror: https://mirror.corp/qubesight).
func ValidateBaseURL(s string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(s))
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Hostname() == "" {
		return nil, errf(ErrCodeConfig, "güncelleme adresi https://sunucu biçiminde olmalı: %q", s)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return nil, errf(ErrCodeConfig, "güncelleme adresinde kullanıcı bilgisi, sorgu ya da parça olamaz")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	return u, nil
}

// ValidateProxyURL: an http:// or https:// proxy; the credentials are kept in separate fields, not in the URL.
func ValidateProxyURL(s string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(s))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return nil, errf(ErrCodeConfig, "vekil adresi http://sunucu:port biçiminde olmalı")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, errf(ErrCodeConfig, "vekil adresinde yol, sorgu ya da kullanıcı bilgisi olamaz (kullanıcı adı/parola ayrı alanlardadır)")
	}
	u.Path = ""
	return u, nil
}

// ParseCAPEM reads the extra root certificates and returns their count (empty text: 0, no error).
func ParseCAPEM(s string) ([]*x509.Certificate, error) {
	rest := []byte(strings.TrimSpace(s))
	var out []*x509.Certificate
	for len(rest) > 0 {
		var b *pem.Block
		b, rest = pem.Decode(rest)
		if b == nil {
			if len(strings.TrimSpace(string(rest))) > 0 {
				return nil, errf(ErrCodeConfig, "kök sertifika PEM biçiminde değil")
			}
			break
		}
		if b.Type != "CERTIFICATE" {
			continue
		}
		c, err := x509.ParseCertificate(b.Bytes)
		if err != nil {
			return nil, errf(ErrCodeConfig, "kök sertifika okunamadı: %v", err)
		}
		out = append(out, c)
	}
	if strings.TrimSpace(s) != "" && len(out) == 0 {
		return nil, errf(ErrCodeConfig, "PEM metninde sertifika yok")
	}
	return out, nil
}

// NewClient builds a client from the configuration.
func NewClient(cfg ClientConfig) (*Client, error) {
	base, err := ValidateBaseURL(cfg.BaseURL)
	if err != nil {
		return nil, err
	}
	roots, err := x509.SystemCertPool()
	if err != nil || roots == nil {
		roots = x509.NewCertPool()
	}
	extra, err := ParseCAPEM(cfg.CAPEM)
	if err != nil {
		return nil, err
	}
	for _, c := range extra {
		roots.AddCert(c)
	}
	proxy := http.ProxyFromEnvironment
	if strings.TrimSpace(cfg.ProxyURL) != "" {
		pu, err := ValidateProxyURL(cfg.ProxyURL)
		if err != nil {
			return nil, err
		}
		if cfg.ProxyUser != "" {
			pu.User = url.UserPassword(cfg.ProxyUser, cfg.ProxyPassword)
		}
		proxy = http.ProxyURL(pu)
	}
	rt := cfg.Transport
	if rt == nil {
		rt = &http.Transport{
			Proxy:                 proxy,
			DialContext:           (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			TLSClientConfig:       &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
			TLSHandshakeTimeout:   15 * time.Second,
			ResponseHeaderTimeout: 30 * time.Second,
			ExpectContinueTimeout: time.Second,
			MaxIdleConns:          4,
			IdleConnTimeout:       60 * time.Second,
			// The package bytes and their SHA-256 must arrive as-is; compression is not requested together with Range.
			DisableCompression: true,
			ForceAttemptHTTP2:  true,
		}
	}
	c := &Client{base: base, ua: cfg.UserAgent, idle: cfg.Idle, manifestT: cfg.ManifestTimeout}
	if c.ua == "" {
		c.ua = "QubeSight-Updater"
	}
	if c.idle <= 0 {
		c.idle = 60 * time.Second
	}
	if c.manifestT <= 0 {
		c.manifestT = 60 * time.Second
	}
	c.hc = &http.Client{Transport: rt, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		// Redirects are followed only to the same server (same scheme and host:port) and at most 3 times: it never leaves the single address the customer allowed.
		if len(via) > 3 {
			return errf(ErrCodeRedirect, "çok fazla yönlendirme")
		}
		if req.URL.Scheme != base.Scheme || !strings.EqualFold(req.URL.Host, base.Host) {
			return errf(ErrCodeRedirect, "kanal sunucusu başka bir adrese yönlendirdi (%s): izin verilmez", req.URL.Host)
		}
		return nil
	}}
	return c, nil
}

// Base is the root address of the channel.
func (c *Client) Base() string { return c.base.String() }

// URL turns a path relative to the channel root into a full address; the result is always on the same server.
func (c *Client) URL(rel string) (string, error) {
	if !ValidPath(rel) {
		return "", errf(ErrCodeInvalid, "yol güvenli değil: %q", rel)
	}
	u := *c.base
	u.Path = c.base.Path + "/" + rel
	u.RawPath = ""
	if u.Host != c.base.Host || u.Scheme != c.base.Scheme {
		return "", errf(ErrCodeInvalid, "yol başka bir sunucuya çözülüyor")
	}
	return u.String(), nil
}

// ManifestPaths are the paths of the manifest and its signature from the channel root.
func ManifestPaths(channel string) (manifest, sig string) {
	return "channels/" + channel + "/manifest.json", "channels/" + channel + "/manifest.sig"
}

func (c *Client) get(ctx context.Context, rel, query string, hdr map[string]string) (*http.Response, error) {
	u, err := c.URL(rel)
	if err != nil {
		return nil, err
	}
	if query != "" {
		u += "?" + query
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", c.ua)
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("Cache-Control", "no-cache")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		var ce *Error
		if errors.As(err, &ce) {
			return nil, ce
		}
		return nil, errf(ErrCodeUnreachable, "kanal sunucusuna ulaşılamadı (%s): %v", c.base.Host, trimURLErr(err))
	}
	return resp, nil
}

// trimURLErr strips the repeated `Get "...":` prefix of a url.Error.
func trimURLErr(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err.Error()
	}
	return err.Error()
}

func (c *Client) fetchSmall(ctx context.Context, rel string, max int64) ([]byte, error) {
	resp, err := c.get(ctx, rel, "", nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return nil, errf(ErrCodeHTTP, "kanal sunucusu %s için HTTP %d döndü", rel, resp.StatusCode)
	}
	if resp.ContentLength > max {
		return nil, errf(ErrCodeTooLarge, "%s çok büyük (%d bayt)", rel, resp.ContentLength)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
	if err != nil {
		return nil, errf(ErrCodeUnreachable, "%s okunurken bağlantı koptu: %v", rel, err)
	}
	if int64(len(data)) > max {
		return nil, errf(ErrCodeTooLarge, "%s çok büyük (> %d bayt)", rel, max)
	}
	return data, nil
}

// FetchManifest downloads the channel's manifest and its signature (it does not verify them).
func (c *Client) FetchManifest(ctx context.Context, channel string) (raw, sig []byte, err error) {
	if !ValidChannel(channel) {
		return nil, nil, errf(ErrCodeConfig, "kanal adı geçersiz: %q", channel)
	}
	ctx, cancel := context.WithTimeout(ctx, c.manifestT)
	defer cancel()
	mp, sp := ManifestPaths(channel)
	if raw, err = c.fetchSmall(ctx, mp, MaxManifestBytes); err != nil {
		return nil, nil, err
	}
	if sig, err = c.fetchSmall(ctx, sp, MaxSignatureBytes); err != nil {
		return nil, nil, err
	}
	return raw, sig, nil
}

var errIdle = errors.New("indirmede veri gelmiyor (boşta kalma süresi aşıldı)")

// Download downloads the [offset, size) range of the package at path rel and hands it to fn piece by piece. If the server does not support Range (200),
// it reads from the start and skips up to offset. If the file is shorter or longer than the declared size, an error is returned; a download left short can later
// be resumed from where it stopped (the bytes handed to fn are persistent). There is no total time limit; it is cut if no bytes arrive for Idle.
//
// query is the signed query returned by the authorization endpoint (empty: unauthorized channel). 401/403 returns ErrCodeForbidden: the caller obtains
// authorization again once and resumes.
func (c *Client) Download(ctx context.Context, rel, query string, offset, size int64, fn func([]byte) error) error {
	if offset < 0 || size <= 0 || offset > size || size > MaxArtifactBytes {
		return errf(ErrCodeSize, "geçersiz indirme aralığı (%d/%d)", offset, size)
	}
	if offset == size {
		return nil
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	timer := time.AfterFunc(c.idle, func() { cancel(errIdle) })
	defer timer.Stop()
	hdr := map[string]string{}
	if offset > 0 {
		hdr["Range"] = "bytes=" + strconv.FormatInt(offset, 10) + "-"
	}
	resp, err := c.get(ctx, rel, query, hdr)
	if err != nil {
		if context.Cause(ctx) == errIdle {
			return errf(ErrCodeDownload, "%v", errIdle)
		}
		return err
	}
	defer resp.Body.Close()
	skip := int64(0)
	switch resp.StatusCode {
	case http.StatusPartialContent:
		start, total, ok := parseContentRange(resp.Header.Get("Content-Range"))
		if !ok || start != offset || (total >= 0 && total != size) {
			return errf(ErrCodeSize, "kanal sunucusunun Content-Range yanıtı beklenenle uyuşmuyor (%q; beklenen %d-/%d)", resp.Header.Get("Content-Range"), offset, size)
		}
	case http.StatusOK:
		if resp.ContentLength >= 0 && resp.ContentLength != size {
			return errf(ErrCodeSize, "paketin boyutu bildirgedekiyle uyuşmuyor (sunucu %d, bildirge %d)", resp.ContentLength, size)
		}
		skip = offset
	case http.StatusUnauthorized, http.StatusForbidden:
		return errf(ErrCodeForbidden, "kanal sunucusu paketi vermedi (HTTP %d): indirme yetkisi yok ya da süresi doldu", resp.StatusCode)
	case http.StatusRequestedRangeNotSatisfiable:
		return errf(ErrCodeSize, "sunucudaki paket bildirgedekinden kısa (aralık karşılanamıyor)")
	default:
		return errf(ErrCodeHTTP, "kanal sunucusu paket için HTTP %d döndü", resp.StatusCode)
	}
	buf := make([]byte, 256<<10)
	pos := offset - skip // position in the stream (from the start of the file)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			timer.Reset(c.idle)
			p := buf[:n]
			if skip > 0 {
				d := min(skip, int64(len(p)))
				p, skip, pos = p[d:], skip-d, pos+d
			}
			if len(p) > 0 {
				if pos+int64(len(p)) > size {
					return errf(ErrCodeSize, "sunucudaki paket bildirgedeki boyuttan (%d) uzun", size)
				}
				if err := fn(p); err != nil {
					return err
				}
				pos += int64(len(p))
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			if context.Cause(ctx) == errIdle {
				return errf(ErrCodeDownload, "%v", errIdle)
			}
			return errf(ErrCodeDownload, "indirme kesildi (%d/%d bayt): %v", pos, size, rerr)
		}
	}
	if pos != size {
		return errf(ErrCodeDownload, "indirme erken bitti (%d/%d bayt)", pos, size)
	}
	return nil
}

// parseContentRange reads the "bytes START-END/TOTAL" header (-1 if TOTAL is "*").
func parseContentRange(s string) (start, total int64, ok bool) {
	rest, found := strings.CutPrefix(strings.TrimSpace(s), "bytes ")
	if !found {
		return 0, 0, false
	}
	rng, tot, found := strings.Cut(rest, "/")
	if !found {
		return 0, 0, false
	}
	a, _, found := strings.Cut(rng, "-")
	if !found {
		return 0, 0, false
	}
	start, err := strconv.ParseInt(a, 10, 64)
	if err != nil || start < 0 {
		return 0, 0, false
	}
	if tot == "*" {
		return start, -1, true
	}
	total, err = strconv.ParseInt(tot, 10, 64)
	if err != nil {
		return 0, 0, false
	}
	return start, total, true
}

// String writes the client's target (for logging; it contains no proxy password).
func (c *Client) String() string { return fmt.Sprintf("channel client → %s", c.base.Host) }

// Grant is the short-lived download authorization returned by the authorization endpoint.
type Grant struct {
	Query     string    `json:"query"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Valid reports whether the grant remains valid for at least margin longer.
func (g Grant) Valid(now time.Time, margin time.Duration) bool {
	return g.Query != "" && now.Add(margin).Before(g.ExpiresAt)
}

// Authorize sends the license proof (body, JSON) to the channel's authorization endpoint and returns the download grant. The endpoint is on the same server
// (the path comes from the signed manifest). The response is size-limited and the query text may contain only safe characters.
func (c *Client) Authorize(ctx context.Context, rel string, body []byte) (Grant, error) {
	u, err := c.URL(rel)
	if err != nil {
		return Grant{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, c.manifestT)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, strings.NewReader(string(body)))
	if err != nil {
		return Grant{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", c.ua)
	// CloudFront's access control (OAC) for a Lambda function URL does not sign the body: the SHA-256 of the body is expected from the client.
	sum := sha256.Sum256(body)
	req.Header.Set("X-Amz-Content-Sha256", hex.EncodeToString(sum[:]))
	resp, err := c.hc.Do(req)
	if err != nil {
		var ce *Error
		if errors.As(err, &ce) {
			return Grant{}, ce
		}
		return Grant{}, errf(ErrCodeUnreachable, "yetkilendirme ucuna ulaşılamadı (%s): %v", c.base.Host, trimURLErr(err))
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
	if err != nil {
		return Grant{}, errf(ErrCodeUnreachable, "yetkilendirme yanıtı okunamadı: %v", err)
	}
	var e struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	switch {
	case resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnauthorized:
		_ = json.Unmarshal(data, &e)
		msg := e.Message
		if msg == "" {
			msg = "kanıt kabul edilmedi"
		}
		ge := errf(ErrCodeNotEntitled, "kanal sunucusu indirme yetkisi vermedi (%s): %s", e.Error, clip(msg, 200))
		ge.Reason = e.Error
		return Grant{}, ge
	case resp.StatusCode == http.StatusTooManyRequests:
		// The unlicensed (Community) download grant is rate-limited (2.0.140): temporary; the controller retries after 30 minutes.
		_ = json.Unmarshal(data, &e)
		ge := errf(ErrCodeHTTP, "yetkilendirme ucu şu an çok sık istek görüyor (HTTP 429); daha sonra yeniden denenecek")
		ge.Reason = "rate_limited"
		return Grant{}, ge
	case resp.StatusCode != http.StatusOK:
		return Grant{}, errf(ErrCodeHTTP, "yetkilendirme ucu HTTP %d döndü", resp.StatusCode)
	}
	var g Grant
	if err := json.Unmarshal(data, &g); err != nil || g.Query == "" || len(g.Query) > 4096 || g.ExpiresAt.IsZero() {
		return Grant{}, errf(ErrCodeInvalid, "yetkilendirme yanıtı geçersiz")
	}
	if _, err := url.ParseQuery(g.Query); err != nil || strings.ContainsAny(g.Query, "#/\\ \r\n") {
		return Grant{}, errf(ErrCodeInvalid, "yetkilendirme yanıtındaki sorgu geçersiz")
	}
	return g, nil
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

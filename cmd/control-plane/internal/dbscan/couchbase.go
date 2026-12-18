// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package dbscan

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

func init() { Register(Couchbase, couchbaseConnector{}) }

// Couchbase is scanned over HTTP through the N1QL query service (no extra driver needed). The bucket/scope/collection list comes from system:keyspaces,
// documents are read with "SELECT RAW d FROM <keyspace> d LIMIT n"; the query needs a primary index on the keyspace.
type couchbaseConnector struct{}

type couchbaseSession struct {
	p      Params
	client *http.Client
	base   string
	v7     bool // scope/collection support (7.0+)
}

type n1qlResponse struct {
	Results json.RawMessage `json:"results"`
	Status  string          `json:"status"`
	Errors  []struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
	} `json:"errors"`
}

// couchbaseProbeTimeout is the upper limit of the TLS (18093) attempt in "prefer" mode; a closed/filtered port must not delay the fallback to a plain connection.
const couchbaseProbeTimeout = 5 * time.Second

func (couchbaseConnector) Open(ctx context.Context, p Params) (Session, error) {
	mode := p.tlsMode()
	if mode == TLSPrefer && p.noPlainFallback() {
		mode = TLSRequire // if there is a password it does not fall back to plain HTTP (Basic authentication: the password goes in the clear)
	}
	switch mode {
	case TLSDisable:
		return couchbaseConnect(ctx, p, "http", p.Port, nil, p.timeout())
	case TLSRequire, TLSVerify:
		port := p.Port
		if port == DefaultPort(Couchbase) {
			port = 18093
		}
		// require/prefer does not verify the certificate: the password in Basic authentication goes inside TLS, a man in the middle can take it ("unprotected").
		tc, err := p.clientTLS()
		if err != nil {
			return nil, err
		}
		return couchbaseConnect(ctx, p, "https", port, tc, p.timeout())
	}
	// prefer (only when there is no password): TLS (18093) is tried first on the default query port, otherwise plain HTTP.
	// If the credential is rejected (a TLS connection was established) it does not fall back to a plain connection.
	if p.Port == DefaultPort(Couchbase) {
		sess, err := couchbaseConnect(ctx, p, "https", 18093, unverifiedTLS(), couchbaseProbeTimeout)
		if err == nil {
			return sess, nil
		}
		if KindOf(err) == KindAuth {
			return nil, err
		}
	}
	return couchbaseConnect(ctx, p, "http", p.Port, nil, p.timeout())
}

// couchbaseConnect connects to the query service; tc is used only for https (nil: plain HTTP).
func couchbaseConnect(ctx context.Context, p Params, scheme string, port int, tc *tls.Config, timeout time.Duration) (Session, error) {
	tr := &http.Transport{TLSClientConfig: tc,
		ResponseHeaderTimeout: queryTimeout + 15*time.Second, DialContext: (&net.Dialer{Timeout: timeout}).DialContext, TLSHandshakeTimeout: timeout}
	// Redirects are not followed: so that the credential is not carried to a server other than the first checked address.
	client := &http.Client{Transport: tr, Timeout: queryTimeout + 30*time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	s := &couchbaseSession{p: p, client: client, base: fmt.Sprintf("%s://%s", scheme, p.addrWith(port))}
	pctx, cancel := context.WithTimeout(ctx, timeout+5*time.Second)
	defer cancel()
	if _, err := s.query(pctx, "SELECT RAW CLUSTER_VERSION", nil); err != nil {
		// if there is no version function, probe the connection with a simple statement
		if _, err2 := s.query(pctx, "SELECT 1", nil); err2 != nil {
			s.Close()
			return nil, err2
		}
	}
	_, err := s.query(pctx, "SELECT RAW name FROM system:keyspaces WHERE `scope` IS NOT MISSING LIMIT 1", nil)
	s.v7 = err == nil
	return s, nil
}

func (s *couchbaseSession) Schemaless() bool { return true }
func (s *couchbaseSession) Close() error     { s.client.CloseIdleConnections(); return nil }

func (s *couchbaseSession) query(ctx context.Context, stmt string, args []any) (json.RawMessage, error) {
	qctx, cancel := withTimeout(ctx)
	defer cancel()
	form := url.Values{}
	form.Set("statement", stmt)
	if len(args) > 0 {
		b, _ := json.Marshal(args)
		form.Set("args", string(b))
	}
	form.Set("timeout", fmt.Sprintf("%ds", int(queryTimeout.Seconds())))
	req, err := http.NewRequestWithContext(qctx, http.MethodPost, s.base+"/query/service", bytes.NewBufferString(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth(s.p.Username, s.p.Password)
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, &Error{Kind: KindAuth, Msg: "Couchbase kimlik doğrulaması başarısız (kullanıcı adı/parola)"}
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return nil, &Error{Kind: KindConfig, Msg: fmt.Sprintf("Couchbase yönlendirme döndürdü (HTTP %d); adresi ve bağlantı noktasını (sorgu hizmeti, varsayılan 8093) denetleyin", resp.StatusCode)}
	}
	var r n1qlResponse
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, fmt.Errorf("Couchbase yanıtı çözülemedi (HTTP %d): %w", resp.StatusCode, err)
	}
	if len(r.Errors) > 0 {
		msg := r.Errors[0].Msg
		switch r.Errors[0].Code {
		case 4000, 4010:
			return nil, &Error{Kind: KindConfig, Msg: "anahtar uzayında birincil indeks yok (CREATE PRIMARY INDEX gerekir): " + msg}
		case 13014, 13015:
			return nil, &Error{Kind: KindPermission, Msg: "yetki yok: " + msg}
		}
		return nil, fmt.Errorf("N1QL %d: %s", r.Errors[0].Code, msg)
	}
	return r.Results, nil
}

func (s *couchbaseSession) Version(ctx context.Context) (string, error) {
	res, err := s.query(ctx, "SELECT RAW CLUSTER_VERSION", nil)
	if err != nil {
		res, err = s.query(ctx, "SELECT RAW version FROM system:nodes LIMIT 1", nil)
		if err != nil {
			return "Couchbase", nil
		}
	}
	var v []string
	if json.Unmarshal(res, &v) == nil && len(v) > 0 {
		return "Couchbase " + v[0], nil
	}
	return "Couchbase", nil
}

func (s *couchbaseSession) Databases(ctx context.Context) ([]string, error) {
	res, err := s.query(ctx, "SELECT RAW name FROM system:buckets ORDER BY name", nil)
	if err != nil {
		return nil, err
	}
	var names []string
	if err := json.Unmarshal(res, &names); err != nil {
		return nil, err
	}
	return names, nil
}

func quoteCB(s string) string { return quoteBacktick(s) }

func (s *couchbaseSession) Tables(ctx context.Context, bucket string) ([]Table, error) {
	if !s.v7 {
		return []Table{{Name: bucket, Type: "COLLECTION", RowEstimate: -1}}, nil
	}
	res, err := s.query(ctx, "SELECT `scope`, `name` FROM system:keyspaces WHERE `bucket` = $1 AND `scope` != '_system' ORDER BY `scope`, `name`", []any{bucket})
	if err != nil {
		return nil, err
	}
	var rows []struct {
		Scope string `json:"scope"`
		Name  string `json:"name"`
	}
	if err := json.Unmarshal(res, &rows); err != nil {
		return nil, err
	}
	var out []Table
	hasDefault := false
	for _, r := range rows {
		if r.Scope == "_default" && r.Name == "_default" {
			hasDefault = true
		}
		out = append(out, Table{Schema: r.Scope, Name: r.Name, Type: "COLLECTION", RowEstimate: -1})
	}
	// Default collection: some versions (lab: 7.6 CE) show it in system:keyspaces not as a separate scope/collection row but only as the bucket's
	// own row ({"name": bucket}, no bucket field). Buckets that use only the default collection (old and common usage)
	// would otherwise never be scanned. If there is a bucket row and _default._default is not listed separately it is added with the bucket name (default collection).
	if !hasDefault {
		if res, err := s.query(ctx, "SELECT RAW name FROM system:keyspaces WHERE `name` = $1 AND `bucket` IS MISSING LIMIT 1", []any{bucket}); err == nil {
			var names []string
			if json.Unmarshal(res, &names) == nil && len(names) > 0 {
				out = append([]Table{{Name: bucket, Type: "COLLECTION", RowEstimate: -1}}, out...)
			}
		}
	}
	return out, nil
}

func (s *couchbaseSession) keyspace(bucket string, t Table) string {
	if s.v7 && t.Schema != "" {
		return quoteCB(bucket) + "." + quoteCB(t.Schema) + "." + quoteCB(t.Name)
	}
	return quoteCB(bucket)
}

func (s *couchbaseSession) Sample(ctx context.Context, bucket string, t Table, _ []Column, limit int) (Sample, error) {
	if limit <= 0 {
		return Sample{}, nil
	}
	res, err := s.query(ctx, fmt.Sprintf("SELECT RAW d FROM %s AS d LIMIT %d", s.keyspace(bucket, t), limit), nil)
	if err != nil {
		return Sample{}, err
	}
	dec := json.NewDecoder(bytes.NewReader(res))
	dec.UseNumber()
	var docs []any
	if err := dec.Decode(&docs); err != nil {
		return Sample{}, err
	}
	var flat []*flatDoc
	for _, d := range docs {
		f := newFlatDoc()
		f.add("", jsonValue(d), 0)
		flat = append(flat, f)
	}
	return inferSample(flat), nil
}

// jsonValue converts json.Number values to numbers (the flattener recognizes scalar types).
func jsonValue(v any) any {
	switch x := v.(type) {
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return i
		}
		if !strings.ContainsAny(x.String(), ".eE") {
			return bigNumber(x.String()) // integer outside int64: the digits are kept
		}
		if f, err := x.Float64(); err == nil {
			return f
		}
		return x.String()
	case map[string]any:
		m := make(map[string]any, len(x))
		for k, e := range x {
			m[k] = jsonValue(e)
		}
		return m
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = jsonValue(e)
		}
		return out
	}
	return v
}

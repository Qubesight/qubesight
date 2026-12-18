// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package db

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// HTTPClient is ClickHouse's HTTP interface. The native driver reads/writes row by row; a file-format stream (FORMAT Parquet / Native) goes in and out
// only over HTTP as raw bytes. The log copies and ClickHouse tables that go to the backup location (SFTP) are streamed this way: memory use stays constant.
type HTTPClient struct {
	base     string
	user     string
	password string
	database string
	hc       *http.Client
}

// NewHTTPClient builds an HTTP client with the product's ClickHouse credentials. The address is CLICKHOUSE_HTTP_ADDR (host:port); if not given, port 8123 of the server at the
// native driver's address (CLICKHOUSE_ADDR). If database is empty, the product's database.
func NewHTTPClient(database string) (*HTTPClient, error) {
	addr := strings.TrimSpace(os.Getenv("CLICKHOUSE_HTTP_ADDR"))
	if addr == "" {
		native := strings.TrimSpace(os.Getenv("CLICKHOUSE_ADDR"))
		if native == "" {
			native = "clickhouse:9000"
		}
		host, _, err := net.SplitHostPort(native)
		if err != nil {
			host = native
		}
		addr = net.JoinHostPort(host, "8123")
	}
	opts, err := clickhouseOptions(addr, database)
	if err != nil {
		return nil, err
	}
	if database == "" {
		database = ConfiguredDatabase()
	}
	scheme := "http"
	if strings.HasPrefix(addr, "https://") || strings.HasPrefix(addr, "http://") {
		u, err := url.Parse(addr)
		if err != nil {
			return nil, err
		}
		scheme, addr = u.Scheme, u.Host
	}
	// Long streams (a day's Parquet file) are not cut by a timeout; the connection setup and response header times are limited.
	tr := &http.Transport{DialContext: (&net.Dialer{Timeout: 20 * time.Second}).DialContext, ResponseHeaderTimeout: 30 * time.Minute}
	return &HTTPClient{base: scheme + "://" + addr + "/", user: opts.Auth.Username, password: opts.Auth.Password, database: database, hc: &http.Client{Transport: tr}}, nil
}

// Addr is the host:port of ClickHouse's HTTP interface (to find the local address ClickHouse will connect back to).
func (c *HTTPClient) Addr() string {
	u, err := url.Parse(c.base)
	if err != nil {
		return ""
	}
	return u.Host
}

// Query runs the query; if body is given (INSERT ... FORMAT X) it is streamed as the request body. The caller closes the returned body.
func (c *HTTPClient) Query(ctx context.Context, query string, body io.Reader, settings map[string]string) (io.ReadCloser, error) {
	q := url.Values{}
	q.Set("database", c.database)
	for k, v := range settings {
		q.Set(k, v)
	}
	var req *http.Request
	var err error
	if body == nil {
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, c.base+"?"+q.Encode(), strings.NewReader(query))
	} else {
		q.Set("query", query)
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, c.base+"?"+q.Encode(), body)
	}
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth(c.user, c.password)
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("ClickHouse HTTP: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		return nil, &HTTPError{Status: resp.StatusCode, Message: strings.TrimSpace(string(msg))}
	}
	return resp.Body, nil
}

// Exec runs a query whose result is not read (INSERT, DDL).
func (c *HTTPClient) Exec(ctx context.Context, query string, body io.Reader, settings map[string]string) error {
	rc, err := c.Query(ctx, query, body, settings)
	if err != nil {
		return err
	}
	_, err = io.Copy(io.Discard, rc)
	rc.Close()
	return err
}

// HTTPError is ClickHouse's error response.
type HTTPError struct {
	Status  int
	Message string
}

func (e *HTTPError) Error() string { return fmt.Sprintf("ClickHouse HTTP %d: %s", e.Status, e.Message) }

// IsHTTPError says that the error is a query error returned by ClickHouse (not a network error).
func IsHTTPError(err error) bool {
	var he *HTTPError
	return errors.As(err, &he)
}

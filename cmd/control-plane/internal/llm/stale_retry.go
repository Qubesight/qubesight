// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package llm

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"syscall"
	"time"
)

// staleRetryWindow: a request that fails with a closed connection and no response byte after longer than this was probably being processed (a CPU model works on a prompt for minutes before it
// writes a header): it is not repeated.
const staleRetryWindow = 10 * time.Second

// WithStaleRetry returns a copy of hc for the built-in local model: a request that fails with EOF or a connection reset BEFORE a single response byte was read is sent once more on a fresh
// connection. The usual cause is a kept-alive connection that the model server closed while it sat idle (llama-server's HTTP layer closes a connection after a few seconds idle and after a
// fixed number of requests); Go does not repeat a POST on its own, so the next request after a pause failed with a bare "EOF". Nothing was generated for the caller when no response byte
// arrived, so repeating it is safe; a failure after the window (the server was already working on the prompt) and every failure after response bytes are returned as they are.
func WithStaleRetry(hc *http.Client) *http.Client {
	if hc == nil {
		return nil
	}
	if _, ok := hc.Transport.(*staleRetry); ok {
		return hc
	}
	base := hc.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	c := *hc
	c.Transport = &staleRetry{base: base}
	return &c
}

type staleRetry struct{ base http.RoundTripper }

func (t *staleRetry) RoundTrip(req *http.Request) (*http.Response, error) {
	started := time.Now()
	resp, err := t.base.RoundTrip(req)
	if err == nil || !closedBeforeResponse(err) || req.Context().Err() != nil || time.Since(started) > staleRetryWindow {
		return resp, err
	}
	retry := req
	if req.Body != nil && req.Body != http.NoBody {
		if req.GetBody == nil {
			return resp, err
		}
		body, gerr := req.GetBody()
		if gerr != nil {
			return resp, err
		}
		retry = req.Clone(req.Context())
		retry.Body = body
	}
	if c, ok := t.base.(interface{ CloseIdleConnections() }); ok {
		c.CloseIdleConnections() // the next request dials a new connection
	}
	return t.base.RoundTrip(retry)
}

// closedBeforeResponse: the error of a connection that was closed or reset (RoundTrip returns an error only when the response headers were not read).
func closedBeforeResponse(err error) bool {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) {
		return true
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "server closed idle connection") || strings.Contains(low, "connection reset by peer") || strings.Contains(low, "broken pipe")
}

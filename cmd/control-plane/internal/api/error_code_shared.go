// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"encoding/json"
	"net/http"
)

// ---- error codes ----

// codeWriter buffers the response: if an error response has no "code" a machine code derived from the status is added (EVERY error of the streaming endpoints has a code).
type codeWriter struct {
	http.ResponseWriter
	status int
	buf    bytes.Buffer
}

func (c *codeWriter) WriteHeader(code int) {
	if c.status == 0 {
		c.status = code
	}
}

func (c *codeWriter) Write(b []byte) (int, error) {
	if c.status == 0 {
		c.status = http.StatusOK
	}
	return c.buf.Write(b)
}

func errorCodeFor(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "bad_request"
	case http.StatusUnauthorized:
		return "unauthenticated"
	case http.StatusForbidden:
		return "forbidden"
	case http.StatusNotFound:
		return "not_found"
	case http.StatusConflict:
		return "conflict"
	case http.StatusPaymentRequired:
		return "not_licensed"
	case http.StatusTooManyRequests:
		return "rate_limited"
	case http.StatusServiceUnavailable:
		return "unavailable"
	}
	return "internal"
}

func withErrorCode(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cw := &codeWriter{ResponseWriter: w}
		h(cw, r)
		body := cw.buf.Bytes()
		if cw.status >= 400 {
			var m map[string]any
			if json.Unmarshal(body, &m) == nil && m != nil {
				if _, has := m["code"]; !has {
					m["code"] = errorCodeFor(cw.status)
					if _, has := m["status"]; !has {
						m["status"] = "failed"
					}
					body, _ = json.Marshal(m)
					w.Header().Del("Content-Length")
				}
			}
		}
		if cw.status != 0 {
			w.WriteHeader(cw.status)
		}
		_, _ = w.Write(body)
	}
}

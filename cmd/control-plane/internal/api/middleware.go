// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bufio"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"log"
	"math/rand"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/lib/pq"
)

var reqCounter uint64

const maxLoggedErrBody = 512

type trackingResponseWriter struct {
	http.ResponseWriter
	startTime   time.Time
	reqID       string
	statusCode  int
	wroteHeader bool
	errBody     []byte // the first bytes of a 5xx response body: so the cause is also seen in the log

	// 5xx responses are held until the handler finishes (2.0.117 F1): if the body is a database connection error, a 503 service_unavailable goes to the client
	// instead of the raw driver text (node addresses). Other 5xx responses are forwarded as they are.
	held     bool
	heldCode int
	heldBuf  []byte
}

// maxHeldBody is the upper limit of the held 5xx body; if exceeded the response is streamed as it is.
const maxHeldBody = 64 << 10

func (w *trackingResponseWriter) WriteHeader(code int) {
	if !w.wroteHeader {
		w.statusCode = code
		w.wroteHeader = true
		duration := time.Since(w.startTime)
		w.ResponseWriter.Header().Set("X-Response-Time", fmt.Sprintf("%.2fms", float64(duration.Microseconds())/1000.0))
		w.ResponseWriter.Header().Set("X-Request-ID", w.reqID)
		if code >= http.StatusInternalServerError {
			w.held, w.heldCode = true, code
			return
		}
		w.ResponseWriter.WriteHeader(code)
	}
}

// release writes the held 5xx header and body to the client unchanged.
func (w *trackingResponseWriter) release() {
	if !w.held {
		return
	}
	w.held = false
	w.ResponseWriter.WriteHeader(w.heldCode)
	if len(w.heldBuf) > 0 {
		_, _ = w.ResponseWriter.Write(w.heldBuf)
	}
	w.heldBuf = nil
}

// finish evaluates the held 5xx response after the handler returns: if it is a database connection error it replaces it with 503 + Retry-After and
// leaves the raw text only in the server log.
func (w *trackingResponseWriter) finish(r *http.Request) {
	if !w.held {
		return
	}
	if IsDBConnectivityText(string(w.heldBuf)) {
		log.Printf("[API_DB_UNAVAILABLE] %s %s original_status=%d req_id=%s detail=%q", r.Method, r.URL.Path, w.heldCode, w.reqID, strings.TrimSpace(string(w.errBody)))
		h := w.ResponseWriter.Header()
		h.Del("Content-Length")
		h.Del("Content-Encoding")
		h.Set("Content-Type", "application/json")
		h.Set("Retry-After", "5")
		w.held = false
		w.statusCode = http.StatusServiceUnavailable
		w.ResponseWriter.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.ResponseWriter.Write([]byte(`{"status":"failed","error":"service_unavailable","message":"` + dbUnavailableMessage + `","detail":"` + dbUnavailableMessage + `"}` + "\n"))
		w.heldBuf = nil
		return
	}
	w.release()
}

const dbUnavailableMessage = "Temporarily unavailable while the database fails over. Retry shortly."

// IsDBConnectivityText says whether an error text is a PostgreSQL connection/failover error. Only the PostgreSQL driver's and the
// server's own phrases count; connection errors to other servers the user configured (SMTP, LDAP, webhook) do not change.
func IsDBConnectivityText(s string) bool {
	if s == "" {
		return false
	}
	l := strings.ToLower(s)
	for _, m := range dbConnectivityMarkers {
		if strings.Contains(l, m) {
			return true
		}
	}
	return strings.Contains(l, "read-only transaction") && strings.Contains(l, "cannot execute")
}

var dbConnectivityMarkers = []string{
	"pq: could not connect to any of the hosts",
	"driver: bad connection",
	"sql: database is closed",
	"sql: connection is already closed",
	"pq: the database system is starting up",
	"pq: the database system is shutting down",
	"pq: the database system is in recovery mode",
	"pq: terminating connection due to administrator command",
	"pq: terminating connection due to conflict with recovery",
	"server closed the connection unexpectedly",
	"pq: remaining connection slots are reserved",
}

// IsDBConnectivityError says whether an error is a PostgreSQL connection/failover error (type and text).
func IsDBConnectivityError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, driver.ErrBadConn) || errors.Is(err, sql.ErrConnDone) {
		return true
	}
	var pe *pq.Error
	if errors.As(err, &pe) {
		c := string(pe.Code)
		if strings.HasPrefix(c, "08") || strings.HasPrefix(c, "57P") || c == "25006" {
			return true
		}
	}
	return IsDBConnectivityText(err.Error())
}

func (w *trackingResponseWriter) Write(b []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	if w.held {
		if len(w.heldBuf)+len(b) <= maxHeldBody {
			w.heldBuf = append(w.heldBuf, b...)
		} else {
			w.release()
		}
	}
	if w.statusCode >= http.StatusInternalServerError && len(w.errBody) < maxLoggedErrBody {
		room := maxLoggedErrBody - len(w.errBody)
		if len(b) < room {
			room = len(b)
		}
		w.errBody = append(w.errBody, b[:room]...)
	}
	if w.held {
		return len(b), nil
	}
	return w.ResponseWriter.Write(b)
}

// Unwrap lets http.NewResponseController reach the real connection: without it SetReadDeadline/SetWriteDeadline report
// "not supported" and a handler (a large patch upload) cannot extend the server's 30-second read limit.
func (w *trackingResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *trackingResponseWriter) Flush() {
	w.release()
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *trackingResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	w.release()
	if h, ok := w.ResponseWriter.(http.Hijacker); ok {
		return h.Hijack()
	}
	return nil, nil, fmt.Errorf("hijacking not supported")
}

// CorrelationAndTimingMiddleware labels incoming requests with X-Request-ID,
// measures latency, adds the X-Response-Time header and logs slow requests over 500ms.
func CorrelationAndTimingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		reqID := r.Header.Get("X-Request-ID")
		if reqID == "" {
			cnt := atomic.AddUint64(&reqCounter, 1)
			reqID = fmt.Sprintf("req-%d-%d-%04d", time.Now().UnixMilli(), cnt, rand.Intn(10000))
		}

		// Ensure request ID is set on request and response headers
		r.Header.Set("X-Request-ID", reqID)
		w.Header().Set("X-Request-ID", reqID)
		// So that the browser does not ignore the declared Content-Type of the response and execute by looking at the content (e.g. treating a download containing user text as HTML/script).
		w.Header().Set("X-Content-Type-Options", "nosniff")

		tw := &trackingResponseWriter{
			ResponseWriter: w,
			startTime:      start,
			reqID:          reqID,
			statusCode:     http.StatusOK,
		}

		next.ServeHTTP(tw, r)
		tw.finish(r)

		duration := time.Since(start)
		if tw.statusCode >= http.StatusInternalServerError {
			// The error reason was returned only to the client; let it appear in the log too. If the client abandoned the request (the page changed / the tab closed;
			// context "canceled") a 5xx is not a server fault: it is written to the log with a separate label as 499 (client closed request) and is not counted as API_5XX
			// (2.0.130; log scans showed false 5xx). A timeout (deadline exceeded) counts as server-side.
			if errors.Is(r.Context().Err(), context.Canceled) {
				log.Printf("[API_CLIENT_CANCEL] %s %s status=499 original_status=%d took=%v req_id=%s client_gone=true body=%q",
					r.Method, r.URL.Path, tw.statusCode, duration, reqID, strings.TrimSpace(string(tw.errBody)))
			} else {
				log.Printf("[API_5XX] %s %s status=%d took=%v req_id=%s client_gone=%v body=%q",
					r.Method, r.URL.Path, tw.statusCode, duration, reqID, r.Context().Err() != nil, strings.TrimSpace(string(tw.errBody)))
			}
		}
		if duration > 500*time.Millisecond {
			log.Printf("[SLOW_REQUEST] %s %s took %v (req_id=%s, status=%d)",
				r.Method, r.URL.Path, duration, reqID, tw.statusCode)
		}
	})
}

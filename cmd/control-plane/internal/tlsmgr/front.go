// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package tlsmgr

import (
	"crypto/tls"
	"errors"
	"github.com/qubesight/control-plane/internal/locerr"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// ---- one port for HTTPS and the redirect from plain HTTP ----
//
// A browser that still types "http://host:3000" must land on https:// of the same port. The listener below looks at the
// first byte of every connection (0x16 starts a TLS handshake) and hands plain-HTTP connections to the HTTP handler
// unchanged, where RedirectToHTTPS (or a handler that answers a health probe first) takes over.

// SniffTimeout bounds how long a new connection may stay silent before TLS can be told from plain HTTP. It is a variable
// so tests can shorten it.
var SniffTimeout = 10 * time.Second

// sniffListener classifies each accepted connection in its own goroutine, so a client that connects and says nothing
// holds one connection slot for SniffTimeout instead of blocking every other client behind it.
type sniffListener struct {
	net.Listener
	cfg     *tls.Config
	timeout time.Duration // SniffTimeout when the listener was created
	conns   chan net.Conn
	done    chan struct{}
	once    sync.Once
}

// NewSniffListener wraps inner: Accept returns a *tls.Conn (configured with cfg) for clients that start a TLS handshake
// and the plain connection for everybody else. Because the returned *tls.Conn is not wrapped, net/http recognises it
// and sets Request.TLS; plain requests have Request.TLS == nil.
func NewSniffListener(inner net.Listener, cfg *tls.Config) net.Listener {
	l := &sniffListener{Listener: inner, cfg: cfg, timeout: SniffTimeout, conns: make(chan net.Conn), done: make(chan struct{})}
	go l.acceptLoop()
	return l
}

func (l *sniffListener) acceptLoop() {
	var delay time.Duration
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				l.finish()
				return
			}
			select {
			case <-l.done:
				return
			default:
			}
			// a transient failure (out of file descriptors, ...): back off like net/http does instead of giving up
			if delay == 0 {
				delay = 5 * time.Millisecond
			} else if delay *= 2; delay > time.Second {
				delay = time.Second
			}
			select {
			case <-l.done:
				return
			case <-time.After(delay):
			}
			continue
		}
		delay = 0
		go l.classify(c)
	}
}

func (l *sniffListener) finish() { l.once.Do(func() { close(l.done) }) }

func (l *sniffListener) classify(c net.Conn) {
	_ = c.SetReadDeadline(time.Now().Add(l.timeout))
	first := make([]byte, 1)
	if _, err := io.ReadFull(c, first); err != nil {
		_ = c.Close()
		return
	}
	_ = c.SetReadDeadline(time.Time{})
	var out net.Conn = &prefixConn{Conn: c, prefix: first}
	if first[0] == 0x16 { // TLS record type "handshake"
		out = tls.Server(out, l.cfg)
	}
	select {
	case l.conns <- out:
	case <-l.done:
		_ = out.Close()
	}
}

// Accept returns the next classified connection: a *tls.Conn for TLS clients, a plain connection otherwise.
func (l *sniffListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *sniffListener) Close() error {
	err := l.Listener.Close()
	l.finish()
	return err
}

// prefixConn replays the byte that was read to classify the connection.
type prefixConn struct {
	net.Conn
	prefix []byte
}

func (c *prefixConn) Read(p []byte) (int, error) {
	if len(c.prefix) > 0 {
		n := copy(p, c.prefix)
		c.prefix = c.prefix[n:]
		return n, nil
	}
	return c.Conn.Read(p)
}

// RedirectToHTTPS sends the client to the same URL over HTTPS. 307 (not 301/308) keeps the method and body and is not
// cached by browsers, so switching TLS off later does not strand anybody on a remembered redirect.
func RedirectToHTTPS(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !plausibleHost(r.Host) {
		locerr.WriteError(w, http.StatusBadRequest, "bu uç nokta HTTPS gerektirir", "this endpoint requires HTTPS")
		return
	}
	http.Redirect(w, r, "https://"+r.Host+r.URL.RequestURI(), http.StatusTemporaryRedirect)
}

// plausibleHost accepts what can legitimately appear in a Host header (name or IP literal with an optional port) and
// nothing that could change the meaning of the redirect target.
func plausibleHost(h string) bool {
	if h == "" || len(h) > 255 {
		return false
	}
	for _, r := range h {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '.', r == '-', r == '_', r == ':', r == '[', r == ']':
		default:
			return false
		}
	}
	return true
}

// HTTPErrorLog routes net/http's own error lines through logf and drops the handshake noise that port scanners,
// load-balancer probes and browsers abandoning the certificate warning produce. Peers influence these lines, so they are
// quoted: nobody can forge a log entry.
func HTTPErrorLog(logf func(format string, args ...any)) *log.Logger {
	return log.New(errorLogWriter{logf}, "", 0)
}

type errorLogWriter struct {
	logf func(format string, args ...any)
}

func (w errorLogWriter) Write(p []byte) (int, error) {
	s := strings.TrimSpace(string(p))
	if strings.Contains(s, "TLS handshake error") &&
		(strings.HasSuffix(s, "EOF") || strings.Contains(s, "connection reset by peer") || strings.Contains(s, "i/o timeout")) {
		return len(p), nil
	}
	w.logf("[tls] http: %q", s)
	return len(p), nil
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"net"
	"sync"
	"testing"
	"time"
)

// captureListener is a fake server that collects the bytes sent by every client that connects to it ("the attacker's server"): it is used to see whether a stored
// secret was sent to a target chosen by the administrator. It does not respond; after a short silence it closes the connection.
type captureListener struct {
	ln  net.Listener
	mu  sync.Mutex
	got []byte
}

func newCaptureListener(t *testing.T) *captureListener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	c := &captureListener{ln: ln}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				buf := make([]byte, 4096)
				for {
					_ = conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
					n, err := conn.Read(buf)
					if n > 0 {
						c.mu.Lock()
						c.got = append(c.got, buf[:n]...)
						c.mu.Unlock()
					}
					if err != nil {
						return
					}
				}
			}(conn)
		}
	}()
	return c
}

func (c *captureListener) Addr() string { return c.ln.Addr().String() }

func (c *captureListener) Saw(secret string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return bytes.Contains(c.got, []byte(secret))
}

func TestURLEndpointNormalizes(t *testing.T) {
	ports := map[string]int{"ldap": 389, "ldaps": 636}
	cases := []struct {
		a, b string
		same bool
	}{
		{"ldaps://DC1.corp.local", "ldaps://dc1.corp.local:636", true},
		{"ldap://dc1:389", "ldap://dc1", true},
		{"ldaps://dc1:636", "ldaps://evil:636", false},
		{"ldaps://dc1:636", "ldaps://dc1:1636", false},
		{"ldaps://dc1", "ldap://dc1", false},
	}
	for _, c := range cases {
		if got := urlEndpoint(c.a, ports) == urlEndpoint(c.b, ports); got != c.same {
			t.Errorf("%s ~ %s: %v, beklenen %v", c.a, c.b, got, c.same)
		}
	}
}

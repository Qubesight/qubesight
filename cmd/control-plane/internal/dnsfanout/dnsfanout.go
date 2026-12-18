// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package dnsfanout ensures reliable resolution of service names (clickhouse, metadata-db, updater...) in containers connected to multiple networks.
//
// The problem (lab .10, November 12): in Podman's CNI network stack every network has its own dnsmasq (the dnsname plugin, 10.89.x.1) and knows only the containers
// in that network. All these servers are listed in the /etc/resolv.conf of a container on multiple networks. If the host has no external DNS the "wrong"
// dnsmasq returns REFUSED and the resolver moves on to the next server; if there is external DNS (the usual state of a customer server) the "wrong" dnsmasq asks outside,
// gets NXDOMAIN and Go's resolver stops there: `lookup clickhouse on 10.89.2.1:53: no such host`. On Docker (a single embedded DNS, 127.0.0.11) and
// on podman+netavark (aardvark-dns, it knows all the networks of the requesting container) this situation does not exist.
//
// The solution: Install replaces the transport of the default resolver. If there are two or more servers in resolv.conf every DNS question is asked of all servers
// at the same time and the best answer is returned: the first answer containing a record at once; if none, "the name exists but there is no record of this type" (NOERROR), and if not that, NXDOMAIN.
// This way a single server that knows a name is enough; the order, the network names and the host's DNS become irrelevant. In a single-server environment (Docker) the connection
// is made directly to that server as Go itself would do: the behavior does not change. QUBESIGHT_DNS_FANOUT=off turns it off.
package dnsfanout

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"
)

// ResolvConfPath is the file the server list is read from (tests replace it).
var ResolvConfPath = "/etc/resolv.conf"

// noDataGrace: when a server says "the name exists, no record of this type" (NOERROR, empty), the other servers are waited for this long for an answer with a record.
// Local dnsmasq answers are under a millisecond; an answer forwarded outside (or a dead upstream server) is not waited for.
var noDataGrace = 100 * time.Millisecond

// reloadEvery: the interval at which resolv.conf is re-read (the same as Go's own resolver: 5 s). If a network is added while the container is running the list is updated.
const reloadEvery = 5 * time.Second

var (
	installOnce sync.Once
	installed   bool
)

// Install switches net.DefaultResolver to the multi-server query. It does nothing outside Linux and when QUBESIGHT_DNS_FANOUT=off.
// It must be called in the first lines of main, before anything that uses the network starts. It returns true if installed.
func Install() bool {
	installOnce.Do(func() {
		if runtime.GOOS != "linux" || Disabled() {
			return
		}
		net.DefaultResolver.PreferGo = true
		net.DefaultResolver.Dial = Dial
		installed = true
	})
	return installed
}

// Installed says whether Install set up the multi-server query.
func Installed() bool { return installed }

// Disabled says whether it was turned off with QUBESIGHT_DNS_FANOUT.
func Disabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("QUBESIGHT_DNS_FANOUT"))) {
	case "off", "0", "false", "no":
		return true
	}
	return false
}

// ---- server list ----

type serverCache struct {
	mu      sync.Mutex
	path    string
	checked time.Time
	mtime   time.Time
	size    int64
	servers []string
}

var cache serverCache

// serversFunc: the server list of Dial and Check (tests point it to fake servers).
var serversFunc = Servers

// Servers returns the name servers in resolv.conf in host:53 form (cached; refreshed when the file changes).
func Servers() []string {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	now := time.Now()
	if cache.path == ResolvConfPath && now.Sub(cache.checked) < reloadEvery && cache.servers != nil {
		return cache.servers
	}
	cache.checked = now
	fi, err := os.Stat(ResolvConfPath)
	if err != nil {
		cache.path, cache.servers = ResolvConfPath, []string{}
		return cache.servers
	}
	if cache.path == ResolvConfPath && cache.servers != nil && fi.ModTime().Equal(cache.mtime) && fi.Size() == cache.size {
		return cache.servers
	}
	cache.path, cache.mtime, cache.size = ResolvConfPath, fi.ModTime(), fi.Size()
	cache.servers = readServers(ResolvConfPath)
	return cache.servers
}

func readServers(path string) []string {
	f, err := os.Open(path)
	if err != nil {
		return []string{}
	}
	defer f.Close()
	return parseServers(f)
}

func parseServers(r io.Reader) []string {
	out := []string{}
	seen := map[string]bool{}
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		f := strings.Fields(line)
		if len(f) < 2 || f[0] != "nameserver" {
			continue
		}
		// Like Go's resolver: only IP addresses (including zoned IPv6) are accepted.
		host := f[1]
		if ip := net.ParseIP(strings.SplitN(host, "%", 2)[0]); ip == nil {
			continue
		}
		addr := net.JoinHostPort(host, "53")
		if !seen[addr] {
			seen[addr] = true
			out = append(out, addr)
		}
	}
	return out
}

// ---- transport ----

// Dial is the signature of net.Resolver.Dial. With a single server it sets up exactly the connection Go would; with multiple servers it returns a connection that asks all servers
// (Go uses it like a stream connection: a message with a 2-byte length prefix).
func Dial(ctx context.Context, network, server string) (net.Conn, error) {
	servers := serversFunc()
	if len(servers) < 2 {
		var d net.Dialer
		return d.DialContext(ctx, network, server)
	}
	proto := "udp"
	if strings.HasPrefix(network, "tcp") {
		proto = "tcp"
	}
	return &fanoutConn{ctx: ctx, proto: proto, servers: servers}, nil
}

// fanoutConn is NOT a net.PacketConn: for this reason Go writes the question in a single Write with the length prefix and reads the answer in the same form
// (dnsStreamRoundTrip). The question is asked of all servers in Write; the answer is given with Read.
type fanoutConn struct {
	ctx      context.Context
	proto    string
	servers  []string
	mu       sync.Mutex
	deadline time.Time
	pending  []byte
	closed   bool
}

type fanoutAddr string

func (a fanoutAddr) Network() string { return "dnsfanout" }
func (a fanoutAddr) String() string  { return string(a) }

var errShortQuery = errors.New("dnsfanout: eksik DNS sorusu")

type timeoutError struct{}

func (timeoutError) Error() string {
	return "dnsfanout: hiçbir ad sunucusu yanıt vermedi (zaman aşımı)"
}
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

func (c *fanoutConn) Write(b []byte) (int, error) {
	if len(b) < 2 {
		return 0, errShortQuery
	}
	l := int(binary.BigEndian.Uint16(b))
	if len(b) < 2+l || l < 12 {
		return 0, errShortQuery
	}
	c.mu.Lock()
	deadline, closed := c.deadline, c.closed
	c.mu.Unlock()
	if closed {
		return 0, net.ErrClosed
	}
	ctx := c.ctx
	if !deadline.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline)
		defer cancel()
	}
	resp, err := Exchange(ctx, c.proto, c.servers, b[2:2+l])
	if err != nil {
		return 0, err
	}
	framed := make([]byte, 2+len(resp))
	binary.BigEndian.PutUint16(framed, uint16(len(resp)))
	copy(framed[2:], resp)
	c.mu.Lock()
	c.pending = framed
	c.mu.Unlock()
	return len(b), nil
}

func (c *fanoutConn) Read(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return 0, net.ErrClosed
	}
	if len(c.pending) == 0 {
		return 0, io.EOF
	}
	n := copy(p, c.pending)
	c.pending = c.pending[n:]
	return n, nil
}

func (c *fanoutConn) Close() error {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	return nil
}

func (c *fanoutConn) LocalAddr() net.Addr  { return fanoutAddr("dnsfanout") }
func (c *fanoutConn) RemoteAddr() net.Addr { return fanoutAddr(strings.Join(c.servers, ",")) }
func (c *fanoutConn) SetDeadline(t time.Time) error {
	c.mu.Lock()
	c.deadline = t
	c.mu.Unlock()
	return nil
}
func (c *fanoutConn) SetReadDeadline(t time.Time) error  { return nil }
func (c *fanoutConn) SetWriteDeadline(t time.Time) error { return c.SetDeadline(t) }

// Answer ranking.
const (
	rankOther  = iota // SERVFAIL, REFUSED...: let another server be tried
	rankNXName        // NXDOMAIN: this server does not know the name
	rankNoData        // NOERROR, no record: the name exists, there is no record of this type
	rankAnswer        // NOERROR, at least one record
)

func rankOf(resp []byte) int {
	if len(resp) < 12 {
		return rankOther
	}
	switch resp[3] & 0x0f {
	case 0:
		if binary.BigEndian.Uint16(resp[6:8]) > 0 {
			return rankAnswer
		}
		return rankNoData
	case 3:
		return rankNXName
	}
	return rankOther
}

// Exchange asks a DNS question (a raw message, without a prefix) of all servers at the same time and returns the best answer: the first answer containing a record at once;
// if none NOERROR (after a short grace wait), if not that NXDOMAIN, if not that the other error codes. If no answer comes at all a timeout error is returned.
func Exchange(ctx context.Context, proto string, servers []string, query []byte) ([]byte, error) {
	if len(query) < 12 {
		return nil, errShortQuery
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type result struct {
		resp []byte
		err  error
	}
	ch := make(chan result, len(servers))
	for _, s := range servers {
		go func(s string) {
			resp, err := exchangeOne(ctx, proto, s, query)
			ch <- result{resp, err}
		}(s)
	}
	var best []byte
	bestRank := -1
	var lastErr error
	var grace <-chan time.Time
	for got := 0; got < len(servers); {
		select {
		case r := <-ch:
			got++
			if r.err != nil {
				lastErr = r.err
				continue
			}
			rk := rankOf(r.resp)
			if rk == rankAnswer {
				return r.resp, nil
			}
			if rk > bestRank {
				best, bestRank = r.resp, rk
			}
			if rk == rankNoData && grace == nil {
				t := time.NewTimer(noDataGrace)
				defer t.Stop()
				grace = t.C
			}
		case <-grace:
			return best, nil
		case <-ctx.Done():
			if best != nil {
				return best, nil
			}
			return nil, timeoutError{}
		}
	}
	if best != nil {
		return best, nil
	}
	if lastErr == nil {
		lastErr = timeoutError{}
	}
	return nil, lastErr
}

// exchangeOne asks the question of a single server (UDP or TCP). Packets that do not hold the ID or are not an answer are skipped.
func exchangeOne(ctx context.Context, proto, server string, query []byte) ([]byte, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, proto, server)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Now()) })
	defer stop()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	id := binary.BigEndian.Uint16(query[0:2])
	if proto == "tcp" {
		msg := make([]byte, 2+len(query))
		binary.BigEndian.PutUint16(msg, uint16(len(query)))
		copy(msg[2:], query)
		if _, err := conn.Write(msg); err != nil {
			return nil, err
		}
		var lb [2]byte
		if _, err := io.ReadFull(conn, lb[:]); err != nil {
			return nil, err
		}
		resp := make([]byte, binary.BigEndian.Uint16(lb[:]))
		if _, err := io.ReadFull(conn, resp); err != nil {
			return nil, err
		}
		if len(resp) < 12 || binary.BigEndian.Uint16(resp[0:2]) != id || resp[2]&0x80 == 0 {
			return nil, errors.New("dnsfanout: geçersiz yanıt")
		}
		return resp, nil
	}
	if _, err := conn.Write(query); err != nil {
		return nil, err
	}
	buf := make([]byte, 65535)
	for {
		n, err := conn.Read(buf)
		if err != nil {
			return nil, err
		}
		if n < 12 || binary.BigEndian.Uint16(buf[0:2]) != id || buf[2]&0x80 == 0 {
			continue
		}
		return append([]byte(nil), buf[:n]...), nil
	}
}

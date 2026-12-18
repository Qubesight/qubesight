// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package dnsfanout

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeDNS imitates the dnsmasq of a network in Podman CNI: it knows only its own names; for a name it does not know it says NXDOMAIN (asking external DNS) or
// (when there is no external DNS) REFUSED. To an A question it gives a record, to AAAA an empty NOERROR.
type fakeDNS struct {
	names   map[string]string
	unknown byte          // 3 = NXDOMAIN, 5 = REFUSED
	delay   time.Duration // before every answer
	udp     net.PacketConn
	tcp     net.Listener
	queries atomic.Int64
}

func newFakeDNS(t *testing.T, unknown byte, names map[string]string) *fakeDNS {
	return newSlowFakeDNS(t, unknown, names, 0)
}

func newSlowFakeDNS(t *testing.T, unknown byte, names map[string]string, delay time.Duration) *fakeDNS {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := pc.LocalAddr().(*net.UDPAddr).Port
	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		ln, err = net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
	}
	f := &fakeDNS{names: names, unknown: unknown, delay: delay, udp: pc, tcp: ln}
	t.Cleanup(func() { pc.Close(); ln.Close() })
	go func() {
		buf := make([]byte, 1500)
		for {
			n, addr, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			q := append([]byte(nil), buf[:n]...)
			go func() {
				if resp := f.answer(q); resp != nil {
					_, _ = pc.WriteTo(resp, addr)
				}
			}()
		}
	}()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				var lb [2]byte
				if _, err := io.ReadFull(c, lb[:]); err != nil {
					return
				}
				q := make([]byte, binary.BigEndian.Uint16(lb[:]))
				if _, err := io.ReadFull(c, q); err != nil {
					return
				}
				resp := f.answer(q)
				out := binary.BigEndian.AppendUint16(nil, uint16(len(resp)))
				_, _ = c.Write(append(out, resp...))
			}(c)
		}
	}()
	return f
}

func (f *fakeDNS) addr() string { return f.udp.LocalAddr().String() }

func (f *fakeDNS) answer(q []byte) []byte {
	f.queries.Add(1)
	if f.delay > 0 {
		time.Sleep(f.delay)
	}
	if len(q) < 12 {
		return nil
	}
	off := 12
	var labels []string
	for off < len(q) && q[off] != 0 {
		l := int(q[off])
		labels = append(labels, string(q[off+1:off+1+l]))
		off += 1 + l
	}
	off++
	qtype := binary.BigEndian.Uint16(q[off : off+2])
	question := q[12 : off+4]
	name := strings.ToLower(strings.Join(labels, "."))
	resp := []byte{q[0], q[1], 0x81, 0x80, 0, 1, 0, 0, 0, 0, 0, 0}
	ip, ok := f.names[name]
	if !ok {
		resp[3] = 0x80 | f.unknown
		return append(resp, question...)
	}
	resp = append(resp, question...)
	if qtype == 1 {
		binary.BigEndian.PutUint16(resp[6:8], 1)
		resp = append(resp, 0xc0, 0x0c, 0, 1, 0, 1, 0, 0, 0, 30, 0, 4)
		resp = append(resp, net.ParseIP(ip).To4()...)
	}
	return resp
}

func withServers(t *testing.T, servers ...string) {
	t.Helper()
	old := serversFunc
	serversFunc = func() []string { return servers }
	t.Cleanup(func() { serversFunc = old })
}

// Today's (unfixed) Go resolver: it asks the first server in resolv.conf and stops at NXDOMAIN. This imitates the bug in the lab.
func firstServerResolver(server string) *net.Resolver {
	return &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, server)
	}}
}

var fanoutResolver = &net.Resolver{PreferGo: true, Dial: Dial}

// The state of lab .10: the control-plane is on three networks; the ops network's dnsmasq is first and the host has external DNS (an unknown name -> NXDOMAIN).
func cniLab(t *testing.T, unknown byte) (ops, def, meta *fakeDNS) {
	ops = newFakeDNS(t, unknown, map[string]string{"updater": "10.89.2.2", "gateway": "10.89.2.3", "updater.dns.podman": "10.89.2.2"})
	def = newFakeDNS(t, unknown, map[string]string{"clickhouse": "10.89.0.2", "redpanda": "10.89.0.3", "clickhouse.dns.podman": "10.89.0.2"})
	meta = newFakeDNS(t, unknown, map[string]string{"metadata-db": "10.89.1.2", "metadata-db.dns.podman": "10.89.1.2"})
	withServers(t, ops.addr(), def.addr(), meta.addr())
	return
}

func TestSplitDNSBreaksPlainResolverButNotFanout(t *testing.T) {
	ops, _, _ := cniLab(t, 3)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// Before: the bug is reproduced.
	_, err := firstServerResolver(ops.addr()).LookupHost(ctx, "clickhouse")
	var de *net.DNSError
	if !errors.As(err, &de) || !de.IsNotFound {
		t.Fatalf("plain resolver: want not-found (the lab bug), got %v", err)
	}
	// After: every name is resolved, whichever network it is on.
	for name, want := range map[string]string{"clickhouse": "10.89.0.2", "metadata-db": "10.89.1.2", "updater": "10.89.2.2", "redpanda": "10.89.0.3"} {
		addrs, err := fanoutResolver.LookupHost(ctx, name)
		if err != nil || len(addrs) != 1 || addrs[0] != want {
			t.Fatalf("fanout %s: got %v %v, want %s", name, addrs, err, want)
		}
	}
}

func TestFanoutWorksWhenUnknownNamesAreRefused(t *testing.T) {
	cniLab(t, 5) // no external DNS: an unknown name is REFUSED (the lab's old state)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	addrs, err := fanoutResolver.LookupHost(ctx, "metadata-db")
	if err != nil || len(addrs) != 1 || addrs[0] != "10.89.1.2" {
		t.Fatalf("got %v %v", addrs, err)
	}
}

func TestFanoutNotFoundEverywhere(t *testing.T) {
	cniLab(t, 3)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := fanoutResolver.LookupHost(ctx, "no-such-service")
	var de *net.DNSError
	if !errors.As(err, &de) || !de.IsNotFound {
		t.Fatalf("want not-found, got %v", err)
	}
}

// An answer containing a record does not wait for a slow server; an empty NOERROR (AAAA) waits only a short grace (noDataGrace). (NXDOMAIN waits for all
// servers: only the slow server may know the name.)
func TestFanoutDoesNotWaitForSlowServers(t *testing.T) {
	slow := newSlowFakeDNS(t, 3, nil, 3*time.Second)
	fast := newFakeDNS(t, 3, map[string]string{"clickhouse": "10.89.0.2"})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, qt := range []uint16{1, 28} {
		q, _ := buildQuery("clickhouse", qt)
		start := time.Now()
		resp, err := Exchange(ctx, "udp", []string{slow.addr(), fast.addr()}, q)
		if err != nil {
			t.Fatalf("qtype %d: %v", qt, err)
		}
		want := rankAnswer
		if qt == 28 {
			want = rankNoData
		}
		if rankOf(resp) != want {
			t.Fatalf("qtype %d: rank %d want %d", qt, rankOf(resp), want)
		}
		if el := time.Since(start); el > time.Second {
			t.Fatalf("qtype %d waited for the slow server: %v", qt, el)
		}
	}
}

func TestExchangeTCPAndRanking(t *testing.T) {
	a := newFakeDNS(t, 3, nil)
	b := newFakeDNS(t, 3, map[string]string{"metadata-db": "10.89.1.2"})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	q, _ := buildQuery("metadata-db", 1)
	resp, err := Exchange(ctx, "tcp", []string{a.tcp.Addr().String(), b.tcp.Addr().String()}, q)
	if err != nil || rankOf(resp) != rankAnswer {
		t.Fatalf("tcp exchange: rank %d err %v", rankOf(resp), err)
	}
	// AAAA: one server NOERROR (empty), the other NXDOMAIN -> NOERROR is returned (the name exists).
	q6, _ := buildQuery("metadata-db", 28)
	resp, err = Exchange(ctx, "udp", []string{a.addr(), b.addr()}, q6)
	if err != nil || rankOf(resp) != rankNoData {
		t.Fatalf("aaaa: rank %d err %v", rankOf(resp), err)
	}
}

func TestExchangeTimeout(t *testing.T) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0") // gives no answer at all
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	q, _ := buildQuery("x", 1)
	_, err = Exchange(ctx, "udp", []string{pc.LocalAddr().String(), pc.LocalAddr().String()}, q)
	var ne net.Error
	if !errors.As(err, &ne) || !ne.Timeout() {
		t.Fatalf("want timeout, got %v", err)
	}
}

// A single name server (Docker's 127.0.0.11): Go's own connection is set up as it is.
func TestSingleServerIsPassthrough(t *testing.T) {
	f := newFakeDNS(t, 3, map[string]string{"clickhouse": "172.18.0.2"})
	withServers(t, f.addr())
	c, err := Dial(context.Background(), "udp", f.addr())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, ok := c.(*net.UDPConn); !ok {
		t.Fatalf("single server: want a plain *net.UDPConn, got %T", c)
	}
}

func TestParseServers(t *testing.T) {
	in := "# podman\nsearch dns.podman dns.podman\nnameserver 10.89.2.1\nnameserver 10.89.0.1\n nameserver 10.89.2.1\nnameserver fe80::1%eth0\nnameserver bogus\noptions ndots:1\n"
	got := strings.Join(parseServers(strings.NewReader(in)), " ")
	want := "10.89.2.1:53 10.89.0.1:53 [fe80::1%eth0]:53"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestHostNames(t *testing.T) {
	got := strings.Join(hostNames("clickhouse:9000", "redpanda:29092,redpanda-2:29092", "http://worker:8088", "metadata-db", "10.0.0.5", "pg-a,pg-b",
		"http://127.0.0.1:9090", "", "localhost:1", "[fd00::1]:5432", "http://Gateway:9091"), " ")
	want := "clickhouse gateway metadata-db pg-a pg-b redpanda redpanda-2 worker"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestCheckDetectsSplitDNS(t *testing.T) {
	cniLab(t, 3)
	old := lookupResolver
	lookupResolver = fanoutResolver
	t.Cleanup(func() { lookupResolver = old })
	rep := Check(context.Background(), []string{"clickhouse", "metadata-db", "updater"})
	if rep.Status != "compensated" || !rep.Split || len(rep.SplitNames) != 3 || len(rep.Unresolved) != 0 {
		t.Fatalf("report: %+v", rep)
	}
	if !strings.Contains(rep.SummaryEN, "netavark") || !strings.Contains(rep.Summary, "netavark") {
		t.Fatalf("summary does not explain the fix: %s", rep.SummaryEN)
	}
	// Process without the fix: the name cannot be resolved in the same environment and the report says why.
	ops := rep.Servers[0]
	lookupResolver = firstServerResolver(ops)
	rep = Check(context.Background(), []string{"clickhouse"})
	if rep.Status != "broken" || !rep.Split || !strings.Contains(rep.SummaryEN, "split DNS") {
		t.Fatalf("broken report: %+v", rep)
	}
	if txt := rep.Text(); !strings.Contains(txt, "=nxdomain") || !strings.Contains(txt, "=answer") {
		t.Fatalf("text: %s", txt)
	}
}

// An optional service (the restore-mysql profile is off) is on no network: it does not count as a DNS problem.
func TestCheckAbsentServiceIsNotBroken(t *testing.T) {
	cniLab(t, 3)
	old := lookupResolver
	lookupResolver = fanoutResolver
	t.Cleanup(func() { lookupResolver = old })
	rep := Check(context.Background(), []string{"clickhouse", "restore-mysql"})
	if rep.Status != "compensated" || len(rep.Unresolved) != 0 || len(rep.Missing) != 1 || rep.Missing[0] != "restore-mysql" {
		t.Fatalf("report: %+v", rep)
	}
	if !strings.Contains(rep.Text(), "absent") {
		t.Fatalf("text: %s", rep.Text())
	}
	// If no server answers (dnsmasq is dead) the name is not "absent", it is a problem.
	dead, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer dead.Close()
	withServers(t, dead.LocalAddr().String(), dead.LocalAddr().String())
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	rep = Check(ctx, []string{"clickhouse"})
	if rep.Status != "broken" || len(rep.Unresolved) != 1 {
		t.Fatalf("dead servers: %+v", rep)
	}
}

func TestCheckOKWhenConsistent(t *testing.T) {
	names := map[string]string{"clickhouse": "10.89.0.2"}
	a, b := newFakeDNS(t, 3, names), newFakeDNS(t, 3, names) // netavark: every server knows all the networks
	withServers(t, a.addr(), b.addr())
	old := lookupResolver
	lookupResolver = fanoutResolver
	t.Cleanup(func() { lookupResolver = old })
	rep := Check(context.Background(), []string{"clickhouse"})
	if rep.Status != "ok" || rep.Split {
		t.Fatalf("report: %+v", rep)
	}
}

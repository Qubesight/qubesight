// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"bufio"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
)

// Client address and trusted proxies.
//
// The browser does not connect to the control-plane directly: the front door (gateway) takes the connection, discards the X-Forwarded-For/X-Real-IP
// values the client wrote and writes the real address it sees. The control-plane trusts these headers ONLY if the connection comes from a trusted proxy (the front door, the UI
// server, our own components on the same container network). Previously "every connection from a private network" was trusted: when every client on the corporate
// network (192.168.x, 10.x) could reach the control-plane directly it could choose its address with X-Forwarded-For, have someone else's address written in the audit trail
// and bypass address-bound limits (the SSO request limit).
//
// Default trust set: loopback (127.0.0.0/8, ::1) and, if the process runs in a container, the networks the container is attached to; EXCEPT the gateway of those networks
// (the host side of the bridge, e.g. 10.89.0.1). A connection that comes from the host or through address translation (published port, SSH tunnel,
// Tailscale) appears with that address; who is behind that address cannot be known, so it is not trusted. If CONTROL_PLANE_TRUSTED_PROXIES
// (comma-separated address/CIDR) is set, that list is used instead of the container networks (loopback is always trusted).

// proxyTrust holds the trusted proxy networks and the untrusted addresses inside those networks (gateways).
type proxyTrust struct {
	nets []*net.IPNet
	deny []net.IP
}

var trustedProxies atomic.Pointer[proxyTrust]

func init() {
	trustedProxies.Store(&proxyTrust{nets: loopbackNets()})
}

func loopbackNets() []*net.IPNet {
	_, v4, _ := net.ParseCIDR("127.0.0.0/8")
	_, v6, _ := net.ParseCIDR("::1/128")
	return []*net.IPNet{v4, v6}
}

// SetTrustedProxies sets the proxy networks whose headers are read (loopback is always added). deny holds the addresses inside these networks that are not trusted
// (the container network's gateway).
func SetTrustedProxies(nets []*net.IPNet, deny []net.IP) {
	all := append(loopbackNets(), nets...)
	trustedProxies.Store(&proxyTrust{nets: all, deny: append([]net.IP(nil), deny...)})
}

// TrustedProxyNets returns the current trust set as text (for the start-up log).
func TrustedProxyNets() string {
	t := trustedProxies.Load()
	parts := make([]string, 0, len(t.nets)+len(t.deny))
	for _, n := range t.nets {
		parts = append(parts, n.String())
	}
	for _, ip := range t.deny {
		parts = append(parts, "!"+ip.String())
	}
	return strings.Join(parts, ",")
}

// isTrustedProxy says whether the address is a proxy whose headers are trusted.
func isTrustedProxy(ip net.IP) bool {
	if ip == nil {
		return false
	}
	t := trustedProxies.Load()
	for _, d := range t.deny {
		if d.Equal(ip) {
			return false
		}
	}
	for _, n := range t.nets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// ParseTrustedProxies parses a list in the form "10.89.0.0/24,192.0.2.5" (a single address becomes /32 or /128).
func ParseTrustedProxies(list string) ([]*net.IPNet, error) {
	var out []*net.IPNet
	for _, tok := range strings.Split(list, ",") {
		if tok = strings.TrimSpace(tok); tok == "" {
			continue
		}
		if !strings.Contains(tok, "/") {
			ip := net.ParseIP(tok)
			if ip == nil {
				return nil, lerrf("%q: geçerli bir adres değil", "%q is not a valid address", tok)
			}
			if ip.To4() != nil {
				tok += "/32"
			} else {
				tok += "/128"
			}
		}
		_, n, err := net.ParseCIDR(tok)
		if err != nil {
			return nil, fmt.Errorf("%q: %w", tok, err)
		}
		out = append(out, n)
	}
	return out, nil
}

// InContainer says whether the process runs in a container (docker/podman).
func InContainer() bool {
	for _, p := range []string{"/.dockerenv", "/run/.containerenv"} {
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	return false
}

// ContainerNetworks returns the private networks the container is attached to and the gateways of those networks. The gateway is the gateways in the routing table and
// the first address of every network (the host side of the podman/docker bridge, e.g. 10.89.0.1).
func ContainerNetworks() (nets []*net.IPNet, gateways []net.IP) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, nil
	}
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok || !ipn.IP.IsPrivate() || ipn.IP.IsLinkLocalUnicast() {
				continue
			}
			n := &net.IPNet{IP: ipn.IP.Mask(ipn.Mask), Mask: ipn.Mask}
			nets = append(nets, n)
			first := append(net.IP(nil), n.IP...)
			first[len(first)-1]++
			gateways = append(gateways, first)
		}
	}
	gateways = append(gateways, routeGateways("/proc/net/route")...)
	return nets, gateways
}

// routeGateways reads the gateway addresses (IPv4) in the Linux routing table.
func routeGateways(path string) []net.IP {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []net.IP
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 3 || fields[0] == "Iface" {
			continue
		}
		b, err := hex.DecodeString(fields[2])
		if err != nil || len(b) != 4 || (b[0]|b[1]|b[2]|b[3]) == 0 {
			continue
		}
		// /proc/net/route writes addresses in host byte order (x86/arm: little-endian).
		out = append(out, net.IPv4(b[3], b[2], b[1], b[0]))
	}
	return out
}

// ClientIP returns the client address. If the connection comes from a trusted proxy the X-Forwarded-For chain is read from the right (the proxy nearest to us)
// and the first address that is not a trusted proxy is the client; if there is no chain X-Real-IP is used. On an untrusted connection the headers are
// ignored (so that an address cannot be chosen with a forged header). Address limits (the SSO request limit) and audit records use this value.
func ClientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	host = strings.Trim(host, "[]")
	peer := net.ParseIP(host)
	if !isTrustedProxy(peer) {
		return host
	}
	var chain []string
	for _, v := range r.Header.Values("X-Forwarded-For") {
		for _, tok := range strings.Split(v, ",") {
			if tok = strings.TrimSpace(tok); tok != "" {
				chain = append(chain, tok)
			}
		}
	}
	if len(chain) > 0 {
		client := host
		for i := len(chain) - 1; i >= 0; i-- {
			ip := net.ParseIP(strings.Trim(chain[i], "[]"))
			if ip == nil {
				// An unreadable value breaks the chain: those to its left cannot be verified.
				break
			}
			client = ip.String()
			if !isTrustedProxy(ip) {
				break
			}
		}
		return client
	}
	if xr := net.ParseIP(strings.TrimSpace(r.Header.Get("X-Real-IP"))); xr != nil {
		return xr.String()
	}
	return host
}

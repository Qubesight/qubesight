// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Log ingest virtual IP (single host): same behavior as install.sh --vip. Sources are pointed at the virtual IP from the start; VRRP does not
// work on a single server, so the qs-keepalived container adds the address to the interface (deploy/cluster/keepalived/entrypoint.sh). When a cluster is formed, the Join cluster wizard
// recreates the same container in keepalived mode with the peer list (same format as api.applyVIP).

const (
	keepalivedImage   = "qubesight/keepalived:3"
	keepalivedPassDir = "/srv/qs-keepalived"
)

// ingestVIP is the counterpart of the plan's virtual IP on this server.
type ingestVIP struct {
	Addr   string
	Prefix int
	Iface  string
	HostIP string
}

// interfaceLookup returns the interface that carries an IPv4 address and its subnet (replaced in tests).
type interfaceLookup func(ip string) (iface string, network *net.IPNet, err error)

func localInterfaceFor(ip string) (string, *net.IPNet, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return "", nil, err
	}
	for _, it := range ifaces {
		addrs, err := it.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && n.IP.String() == ip {
				return it.Name, &net.IPNet{IP: n.IP.Mask(n.Mask), Mask: n.Mask}, nil
			}
		}
	}
	return "", nil, fmt.Errorf("%s adresini taşıyan ağ arayüzü bulunamadı", ip)
}

// resolveIngestVIP checks the plan's "address[/prefix]" value against the server's address: same subnet, and not the server's own/network/broadcast address.
func resolveIngestVIP(value, hostIP string, lookup interfaceLookup) (ingestVIP, error) {
	var v ingestVIP
	addr, prefix, hasPrefix := strings.Cut(strings.TrimSpace(value), "/")
	ip := net.ParseIP(addr).To4()
	if ip == nil {
		return v, fmt.Errorf("sanal IP geçerli bir IPv4 adresi değil: %q", addr)
	}
	host := net.ParseIP(strings.TrimSpace(hostIP)).To4()
	if host == nil {
		return v, fmt.Errorf("sanal IP için sunucunun IPv4 adresi gerekli (genel adres %q bir IPv4 değil)", hostIP)
	}
	if lookup == nil {
		lookup = localInterfaceFor
	}
	iface, network, err := lookup(host.String())
	if err != nil {
		return v, err
	}
	ones, _ := network.Mask.Size()
	if hasPrefix {
		n, err := strconv.Atoi(prefix)
		if err != nil || n < 8 || n > 30 {
			return v, errors.New("sanal IP ön eki 8 ile 30 arasında olmalı")
		}
		ones = n
	}
	mask := net.CIDRMask(ones, 32)
	if !ip.Mask(mask).Equal(host.Mask(mask)) {
		return v, fmt.Errorf("sanal IP %s/%d sunucunun alt ağında değil (%s, %s)", ip, ones, host, iface)
	}
	if ip.Equal(host) {
		return v, errors.New("sanal IP sunucunun kendi adresi olamaz")
	}
	u, m := binary.BigEndian.Uint32(ip), binary.BigEndian.Uint32(net.IP(mask).To4())
	if u&^m == 0 || u|m == 0xFFFFFFFF {
		return v, errors.New("ağ ya da yayın adresi sanal IP olamaz")
	}
	return ingestVIP{Addr: ip.String(), Prefix: ones, Iface: iface, HostIP: host.String()}, nil
}

// stepIngestVIP: if the plan wants a virtual IP, qs-keepalived is started while the services are healthy and access to the log port through the virtual IP is verified.
func (e *PrivilegedExecutor) stepIngestVIP(ctx context.Context, p *DetailedSetupPlan) error {
	if p == nil || p.IngestVIP == "" {
		return nil
	}
	options := e.localDeployOptions()
	stackDir, err := options.absoluteStackDir()
	if err != nil {
		return err
	}
	env := readStackEnv(filepath.Join(stackDir, ".env"))
	v, err := resolveIngestVIP(p.IngestVIP, env["QUBESIGHT_PUBLIC_HOST"], options.InterfaceLookup)
	if err != nil {
		return err
	}
	// A container managed in a cluster (with peers) is left untouched.
	if out, _, code, runErr := options.docker(ctx, stackDir, "inspect", "-f", "{{range .Config.Env}}{{println .}}{{end}}", "qs-keepalived"); runErr == nil && code == 0 {
		for _, l := range strings.Split(string(out), "\n") {
			if peers, ok := strings.CutPrefix(l, "QS_PEERS="); ok && strings.Trim(peers, " ,") != "" {
				return nil
			}
		}
	}
	if _, _, code, runErr := options.docker(ctx, stackDir, "image", "inspect", "--format", "{{.Id}}", keepalivedImage); runErr != nil || code != 0 {
		if manifest, _ := e.verifiedOfflineManifest(); manifest != nil {
			return fmt.Errorf("çevrimdışı pakette %s imajı yok: sanal IP için paket bu imajla yeniden üretilmeli", keepalivedImage)
		}
		stdout, stderr, code, runErr := options.docker(ctx, stackDir, "build", "-q", "-t", keepalivedImage,
			"-f", filepath.Join(stackDir, "deploy", "keepalived", "Containerfile"), filepath.Join(stackDir, "deploy", "keepalived"))
		if runErr != nil || code != 0 {
			return commandFailure("keepalived image build failed", stdout, stderr, code, runErr)
		}
	}
	passFile := filepath.Join(options.keepalivedDir(), "vrrp.pass")
	if b, err := os.ReadFile(passFile); err != nil || len(strings.TrimSpace(string(b))) == 0 {
		buf := make([]byte, 4)
		if _, err := rand.Read(buf); err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(passFile), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(passFile, []byte(hex.EncodeToString(buf)), 0o600); err != nil {
			return fmt.Errorf("VRRP parola dosyası yazılamadı: %w", err)
		}
	}
	port := strings.TrimSpace(env["SYSLOG_PORT"])
	if _, err := strconv.Atoi(port); err != nil {
		port = "5140"
	}
	// The GUI port (UI_PORT, published by the front gateway on every address) so the container has the same variable as the cluster-rendered ones
	// and the HTTP readiness check exists from the start; with no peers it is not used yet (docs/plans/VIP_HEALTH_TRACKING.md).
	guiPort := strings.TrimSpace(env["UI_PORT"])
	if n, err := strconv.Atoi(guiPort); err != nil || n < 1 || n > 65535 {
		guiPort = "3000"
	}
	host, _ := os.Hostname()
	if i := strings.IndexByte(host, '.'); i > 0 {
		host = host[:i]
	}
	if host == "" || !safeEnvValue(host) {
		host = "qs"
	}
	_, _, _, _ = options.docker(ctx, stackDir, "stop", "-t", "10", "qs-keepalived") // stops cleanly: removes the address from the interface
	_, _, _, _ = options.docker(ctx, stackDir, "rm", "-f", "qs-keepalived")
	stdout, stderr, code, runErr := options.docker(ctx, stackDir, "run", "-d", "--name", "qs-keepalived", "--restart=always", "--network", "host",
		"--cap-add", "NET_ADMIN", "--cap-add", "NET_BROADCAST", "--cap-add", "NET_RAW", "-v", passFile+":/run/vrrp.pass:ro",
		"-e", "QS_VIP="+v.Addr+"/"+strconv.Itoa(v.Prefix), "-e", "QS_IFACE="+v.Iface, "-e", "QS_SELF_IP="+v.HostIP, "-e", "QS_PEERS=",
		"-e", "QS_PRIORITY=150", "-e", "QS_NODE_NAME="+host, "-e", "QS_VRID=61", "-e", "QS_CHECK_PORT="+port, "-e", "QS_GUI_PORT="+guiPort, "-e", "QS_VRRP_PASS_FILE=/run/vrrp.pass",
		keepalivedImage)
	if runErr != nil || code != 0 {
		return commandFailure("ingest virtual IP container failed to start", stdout, stderr, code, runErr)
	}
	dial := options.VIPDial
	if dial == nil {
		dial = func(ctx context.Context, addr string) error {
			c, err := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "tcp", addr)
			if err == nil {
				c.Close()
			}
			return err
		}
	}
	target := net.JoinHostPort(v.Addr, port)
	var last error
	for i := 0; i < 15; i++ {
		if last = dial(ctx, target); last == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return fmt.Errorf("sanal IP %s üzerinden log portuna ulaşılamadı (docker logs qs-keepalived): %v", target, last)
}

func readStackEnv(path string) map[string]string {
	b, err := os.ReadFile(path)
	if err != nil {
		return map[string]string{}
	}
	return ParseEnvFile(b)
}

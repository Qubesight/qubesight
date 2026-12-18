// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func fakeLookup(ip string) (string, *net.IPNet, error) {
	if ip == "192.168.50.10" {
		_, n, _ := net.ParseCIDR("192.168.50.0/24")
		return "eth0", n, nil
	}
	return "", nil, errors.New("arayüz yok")
}

func TestResolveIngestVIP(t *testing.T) {
	v, err := resolveIngestVIP("192.168.50.200", "192.168.50.10", fakeLookup)
	if err != nil || v != (ingestVIP{Addr: "192.168.50.200", Prefix: 24, Iface: "eth0", HostIP: "192.168.50.10"}) {
		t.Fatalf("%+v %v", v, err)
	}
	if v, err := resolveIngestVIP("192.168.50.200/23", "192.168.50.10", fakeLookup); err != nil || v.Prefix != 23 {
		t.Fatalf("ön ek: %+v %v", v, err)
	}
	for in, want := range map[string]string{
		"10.0.0.5":           "alt ağında değil",
		"192.168.50.10":      "kendi adresi",
		"192.168.50.0":       "ağ ya da yayın",
		"192.168.50.255":     "ağ ya da yayın",
		"192.168.50.200/31":  "8 ile 30",
		"x.y":                "IPv4",
		"192.168.50.200/abc": "8 ile 30",
	} {
		if _, err := resolveIngestVIP(in, "192.168.50.10", fakeLookup); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v (beklenen %q)", in, err, want)
		}
	}
	if _, err := resolveIngestVIP("192.168.50.200", "qubesight.example", fakeLookup); err == nil {
		t.Error("sunucu adresi ad ise sanal IP denetlenemez")
	}
}

func TestPlanNormalizesIngestVIP(t *testing.T) {
	p := DefaultDetailedSetupPlan()
	p.AdminPassword = "Str0ng!Passw0rd"
	p.IngestVIP = " 192.168.50.200/24 "
	if err := p.Normalize(); err != nil || p.IngestVIP != "192.168.50.200/24" {
		t.Fatalf("%q %v", p.IngestVIP, err)
	}
	for _, bad := range []string{"300.1.1.1", "127.0.0.1", "192.168.50.200/40"} {
		q := DefaultDetailedSetupPlan()
		q.AdminPassword = "Str0ng!Passw0rd"
		q.IngestVIP = bad
		if err := q.Normalize(); err == nil {
			t.Errorf("%s reddedilmeli", bad)
		}
	}
}

type vipDocker struct {
	mu      sync.Mutex
	calls   []string
	peers   string // QS_PEERS value of the running qs-keepalived ("" means none)
	noImage bool
}

func (d *vipDocker) Run(ctx context.Context, dir, name string, args ...string) ([]byte, []byte, int, error) {
	d.mu.Lock()
	d.calls = append(d.calls, strings.Join(args, " "))
	d.mu.Unlock()
	switch {
	case args[0] == "inspect" && args[len(args)-1] == "qs-keepalived":
		if d.peers == "" {
			return nil, []byte("no such container"), 1, nil
		}
		return []byte("PATH=/usr/bin\nQS_PEERS=" + d.peers + "\n"), nil, 0, nil
	case args[0] == "image" && args[1] == "inspect":
		if d.noImage {
			return nil, []byte("No such image"), 1, nil
		}
		return []byte("sha256:1\n"), nil, 0, nil
	}
	return []byte("ok\n"), nil, 0, nil
}

func (d *vipDocker) find(prefix string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, c := range d.calls {
		if strings.HasPrefix(c, prefix) {
			return c
		}
	}
	return ""
}

func vipExecutor(t *testing.T, d *vipDocker, dial func(context.Context, string) error) (*PrivilegedExecutor, string) {
	t.Helper()
	root := t.TempDir()
	stack := filepath.Join(root, "stack")
	if err := os.MkdirAll(stack, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stack, ".env"), []byte("QUBESIGHT_PUBLIC_HOST=192.168.50.10\nSYSLOG_PORT=5140\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e := NewPrivilegedExecutor(filepath.Join(root, "secrets"), filepath.Join(root, "secrets", "qubesight.conf"))
	e.SetLocalDeploy(&LocalDeployOptions{Enabled: true, StackDir: stack, Runner: d, InterfaceLookup: fakeLookup, VIPDial: dial,
		KeepalivedDir: filepath.Join(root, "ka")})
	return e, root
}

func TestStepIngestVIPStartsSingleNodeKeepalivedAndVerifiesThePort(t *testing.T) {
	d := &vipDocker{noImage: true}
	var dialed []string
	e, root := vipExecutor(t, d, func(_ context.Context, addr string) error { dialed = append(dialed, addr); return nil })
	p := &DetailedSetupPlan{IngestVIP: "192.168.50.200"}
	if err := e.stepIngestVIP(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	// In an internet-connected (no bundle) installation the image is built from the embedded files.
	if b := d.find("build -q -t " + keepalivedImage); !strings.HasSuffix(b, filepath.Join("stack", "deploy", "keepalived")) ||
		!strings.Contains(b, " -f ") || !strings.Contains(b, filepath.Join("stack", "deploy", "keepalived", "Containerfile")+" ") {
		t.Fatalf("derleme: %q", b)
	}
	if d.find("stop -t 10 qs-keepalived") == "" {
		t.Fatal("eski konteyner önce düzgün durdurulmalı (adres arayüzde kalmasın)")
	}
	run := d.find("run -d --name qs-keepalived")
	for _, want := range []string{"--network host", "-e QS_VIP=192.168.50.200/24", "-e QS_IFACE=eth0", "-e QS_SELF_IP=192.168.50.10", "-e QS_PEERS= ", "-e QS_CHECK_PORT=5140", "-e QS_GUI_PORT=3000", keepalivedImage} {
		if !strings.Contains(run+" ", want) {
			t.Fatalf("run'da %q yok: %s", want, run)
		}
	}
	st, err := os.Stat(filepath.Join(root, "ka", "vrrp.pass"))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("parola dosyası: %v %v", st, err)
	}
	if len(dialed) != 1 || dialed[0] != "192.168.50.200:5140" {
		t.Fatalf("log portu sanal IP üzerinden denenmeli: %v", dialed)
	}
}

func TestStepIngestVIPLeavesClusterManagedKeepalivedAlone(t *testing.T) {
	d := &vipDocker{peers: "192.168.50.11"}
	e, _ := vipExecutor(t, d, func(context.Context, string) error { return nil })
	if err := e.stepIngestVIP(context.Background(), &DetailedSetupPlan{IngestVIP: "192.168.50.200"}); err != nil {
		t.Fatal(err)
	}
	if d.find("run ") != "" || d.find("stop ") != "" {
		t.Fatalf("kümede yönetilen konteynere dokunulmamalı: %v", d.calls)
	}
}

func TestStepIngestVIPFailsWhenThePortIsUnreachable(t *testing.T) {
	d := &vipDocker{}
	e, _ := vipExecutor(t, d, func(context.Context, string) error { return errors.New("bağlantı reddedildi") })
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // the wait loop ends immediately
	err := e.stepIngestVIP(ctx, &DetailedSetupPlan{IngestVIP: "192.168.50.200"})
	if err == nil {
		t.Fatal("log portuna ulaşılamıyorsa adım başarısız olmalı")
	}
}

func TestRenderStackEnvWritesIngestVIP(t *testing.T) {
	p := DefaultDetailedSetupPlan()
	p.AdminPassword = "Str0ng!Passw0rd"
	p.IngestVIP = "192.168.50.200"
	if err := p.Normalize(); err != nil {
		t.Fatal(err)
	}
	out, err := RenderStackEnv(StackEnvParams{Plan: p, SecretsDir: "/opt/qs/secrets", HostDir: "/opt/qs", PublicHost: "192.168.50.10", InterfaceLookup: fakeLookup, Random: deterministicRandom()})
	if err != nil {
		t.Fatal(err)
	}
	env := ParseEnvFile([]byte(out))
	if env["QUBESIGHT_INGEST_VIP"] != "192.168.50.200" || env["QUBESIGHT_INGEST_VIP_PREFIX"] != "24" || env["QUBESIGHT_INGEST_IFACE"] != "eth0" {
		t.Fatalf("%v", env)
	}
	p.IngestVIP = "10.0.0.5"
	if _, err := RenderStackEnv(StackEnvParams{Plan: p, SecretsDir: "/opt/qs/secrets", HostDir: "/opt/qs", PublicHost: "192.168.50.10", InterfaceLookup: fakeLookup, Random: deterministicRandom()}); err == nil {
		t.Fatal("alt ağ dışı sanal IP reddedilmeli")
	}
}

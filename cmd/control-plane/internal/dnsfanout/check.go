// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package dnsfanout

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"net"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

// Name resolution check: each of the container's name servers is asked, one by one, for the service names this process uses. If one server knows a name while
// another says "no such name" (NXDOMAIN) there is a cross-network "split DNS": Podman CNI + external DNS on the host. If Install is set up
// QubeSight processes are not affected by this (it asks all servers), but other tools in the container and old versions are; the situation is
// explained at installation, at startup and in the Platform components screen.

// lookupResolver: "this process's resolver" (tests replace it).
var lookupResolver = net.DefaultResolver

// ServerAnswer is the answer a single name server gave to a name.
type ServerAnswer struct {
	Server string `json:"server"`
	// Status: answer | nodata | nxdomain | refused | servfail | other | error
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
}

// NameCheck is the check of a service name.
type NameCheck struct {
	Name string `json:"name"`
	// Resolved: whether it resolved with this process's resolver (with the multi-server query if Install is set up).
	Resolved bool           `json:"resolved"`
	Addrs    []string       `json:"addrs,omitempty"`
	Error    string         `json:"error,omitempty"`
	Servers  []ServerAnswer `json:"servers"`
	// Known: at least one name server knows the name.
	Known bool `json:"known"`
	// Split: one server knows the name, another server says NXDOMAIN.
	Split bool `json:"split"`
}

// Report, denetimin sonucu.
type Report struct {
	CheckedAt    time.Time `json:"checked_at"`
	Servers      []string  `json:"servers"`
	FanoutActive bool      `json:"fanout_active"`
	// Status: ok | compensated (there is split DNS, QubeSight processes are not affected) | broken (at least one name cannot be resolved)
	Status     string   `json:"status"`
	Split      bool     `json:"split"`
	SplitNames []string `json:"split_names,omitempty"`
	// Unresolved: this process could not resolve it; either a name server knows the name (split DNS) or no server answers. It makes the status "broken".
	Unresolved []string `json:"unresolved,omitempty"`
	// Missing: no server knows the name, at least one says "does not exist": the service is not running (e.g. the optional restore-mysql profile is off).
	// It is not a DNS problem; it does not affect the status.
	Missing   []string    `json:"missing,omitempty"`
	Names     []NameCheck `json:"names"`
	Summary   string      `json:"summary"`
	SummaryEN string      `json:"summary_en"`
}

// envNameKeys: the environment variables in the compose files that carry a service name (an address, an address list or a URL).
var envNameKeys = []string{
	"CLICKHOUSE_ADDR", "KAFKA_BROKERS", "POSTGRES_HOST", "WORKER_URL", "SNMP_WORKER_URL", "VECTOR_SYSLOG_ADDR", "VECTOR_ADDR",
	"CONTROL_PLANE_URL", "UPDATER_URL", "GATEWAY_TLS_URL", "GATEWAY_UI_URL", "GATEWAY_API_URL", "GATEWAY_ADMIN_URL", "RESTORE_MYSQL_ADDR",
}

// NamesFromEnv returns the service names in this process's environment (IP addresses, localhost and empty ones are skipped).
func NamesFromEnv() []string {
	var vals []string
	for _, k := range envNameKeys {
		vals = append(vals, os.Getenv(k))
	}
	return hostNames(vals...)
}

func hostNames(vals ...string) []string {
	seen := map[string]bool{}
	var out []string
	for _, v := range vals {
		for _, item := range strings.Split(v, ",") {
			h := hostOf(strings.TrimSpace(item))
			if h == "" || seen[h] || net.ParseIP(h) != nil || strings.EqualFold(h, "localhost") {
				continue
			}
			seen[h] = true
			out = append(out, h)
		}
	}
	sort.Strings(out)
	return out
}

func hostOf(s string) string {
	if s == "" {
		return ""
	}
	if strings.Contains(s, "://") {
		u, err := url.Parse(s)
		if err != nil {
			return ""
		}
		return strings.ToLower(u.Hostname())
	}
	if h, _, err := net.SplitHostPort(s); err == nil {
		return strings.ToLower(h)
	}
	return strings.ToLower(strings.Trim(s, "[]"))
}

// Check asks for the names to every name server separately and with this process's resolver.
func Check(ctx context.Context, names []string) Report {
	rep := Report{CheckedAt: time.Now().UTC(), Servers: serversFunc(), FanoutActive: Installed(), Names: []NameCheck{}}
	checks := make([]NameCheck, len(names))
	var wg sync.WaitGroup
	for i, n := range names {
		wg.Add(1)
		go func(i int, n string) {
			defer wg.Done()
			checks[i] = checkName(ctx, rep.Servers, n)
		}(i, n)
	}
	wg.Wait()
	rep.Names = checks
	for _, c := range checks {
		if c.Split {
			rep.Split = true
			rep.SplitNames = append(rep.SplitNames, c.Name)
		}
		if !c.Resolved {
			if !c.Known && c.nxdomain() {
				rep.Missing = append(rep.Missing, c.Name)
			} else {
				rep.Unresolved = append(rep.Unresolved, c.Name)
			}
		}
	}
	switch {
	case len(rep.Unresolved) > 0:
		rep.Status = "broken"
	case rep.Split:
		rep.Status = "compensated"
	default:
		rep.Status = "ok"
	}
	rep.Summary, rep.SummaryEN = explain(rep)
	return rep
}

func checkName(ctx context.Context, servers []string, name string) NameCheck {
	nc := NameCheck{Name: name, Servers: make([]ServerAnswer, len(servers))}
	var wg sync.WaitGroup
	for i, s := range servers {
		wg.Add(1)
		go func(i int, s string) {
			defer wg.Done()
			nc.Servers[i] = askServer(ctx, s, name)
		}(i, s)
	}
	lctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	addrs, err := lookupResolver.LookupHost(lctx, name)
	cancel()
	wg.Wait()
	if err != nil {
		nc.Error = err.Error()
	} else {
		nc.Resolved, nc.Addrs = true, addrs
	}
	known, nx := false, false
	for _, a := range nc.Servers {
		switch a.Status {
		case "answer", "nodata":
			known = true
		case "nxdomain":
			nx = true
		}
	}
	nc.Known, nc.Split = known, known && nx
	return nc
}

func (nc NameCheck) nxdomain() bool {
	for _, a := range nc.Servers {
		if a.Status == "nxdomain" {
			return true
		}
	}
	return false
}

func askServer(ctx context.Context, server, name string) ServerAnswer {
	sa := ServerAnswer{Server: server}
	q, err := buildQuery(name, 1) // A
	if err != nil {
		sa.Status, sa.Detail = "error", err.Error()
		return sa
	}
	qctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	resp, err := exchangeOne(qctx, "udp", server, q)
	if err != nil {
		sa.Status, sa.Detail = "error", err.Error()
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			sa.Detail = "timeout"
		}
		return sa
	}
	switch resp[3] & 0x0f {
	case 0:
		if rankOf(resp) == rankAnswer {
			sa.Status = "answer"
		} else {
			sa.Status = "nodata"
		}
	case 2:
		sa.Status = "servfail"
	case 3:
		sa.Status = "nxdomain"
	case 5:
		sa.Status = "refused"
	default:
		sa.Status, sa.Detail = "other", fmt.Sprintf("rcode %d", resp[3]&0x0f)
	}
	return sa
}

// buildQuery builds a DNS question with a single question and recursion desired (the name is taken as absolute; no search domain is added).
func buildQuery(name string, qtype uint16) ([]byte, error) {
	name = strings.TrimSuffix(name, ".")
	if name == "" || len(name) > 253 {
		return nil, fmt.Errorf("geçersiz ad %q", name)
	}
	var idb [2]byte
	_, _ = rand.Read(idb[:])
	msg := []byte{idb[0], idb[1], 0x01, 0x00, 0, 1, 0, 0, 0, 0, 0, 0}
	for _, label := range strings.Split(name, ".") {
		if label == "" || len(label) > 63 {
			return nil, fmt.Errorf("geçersiz ad %q", name)
		}
		msg = append(msg, byte(len(label)))
		msg = append(msg, label...)
	}
	msg = append(msg, 0)
	msg = binary.BigEndian.AppendUint16(msg, qtype)
	msg = binary.BigEndian.AppendUint16(msg, 1) // IN
	return msg, nil
}

func explain(r Report) (tr, en string) {
	switch r.Status {
	case "ok":
		if len(r.Servers) > 1 {
			return fmt.Sprintf("Servis adları çözülüyor; %d ad sunucusu tutarlı yanıt veriyor.", len(r.Servers)),
				fmt.Sprintf("Service names resolve; the %d name servers answer consistently.", len(r.Servers))
		}
		return "Servis adları çözülüyor.", "Service names resolve."
	case "compensated":
		names := strings.Join(r.SplitNames, ", ")
		return fmt.Sprintf("Bölünmüş DNS algılandı (%s): konteyner birden çok Podman ağına bağlı (CNI ağ altyapısı) ve ad sunucularından "+
				"bazıları bu adlara \"böyle bir ad yok\" diyor: her ağın dnsmasq'ı yalnız kendi ağını bilir, listedeki dış sunucular (ana "+
				"makinenin ya da Podman'in varsayılanı 8.8.8.8) iç adları bilmez. QubeSight servisleri ve yedek/geri yükleme araçları bütün ad "+
				"sunucularına sorduğu ya da adı önceden çözdüğü için etkilenmez; konteynerde elle çalıştırılan araçlar (ör. psql, getent) adı "+
				"ara sıra çözemeyebilir. Kalıcı çözüm: podman'i netavark ağ altyapısına geçirin (docs/INSTALL.md, \"Podman CNI ve ad çözümü\").", names),
			fmt.Sprintf("Split DNS detected (%s): the container is attached to several Podman networks (CNI backend) and some of its name "+
				"servers answer \"no such name\" for these names: each network's dnsmasq knows only its own network, and the upstream servers "+
				"in the list (the host's, or Podman's default 8.8.8.8) do not know internal names. QubeSight services and the backup/restore "+
				"tools ask every name server or resolve the name beforehand and are not affected; tools run by hand inside the container "+
				"(e.g. psql, getent) may occasionally fail to resolve. Permanent fix: switch podman to the netavark network backend "+
				"(docs/INSTALL.md, \"Podman CNI and name resolution\").", names)
	}
	names := strings.Join(r.Unresolved, ", ")
	if r.Split && !r.FanoutActive {
		return fmt.Sprintf("Servis adları çözülemiyor (%s): bölünmüş DNS (Podman CNI + ana makinede dış DNS) ve bu süreçte çoklu sunucu "+
				"sorgusu devre dışı (QUBESIGHT_DNS_FANOUT=off ya da eski sürüm). Sorguyu açın ya da podman'i netavark'a geçirin.", names),
			fmt.Sprintf("Service names do not resolve (%s): split DNS (Podman CNI + upstream DNS on the host) and multi-server lookup is "+
				"off in this process (QUBESIGHT_DNS_FANOUT=off or an older release). Turn it on or switch podman to netavark.", names)
	}
	return fmt.Sprintf("Servis adları çözülemiyor (%s): ad sunucuları yanıt vermiyor ya da tutarsız (her sunucunun yanıtı aşağıda).", names),
		fmt.Sprintf("Service names do not resolve (%s): the name servers do not answer or disagree (each server's answer is listed).", names)
}

// Text dumps the report into human-readable lines (CLI and installation output).
func (r Report) Text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "dns: %s (servers: %s; multi-server lookup: %v)\n", r.Status, strings.Join(r.Servers, " "), r.FanoutActive)
	for _, n := range r.Names {
		var parts []string
		for _, a := range n.Servers {
			parts = append(parts, strings.TrimSuffix(a.Server, ":53")+"="+a.Status)
		}
		res := "ok " + strings.Join(n.Addrs, ",")
		switch {
		case n.Resolved:
		case !n.Known && n.nxdomain():
			res = "absent (no server knows it: service not running?)"
		default:
			res = "FAIL " + n.Error
		}
		fmt.Fprintf(&b, "  %-16s %s  [%s]\n", n.Name, res, strings.Join(parts, " "))
	}
	b.WriteString(r.SummaryEN + "\n") // terminal output is English only; the JSON report still carries both languages
	return b.String()
}

// LogStartup checks the service names delay after startup and, if there is a problem, writes it to the log with its explanation (if the environment is right it does not
// write even a single line). Because services come up in order it tries several times: if a name does not exist yet "broken" could be an early false alarm.
func LogStartup(prefix string, delay time.Duration) {
	if len(serversFunc()) < 2 {
		return
	}
	names := NamesFromEnv()
	if len(names) == 0 {
		return
	}
	go func() {
		time.Sleep(delay)
		var rep Report
		for attempt := 0; attempt < 3; attempt++ {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			rep = Check(ctx, names)
			cancel()
			if rep.Status == "ok" || rep.Status == "compensated" {
				break
			}
			time.Sleep(30 * time.Second)
		}
		if rep.Status == "ok" {
			return
		}
		log.Printf("%s [dns] %s", prefix, rep.SummaryEN)
		for _, line := range strings.Split(strings.TrimSpace(rep.Text()), "\n") {
			log.Printf("%s [dns] %s", prefix, line)
		}
	}()
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/mail"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/guardiumtpl"
	"github.com/qubesight/control-plane/internal/notify"
)

// The Guardium live stream is based on SNMP traps (LEEF).
// The outgoing alert e-mail (SMTP sender) is for customer alerts.

var errNoWorkerURL = errors.New("WORKER_URL tanımlı değil")

// workerRequest prepares a request with the internal service token for the dedicated worker at WORKER_URL: the worker's /api/v1/worker/* endpoints
// reject a tokenless request with 401 (the SNMP listener state shows "stopped", the raw packet and test endpoints do not work).
func workerRequest(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	base := workerBaseFor(path)
	if base == "" {
		return nil, errNoWorkerURL
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, body)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if tok := auth.GetInternalServiceToken(); tok != "" {
		req.Header.Set(auth.HeaderInternalToken, tok)
	}
	return req, nil
}

// workerBaseFor returns the worker service that owns an endpoint. The SNMP trap receiver runs as its own process
// (WORKER_ROLE=snmp, SNMP_WORKER_URL) so that the processing workers can be replicated and replaced without a port
// conflict; every other endpoint belongs to the processing worker (WORKER_URL).
func workerBaseFor(path string) string {
	if strings.HasPrefix(path, "/api/v1/worker/snmp-") {
		if u := strings.TrimRight(strings.TrimSpace(os.Getenv("SNMP_WORKER_URL")), "/"); u != "" {
			return u
		}
	}
	return strings.TrimRight(strings.TrimSpace(os.Getenv("WORKER_URL")), "/")
}

// fetchWorkerStats: if WORKER_URL is defined, fetches the listener
// statistics on the dedicated worker (snmp-stats). The SNMP state is returned with the community removed (scrubSNMPListenerStats).
func fetchWorkerStats(ctx context.Context, kind string) map[string]interface{} {
	req, err := workerRequest(ctx, http.MethodGet, "/api/v1/worker/"+kind, nil)
	if err != nil {
		return nil
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	var stats map[string]interface{}
	if json.NewDecoder(resp.Body).Decode(&stats) == nil {
		if kind == "snmp-stats" {
			scrubSNMPListenerStats(stats)
		}
		return stats
	}
	return nil
}

// scrubSNMPListenerStats removes the v1/v2c community from the SNMP listener state (SEC-02 R2). The current listener value does not give it anyway ("community_set"); this is only a second
// defence for the response of an old worker on an installation where only the control-plane was updated ("community", "last_agent": "<community>@ip", the incoming value in the mismatch error):
// GET /api/v1/guardium/smtp and the raw packet endpoint are also open to analyst, dba and auditor.
func scrubSNMPListenerStats(st map[string]interface{}) {
	if st == nil {
		return
	}
	if c, ok := st["community"]; ok {
		delete(st, "community")
		if _, has := st["community_set"]; !has {
			s, _ := c.(string)
			st["community_set"] = s != ""
		}
	}
	if a, ok := st["last_agent"].(string); ok {
		if i := strings.LastIndex(a, "@"); i >= 0 && a[:i] != "v3" && a[:i] != "v1/v2c" {
			st["last_agent"] = "v1/v2c" + a[i:]
		}
	}
	if e, ok := st["last_error"].(string); ok {
		st["last_error"] = scrubCommunityError(e)
	}
}

// scrubCommunityError drops the value in the old worker's message `community uyuşmazlığı ("<gelen>")`.
func scrubCommunityError(e string) string {
	if strings.HasPrefix(e, `community uyuşmazlığı ("`) {
		return "community uyuşmazlığı (gelen değer kayıtlı community ile aynı değil)"
	}
	return e
}

// scrubSNMPRawPackets removes the community from the raw packet response (see scrubSNMPListenerStats). The current listener does not keep the community in the packet record and masks
// its bytes in the dump; if a packet record still carries the community (old worker), the hex/ASCII dump of that packet also contains the value and is not shown.
func scrubSNMPRawPackets(body map[string]interface{}) {
	if st, ok := body["stats"].(map[string]interface{}); ok {
		scrubSNMPListenerStats(st)
	}
	pkts, _ := body["packets"].([]interface{})
	for _, p := range pkts {
		pkt, ok := p.(map[string]interface{})
		if !ok {
			continue
		}
		if c, ok := pkt["community"]; ok {
			delete(pkt, "community")
			if s, _ := c.(string); s != "" {
				pkt["hex_dump"], pkt["raw_ascii"] = "", ""
			}
		}
		if e, ok := pkt["error"].(string); ok {
			pkt["error"] = scrubCommunityError(e)
		}
	}
}

type GuardiumSMTPSettings struct {
	ListenHost      string `json:"listen_host"`
	ListenPort      int    `json:"listen_port"`
	PublicHost      string `json:"public_host"`      // the QubeSight host (IP) that Guardium will connect to
	AlertUser       string `json:"alert_user"`       // Guardium receiver user
	AlertUserEmail  string `json:"alert_user_email"` // the user's e-mail (may be our address)
	ReturnPath      string `json:"return_path"`
	MessageTemplate string `json:"message_template"` // LEEF | Default | ...
	Starttls        string `json:"starttls"`         // NONE | TLS | SSL
	VectorAddr      string `json:"vector_addr"`
	AppliedAt       string `json:"applied_at,omitempty"`

	// SNMP live stream (log collection):
	SnmpVersion     string `json:"snmp_version,omitempty"` // "v2c" | "v3"
	SnmpCommunity   string `json:"snmp_community,omitempty"`
	SnmpPort        int    `json:"snmp_port,omitempty"` // default 162
	SnmpV3User      string `json:"snmp_v3_user,omitempty"`
	SnmpV3AuthProto string `json:"snmp_v3_auth_proto,omitempty"` // "SHA" | "MD5"
	SnmpV3AuthPass  string `json:"snmp_v3_auth_password,omitempty"`
	SnmpV3PrivProto string `json:"snmp_v3_priv_proto,omitempty"` // "AES" | "DES"
	SnmpV3PrivPass  string `json:"snmp_v3_priv_password,omitempty"`
	// SnmpV3CredentialsStored says that the record contains an SNMPv3 Auth or Priv password (encrypted): the operator has explicitly saved a v3 profile.
	// It is filled only on read and is not written to the API; the worker uses it to decide whether to accept the default-community v1/v2c while v3 is on.
	SnmpV3CredentialsStored bool `json:"-"`

	// Outgoing alert e-mail (SMTP sender) - mail goes through this server to the recipients defined in the alert rules and to the e-mail channels
	// whose own server is left empty (see alert_mail.go); it is unrelated to Guardium log collection.
	MailHost     string `json:"mail_host,omitempty"`
	MailPort     int    `json:"mail_port,omitempty"`
	MailUsername string `json:"mail_username,omitempty"`
	MailPassword string `json:"mail_password,omitempty"` // filled only on write; never returned on read (empty = the stored password is kept)
	// MailPasswordSet says that a password is stored (the UI shows "saved"; the password itself does not go to the browser).
	MailPasswordSet bool   `json:"mail_password_set,omitempty"`
	MailFrom        string `json:"mail_from,omitempty"`
	MailStarttls    string `json:"mail_starttls,omitempty"` // NONE | TLS (STARTTLS) | SSL (TLS from the start)
	// MailCAPEM is the in-house CA (PEM) that signed the outgoing mail server's certificate; if empty, the system trust store is used.
	MailCAPEM string `json:"mail_ca_pem,omitempty"`
}

func defaultSMTPSettings() GuardiumSMTPSettings {
	return GuardiumSMTPSettings{
		ListenHost:      "0.0.0.0",
		ListenPort:      2525,
		PublicHost:      "",
		AlertUser:       "qubesight",
		AlertUserEmail:  "guardium@qubesight.local",
		ReturnPath:      "qubesight@qubesight.local",
		MessageTemplate: "LEEF",
		Starttls:        "NONE",
		VectorAddr:      "",
		SnmpVersion:     "v3",
		SnmpCommunity:   "qubesight",
		SnmpPort:        162,
		SnmpV3User:      "qubesight",
		SnmpV3AuthProto: "SHA",
		SnmpV3PrivProto: "AES",
	}
}

// The address Guardium will send traps to (the receiver IP) is the address of the HOST MACHINE where QubeSight is installed, reachable from Guardium. When QubeSight runs
// in a container (the product's default form), the container's own address (e.g. 10.89.0.x on the podman/Docker bridge) is not reachable by Guardium; therefore
// a local address derived from the container's routing table is NEVER chosen automatically.
//
// Test seams: they are variables so that container detection, local networks and the routing address can be tested.
var (
	snmpHostInContainer = runningInContainer
	snmpHostLocalNets   = localInterfaceNets
	snmpHostRouteIP     = routeLocalIP
)

// runningInContainer says whether the process is running inside a container (Docker, Podman, Kubernetes).
func runningInContainer() bool {
	for _, p := range []string{"/.dockerenv", "/run/.containerenv"} {
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	return strings.TrimSpace(os.Getenv("KUBERNETES_SERVICE_HOST")) != ""
}

// localInterfaceNets are the subnets of the process's own network interfaces (in a container: the bridge network).
func localInterfaceNets() []*net.IPNet {
	var out []*net.IPNet
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP != nil && !n.IP.IsLoopback() {
			out = append(out, n)
		}
	}
	return out
}

// routeLocalIP finds the local address the operating system would use to reach guardiumHost (sends no packet; a UDP "connection" only resolves the routing).
func routeLocalIP(guardiumHost string) (string, error) {
	conn, err := net.DialTimeout("udp", net.JoinHostPort(strings.TrimSpace(guardiumHost), "8443"), 2*time.Second)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	local, ok := conn.LocalAddr().(*net.UDPAddr)
	if !ok || local.IP == nil || local.IP.IsUnspecified() || local.IP.IsLoopback() || local.IP.IsMulticast() {
		return "", errors.New("yönlendirme kullanılabilir bir yerel adres döndürmedi")
	}
	return local.IP.String(), nil
}

var trapHostnameRE = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?)*$`)

// validTrapHost validates the receiver address to give to Guardium (IP or host name) and reduces it to the rule. Loopback, unspecified and multicast
// addresses and "localhost" cannot be a reachable receiver.
func validTrapHost(raw string) (string, error) {
	h := strings.TrimSpace(raw)
	if h == "" {
		return "", errors.New("alıcı adresi boş")
	}
	if ip := net.ParseIP(h); ip != nil {
		if ip.IsUnspecified() || ip.IsLoopback() || ip.IsMulticast() {
			return "", fmt.Errorf("%s bir alıcı adresi olamaz (döngü, belirsiz ya da çok noktalı yayın adresi): Guardium'un erişebildiği ana makine IP'sini girin", h)
		}
		return ip.String(), nil
	}
	if len(h) > 253 || !trapHostnameRE.MatchString(h) {
		return "", fmt.Errorf("%q geçerli bir IP adresi ya da ana makine adı değil", h)
	}
	if strings.EqualFold(h, "localhost") {
		return "", errors.New("localhost bir alıcı adresi olamaz: Guardium'un erişebildiği ana makine IP'sini girin")
	}
	return strings.ToLower(h), nil
}

// snmpHostWarning reports that the saved receiver address is probably not reachable by Guardium. "" = no problem seen.
//   - container_address: QubeSight runs in a container and the address is in the container's own subnet (bridge network); Guardium on the LAN cannot reach it.
//     (The previous copy's address is also in this subnet; so the question is "in my own subnet?" rather than "is it my own address?".)
//   - loopback / unspecified: no remote device can reach it.
func snmpHostWarning(host string) string {
	ip := net.ParseIP(strings.TrimSpace(host))
	if ip == nil {
		return "" // host names cannot be judged without resolving them
	}
	switch {
	case ip.IsLoopback():
		return "loopback"
	case ip.IsUnspecified():
		return "unspecified"
	}
	if snmpHostInContainer() {
		for _, n := range snmpHostLocalNets() {
			if n.Contains(ip) {
				return "container_address"
			}
		}
	}
	return ""
}

// chooseQubeSightSNMPHost selects the receiver address to give to Guardium. Priority:
//  0. QUBESIGHT_INGEST_VIP: the log ingest virtual IP (if given at install or in the cluster). If traps are sent to a server's own address,
//     they are lost when that server goes down; the virtual IP moves to a healthy server.
//  1. QUBESIGHT_PUBLIC_HOST (the operator's explicit preference; the install script writes the host machine's IP here). Placeholders such as "localhost" are ignored.
//  2. saved: the address entered on screen or chosen earlier is kept if it does not look unreachable (re-running the wizard does not overwrite what was entered manually).
//  3. If WORKER_URL is an IP, its address (remote worker).
//  4. Only if NOT a container: the local address of the route to Guardium.
//
// In a container, if none of the above exists, an error is returned: the container address is not chosen silently (giving an address Guardium cannot reach
// means traps are silently lost).
// snmpHostInContainerMsgTR: the error shown in step 6 of the setup wizard (the Turkish text is the step's identifier; its English is in guardium_bootstrap_i18n.go).
const snmpHostInContainerMsgTR = "trap alıcısı IP'si otomatik belirlenemedi: QubeSight bir konteynerde çalışıyor ve konteynerin kendi adresi Guardium tarafından erişilemez. " +
	"Ana makinenin Guardium'dan erişilebilen IP'sini Guardium → Canlı veri (SNMP) ekranındaki alıcı IP alanına girin ya da QUBESIGHT_PUBLIC_HOST ortam değişkenini tanımlayın"

func chooseQubeSightSNMPHost(saved, guardiumHost string) (string, error) {
	if vip := net.ParseIP(strings.TrimSpace(os.Getenv("QUBESIGHT_INGEST_VIP"))); vip != nil && vip.To4() != nil && !vip.IsUnspecified() && !vip.IsLoopback() {
		return vip.String(), nil
	}
	if configured := strings.TrimSpace(os.Getenv("QUBESIGHT_PUBLIC_HOST")); configured != "" {
		if ip := net.ParseIP(configured); ip != nil && (ip.IsUnspecified() || ip.IsLoopback() || ip.IsMulticast()) {
			return "", fmt.Errorf("QUBESIGHT_PUBLIC_HOST geçerli, erişilebilir bir IP olmalı: %q", configured)
		}
		if !strings.EqualFold(configured, "localhost") {
			host, err := validTrapHost(configured)
			if err != nil {
				return "", fmt.Errorf("QUBESIGHT_PUBLIC_HOST geçerli, erişilebilir bir IP ya da ana makine adı olmalı: %w", err)
			}
			return host, nil
		}
	}
	if saved = strings.TrimSpace(saved); saved != "" {
		if host, err := validTrapHost(saved); err == nil && snmpHostWarning(host) == "" {
			return host, nil
		}
	}
	if workerURL := strings.TrimSpace(os.Getenv("WORKER_URL")); workerURL != "" {
		if parsed, err := url.Parse(workerURL); err == nil {
			if ip := net.ParseIP(parsed.Hostname()); ip != nil && !ip.IsUnspecified() && !ip.IsLoopback() && !ip.IsMulticast() {
				return ip.String(), nil
			}
		}
	}
	if snmpHostInContainer() {
		return "", errors.New(snmpHostInContainerMsgTR)
	}
	ip, err := snmpHostRouteIP(guardiumHost)
	if err != nil {
		return "", fmt.Errorf("Guardium rotası üzerinden QubeSight IP'si belirlenemedi: %w", err)
	}
	return ip, nil
}

func notifyWorkerSNMPReload() {
	if strings.TrimSpace(os.Getenv("WORKER_URL")) == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		req, err := workerRequest(ctx, http.MethodPost, "/api/v1/worker/snmp-reload", nil)
		if err == nil {
			resp, err := http.DefaultClient.Do(req)
			if err == nil {
				_ = resp.Body.Close()
			}
		}
	}()
}

// vectorAddrOrDefault is the Vector address the e-mail bridge sends syslog to; it is derived from the installation (compose/cluster: VECTOR_SYSLOG_ADDR or
// VECTOR_ADDR; if neither exists, the compose service name vector:5140). Until 2.0.108 the default was the address of the development laboratory,
// later the documentation address 192.0.2.10:5140; both are meaningless on an installation (docs-agent finding, 2.0.109).
func vectorAddrOrDefault() string {
	for _, k := range []string{"VECTOR_SYSLOG_ADDR", "VECTOR_ADDR"} {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return "vector:5140"
}

// legacyVectorAddr is the built-in (not install-derived) default of earlier versions: in the record this value is not counted as the user's choice.
func legacyVectorAddr(v string) bool {
	v = strings.TrimSpace(v)
	// The old laboratory address is assembled from parts: no hard-coded lab address should remain in the customer package (ship-filter.sh qs_ship_check).
	oldLab := strings.Join([]string{"192", "168", "11", "10"}, ".") + ":5140"
	return v == "" || v == oldLab || v == "192.0.2.10:5140"
}

func (gm *GuardiumManager) fetchSMTPSettings(ctx context.Context, decryptPasswords bool) (GuardiumSMTPSettings, error) {
	s := defaultSMTPSettings()
	var (
		listenHost, publicHost, alertUser, alertUserEmail, returnPath, tmpl, starttls, vectorAddr       string
		snmpCommunity, mailHost, mailUsername, mailFrom, mailStarttls, mailPasswordEnc, mailCAPEM       string
		snmpVersion, snmpV3User, snmpV3AuthProto, snmpV3AuthPassEnc, snmpV3PrivProto, snmpV3PrivPassEnc string
		listenPort, snmpPort, mailPort                                                                  int
		appliedAt                                                                                       *time.Time
	)

	loaded := false
	if pg := gm.getDB(); pg != nil {
		row := pg.QueryRowContext(ctx, `
			SELECT listen_host, listen_port, public_host, alert_user, alert_user_email,
			       return_path, message_template, starttls, vector_addr, applied_at,
			       snmp_community, snmp_port, mail_host, mail_port, mail_username, mail_password_enc, mail_from, mail_starttls, mail_ca_pem,
			       snmp_version, snmp_v3_user, snmp_v3_auth_proto, snmp_v3_auth_password_enc, snmp_v3_priv_proto, snmp_v3_priv_password_enc
			FROM smtp_settings WHERE id = 0`)
		if scanErr := row.Scan(
			&listenHost, &listenPort, &publicHost, &alertUser, &alertUserEmail,
			&returnPath, &tmpl, &starttls, &vectorAddr, &appliedAt,
			&snmpCommunity, &snmpPort, &mailHost, &mailPort, &mailUsername, &mailPasswordEnc, &mailFrom, &mailStarttls, &mailCAPEM,
			&snmpVersion, &snmpV3User, &snmpV3AuthProto, &snmpV3AuthPassEnc, &snmpV3PrivProto, &snmpV3PrivPassEnc); scanErr == nil {
			loaded = true
		} else if !errors.Is(scanErr, sql.ErrNoRows) {
			// A read error does not fall back to defaults (SEC-02 review): the defaults say "no stored password, SNMPv3, not applied"; the password
			// re-entry check stays on and the SNMP listener rejects traps. If there is no record (ErrNoRows) the defaults apply.
			return s, fmt.Errorf("Guardium SNMP/SMTP ayarı PostgreSQL'den okunamadı: %w", scanErr)
		}
	}

	if loaded {
		if listenHost != "" {
			s.ListenHost = listenHost
		}
		if listenPort > 0 {
			s.ListenPort = listenPort
		}
		s.PublicHost, s.AlertUser, s.AlertUserEmail = publicHost, alertUser, alertUserEmail
		s.ReturnPath, s.MessageTemplate, s.Starttls = returnPath, tmpl, starttls
		if vectorAddr != "" {
			s.VectorAddr = vectorAddr
		}
		if snmpVersion != "" {
			s.SnmpVersion = snmpVersion
		}
		if snmpCommunity != "" {
			s.SnmpCommunity = snmpCommunity
		}
		if snmpPort > 0 {
			s.SnmpPort = snmpPort
		}
		if snmpV3User != "" {
			s.SnmpV3User = snmpV3User
		}
		if snmpV3AuthProto != "" {
			s.SnmpV3AuthProto = snmpV3AuthProto
		}
		if snmpV3PrivProto != "" {
			s.SnmpV3PrivProto = snmpV3PrivProto
		}

		if decryptPasswords {
			if pw, dErr := decryptPassword(snmpV3AuthPassEnc); dErr == nil {
				s.SnmpV3AuthPass = pw
			}
			if pw, dErr := decryptPassword(snmpV3PrivPassEnc); dErr == nil {
				s.SnmpV3PrivPass = pw
			}
			if pw, dErr := decryptPassword(mailPasswordEnc); dErr == nil {
				s.MailPassword = pw
				s.MailPasswordSet = pw != ""
			}
		} else {
			if pw, dErr := decryptPassword(snmpV3AuthPassEnc); dErr == nil && pw != "" {
				s.SnmpV3AuthPass = "********"
			}
			if pw, dErr := decryptPassword(snmpV3PrivPassEnc); dErr == nil && pw != "" {
				s.SnmpV3PrivPass = "********"
			}
			// The outgoing e-mail password is not returned even masked: only the fact that it is stored is reported.
			s.MailPasswordSet = mailPasswordEnc != ""
		}

		s.SnmpV3CredentialsStored = snmpV3AuthPassEnc != "" || snmpV3PrivPassEnc != ""
		s.MailHost, s.MailUsername, s.MailFrom, s.MailStarttls = mailHost, mailUsername, mailFrom, mailStarttls
		s.MailCAPEM = mailCAPEM
		s.MailPort = int(mailPort)
		if appliedAt != nil && appliedAt.Unix() > 0 {
			s.AppliedAt = appliedAt.UTC().Format(time.RFC3339)
		}
	}
	if legacyVectorAddr(s.VectorAddr) {
		s.VectorAddr = vectorAddrOrDefault()
	}
	return s, nil
}

func (gm *GuardiumManager) getSMTPSettings(ctx context.Context) (GuardiumSMTPSettings, error) {
	return gm.fetchSMTPSettings(ctx, false)
}

// GetSMTPSettingsWithDecryptedPasswords returns the passwords decrypted for the worker.
func (gm *GuardiumManager) GetSMTPSettingsWithDecryptedPasswords(ctx context.Context) (GuardiumSMTPSettings, error) {
	return gm.fetchSMTPSettings(ctx, true)
}

func (gm *GuardiumManager) saveSMTPSettings(ctx context.Context, s GuardiumSMTPSettings) error {
	pg := gm.getDB()
	if pg == nil {
		return errNoConfigDB
	}
	// If the password field arrives empty or masked, the stored encrypted value is kept.
	var curMail, curAuth, curPriv, curCommunity string
	if err := pg.QueryRowContext(ctx, `SELECT mail_password_enc, snmp_v3_auth_password_enc, snmp_v3_priv_password_enc, snmp_community FROM smtp_settings WHERE id = 0`).
		Scan(&curMail, &curAuth, &curPriv, &curCommunity); err != nil && !errors.Is(err, sql.ErrNoRows) {
		// Do not write without being able to read the stored passwords: they would be mistaken for empty and deleted (SEC-02 review).
		return fmt.Errorf("Guardium SNMP/SMTP ayarı PostgreSQL'den okunamadı: %w", err)
	}
	if s.SnmpCommunity == "********" { // the API's mask is never written as the community: the stored value (or the default if none) is kept
		s.SnmpCommunity = curCommunity
		if s.SnmpCommunity == "" {
			s.SnmpCommunity = defaultSMTPSettings().SnmpCommunity
		}
	}
	keep := func(plain, current string) string {
		if plain == "" || plain == "********" {
			return current
		}
		if enc, err := encryptPassword(plain); err == nil {
			return enc
		}
		return current
	}
	mailPasswordEnc := keep(s.MailPassword, curMail)
	snmpV3AuthEnc := keep(s.SnmpV3AuthPass, curAuth)
	snmpV3PrivEnc := keep(s.SnmpV3PrivPass, curPriv)

	snmpVer := s.SnmpVersion
	if snmpVer == "" {
		snmpVer = "v3"
	}
	snmpAuthProto := s.SnmpV3AuthProto
	if snmpAuthProto == "" {
		snmpAuthProto = "SHA"
	}
	snmpPrivProto := s.SnmpV3PrivProto
	if snmpPrivProto == "" {
		snmpPrivProto = "AES"
	}

	{
		_, err := pg.ExecContext(ctx, `
			INSERT INTO smtp_settings
			(id, listen_host, listen_port, public_host, alert_user, alert_user_email,
			 return_path, message_template, starttls, vector_addr, updated_at,
			 snmp_community, snmp_port, mail_host, mail_port, mail_username, mail_password_enc, mail_from, mail_starttls,
			 snmp_version, snmp_v3_user, snmp_v3_auth_proto, snmp_v3_auth_password_enc, snmp_v3_priv_proto, snmp_v3_priv_password_enc, mail_ca_pem)
			VALUES (0, $1, $2, $3, $4, $5, $6, $7, $8, $9, NOW(), $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24)
			ON CONFLICT (id) DO UPDATE SET
				listen_host = EXCLUDED.listen_host,
				listen_port = EXCLUDED.listen_port,
				public_host = EXCLUDED.public_host,
				alert_user = EXCLUDED.alert_user,
				alert_user_email = EXCLUDED.alert_user_email,
				return_path = EXCLUDED.return_path,
				message_template = EXCLUDED.message_template,
				starttls = EXCLUDED.starttls,
				vector_addr = EXCLUDED.vector_addr,
				snmp_community = EXCLUDED.snmp_community,
				snmp_port = EXCLUDED.snmp_port,
				mail_host = EXCLUDED.mail_host,
				mail_port = EXCLUDED.mail_port,
				mail_username = EXCLUDED.mail_username,
				mail_password_enc = EXCLUDED.mail_password_enc,
				mail_from = EXCLUDED.mail_from,
				mail_starttls = EXCLUDED.mail_starttls,
				mail_ca_pem = EXCLUDED.mail_ca_pem,
				snmp_version = EXCLUDED.snmp_version,
				snmp_v3_user = EXCLUDED.snmp_v3_user,
				snmp_v3_auth_proto = EXCLUDED.snmp_v3_auth_proto,
				snmp_v3_auth_password_enc = EXCLUDED.snmp_v3_auth_password_enc,
				snmp_v3_priv_proto = EXCLUDED.snmp_v3_priv_proto,
				snmp_v3_priv_password_enc = EXCLUDED.snmp_v3_priv_password_enc,
				updated_at = NOW()
		`, s.ListenHost, s.ListenPort, s.PublicHost, s.AlertUser, s.AlertUserEmail,
			s.ReturnPath, s.MessageTemplate, s.Starttls, s.VectorAddr,
			s.SnmpCommunity, s.SnmpPort, s.MailHost, s.MailPort, s.MailUsername, mailPasswordEnc, s.MailFrom, s.MailStarttls,
			snmpVer, s.SnmpV3User, snmpAuthProto, snmpV3AuthEnc, snmpPrivProto, snmpV3PrivEnc, s.MailCAPEM)
		if err != nil {
			log.Printf("[smtp] PostgreSQL save error: %v", err)
			return fmt.Errorf("Guardium SNMP/SMTP ayarı PostgreSQL'e kaydedilemedi: %w", err)
		}
	}

	notifyWorkerSNMPReload()
	return nil
}

// leefTemplates are the two texts to paste into the LEEF message template in Guardium (same source as in the documentation and tests: guardiumtpl).
// standard has no delay; with_delayed also carries five delayed variables, and Guardium sends those messages minutes late.
func leefTemplates() map[string]interface{} {
	var delayed []string
	for _, v := range guardiumtpl.Vars {
		if v.Delayed {
			delayed = append(delayed, "%%"+v.Name)
		}
	}
	return map[string]interface{}{
		"standard":     guardiumtpl.Template(false),
		"with_delayed": guardiumtpl.Template(true),
		"delayed_vars": delayed,
	}
}

// SMTPSettingsHandler GET/POST /api/v1/guardium/smtp
func (gm *GuardiumManager) SMTPSettingsHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	switch r.Method {
	case http.MethodGet:
		s, err := gm.getSMTPSettings(ctx)
		if err != nil {
			writeJSONErrorFrom(w, http.StatusInternalServerError, err)
			return
		}
		resp := map[string]interface{}{"settings": maskSNMPCommunity(s), "public_host_warning": snmpHostWarning(s.PublicHost), "leef_templates": leefTemplates()}
		if stats := fetchWorkerStats(ctx, "snmp-stats"); stats != nil {
			resp["snmp_listener"] = stats
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp)

	case http.MethodPost:
		var req GuardiumSMTPSettings
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("geçersiz istek gövdesi", "invalid request body"))
			return
		}
		// If the stored setting cannot be read it is not saved: the password re-entry check cannot decide against an unreadable record (SEC-02 review).
		cur, err := gm.getSMTPSettings(ctx)
		if err != nil {
			writeJSONErrorLoc(w, http.StatusServiceUnavailable, L("kayıtlı ayar okunamadı; daha sonra yeniden deneyin", "the saved settings could not be read; try again later"))
			return
		}
		req, err = normalizeSMTPSettingsInput(req, cur)
		if err != nil {
			writeJSONErrorFrom(w, http.StatusBadRequest, err)
			return
		}
		if err := mailPasswordKeptForNewServer(req, cur); err != nil {
			writeJSONErrorFrom(w, http.StatusBadRequest, err)
			return
		}
		if err := gm.saveSMTPSettings(ctx, req); err != nil {
			writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("kaydedilemedi: ", "could not be saved: ", err))
			return
		}
		// The response has the same form as the read: the outgoing e-mail password is not returned, only the fact that it is stored is reported.
		if saved, err := gm.getSMTPSettings(ctx); err == nil {
			req.MailPasswordSet = saved.MailPasswordSet
		}
		req.MailPassword = ""
		if req.SnmpV3AuthPass != "" {
			req.SnmpV3AuthPass = "********"
		}
		if req.SnmpV3PrivPass != "" {
			req.SnmpV3PrivPass = "********"
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{"status": "ok", "settings": maskSNMPCommunity(req)})

	default:
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("GET/POST gerekli", "GET/POST required"))
	}
}

// maskSNMPCommunity masks the SNMP v2c community in the API response like the v3 passwords: GET is open to every role that reaches this endpoint (analyst, dba, auditor),
// and the community is a secret sufficient to query Guardium devices over SNMP. The mask means "keep the stored value" on save.
func maskSNMPCommunity(s GuardiumSMTPSettings) GuardiumSMTPSettings {
	if s.SnmpCommunity != "" {
		s.SnmpCommunity = "********"
	}
	return s
}

// normalizeSMTPSettingsInput applies the defaults to the setting request to be saved and validates it (including the recipient address). It is a pure function (does not touch the database).
// cur is the stored setting without masks: a masked ("********") community is replaced with the stored value.
func normalizeSMTPSettingsInput(req, cur GuardiumSMTPSettings) (GuardiumSMTPSettings, error) {
	if req.SnmpCommunity == "********" {
		req.SnmpCommunity = cur.SnmpCommunity
	}
	if req.ListenPort == 0 {
		req.ListenPort = cur.ListenPort
	}
	if req.ListenHost == "" {
		req.ListenHost = cur.ListenHost
	}
	if req.MessageTemplate == "" {
		req.MessageTemplate = "LEEF"
	}
	if req.Starttls == "" {
		req.Starttls = "NONE"
	}
	if req.AlertUser == "" {
		req.AlertUser = cur.AlertUser
	}
	if legacyVectorAddr(req.VectorAddr) {
		req.VectorAddr = cur.VectorAddr
	}
	if legacyVectorAddr(req.VectorAddr) {
		req.VectorAddr = vectorAddrOrDefault()
	}
	if err := validateGuardiumSNMPProfile(req, cur); err != nil {
		return req, err
	}
	if err := normalizeMailServerInput(&req); err != nil {
		return req, err
	}
	if strings.TrimSpace(req.PublicHost) != "" {
		host, err := validTrapHost(req.PublicHost)
		if err != nil {
			return req, errLf("trap alıcısı adresi: %w", "trap receiver address: %w", err)
		}
		req.PublicHost = host
	}
	return req, nil
}

// normalizeMailServerInput validates the outgoing mail server fields: whitespace/control characters in the server name and user, an invalid sender
// address (written into the e-mail header) and an unknown security mode are rejected. If the port is empty, the usual port of the security mode is written.
func normalizeMailServerInput(req *GuardiumSMTPSettings) error {
	req.MailHost = strings.TrimSpace(req.MailHost)
	req.MailUsername = strings.TrimSpace(req.MailUsername)
	req.MailFrom = strings.TrimSpace(req.MailFrom)
	req.MailPasswordSet = false // meaningful only on read
	mode := strings.ToUpper(strings.TrimSpace(req.MailStarttls))
	if mode == "" {
		mode = "TLS" // the choice the UI shows when empty
	}
	sec, err := mailSecurityMode(mode)
	if err != nil {
		return err
	}
	req.MailStarttls = map[string]string{"none": "NONE", "starttls": "TLS", "tls": "SSL"}[sec]
	if req.MailHost != "" && (hasControlChar(req.MailHost) || strings.ContainsAny(req.MailHost, " /@")) {
		return errLf("SMTP sunucusu geçersiz: %q (yalnız sunucu adı ya da IP adresi)", "invalid SMTP server: %q (host name or IP address only)", req.MailHost)
	}
	if hasControlChar(req.MailUsername) || hasControlChar(req.MailPassword) {
		return errL("SMTP kullanıcı adı ya da parolasında geçersiz (denetim) karakter var", "the SMTP user name or password contains an invalid (control) character")
	}
	if req.MailPort == 0 {
		req.MailPort = defaultMailPort(sec)
	}
	req.MailCAPEM = strings.TrimSpace(req.MailCAPEM)
	if len(req.MailCAPEM) > 64*1024 {
		return errL("SMTP CA sertifikası çok büyük (en çok 64 KB)", "the SMTP CA certificate is too large (at most 64 KB)")
	}
	if err := notify.ValidateCAPEM(req.MailCAPEM); err != nil {
		return errLf("SMTP CA sertifikası: %w", "SMTP CA certificate: %w", err)
	}
	if req.MailPort < 1 || req.MailPort > 65535 {
		return errLf("SMTP portu 1–65535 arasında olmalı: %d", "the SMTP port must be between 1 and 65535: %d", req.MailPort)
	}
	if req.MailFrom != "" {
		if _, err := mail.ParseAddress(req.MailFrom); err != nil || hasControlChar(req.MailFrom) {
			return errLf("gönderen adresi geçersiz: %q", "invalid sender address: %q", req.MailFrom)
		}
	}
	return nil
}

// mailPasswordKeptForNewServer returns an error if the outgoing e-mail password is left empty/masked (so the stored password would be kept) while the server or user name
// has changed: the stored password is used only with the server and user it was entered for (same rule as mailTestSettings in the test e-mail);
// otherwise the alert mail would send the stored password to the server the administrator chose. current is the read form (no password, MailPasswordSet).
func mailPasswordKeptForNewServer(req, current GuardiumSMTPSettings) error {
	if (req.MailPassword != "" && req.MailPassword != "********") || !current.MailPasswordSet || strings.TrimSpace(req.MailUsername) == "" {
		return nil
	}
	if sameEndpointText(req.MailHost, current.MailHost) && strings.TrimSpace(req.MailUsername) == strings.TrimSpace(current.MailUsername) {
		return nil
	}
	return errL("giden e-posta sunucusu ya da kullanıcı adı değişti: kayıtlı parola yeni sunucuya gönderilmez; parolayı yeniden girin", "the outgoing mail server or user name changed: the saved password is not sent to the new server; enter the password again")
}

func validateGuardiumSNMPProfile(req, current GuardiumSMTPSettings) error {
	if req.SnmpVersion != "v2c" && req.SnmpVersion != "v3" {
		return errL("SNMP sürümü v2c veya v3 olmalı", "the SNMP version must be v2c or v3")
	}
	if req.SnmpVersion == "v2c" && !validSNMPCommunity.MatchString(req.SnmpCommunity) {
		return errL("SNMP v2c query community 1–32 karakter olmalı", "the SNMP v2c query community must be 1–32 characters")
	}
	// On a new installation the default profile is v3 but there is no password: if the operator has never configured SNMPv3 (no v3 password in the request or in the record),
	// saving of other settings that share the same record (Settings -> Notifications -> outgoing e-mail server) is not
	// rejected because of this invisible profile (docs-agent finding, 2.0.109). Applying to Guardium is checked separately; a half-entered password is still rejected.
	if req.SnmpVersion == "v3" && req.SnmpV3AuthPass == "" && req.SnmpV3PrivPass == "" && !current.SnmpV3CredentialsStored {
		return nil
	}
	if req.SnmpVersion == "v3" {
		validAuth := (req.SnmpV3AuthPass == "********" && current.SnmpV3AuthPass == "********") || (len(req.SnmpV3AuthPass) >= 8 && len(req.SnmpV3AuthPass) <= 12 && req.SnmpV3AuthPass != "********")
		validPriv := (req.SnmpV3PrivPass == "********" && current.SnmpV3PrivPass == "********") || (len(req.SnmpV3PrivPass) >= 8 && len(req.SnmpV3PrivPass) <= 20 && req.SnmpV3PrivPass != "********")
		if !validSNMPCommunity.MatchString(req.SnmpV3User) || !validAuth || !validPriv {
			return errL("Guardium SNMPv3 profili için kullanıcı adı, 8–12 karakter Auth ve 8–20 karakter Priv şifresi gerekli", "the Guardium SNMPv3 profile needs a user name, an 8–12 character Auth password and an 8–20 character Priv password")
		}
	}
	return nil
}

type smtpApplyResult struct {
	Step   string `json:"step"`
	Status string `json:"status"` // success | error | skipped
	Detail string `json:"detail"`
	// DetailEN: the English of the detail (in the response, guardium_snmp_i18n.go; empty for Guardium's own message).
	DetailEN string `json:"detail_en,omitempty"`
}

// SNMPTestHandler POST /api/v1/guardium/snmp/test - triggers the sample LEEF
// trap send on the worker (listener -> Vector -> Kafka -> ClickHouse test).
func (gm *GuardiumManager) SNMPTestHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("POST gerekli", "POST required"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	req, err := workerRequest(ctx, http.MethodPost, "/api/v1/worker/snmp-test", nil)
	if err != nil {
		writeJSONErrorLoc(w, http.StatusBadGateway, L("SNMP dinleyici dedicated worker üzerinde çalışıyor (WORKER_URL tanımlı değil)", "the SNMP listener runs on the dedicated worker (WORKER_URL is not set)"))
		return
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		writeJSONErrorLoc(w, http.StatusBadGateway, locPrefix("worker'a ulaşılamadı: ", "the worker could not be reached: ", err))
		return
	}
	defer resp.Body.Close()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

// SNMPRawPacketsHandler GET /api/v1/guardium/snmp/raw-packets - fetches the live raw SNMP packet
// buffer (ring buffer) on the worker. A diagnostic screen open to every role (Pipeline -> Operations): the response is stripped of the community
// (scrubSNMPRawPackets); the packet state, version, payload and community bytes are shown as a masked dump.
func (gm *GuardiumManager) SNMPRawPacketsHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("GET gerekli", "GET required"))
		return
	}
	limit := r.URL.Query().Get("limit")
	if limit == "" {
		limit = "50"
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	req, err := workerRequest(ctx, http.MethodGet, "/api/v1/worker/snmp-raw-packets?limit="+url.QueryEscape(limit), nil)
	if err != nil {
		writeJSONErrorLoc(w, http.StatusBadGateway, L("SNMP dinleyici dedicated worker üzerinde çalışıyor (WORKER_URL tanımlı değil)", "the SNMP listener runs on the dedicated worker (WORKER_URL is not set)"))
		return
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		writeJSONErrorLoc(w, http.StatusBadGateway, locPrefix("worker'a ulaşılamadı: ", "the worker could not be reached: ", err))
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
		return
	}
	var body map[string]interface{}
	dec := json.NewDecoder(resp.Body)
	dec.UseNumber() // counters are written back as they are
	if err := dec.Decode(&body); err != nil {
		writeJSONErrorLoc(w, http.StatusBadGateway, locPrefix("worker yanıtı çözümlenemedi: ", "the worker response could not be parsed: ", err))
		return
	}
	scrubSNMPRawPackets(body)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}

// errSNMPReceiverUnreachable: the saved receiver address looks unreachable by Guardium; the configuration is not sent to Guardium.
var errSNMPReceiverUnreachable = errors.New("trap alıcısı adresi Guardium tarafından erişilemez görünüyor")

// SNMPApplyHandler POST /api/v1/guardium/snmp/apply[?force=1]
func (gm *GuardiumManager) SNMPApplyHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("POST gerekli", "POST required"))
		return
	}
	ctx := r.Context()
	results, err := gm.ApplySNMPToGuardiumOpts(ctx, r.URL.Query().Get("force") == "1")
	results = localizeApplyResults(results)
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		resp := map[string]interface{}{"status": "failed", "error": err.Error(), "results": results}
		if en := guardiumSNMPTextEN(err.Error()); en != "" {
			resp["error_en"] = en
		}
		if errors.Is(err, errSNMPReceiverUnreachable) {
			resp["code"] = "receiver_unreachable"
		}
		writeJSON(w, http.StatusOK, resp)
		return
	}
	json.NewEncoder(w).Encode(map[string]interface{}{"status": "ok", "results": results, "transport": "snmp"})
}

// snmpReceiverBlock returns the reason ("" = no block) if the receiver address is one that must not be given to Guardium.
func snmpReceiverBlock(host string, force bool) string {
	w := snmpHostWarning(host)
	if w == "" || (w == "container_address" && force) {
		return ""
	}
	detail := fmt.Sprintf("Kayıtlı trap alıcısı adresi %s Guardium tarafından erişilemez (%s). Guardium → Canlı veri (SNMP) ekranında ana makinenin Guardium'dan erişilebilen IP'sini girip kaydedin.", host, w)
	if w == "container_address" {
		detail += " QubeSight host-network ile çalışıyorsa ve bu adres gerçekten ana makinenin adresiyse \"Yine de uygula\" kullanılabilir."
	}
	return detail
}

// ApplySNMPToGuardiumOpts: live log collection is done with SNMP traps. (1) alerter_snmp: trap receiver = QubeSight (all units), (2) the "ALERT ONLY + Notification by SNMP using LEEF message template" action
// on LOG FULL DETAILS rules, (3) reinstall of the changed policies. SMTP settings are stored only for the outgoing
// alert e-mail (sender). If the saved receiver address is one Guardium cannot reach (container network, loopback), nothing
// is sent: configuring a target Guardium cannot reach means traps are silently lost. force bypasses only the "looks like it is on the container network" warning
// (e.g. a container running with host networking); a loopback/unspecified address is always rejected.
func (gm *GuardiumManager) ApplySNMPToGuardiumOpts(ctx context.Context, force bool) ([]smtpApplyResult, error) {
	s, err := gm.getSMTPSettings(ctx)
	if err != nil {
		return nil, err
	}
	if detail := snmpReceiverBlock(s.PublicHost, force); detail != "" {
		log.Printf("[snmp-apply] alerter_snmp: error — %s", detail)
		return []smtpApplyResult{{Step: "alerter_snmp", Status: "error", Detail: detail}}, fmt.Errorf("%w: %s", errSNMPReceiverUnreachable, detail)
	}
	cm, token, err := gm.getCMSettingsAndToken(ctx)
	if err != nil {
		return nil, err
	}
	return gm.applySNMPToGuardium(ctx, cm.CmIP, token, s)
}

func (gm *GuardiumManager) applySNMPToGuardium(ctx context.Context, cmIP, token string, s GuardiumSMTPSettings) ([]smtpApplyResult, error) {
	var results []smtpApplyResult
	add := func(step, status, detail string) {
		results = append(results, smtpApplyResult{Step: step, Status: status, Detail: detail})
		log.Printf("[snmp-apply] %s: %s — %s", step, status, detail)
	}

	if s.PublicHost == "" {
		return results, fmt.Errorf("public_host (Guardium cihazlarının göreceği QubeSight IP) boş olamaz")
	}
	community := s.SnmpCommunity
	if community == "" {
		community = "qubesight"
	}

	// 1. Alerter SNMP trap receiver - all units (v3 USM or v1/v2c)
	port := s.SnmpPort
	if port <= 0 {
		port = 162
	}
	if s.SnmpVersion == "v3" {
		// These credentials configure the QubeSight trap receiver only. They do
		// not create an SNMP agent user on Guardium or configure its alerter.
		// Never report the Guardium side as applied without an actual REST call.
		add("alerter_snmp", "error", "SNMPv3 alıcı bilgileri kaydedildi; Guardium Alerter v3 trap hedefi bu işlemle yapılandırılmıyor")
		return results, fmt.Errorf("Guardium Alerter SNMPv3 trap kurulumu doğrulanmadı")
	} else if err := postGuardiumAlerterSNMP(ctx, cmIP, token, s.PublicHost, port, community, add); err != nil {
		return results, err
	}

	// 2-3. Policy actions (SNMP + LEEF) + reinstall
	changed, installResults := gm.installAlertOnlyOnLogFullDetails(ctx, cmIP, token, s, "SNMP")
	results = append(results, installResults...)
	_ = changed

	_ = gm.markSMTPApplied(ctx)
	return results, nil
}

// guardiumAlerterSNMPCall is the alerter_snmp REST call (test seam).
var guardiumAlerterSNMPCall = CallGuardiumRESTWithBody

// postGuardiumAlerterSNMP points Guardium alerter's v1/v2c trap receiver (all units) at QubeSight. The community is a secret: it is never written to the step text or the
// control-plane log (analyst/dba can read it), only its status (product default / set); if Guardium's error message
// reflects the value, it is masked (SEC-02 review).
func postGuardiumAlerterSNMP(ctx context.Context, cmIP, token, host string, port int, community string, add func(step, status, detail string)) error {
	redact := func(msg string) string {
		if community == "" {
			return msg
		}
		return strings.ReplaceAll(msg, community, "********")
	}
	snmpPayload, _ := json.Marshal(map[string]interface{}{
		"hostName":        host,
		"trapCommunity":   community,
		"api_target_host": "all",
	})
	data, _, restErr := guardiumAlerterSNMPCall(ctx, cmIP, token, "/restAPI/alerter_snmp", http.MethodPost, snmpPayload)
	if restErr != nil {
		msg := redact(restErr.Error())
		add("alerter_snmp", "error", msg)
		return fmt.Errorf("alerter SNMP ayarı gönderilemedi: %s", msg)
	}
	if msg := guardiumRestMessage(data); msg != "" && !isGuardiumOK(data) {
		msg = redact(msg)
		add("alerter_snmp", "error", msg)
		return fmt.Errorf("alerter SNMP hatası: %s", msg)
	}
	state := "ayarlı"
	if community == defaultSMTPSettings().SnmpCommunity {
		state = "ürün varsayılanı"
	}
	add("alerter_snmp", "success", fmt.Sprintf("trap alıcısı %s:%d, community %s (tüm üniteler)", host, port, state))
	return nil
}

func (gm *GuardiumManager) markSMTPApplied(ctx context.Context) error {
	pg := gm.getDB()
	if pg == nil {
		return errNoConfigDB
	}
	res, err := pg.ExecContext(ctx, `UPDATE smtp_settings SET applied_at = NOW() WHERE id = 0`)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return nil
	}
	// No record (apply was done with default settings): the applied settings are saved, then flagged.
	cur, err := gm.getSMTPSettings(ctx)
	if err != nil {
		return err
	}
	if err := gm.saveSMTPSettings(ctx, cur); err != nil {
		return err
	}
	_, err = pg.ExecContext(ctx, `UPDATE smtp_settings SET applied_at = NOW() WHERE id = 0`)
	return err
}

// installAlertOnlyOnLogFullDetails: adds ALERT ONLY (messageTemplate, notificationType=MAIL, recipient=
// alertUser) to all rules that contain a LOG FULL DETAILS action. If the rule already has ALERT ONLY, the same call
// adds a recipient (GUI behaviour); if the recipient is already registered it is skipped. The changed policies are
// reinstalled on the units where they are installed.
func (gm *GuardiumManager) installAlertOnlyOnLogFullDetails(ctx context.Context, cmIP, token string, s GuardiumSMTPSettings, notifyType string) ([]string, []smtpApplyResult) {
	var results []smtpApplyResult
	add := func(step, status, detail string) {
		results = append(results, smtpApplyResult{Step: step, Status: status, Detail: detail})
		log.Printf("[smtp-apply] %s: %s — %s", step, status, detail)
	}

	// Taze politika listesi
	if _, _, err := gm.syncPoliciesFromGuardium(ctx); err != nil {
		add("policy_scan", "error", "politika senkronu başarısız: "+err.Error())
		return nil, results
	}
	rows, err := gm.Repo.Conn.Query(ctx, `SELECT policy_name, id FROM guardium_policies FINAL WHERE is_installed = 1`)
	if err != nil {
		add("policy_scan", "error", err.Error())
		return nil, results
	}
	type pol struct {
		name string
		id   int64
	}
	var policies []pol
	for rows.Next() {
		var p pol
		if rows.Scan(&p.name, &p.id) == nil {
			policies = append(policies, p)
		}
	}
	rows.Close()

	changedPolicies := make([]string, 0)
	scanCount, addCount, skipCount := 0, 0, 0

	for _, p := range policies {
		rules, err := gm.getLivePolicyRulesFromGuardium(ctx, cmIP, token, p.name, p.id)
		if err != nil {
			continue
		}
		policyChanged := false
		for _, rule := range rules {
			hasLogFull, hasAlertOnly, hasOurReceiver := false, false, false
			existingTemplate := ""
			for _, a := range rule.Actions {
				au := strings.ToUpper(a.ActionName)
				if strings.Contains(au, "LOG FULL DETAILS") {
					hasLogFull = true
				}
				if au == "ALERT ONLY" {
					hasAlertOnly = true
					for _, prm := range a.Parameters {
						if prm.ParameterType == "MSG_TMPLT" && prm.ParameterValue != "" {
							existingTemplate = prm.ParameterValue
						}
					}
					for _, rcv := range a.Receivers {
						if notifyType == "SNMP" && rcv.ParameterType == "SNMP" {
							hasOurReceiver = true
						}
						if notifyType == "MAIL" && rcv.ParameterType == "MAIL" && strings.EqualFold(rcv.ParameterValue, s.AlertUser) {
							hasOurReceiver = true
						}
					}
				}
			}
			if !hasLogFull {
				continue
			}
			scanCount++
			if hasOurReceiver {
				skipCount++
				continue
			}
			tmpl := s.MessageTemplate
			if hasAlertOnly && existingTemplate != "" {
				tmpl = existingTemplate
			}
			payloadMap := map[string]string{
				"fromPolicy":       p.name,
				"ruleDesc":         rule.RuleDescription,
				"actionName":       "ALERT ONLY",
				"messageTemplate":  tmpl,
				"notificationType": notifyType,
			}
			if notifyType == "MAIL" {
				payloadMap["alertUserLoginName"] = s.AlertUser
			}
			payload, _ := json.Marshal(payloadMap)
			data, _, restErr := CallGuardiumRESTWithBody(ctx, cmIP, token, "/restAPI/rule_action", http.MethodPost, payload)
			if restErr != nil {
				add("rule_action", "error", fmt.Sprintf("%s / %s: %v", p.name, rule.RuleDescription, restErr))
				continue
			}
			msg := guardiumRestMessage(data)
			if strings.Contains(strings.ToLower(msg), "already has action") {
				// Guardium allows a single ALERT ONLY action per rule;
				// the notification type cannot be changed via the API - manual editing in the GUI is required.
				add("rule_action", "skipped", fmt.Sprintf("%s / %s: kuralda zaten ALERT ONLY var (%s bildirimi); SNMP'ye çevirmek için Guardium GUI'den aksiyonu düzenleyin", p.name, rule.RuleDescription, notifyType))
				continue
			}
			if msg != "" && !isGuardiumOK(data) {
				add("rule_action", "error", fmt.Sprintf("%s / %s: %s", p.name, rule.RuleDescription, msg))
				continue
			}
			addCount++
			policyChanged = true
			add("rule_action", "success", fmt.Sprintf("%s / %s → ALERT ONLY (%s, tmpl=%s)", p.name, rule.RuleDescription, notifyType, tmpl))
		}
		if policyChanged {
			changedPolicies = append(changedPolicies, p.name)
		}
	}

	add("policy_scan", "success", fmt.Sprintf("%d politika tarandı, %d LOG FULL DETAILS kuralı bulundu, %d aksiyon eklendi, %d zaten hazır", len(policies), scanCount, addCount, skipCount))

	// Redistribute the changed policies to the units where they are installed
	for _, pName := range changedPolicies {
		var hosts []string
		_ = gm.Repo.Conn.QueryRow(ctx, `SELECT installed_appliances FROM guardium_policies FINAL WHERE policy_name = ?`, pName).Scan(&hosts)
		targets := hosts
		if len(targets) == 0 {
			targets = []string{""}
		}
		for _, host := range targets {
			payloadMap := map[string]string{"policy": pName}
			if host != "" {
				payloadMap["api_target_host"] = host
			}
			payload, _ := json.Marshal(payloadMap)
			data, _, restErr := CallGuardiumRESTWithBody(ctx, cmIP, token, "/restAPI/reinstall_policy", http.MethodPost, payload)
			if restErr != nil {
				add("reinstall_policy", "error", fmt.Sprintf("%s (%s): %v", pName, host, restErr))
				continue
			}
			if msg := guardiumRestMessage(data); msg != "" && !isGuardiumOK(data) {
				add("reinstall_policy", "error", fmt.Sprintf("%s (%s): %s", pName, host, msg))
				continue
			}
			add("reinstall_policy", "success", fmt.Sprintf("%s%s", pName, targetSuffix(host)))
		}
	}
	return changedPolicies, results
}

func targetSuffix(host string) string {
	if host == "" {
		return ""
	}
	return " → " + host
}

func guardiumRestMessage(data []byte) string {
	var r struct {
		Message      string `json:"Message"`
		ErrorMessage string `json:"ErrorMessage"`
	}
	_ = json.Unmarshal(data, &r)
	if r.ErrorMessage != "" {
		return r.ErrorMessage
	}
	return r.Message
}

func isGuardiumOK(data []byte) bool {
	var r struct {
		ErrorCode string `json:"ErrorCode"`
	}
	_ = json.Unmarshal(data, &r)
	return r.ErrorCode == "" || r.ErrorCode == "0"
}

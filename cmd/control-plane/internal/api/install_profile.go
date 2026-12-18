// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/recovery"
	"github.com/qubesight/control-plane/internal/tlsmgr"
	"golang.org/x/crypto/ssh"
)

// Installation settings (system_settings 'install_profile'). The installation's ports, listen address, time zone, components, server address and virtual
// IP used to live only in .env; on return from a disaster the wizard asked for them again (which also violated the "settings live in PostgreSQL" rule).
// At the end of every successful install / re-run, install.sh writes this server's settings (control-plane -set-install-profile, JSON from
// standard input; contains no secrets). The record enters the settings backup on its own; "Test the backup" (-disaster-restore --check --describe) and
// install.sh --restore-from (-disaster-restore --plan) read it from the backup.
//
// In a cluster PostgreSQL is shared: the record keeps a separate entry (by address) for every server installed with the install script. When writing, the entries of
// servers no longer in the cluster are dropped (on a single server only itself remains; the entry of an old server that moved to another machine does not accumulate).

const settingInstallProfile = "install_profile"

// InstallPorts are the ports the installation opens on the host.
type InstallPorts struct {
	UI               int `json:"ui"`
	API              int `json:"api"`
	Syslog           int `json:"syslog"`
	Kafka            int `json:"kafka"`
	SNMP             int `json:"snmp"`
	ClickHouseHTTP   int `json:"clickhouse_http"`
	ClickHouseNative int `json:"clickhouse_native"`
}

// InstallProfile is the installation settings of a server installed with the install script (contains no secrets).
type InstallProfile struct {
	Address    string       `json:"address"` // the server's IPv4 address (entries are separated by it)
	Hostname   string       `json:"hostname,omitempty"`
	PublicHost string       `json:"public_host"` // the name/IP that log senders reach (QUBESIGHT_PUBLIC_HOST)
	BindPublic string       `json:"bind_public"` // BIND_PUBLIC
	Ports      InstallPorts `json:"ports"`
	Timezone   string       `json:"timezone,omitempty"`
	Profiles   []string     `json:"profiles"`      // COMPOSE_PROFILES (restore, updater, minio ...)
	VIP        string       `json:"vip,omitempty"` // log ingest virtual IP: address/prefix
	TLS        string       `json:"tls,omitempty"` // on | off (GATEWAY_TLS)
	InstallDir string       `json:"install_dir,omitempty"`
	Version    string       `json:"version,omitempty"`
	// Tuning: the server's tuned resource limits and data settings (.env keys, see install_profile_tuning.go); written when rejoining the cluster.
	Tuning    map[string]string `json:"tuning,omitempty"`
	UpdatedAt time.Time         `json:"updated_at"`
}

// wizardLayoutPorts: the ports published by a cluster node installed with the wizard (clusternode/render.go: front door 3000, API 8085, syslog 5140,
// Kafka 9092, SNMP 162/udp; ClickHouse is not opened to the host, the installation defaults are written).
var wizardLayoutPorts = InstallPorts{UI: 3000, API: 8085, Syslog: 5140, Kafka: 9092, SNMP: 162, ClickHouseHTTP: 8123, ClickHouseNative: 9002}

// installProfileSet is the record's value: one entry per server installed with the install script.
type installProfileSet struct {
	Servers []InstallProfile `json:"servers"`
}

var (
	profileHostRE    = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,253}$`)
	profileNameRE    = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)
	profileTZRE      = regexp.MustCompile(`^[A-Za-z0-9_/+-]{1,64}$`)
	profileProfileRE = regexp.MustCompile(`^[a-z0-9_-]{1,32}$`)
	profileVersionRE = regexp.MustCompile(`^[A-Za-z0-9._+-]{1,64}$`)
)

func validIPv4(s string) bool {
	ip := net.ParseIP(s)
	return ip != nil && ip.To4() != nil && strings.Count(s, ".") == 3
}

// validVIP: a.b.c.d or a.b.c.d/prefix (8-30); the same rule as install.sh --vip.
func validVIP(s string) bool {
	addr, prefix, has := strings.Cut(s, "/")
	if !validIPv4(addr) {
		return false
	}
	if !has {
		return true
	}
	n, err := strconv.Atoi(prefix)
	return err == nil && n >= 8 && n <= 30 && strconv.Itoa(n) == prefix
}

// Validate checks and simplifies the record. The values can be written back to .env (install.sh) and to the wizard's fields: only safe forms.
func (p *InstallProfile) Validate() error {
	p.Address, p.Hostname, p.PublicHost = strings.TrimSpace(p.Address), strings.TrimSpace(p.Hostname), strings.TrimSpace(p.PublicHost)
	p.BindPublic, p.Timezone, p.VIP, p.TLS = strings.TrimSpace(p.BindPublic), strings.TrimSpace(p.Timezone), strings.TrimSpace(p.VIP), strings.TrimSpace(p.TLS)
	if p.Address == "" && p.Hostname == "" {
		return errors.New("address ya da hostname gerekli")
	}
	if p.Address != "" && !validIPv4(p.Address) {
		return fmt.Errorf("address bir IPv4 adresi olmalı: %q", p.Address)
	}
	if p.Hostname != "" && !profileNameRE.MatchString(p.Hostname) {
		return fmt.Errorf("hostname geçersiz: %q", p.Hostname)
	}
	if !profileHostRE.MatchString(p.PublicHost) {
		return fmt.Errorf("public_host geçersiz: %q", p.PublicHost)
	}
	if p.BindPublic == "" {
		p.BindPublic = "0.0.0.0"
	}
	if !validIPv4(p.BindPublic) {
		return fmt.Errorf("bind_public bir IPv4 adresi olmalı: %q", p.BindPublic)
	}
	for name, v := range map[string]int{"ui": p.Ports.UI, "api": p.Ports.API, "syslog": p.Ports.Syslog, "kafka": p.Ports.Kafka, "snmp": p.Ports.SNMP,
		"clickhouse_http": p.Ports.ClickHouseHTTP, "clickhouse_native": p.Ports.ClickHouseNative} {
		if v < 1 || v > 65535 {
			return fmt.Errorf("ports.%s 1-65535 arasında olmalı", name)
		}
	}
	if p.Timezone != "" && !profileTZRE.MatchString(p.Timezone) {
		return fmt.Errorf("timezone geçersiz: %q", p.Timezone)
	}
	if len(p.Profiles) > 16 {
		return errors.New("profiles en çok 16 öğe")
	}
	seen := map[string]bool{}
	var profiles []string
	for _, x := range p.Profiles {
		x = strings.TrimSpace(x)
		if x == "" || seen[x] {
			continue
		}
		if !profileProfileRE.MatchString(x) {
			return fmt.Errorf("profil adı geçersiz: %q", x)
		}
		seen[x] = true
		profiles = append(profiles, x)
	}
	sort.Strings(profiles)
	p.Profiles = profiles
	if p.VIP != "" && !validVIP(p.VIP) {
		return fmt.Errorf("vip a.b.c.d[/8-30] olmalı: %q", p.VIP)
	}
	if p.TLS != "" && p.TLS != "on" && p.TLS != "off" {
		return fmt.Errorf("tls on ya da off olmalı: %q", p.TLS)
	}
	if p.InstallDir != "" && (!strings.HasPrefix(p.InstallDir, "/") || len(p.InstallDir) > 1024 || strings.ContainsAny(p.InstallDir, "\x00\n\r\t")) {
		return fmt.Errorf("install_dir mutlak bir yol olmalı: %q", p.InstallDir)
	}
	if p.Version != "" && !profileVersionRE.MatchString(p.Version) {
		return fmt.Errorf("version geçersiz: %q", p.Version)
	}
	return p.validateTuning()
}

// HasProfile is whether the compose profile is on.
func (p *InstallProfile) HasProfile(name string) bool {
	for _, x := range p.Profiles {
		if x == name {
			return true
		}
	}
	return false
}

// sameServer: are two entries the same server (address; name if there is no address).
func (p *InstallProfile) sameServer(o *InstallProfile) bool {
	if p.Address != "" || o.Address != "" {
		return p.Address == o.Address
	}
	return p.Hostname == o.Hostname
}

func parseInstallProfiles(raw []byte) []InstallProfile {
	var set installProfileSet
	if json.Unmarshal(raw, &set) != nil {
		return nil
	}
	var out []InstallProfile
	for _, p := range set.Servers {
		if p.Validate() == nil {
			out = append(out, p)
		}
	}
	return out
}

// SaveInstallProfile writes this server's installation settings (in place of the same server's old entry). Entries of servers not in the cluster
// are dropped. Returns the number of servers in the record.
func SaveInstallProfile(ctx context.Context, db *sql.DB, p InstallProfile) (int, error) {
	if db == nil {
		return 0, errNoDB
	}
	if err := p.Validate(); err != nil {
		return 0, err
	}
	if p.UpdatedAt.IsZero() {
		p.UpdatedAt = time.Now().UTC()
	}
	members := map[string]bool{}
	if spec, ok, err := loadClusterSpec(ctx, db); err != nil {
		return 0, fmt.Errorf("küme tanımı okunamadı: %w", err)
	} else if ok && spec != nil {
		members = clusterMemberAddresses(spec)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback() //nolint:errcheck // Commit'ten sonra etkisizdir
	var raw []byte
	if err := tx.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1 FOR UPDATE`, settingInstallProfile).Scan(&raw); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	set := installProfileSet{Servers: []InstallProfile{p}}
	for _, o := range parseInstallProfiles(raw) {
		if !o.sameServer(&p) && o.Address != "" && members[o.Address] {
			set.Servers = append(set.Servers, o)
		}
	}
	sort.Slice(set.Servers, func(i, j int) bool {
		return set.Servers[i].Address+set.Servers[i].Hostname < set.Servers[j].Address+set.Servers[j].Hostname
	})
	b, err := json.Marshal(set)
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, settingInstallProfile, string(b)); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return len(set.Servers), nil
}

// PickInstallProfile picks this server's entry from the entries in the backup: the address of its place in the cluster, one of the server's own addresses, the single entry,
// or (on return to a new machine) the most recently written.
func PickInstallProfile(list []InstallProfile, hostAddrs []string, nodeAddr string) *InstallProfile {
	if len(list) == 0 {
		return nil
	}
	for i := range list {
		if nodeAddr != "" && list[i].Address == nodeAddr {
			return &list[i]
		}
	}
	for _, a := range hostAddrs {
		for i := range list {
			if list[i].Address != "" && list[i].Address == strings.TrimSpace(a) {
				return &list[i]
			}
		}
	}
	best := 0
	for i := range list {
		if list[i].UpdatedAt.After(list[best].UpdatedAt) {
			best = i
		}
	}
	return &list[best]
}

// RestoreSettings are those of the installation settings in the backup that can be applied to this server (empty field: not applied, the installation uses its own value).
// The wizard fills the Network and Components steps with them (on return to its place in a cluster the steps are skipped, the values are shown read-only); install.sh
// --restore-from writes them to .env for options the user did not give.
type RestoreSettings struct {
	PublicHost string        `json:"public_host,omitempty"`
	BindPublic string        `json:"bind_public,omitempty"`
	Ports      *InstallPorts `json:"ports,omitempty"`
	Timezone   string        `json:"timezone,omitempty"`
	// Restore: the Guardium archive restore component (compose profile restore). The local MinIO is not carried over: the locked store setting comes from the backup and an empty MinIO on the new
	// server does not replace the one at the source.
	Restore *bool  `json:"restore,omitempty"`
	VIP     string `json:"vip,omitempty"`
	TLS     string `json:"tls,omitempty"`
}

// restoreSettingsFor: the address of a server returning to its place in the cluster (first/rejoin) is the same as at the source, and the server name is valid too. When returning as a single server
// to another machine, the old IP address is not written if it is not this server's (the DNS name is kept). The virtual IP is in the cluster definition in a cluster (the cluster job
// sets it up); it is carried only on a single-server return (install.sh separately checks that it is in this server's subnet).
func restoreSettingsFor(p *InstallProfile, plan RestorePlan, hostAddrs []string) RestoreSettings {
	var s RestoreSettings
	samePlace := plan.Mode == "first" || plan.Mode == "rejoin"
	if samePlace && plan.Layout == "wizard" {
		// A node installed with the wizard (/opt/qubesight-node): its ports are those of the cluster node template (clusternode/render.go), it has no install script
		// entry; the server address is its address in the cluster.
		ports := wizardLayoutPorts
		s.PublicHost, s.BindPublic, s.Ports, s.TLS = plan.Address, "0.0.0.0", &ports, "on"
		if p != nil {
			s.Timezone = p.Timezone
		}
		return s
	}
	if p == nil {
		if samePlace {
			s.PublicHost = plan.Address
		}
		return s
	}
	mine := map[string]bool{}
	for _, a := range hostAddrs {
		mine[strings.TrimSpace(a)] = true
	}
	switch {
	case samePlace, !validIPv4(p.PublicHost), mine[p.PublicHost]:
		s.PublicHost = p.PublicHost
	case p.Address != "" && mine[p.Address]:
		s.PublicHost = p.Address
	}
	if samePlace && s.PublicHost == "" {
		s.PublicHost = plan.Address
	}
	ports := p.Ports
	s.Ports, s.Timezone, s.TLS = &ports, p.Timezone, p.TLS
	// Listen address: all addresses, this machine only, one of this server's addresses, or return to its place in the cluster (the same address). On return to another
	// machine the source's own IP is not written: services could not bind to that address ("cannot assign requested address"); the installation
	// default remains. install.sh (apply_restore_profile) does the same check separately.
	switch bp := strings.TrimSpace(p.BindPublic); {
	case bp == "":
	case samePlace, bp == "0.0.0.0", bp == "127.0.0.1", mine[bp]:
		s.BindPublic = bp
	}
	restore := p.HasProfile("restore")
	s.Restore = &restore
	if plan.Mode != "first" && plan.Mode != "rejoin" {
		s.VIP = p.VIP
	}
	return s
}

// EnvLines are the settings as lines install.sh reads (QS_PROFILE_<KEY>=value; the values have passed Validate).
func (s RestoreSettings) EnvLines() []string {
	var out []string
	add := func(k, v string) {
		if v != "" {
			out = append(out, "QS_PROFILE_"+k+"="+v)
		}
	}
	add("QUBESIGHT_PUBLIC_HOST", s.PublicHost)
	add("BIND_PUBLIC", s.BindPublic)
	if s.Ports != nil {
		for _, kv := range []struct {
			k string
			v int
		}{{"UI_PORT", s.Ports.UI}, {"API_PORT", s.Ports.API}, {"SYSLOG_PORT", s.Ports.Syslog}, {"KAFKA_PORT", s.Ports.Kafka}, {"SNMP_TRAP_PORT", s.Ports.SNMP},
			{"CLICKHOUSE_HTTP_PORT", s.Ports.ClickHouseHTTP}, {"CLICKHOUSE_NATIVE_PORT", s.Ports.ClickHouseNative}} {
			if kv.v > 0 {
				add(kv.k, strconv.Itoa(kv.v))
			}
		}
	}
	add("TZ", s.Timezone)
	if s.Restore != nil {
		add("RESTORE", map[bool]string{true: "on", false: "off"}[*s.Restore])
	}
	add("QUBESIGHT_INGEST_VIP", s.VIP)
	add("GATEWAY_TLS", s.TLS)
	return out
}

// BackupDescription is what "Test the backup" (and --plan) reads from the backup: this server's place in the cluster, installation settings, source version and schema.
type BackupDescription struct {
	Cluster        RestorePlan     `json:"cluster"`
	Profile        *InstallProfile `json:"install_profile,omitempty"`
	Settings       RestoreSettings `json:"settings"`
	SourceVersion  string          `json:"source_version,omitempty"`
	SourceSchema   int             `json:"source_schema"`
	KnownSchema    int             `json:"known_schema"`
	GUIFingerprint string          `json:"gui_fingerprint,omitempty"` // cluster GUI certificate (the record in the backup)
	GUICertOrigin  string          `json:"gui_cert_origin,omitempty"` // the original source of that certificate (custom | self-signed | installer | cluster)
	// GUICertServed: after the return, will this server's front door serve the GUI certificate in the backup (GUIFingerprint). On rejoining the cluster it serves it
	// (the cluster syncs). On a single server / first node only a corporate (custom) certificate or a product certificate whose root is not in the backup is installed; if the root
	// is returning too, the product certificate is not installed and the front door continues with its own certificate (installRestoredGUICert). If it does not serve it, the installation reports
	// as the fingerprint what the front door actually serves.
	GUICertServed bool `json:"gui_cert_served,omitempty"`
	// SchemaError: if the data will return from the backup (single server or the first node of a cluster) and the backup's schema is newer than this build, the restore is rejected.
	// On rejoining the cluster the data comes from the cluster and the node is installed with the cluster's version: the check does not apply.
	SchemaError     string `json:"schema_error,omitempty"`
	RequiredVersion string `json:"required_version,omitempty"`
	// ProductKeyFingerprint / ProductKeyComment (SEC-02 #12): on return to its place in a cluster (first | rejoin) the installation adds the product SSH public key in the backup to the root account
	// only if the operator confirms the fingerprint. The wizard asks for the confirmation before installation with this fingerprint (ssh-keygen -lf
	// format, "SHA256:...") and passes it to install.sh as --trust-backup-ssh-key. Empty if it is not a single-line OpenSSH key without options.
	ProductKeyFingerprint string `json:"product_key_fingerprint,omitempty"`
	ProductKeyComment     string `json:"product_key_comment,omitempty"`
}

// DescribeBackup summarizes the backup read, for this server. alive: does the PostgreSQL (Patroni) of the full node respond in a cluster that has a leader.
func DescribeBackup(bc *BackupCluster, hostAddrs []string, alive func(clusterSpecNode) bool, guard recovery.SchemaGuard) BackupDescription {
	plan := PlanRestore(bc, hostAddrs, alive)
	d := BackupDescription{Cluster: plan, KnownSchema: guard.Known, SourceVersion: guard.SourceVersion}
	if bc == nil {
		d.Settings = restoreSettingsFor(nil, plan, hostAddrs)
		return d
	}
	d.Profile = PickInstallProfile(bc.Profiles, hostAddrs, plan.Address)
	d.Settings = restoreSettingsFor(d.Profile, plan, hostAddrs)
	d.SourceSchema = recovery.MaxMigration(bc.Manifest)
	d.SourceVersion = recovery.SourceVersionOf(bc.Manifest, guard.SourceVersion)
	d.GUIFingerprint, d.GUICertOrigin = bc.GUIFingerprint, bc.GUICertOrigin
	d.GUICertServed = restoredGUICertServed(bc, plan.Mode)
	if plan.Mode == "first" || plan.Mode == "rejoin" {
		d.ProductKeyFingerprint, d.ProductKeyComment = productKeyFingerprint(bc.PublicKey)
	}
	if plan.Mode != "rejoin" {
		var tooNew *recovery.SchemaTooNewError
		if err := recovery.CheckSchema(bc.Manifest, guard); errors.As(err, &tooNew) {
			d.SchemaError, d.RequiredVersion = err.Error(), tooNew.Version
		}
	}
	return d
}

// productKeyFingerprint: the SHA256 fingerprint and comment of the product SSH public key in the backup (shown for confirmation). Only a single-line key without an option
// prefix (command=, from=...) is accepted (install.sh does not add anything else either); control characters in the comment are dropped.
func productKeyFingerprint(line string) (string, string) {
	if line == "" || strings.ContainsAny(line, "\r\n") {
		return "", ""
	}
	key, comment, options, rest, err := ssh.ParseAuthorizedKey([]byte(line))
	if err != nil || len(options) > 0 || len(rest) > 0 {
		return "", ""
	}
	comment = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, comment)
	return ssh.FingerprintSHA256(key), comment
}

// restoredGUICertServed: is the GUI certificate in the backup served on this server's front door after the return (the decision of installRestoredGUICert:
// the product certificate is not installed if its root is also returning from the backup).
func restoredGUICertServed(bc *BackupCluster, mode string) bool {
	if bc == nil || bc.GUIFingerprint == "" {
		return false
	}
	if mode == "rejoin" {
		return true
	}
	return bc.GUICertOrigin == tlsmgr.SourceCustom || !bc.HasGUICA
}

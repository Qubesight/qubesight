// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package ingestallow is the source IP allow list of the log ingestion endpoints (Vector syslog TCP 5140, SNMP trap UDP 162).
//
// There is no authentication on these endpoints: any machine on the network could write a fake audit event. While the allow list is "enforce" only events coming from
// the addresses in the list (a single IP or a CIDR) are accepted; the others are dropped and counted by source address (ingest_source_seen).
//
// The setting is in the PostgreSQL system_settings record 'ingest_source_allowlist'; the control-plane produces the Vector configuration from it, the SNMP
// listener in the worker reads the same record. The default is "off" (backward compatibility); while "off" the Assurance screens show an explicit warning.
//
// QubeSight's own internal forwarding (the lines the SNMP listener forwards to Vector, reprocessing from quarantine) comes to Vector from the container network and
// the source address changes at every restart; these lines are recognized not by address but by the internal forwarding token in PostgreSQL (the "QSINT:<token> " prefix).
package ingestallow

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sort"
	"strings"
	"time"
)

const (
	// SettingKey is the PostgreSQL system_settings key.
	SettingKey = "ingest_source_allowlist"
	// TokenKey is the system_settings key of the internal forwarding token.
	TokenKey = "ingest_internal_token"

	ModeOff     = "off"
	ModeEnforce = "enforce"

	// MaxEntries is the maximum number of entries in the list (one condition per entry is written into the Vector configuration).
	MaxEntries = 512
	// MaxNote is the maximum number of characters of the description note.
	MaxNote = 200

	// InternalPrefix is the prefix of internal forwarding lines: "QSINT:" + 64 hexadecimal characters + a space.
	InternalPrefix = "QSINT:"

	TransportSyslog = "syslog"
	TransportSNMP   = "snmp"
)

// Entry is a single entry in the allow list.
type Entry struct {
	CIDR    string    `json:"cidr"` // a single address ("10.1.2.3") or a network ("192.0.2.0/24")
	Note    string    `json:"note"`
	AddedBy string    `json:"added_by"`
	AddedAt time.Time `json:"added_at"`
}

// Setting is the allow list setting.
type Setting struct {
	Mode      string     `json:"mode"` // off | enforce
	Entries   []Entry    `json:"entries"`
	UpdatedBy string     `json:"updated_by,omitempty"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
}

// Default is the setting in effect when there is no record (off, empty list).
func Default() Setting { return Setting{Mode: ModeOff, Entries: []Entry{}} }

// Enforcing says that the list is applied.
func (s Setting) Enforcing() bool { return s.Mode == ModeEnforce }

// NormalizeCIDR validates the address the user typed and reduces it to a single form: a single address "10.1.2.3" (shortened notation for IPv6), a network "192.0.2.0/24".
// A CIDR that is not a network address ("192.0.2.5/24") is rejected: the user most likely meant the single address and silently opening the whole network would be wrong.
// "0.0.0.0/0" and "::/0" are rejected (a list open to everyone is the same as no list).
func NormalizeCIDR(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", errors.New("adres boş olamaz")
	}
	if strings.Contains(s, "/") {
		ip, n, err := net.ParseCIDR(s)
		if err != nil {
			return "", fmt.Errorf("%q geçerli bir adres ya da CIDR değil (ör. 192.0.2.0/24 ya da 10.1.2.3)", raw)
		}
		ones, bits := n.Mask.Size()
		if ones == 0 {
			return "", fmt.Errorf("%q her adresi kapsar; izin listesi ancak belirli kaynakları açabilir", raw)
		}
		if v4 := ip.To4(); v4 != nil && bits == 32 {
			ip = v4
		}
		if !ip.Equal(n.IP) {
			return "", fmt.Errorf("%q bir ağ adresi değil: tek adres için %s, bütün ağ için %s yazın", raw, ip.String(), n.String())
		}
		if ones == bits {
			return n.IP.String(), nil
		}
		return n.String(), nil
	}
	ip := net.ParseIP(s)
	if ip == nil {
		return "", fmt.Errorf("%q geçerli bir adres ya da CIDR değil (ör. 192.0.2.0/24 ya da 10.1.2.3)", raw)
	}
	if v4 := ip.To4(); v4 != nil {
		return v4.String(), nil
	}
	return ip.String(), nil
}

// CIDRForm always returns a normalized entry in network form ("10.1.2.3" -> "10.1.2.3/32"): Vector's ip_cidr_contains function wants a CIDR.
func CIDRForm(normalized string) string {
	if strings.Contains(normalized, "/") {
		return normalized
	}
	if ip := net.ParseIP(normalized); ip != nil && ip.To4() == nil {
		return normalized + "/128"
	}
	return normalized + "/32"
}

// Normalize validates the entries and reduces them to a single form (in place). The error message is shown to the user.
func (s *Setting) Normalize() error {
	switch s.Mode {
	case "":
		s.Mode = ModeOff
	case ModeOff, ModeEnforce:
	default:
		return fmt.Errorf("geçersiz mod %q (off ya da enforce olmalı)", s.Mode)
	}
	if len(s.Entries) > MaxEntries {
		return fmt.Errorf("izin listesi en çok %d kayıt içerebilir", MaxEntries)
	}
	seen := map[string]bool{}
	out := make([]Entry, 0, len(s.Entries))
	for _, e := range s.Entries {
		c, err := NormalizeCIDR(e.CIDR)
		if err != nil {
			return err
		}
		if seen[c] {
			return fmt.Errorf("%s listede birden çok kez var", c)
		}
		seen[c] = true
		e.CIDR = c
		e.Note = strings.TrimSpace(e.Note)
		if len([]rune(e.Note)) > MaxNote {
			return fmt.Errorf("%s için not en çok %d karakter olabilir", c, MaxNote)
		}
		out = append(out, e)
	}
	s.Entries = out
	return nil
}

// Matcher says whether an address falls into an entry in the list.
type Matcher struct {
	nets []*net.IPNet
}

// NewMatcher builds a matcher from the entries; invalid entries are skipped (entries that have passed Normalize are always valid).
func NewMatcher(entries []Entry) *Matcher {
	m := &Matcher{}
	for _, e := range entries {
		c, err := NormalizeCIDR(e.CIDR)
		if err != nil {
			continue
		}
		if _, n, err := net.ParseCIDR(CIDRForm(c)); err == nil {
			m.nets = append(m.nets, n)
		}
	}
	return m
}

// Contains returns true if the address falls into a network in the list (IPv4-mapped IPv6 addresses count as IPv4).
func (m *Matcher) Contains(ip net.IP) bool {
	if m == nil || ip == nil {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	for _, n := range m.nets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// ContainsString checks a text address (without a port); an address that cannot be parsed does not match.
func (m *Matcher) ContainsString(addr string) bool {
	return m.Contains(net.ParseIP(strings.TrimSpace(addr)))
}

// CoveredBy returns the first entry that covers the address ("" = not covered).
func CoveredBy(entries []Entry, addr string) string {
	ip := net.ParseIP(strings.TrimSpace(addr))
	if ip == nil {
		return ""
	}
	for _, e := range entries {
		if NewMatcher([]Entry{e}).Contains(ip) {
			return e.CIDR
		}
	}
	return ""
}

// VectorCIDRs is the ordered, CIDR-form list to be written into the Vector configuration (only entries that have passed Normalize).
func VectorCIDRs(entries []Entry) []string {
	var out []string
	seen := map[string]bool{}
	for _, e := range entries {
		c, err := NormalizeCIDR(e.CIDR)
		if err != nil {
			continue
		}
		c = CIDRForm(c)
		if !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	sort.Strings(out)
	return out
}

// Fingerprint is the digest of the gate (mode, list, internal forwarding token) that is processed into the Vector configuration: "off" (the default configuration in the repository: no token),
// "off-<16 hex>" or "enforce-<16 hex>". The mark in the configuration file is compared with this; if different (the list changed on another node,
// the file was left over from an old version) the configuration is regenerated.
func Fingerprint(s Setting, token string) string {
	if !s.Enforcing() && token == "" {
		return ModeOff
	}
	h := sha256.New()
	h.Write([]byte(token))
	mode := ModeOff
	if s.Enforcing() {
		mode = ModeEnforce
		for _, c := range VectorCIDRs(s.Entries) {
			h.Write([]byte{0})
			h.Write([]byte(c))
		}
	}
	return mode + "-" + hex.EncodeToString(h.Sum(nil))[:16]
}

// ValidToken checks the form of the internal forwarding token (64 lowercase hexadecimal characters): the token is embedded as text in the Vector configuration.
func ValidToken(t string) bool {
	if len(t) != 64 {
		return false
	}
	for _, c := range t {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// PrefixLine adds the token prefix to an internal forwarding line; if there is no token the line returns as it is.
func PrefixLine(token, line string) string {
	if !ValidToken(token) {
		return line
	}
	return InternalPrefix + token + " " + line
}

// ---- PostgreSQL ----

// Load reads the setting; if there is no record the default (off) is returned.
func Load(ctx context.Context, db *sql.DB) (Setting, error) {
	if db == nil {
		return Default(), errors.New("ayar veritabanı (PostgreSQL) bağlı değil")
	}
	var raw []byte
	err := db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, SettingKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return Default(), nil
	}
	if err != nil {
		return Default(), err
	}
	s := Default()
	if err := json.Unmarshal(raw, &s); err != nil {
		return Default(), fmt.Errorf("izin listesi kaydı okunamadı: %w", err)
	}
	if s.Entries == nil {
		s.Entries = []Entry{}
	}
	if s.Mode != ModeEnforce {
		s.Mode = ModeOff
	}
	return s, nil
}

// Save writes the setting (must have been Normalized beforehand).
func Save(ctx context.Context, db *sql.DB, s Setting) error {
	if db == nil {
		return errors.New("ayar veritabanı (PostgreSQL) bağlı değil")
	}
	if s.Entries == nil {
		s.Entries = []Entry{}
	}
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, SettingKey, string(b))
	return err
}

// EnvKey is the first allow list the installation writes (QUBESIGHT_INGEST_ALLOWLIST; comma-separated addresses/networks or "off").
const EnvKey = "QUBESIGHT_INGEST_ALLOWLIST"

// seedNote is the note of the line the installation adds; it is written in the language of the installation (it is a stored text; in an English installation a Turkish note appeared,
// 2.0.108).
func seedNote(getenv func(string) string) string {
	if strings.EqualFold(strings.TrimSpace(getenv("QUBESIGHT_DEFAULT_LANGUAGE")), "en") {
		return "install: server network"
	}
	return "kurulum: sunucunun ağı"
}

// SeedFromEnv: if the allow list setting has never been saved (a new installation) it starts the list as enabled ("enforce") with the networks the installation wrote. If the variable is empty or
// "off", or if the setting already exists (even if saved as off) it does nothing: the behavior of existing installations does not change.
// seeded=true: this call wrote the setting.
func SeedFromEnv(ctx context.Context, db *sql.DB, getenv func(string) string) (seeded bool, err error) {
	raw := strings.TrimSpace(getenv(EnvKey))
	if db == nil || raw == "" || strings.EqualFold(raw, ModeOff) {
		return false, nil
	}
	now := time.Now().UTC()
	s := Setting{Mode: ModeEnforce, UpdatedBy: "install", UpdatedAt: &now}
	note := seedNote(getenv)
	for _, c := range strings.Split(raw, ",") {
		if c = strings.TrimSpace(c); c != "" {
			s.Entries = append(s.Entries, Entry{CIDR: c, Note: note, AddedBy: "install", AddedAt: now})
		}
	}
	if len(s.Entries) == 0 {
		return false, nil
	}
	if err := s.Normalize(); err != nil {
		return false, fmt.Errorf("%s geçersiz: %w", EnvKey, err)
	}
	b, err := json.Marshal(s)
	if err != nil {
		return false, err
	}
	res, err := db.ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW()) ON CONFLICT (key) DO NOTHING`, SettingKey, string(b))
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// InternalToken reads the internal forwarding token ("" = none yet).
func InternalToken(ctx context.Context, db *sql.DB) (string, error) {
	if db == nil {
		return "", errors.New("ayar veritabanı (PostgreSQL) bağlı değil")
	}
	var raw []byte
	err := db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, TokenKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var t string
	if json.Unmarshal(raw, &t) != nil || !ValidToken(t) {
		return "", nil
	}
	return t, nil
}

// EnsureInternalToken produces the token if there is none (control-planes that start concurrently in a cluster see the same value: ON CONFLICT DO NOTHING) and returns it.
func EnsureInternalToken(ctx context.Context, db *sql.DB) (string, error) {
	if t, err := InternalToken(ctx, db); err != nil || t != "" {
		return t, err
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	v, _ := json.Marshal(hex.EncodeToString(b))
	if _, err := db.ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW()) ON CONFLICT (key) DO NOTHING`, TokenKey, string(v)); err != nil {
		return "", err
	}
	return InternalToken(ctx, db)
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package tlsmgr

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ErrInvalid is returned (with the Report that explains it) when a certificate or key fails validation.
var ErrInvalid = errors.New("the certificate or key is not acceptable")

// ErrNoPrevious is returned by Rollback when there is nothing to go back to.
var ErrNoPrevious = errors.New("there is no previous certificate")

// keepVersions is how many stored versions besides the active and the previous one are kept.
const keepVersions = 3

// Config configures a Manager.
type Config struct {
	// Dir holds the persistent state (read-write). Empty keeps everything in memory (tests, read-only roots).
	Dir string
	// SeedDir may contain server.crt and server.key that are imported when nothing has been activated yet (the
	// certificate the browser installer already showed the administrator, or one placed there by the customer). A "source" file
	// containing "cluster" marks the seed as the HA cluster's certificate (a new node's gateway starts with it, see clusternode).
	SeedDir string
	// Hosts are the names a generated self-signed certificate covers (besides localhost, 127.0.0.1 and ::1).
	Hosts []string
	Now   func() time.Time
	Logf  func(format string, args ...any)
}

type version struct {
	id   string
	info Info
	cert *tls.Certificate
	pem  []byte // the chain as served
	// dns is the DNS-only companion of a product-CA certificate (dnsleaf.go), served to clients that send a DNS server
	// name; nil when there is none. dnsPEM is its chain.
	dns    *tls.Certificate
	dnsPEM []byte
}

type state struct {
	Version  int    `json:"version"`
	Active   string `json:"active"`
	Previous string `json:"previous,omitempty"`
}

type versionMeta struct {
	ID        string    `json:"id"`
	Source    string    `json:"source"`
	AppliedAt time.Time `json:"applied_at"`
}

// Manager owns the gateway's TLS certificate. GetCertificate is safe for concurrent use and never blocks on writers.
type Manager struct {
	cfg        Config
	mu         sync.Mutex // serialises changes
	cur        atomic.Pointer[version]
	prev       *version
	persistent bool
}

// Status is the administrator's view of the certificate configuration.
type Status struct {
	Active     Info     `json:"active"`
	Previous   *Info    `json:"previous,omitempty"`
	Persistent bool     `json:"persistent"`
	Hosts      []string `json:"hosts"`
	PendingCSR *CSR     `json:"pending_csr,omitempty"`
	MinVersion string   `json:"min_tls_version"`
	// DNSLeaf is the DNS-only companion served to clients that send a DNS server name (SNI), when the active certificate has
	// one. DNSLeafSupported tells the control plane that this gateway accepts companions (POST /tls/dns-leaf).
	DNSLeaf          *Info `json:"dns_leaf,omitempty"`
	DNSLeafSupported bool  `json:"dns_leaf_supported"`
}

// New loads the stored certificate, or imports the seed, or generates a self-signed one.
func New(cfg Config) (*Manager, error) {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logf == nil {
		cfg.Logf = log.Printf
	}
	m := &Manager{cfg: cfg}
	if cfg.Dir != "" {
		if err := os.MkdirAll(filepath.Join(cfg.Dir, "v"), 0o700); err != nil {
			cfg.Logf("[tls] the state directory %s is not usable (%v): the certificate will not survive a restart", cfg.Dir, err)
		} else {
			m.persistent = true
		}
	}
	if m.persistent {
		m.load()
	}
	if m.cur.Load() == nil {
		if err := m.seed(); err != nil {
			cfg.Logf("[tls] the seed certificate was not used: %v", err)
		}
	}
	if m.cur.Load() == nil {
		if _, err := m.Regenerate(nil); err != nil {
			return nil, fmt.Errorf("could not generate a certificate: %w", err)
		}
	} else if v := m.cur.Load(); v.info.Source == SourceSelfSigned && v.info.SelfSigned && len(cfg.Hosts) > 0 && ourLeaf(v.cert) {
		// A name was added to GATEWAY_TLS_HOSTS (e.g. the cluster's virtual IP or its DNS name): the gateway's own self-signed certificate
		// is re-issued to cover it. The installer's certificate is kept as it is: the administrator already accepted it in the browser
		// during the installation, and swapping it right after the hand-over makes the browser reject the new connections (names can be
		// added later from Settings -> GUI certificate). A certificate the operator uploaded or brought, and the cluster-wide certificate
		// the control plane installed, are never replaced (the cluster certificate covers every node and the virtual IP).
		if !certCovers(v.cert, cfg.Hosts) {
			if _, err := m.Regenerate(nil); err != nil {
				cfg.Logf("[tls] the self-signed certificate does not cover %v and could not be re-issued: %v", cfg.Hosts, err)
			}
		}
	}
	// A self-signed certificate that expired (or is about to) while the gateway was stopped is replaced before the first
	// connection, not an hour later.
	m.RenewIfNeeded()
	return m, nil
}

func ourLeaf(c *tls.Certificate) bool {
	if c == nil || len(c.Certificate) == 0 {
		return false
	}
	leaf, err := x509.ParseCertificate(c.Certificate[0])
	return err == nil && isOurCertificate(leaf)
}

// certCovers reports whether the served leaf certificate is valid for every host name / IP.
func certCovers(c *tls.Certificate, hosts []string) bool {
	if c == nil || len(c.Certificate) == 0 {
		return false
	}
	leaf := c.Leaf
	if leaf == nil {
		var err error
		if leaf, err = x509.ParseCertificate(c.Certificate[0]); err != nil {
			return false
		}
	}
	for _, h := range hosts {
		if h = strings.TrimSpace(h); h != "" && leaf.VerifyHostname(h) != nil {
			return false
		}
	}
	return true
}

// ---- reading ----

// GetCertificate is the tls.Config callback: the certificate currently active. A client that names a DNS host in its
// ClientHello (SNI) gets the DNS-only companion of a product-CA certificate when there is one covering that name; a client
// that connects by IP address sends no server name and gets the full certificate (dnsleaf.go).
func (m *Manager) GetCertificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	v := m.cur.Load()
	if v == nil {
		return nil, errors.New("no certificate is active")
	}
	if d := v.dns; d != nil && d.Leaf != nil && hello != nil && hello.ServerName != "" && net.ParseIP(hello.ServerName) == nil {
		now := m.cfg.Now()
		if now.After(d.Leaf.NotBefore) && now.Before(d.Leaf.NotAfter) && d.Leaf.VerifyHostname(hello.ServerName) == nil {
			return d, nil
		}
	}
	return v.cert, nil
}

// SetDNSCompanion attaches the DNS-only companion (chain PEM, no key: it shares the active certificate's key) to the active
// certificate. It is checked against the active certificate (checkCompanion); the same companion again changes nothing.
func (m *Manager) SetDNSCompanion(chainPEM []byte) (Info, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cur := m.cur.Load()
	if cur == nil {
		return Info{}, errors.New("no certificate is active")
	}
	pair, err := checkCompanion(cur.cert, cur.pem, chainPEM, m.cfg.Now())
	if err != nil {
		return Info{}, err
	}
	info := companionInfo(pair, m.cfg.Now())
	if cur.dns != nil && bytes.Equal(cur.dns.Certificate[0], pair.Certificate[0]) {
		return info, nil
	}
	if m.persistent {
		if err := writeFileAtomic(filepath.Join(m.vdir(cur.id), "dns.pem"), chainPEM, 0o644); err != nil {
			m.cfg.Logf("[tls] could not store the DNS-only certificate (%v): it is served but will not survive a restart", err)
		}
	}
	nv := *cur
	nv.dns, nv.dnsPEM = pair, append([]byte{}, chainPEM...)
	m.cur.Store(&nv)
	m.cfg.Logf("[tls] DNS-only certificate %s served to clients that name %s", info.Fingerprint, strings.Join(info.DNSNames, ", "))
	return info, nil
}

func companionInfo(c *tls.Certificate, now time.Time) Info {
	certs := make([]*x509.Certificate, 0, len(c.Certificate))
	for _, der := range c.Certificate {
		if x, err := x509.ParseCertificate(der); err == nil {
			certs = append(certs, x)
		}
	}
	if len(certs) == 0 {
		return Info{}
	}
	return refresh(buildInfo(certs, now), now)
}

// TLSConfig is the server configuration for the gateway's public listeners (TLS 1.2 and up, HTTP/2 and HTTP/1.1).
// HTTP/2 matters for a self-signed certificate the user accepted in the browser: every request of a page shares one
// connection, so the browser checks the certificate once. Over HTTP/1.1 it opens a connection per parallel request and
// rejects some of those handshakes although the user accepted the warning ("Failed to fetch" at random).
func (m *Manager) TLSConfig() *tls.Config {
	return &tls.Config{GetCertificate: m.GetCertificate, MinVersion: tls.VersionTLS12, NextProtos: []string{"h2", "http/1.1"}}
}

// Status returns the active and previous certificate and the pending CSR (never key material).
func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := Status{Persistent: m.persistent, Hosts: append([]string{}, m.cfg.Hosts...), MinVersion: "TLS 1.2", DNSLeafSupported: true}
	if v := m.cur.Load(); v != nil {
		st.Active = refresh(v.info, m.cfg.Now())
		if v.dns != nil {
			d := companionInfo(v.dns, m.cfg.Now())
			st.DNSLeaf = &d
		}
	}
	if m.prev != nil {
		p := refresh(m.prev.info, m.cfg.Now())
		st.Previous = &p
	}
	if csr, _, err := m.readPending(); err == nil {
		st.PendingCSR = csr
	}
	return st
}

func refresh(info Info, now time.Time) Info {
	info.DaysLeft = int(info.NotAfter.Sub(now).Hours() / 24)
	return info
}

// Covers reports whether the active certificate is valid for a host name or IP address (what a browser checks).
func (m *Manager) Covers(host string) bool {
	v := m.cur.Load()
	if v == nil || v.cert == nil || v.cert.Leaf == nil {
		return false
	}
	return v.cert.Leaf.VerifyHostname(strings.Trim(strings.TrimSpace(host), "[]")) == nil
}

// CertificatePEM returns the chain that is being served (public data).
func (m *Manager) CertificatePEM() []byte {
	if v := m.cur.Load(); v != nil {
		return append([]byte{}, v.pem...)
	}
	return nil
}

// Validate checks a certificate (and key; when the key is empty the pending CSR's key is used if there is one) without
// changing anything.
func (m *Manager) Validate(certPEM, keyPEM []byte, hosts []string) Report {
	m.mu.Lock()
	defer m.mu.Unlock()
	usedPending := false
	if len(bytes.TrimSpace(keyPEM)) == 0 {
		if k, err := m.pendingKeyLocked(); err == nil {
			keyPEM, usedPending = k, true
		}
	}
	_, rep := Inspect(certPEM, keyPEM, hosts, m.cfg.Now())
	if usedPending {
		rep.Findings = append(rep.Findings, Finding{Level: LevelInfo, Code: "key_from_pending_csr"})
	}
	SortFindings(rep.Findings)
	return rep
}

// ---- changing ----

// Apply validates and activates a customer certificate. With an empty key the key of the pending CSR is used. On a
// validation failure nothing changes and the Report explains why (the error is ErrInvalid).
func (m *Manager) Apply(certPEM, keyPEM []byte, hosts []string) (Info, Report, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	usedPending := false
	if len(bytes.TrimSpace(keyPEM)) == 0 {
		k, err := m.pendingKeyLocked()
		if err != nil {
			rep := Report{OK: false, Findings: []Finding{{Level: LevelError, Code: "private_key_missing"}}}
			return Info{}, rep, ErrInvalid
		}
		keyPEM, usedPending = k, true
	}
	cand, rep := Inspect(certPEM, keyPEM, hosts, m.cfg.Now())
	SortFindings(rep.Findings)
	if cand == nil {
		return Info{}, rep, ErrInvalid
	}
	info := m.commitLocked(cand, SourceCustom)
	if usedPending {
		m.discardPendingLocked()
	}
	rep.Info = &info
	return info, rep, nil
}

// Regenerate replaces the certificate with a fresh self-signed one for the given names (the configured hosts when
// none are given).
func (m *Manager) Regenerate(hosts []string) (Info, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.generateLocked(hosts)
}

// Rollback activates the previous certificate; the one that was active becomes the previous one (so a second rollback
// goes forward again).
func (m *Manager) Rollback() (Info, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cur := m.cur.Load()
	if m.prev == nil || cur == nil {
		return Info{}, ErrNoPrevious
	}
	target := m.prev
	target.info.AppliedAt = m.cfg.Now().UTC()
	m.prev = cur
	m.cur.Store(target)
	m.persistLocked()
	m.writeMeta(target)
	m.cfg.Logf("[tls] rolled back to the certificate %s (%s)", target.info.Fingerprint, target.info.Source)
	return refresh(target.info, m.cfg.Now()), nil
}

// Install activates the cluster-wide certificate handed over by this node's control plane (source "cluster"). The key is required
// (there is no pending CSR involved) and the names are not checked: the certificate was chosen for the whole cluster. When it is the
// certificate already being served, only its source changes, so the version history (and the fingerprint browsers trust) stays as it is.
func (m *Manager) Install(certPEM, keyPEM []byte) (Info, Report, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(bytes.TrimSpace(keyPEM)) == 0 {
		return Info{}, Report{OK: false, Findings: []Finding{{Level: LevelError, Code: "private_key_missing"}}}, ErrInvalid
	}
	cand, rep := Inspect(certPEM, keyPEM, nil, m.cfg.Now())
	SortFindings(rep.Findings)
	if cand == nil {
		return Info{}, rep, ErrInvalid
	}
	if cur := m.cur.Load(); cur != nil && cur.info.Fingerprint == cand.Info.Fingerprint {
		if cur.info.Source != SourceCluster {
			nv := *cur
			nv.info.Source = SourceCluster
			m.cur.Store(&nv)
			m.writeMeta(&nv)
			m.cfg.Logf("[tls] the active certificate %s is now the cluster certificate", nv.info.Fingerprint)
		}
		info := refresh(m.cur.Load().info, m.cfg.Now())
		rep.Info = &info
		return info, rep, nil
	}
	info := m.commitLocked(cand, SourceCluster)
	rep.Info = &info
	return info, rep, nil
}

// Export returns the active certificate chain and its private key (PKCS#8 PEM). Only the control plane of this node asks for it, over
// the token-protected management endpoint, to keep the cluster-wide certificate in PostgreSQL (encrypted with the server key).
func (m *Manager) Export() (certPEM, keyPEM []byte, info Info, err error) {
	v := m.cur.Load()
	if v == nil || v.cert == nil || v.cert.PrivateKey == nil {
		return nil, nil, Info{}, errors.New("no certificate is active")
	}
	der, err := x509.MarshalPKCS8PrivateKey(v.cert.PrivateKey)
	if err != nil {
		return nil, nil, Info{}, err
	}
	return append([]byte{}, v.pem...), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), refresh(v.info, m.cfg.Now()), nil
}

func (m *Manager) generateLocked(hosts []string) (Info, error) {
	if len(hosts) == 0 {
		hosts = m.cfg.Hosts
	}
	certPEM, keyPEM, err := GenerateSelfSigned(hosts, m.cfg.Now())
	if err != nil {
		return Info{}, err
	}
	cand, rep := Inspect(certPEM, keyPEM, nil, m.cfg.Now())
	if cand == nil {
		return Info{}, fmt.Errorf("the generated certificate did not validate: %+v", rep.Findings)
	}
	return m.commitLocked(cand, SourceSelfSigned), nil
}

func newID(now time.Time) string {
	b := make([]byte, 3)
	_, _ = rand.Read(b)
	return now.UTC().Format("20060102T150405Z") + "-" + hex.EncodeToString(b)
}

// commitLocked stores cand as a new version and makes it active.
func (m *Manager) commitLocked(cand *Candidate, source string) Info {
	now := m.cfg.Now().UTC()
	v := &version{id: newID(now), cert: &cand.Certificate, pem: cand.ChainPEM, info: cand.Info}
	v.info.ID, v.info.Source, v.info.AppliedAt = v.id, source, now
	if m.persistent {
		if err := m.writeVersion(v, cand.KeyPEM); err != nil {
			m.cfg.Logf("[tls] could not store the certificate (%v): it is active but will not survive a restart", err)
			m.persistent = false
		}
	}
	if old := m.cur.Load(); old != nil {
		m.prev = old
	}
	m.cur.Store(v)
	m.persistLocked()
	m.pruneLocked()
	m.cfg.Logf("[tls] active certificate: %s (%s), valid until %s", v.info.Fingerprint, source, v.info.NotAfter.Format(time.RFC3339))
	return refresh(v.info, m.cfg.Now())
}

// ---- seed ----

func (m *Manager) seed() error {
	if m.cfg.SeedDir == "" {
		return nil
	}
	certPEM, err := os.ReadFile(filepath.Join(m.cfg.SeedDir, "server.crt"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	keyPEM, err := os.ReadFile(filepath.Join(m.cfg.SeedDir, "server.key"))
	if err != nil {
		return err
	}
	cand, rep := Inspect(certPEM, keyPEM, nil, m.cfg.Now())
	if cand == nil {
		return fmt.Errorf("it did not validate: %s", describeErrors(rep))
	}
	source := SourceInstaller
	if b, err := os.ReadFile(filepath.Join(m.cfg.SeedDir, "source")); err == nil && strings.TrimSpace(string(b)) == SourceCluster {
		source = SourceCluster
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.commitLocked(cand, source)
	return nil
}

func describeErrors(r Report) string {
	var parts []string
	for _, f := range r.Findings {
		if f.Level == LevelError {
			parts = append(parts, f.Code)
		}
	}
	return strings.Join(parts, ", ")
}

// ---- maintenance ----

// Maintain renews a self-signed certificate (generated or installer-provided) shortly before it expires. A customer
// certificate is never replaced automatically: its owner renews it. It returns when ctx ends.
func (m *Manager) Maintain(ctx context.Context, every time.Duration) {
	if every <= 0 {
		every = time.Hour
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.RenewIfNeeded()
		}
	}
}

// RenewIfNeeded regenerates the self-signed certificate (same names) when less than ExpiringSoonDays remain. It reports
// whether it did.
func (m *Manager) RenewIfNeeded() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	v := m.cur.Load()
	if v == nil || Pinned(v.info.Source) || !v.info.SelfSigned {
		return false
	}
	if refresh(v.info, m.cfg.Now()).DaysLeft >= ExpiringSoonDays {
		return false
	}
	hosts := append(append([]string{}, v.info.DNSNames...), v.info.IPAddresses...)
	if _, err := m.generateLocked(hosts); err != nil {
		m.cfg.Logf("[tls] automatic renewal of the self-signed certificate failed: %v", err)
		return false
	}
	m.cfg.Logf("[tls] the self-signed certificate was renewed automatically")
	return true
}

// ---- CSR ----

// CreateCSR generates a key pair and a certificate signing request. The key stays on the server (it is used when the
// signed certificate is applied without a key); a new request replaces an earlier pending one.
func (m *Manager) CreateCSR(commonName string, hosts []string, keyType string) (CSR, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.persistent {
		return CSR{}, errors.New("the state directory is not writable, so a pending key cannot be kept")
	}
	csr, keyPEM, err := createCSR(commonName, hosts, keyType, m.cfg.Now())
	if err != nil {
		return CSR{}, err
	}
	dir := filepath.Join(m.cfg.Dir, "pending")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return CSR{}, err
	}
	meta, _ := json.Marshal(csr)
	for name, data := range map[string][]byte{"key.pem": keyPEM, "meta.json": meta} {
		if err := writeFileAtomic(filepath.Join(dir, name), data, 0o600); err != nil {
			return CSR{}, err
		}
	}
	return csr, nil
}

// DiscardPending removes the pending CSR and its key.
func (m *Manager) DiscardPending() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.discardPendingLocked()
}

func (m *Manager) discardPendingLocked() {
	if m.cfg.Dir != "" {
		_ = os.RemoveAll(filepath.Join(m.cfg.Dir, "pending"))
	}
}

func (m *Manager) readPending() (*CSR, []byte, error) {
	if m.cfg.Dir == "" {
		return nil, nil, os.ErrNotExist
	}
	dir := filepath.Join(m.cfg.Dir, "pending")
	meta, err := os.ReadFile(filepath.Join(dir, "meta.json"))
	if err != nil {
		return nil, nil, err
	}
	var csr CSR
	if err := json.Unmarshal(meta, &csr); err != nil {
		return nil, nil, err
	}
	key, err := os.ReadFile(filepath.Join(dir, "key.pem"))
	if err != nil {
		return nil, nil, err
	}
	return &csr, key, nil
}

func (m *Manager) pendingKeyLocked() ([]byte, error) {
	_, key, err := m.readPending()
	return key, err
}

// ---- persistence ----

func (m *Manager) vdir(id string) string { return filepath.Join(m.cfg.Dir, "v", id) }

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	cleanup := func() { _ = os.Remove(name) }
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(name, path); err != nil {
		cleanup()
		return err
	}
	return nil
}

func (m *Manager) writeVersion(v *version, keyPEM []byte) error {
	final := m.vdir(v.id)
	tmp := final + ".tmp"
	_ = os.RemoveAll(tmp)
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return err
	}
	meta, _ := json.Marshal(versionMeta{ID: v.id, Source: v.info.Source, AppliedAt: v.info.AppliedAt})
	for name, f := range map[string]struct {
		data []byte
		mode os.FileMode
	}{"cert.pem": {v.pem, 0o644}, "key.pem": {keyPEM, 0o600}, "meta.json": {meta, 0o600}} {
		if err := writeFileAtomic(filepath.Join(tmp, name), f.data, f.mode); err != nil {
			_ = os.RemoveAll(tmp)
			return err
		}
	}
	if err := os.Rename(tmp, final); err != nil {
		_ = os.RemoveAll(tmp)
		return err
	}
	return nil
}

func (m *Manager) writeMeta(v *version) {
	if !m.persistent {
		return
	}
	meta, _ := json.Marshal(versionMeta{ID: v.id, Source: v.info.Source, AppliedAt: v.info.AppliedAt})
	_ = writeFileAtomic(filepath.Join(m.vdir(v.id), "meta.json"), meta, 0o600)
}

func (m *Manager) persistLocked() {
	if !m.persistent {
		return
	}
	st := state{Version: 1}
	if v := m.cur.Load(); v != nil {
		st.Active = v.id
	}
	if m.prev != nil {
		st.Previous = m.prev.id
	}
	data, _ := json.Marshal(st)
	if err := writeFileAtomic(filepath.Join(m.cfg.Dir, "active.json"), data, 0o600); err != nil {
		m.cfg.Logf("[tls] could not record the active certificate: %v", err)
	}
}

// validID accepts only the identifiers newID produces, so a damaged state file cannot point outside the version directory.
func validID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for _, r := range id {
		if !(r >= '0' && r <= '9' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r == '-') {
			return false
		}
	}
	return true
}

func (m *Manager) readVersion(id string) (*version, error) {
	if !validID(id) {
		return nil, errors.New("invalid version identifier")
	}
	certPEM, err := os.ReadFile(filepath.Join(m.vdir(id), "cert.pem"))
	if err != nil {
		return nil, err
	}
	keyPEM, err := os.ReadFile(filepath.Join(m.vdir(id), "key.pem"))
	if err != nil {
		return nil, err
	}
	// Stored certificates are re-inspected without the expiry/host rules: an expired certificate must still load
	// (the administrator sees it and replaces it) rather than leave the gateway without any certificate.
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, err
	}
	certs, f := ParseCertificates(certPEM)
	if f != nil {
		return nil, errors.New(f.Code)
	}
	v := &version{id: id, cert: &pair, pem: certPEM, info: buildInfo(certs, m.cfg.Now())}
	pair.Leaf = certs[0]
	v.info.ID = id
	if meta, err := os.ReadFile(filepath.Join(m.vdir(id), "meta.json")); err == nil {
		var vm versionMeta
		if json.Unmarshal(meta, &vm) == nil {
			v.info.Source, v.info.AppliedAt = vm.Source, vm.AppliedAt
		}
	}
	if v.info.Source == "" {
		v.info.Source = SourceCustom
	}
	if dnsPEM, err := os.ReadFile(filepath.Join(m.vdir(id), "dns.pem")); err == nil {
		// The companion is checked at the leaf's own start time (an expired pair still loads, like the certificate itself); one
		// that does not belong to this certificate is ignored.
		if d, err := checkCompanion(v.cert, certPEM, dnsPEM, certs[0].NotBefore.Add(time.Minute)); err == nil {
			v.dns, v.dnsPEM = d, dnsPEM
		} else {
			m.cfg.Logf("[tls] the stored DNS-only certificate of %s is ignored: %v", id, err)
		}
	}
	return v, nil
}

func (m *Manager) load() {
	data, err := os.ReadFile(filepath.Join(m.cfg.Dir, "active.json"))
	var st state
	if err == nil {
		_ = json.Unmarshal(data, &st)
	}
	if st.Active != "" {
		if v, err := m.readVersion(st.Active); err == nil {
			m.cur.Store(v)
			if st.Previous != "" {
				if p, err := m.readVersion(st.Previous); err == nil {
					m.prev = p
				}
			}
			return
		} else {
			m.cfg.Logf("[tls] the active certificate %s cannot be loaded (%v): looking for another one", st.Active, err)
		}
	}
	// Recover the newest readable version.
	entries, _ := os.ReadDir(filepath.Join(m.cfg.Dir, "v"))
	var ids []string
	for _, e := range entries {
		if e.IsDir() && !strings.HasSuffix(e.Name(), ".tmp") {
			ids = append(ids, e.Name())
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(ids)))
	for _, id := range ids {
		if v, err := m.readVersion(id); err == nil {
			m.cur.Store(v)
			m.cfg.Logf("[tls] recovered the stored certificate %s", id)
			return
		}
	}
}

func (m *Manager) pruneLocked() {
	if !m.persistent {
		return
	}
	entries, err := os.ReadDir(filepath.Join(m.cfg.Dir, "v"))
	if err != nil {
		return
	}
	keep := map[string]bool{}
	if v := m.cur.Load(); v != nil {
		keep[v.id] = true
	}
	if m.prev != nil {
		keep[m.prev.id] = true
	}
	var others []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if strings.HasSuffix(e.Name(), ".tmp") {
			_ = os.RemoveAll(filepath.Join(m.cfg.Dir, "v", e.Name()))
			continue
		}
		if !keep[e.Name()] {
			others = append(others, e.Name())
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(others)))
	for i, id := range others {
		if i >= keepVersions {
			_ = os.RemoveAll(m.vdir(id))
		}
	}
}

// Reset removes everything a Manager stores in dir (the versions, the pointer to the active one and a pending CSR), so
// that the next New generates a fresh self-signed certificate. It is the recovery path for a customer certificate that
// locks people out of the UI, run while the gateway is stopped. Other files in dir are left alone.
func Reset(dir string) error {
	if dir == "" {
		return errors.New("no state directory configured")
	}
	for _, name := range []string{"v", "pending", "active.json"} {
		if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
			return err
		}
	}
	return nil
}

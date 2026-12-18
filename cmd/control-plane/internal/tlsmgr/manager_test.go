// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package tlsmgr

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// newManager builds a Manager on a fake clock that starts at now0.
func newManager(t *testing.T, cfg Config) (*Manager, *fakeClock) {
	t.Helper()
	clk := &fakeClock{t: now0}
	return newManagerAt(t, cfg, clk)
}

func newManagerAt(t *testing.T, cfg Config, clk *fakeClock) (*Manager, *fakeClock) {
	t.Helper()
	cfg.Now = clk.Now
	cfg.Logf = t.Logf
	m, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return m, clk
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// signCSR plays the certificate authority: it signs the request the way a CA would (the CA never sees the key).
func signCSR(t *testing.T, p *pki, csrPEM string, now time.Time) []byte {
	t.Helper()
	block, _ := pem.Decode([]byte(csrPEM))
	if block == nil || block.Type != "CERTIFICATE REQUEST" {
		t.Fatalf("not a CSR: %q", csrPEM)
	}
	req, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if err := req.CheckSignature(); err != nil {
		t.Fatalf("CSR signature: %v", err)
	}
	tpl := &x509.Certificate{
		SerialNumber: p.nextSerial(), Subject: req.Subject, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(365 * 24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true, DNSNames: req.DNSNames, IPAddresses: req.IPAddresses,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, p.inter, req.PublicKey, p.interKey)
	if err != nil {
		t.Fatal(err)
	}
	return der
}

func writeSeed(t *testing.T, dir string, certPEM, keyPEM []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "server.crt"), certPEM, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "server.key"), keyPEM, 0o644); err != nil {
		t.Fatal(err)
	}
}

func servedFingerprint(t *testing.T, m *Manager) string {
	t.Helper()
	c, err := m.GetCertificate(nil)
	if err != nil || c == nil {
		t.Fatalf("GetCertificate: %v", err)
	}
	return Fingerprint(c.Certificate[0])
}

func TestNewWithoutADirectoryKeepsASelfSignedCertificateInMemory(t *testing.T) {
	m, _ := newManager(t, Config{Hosts: []string{"qubesight.example", "192.0.2.7"}})
	st := m.Status()
	if st.Persistent {
		t.Fatalf("nothing can be persisted without a directory")
	}
	a := st.Active
	if a.Source != SourceSelfSigned || !a.SelfSigned || a.ID == "" || a.AppliedAt.IsZero() {
		t.Fatalf("active: %+v", a)
	}
	for _, name := range []string{"qubesight.example", "localhost"} {
		if !contains(a.DNSNames, name) {
			t.Fatalf("%s missing from %v", name, a.DNSNames)
		}
	}
	for _, ip := range []string{"192.0.2.7", "127.0.0.1", "::1"} {
		if !contains(a.IPAddresses, ip) {
			t.Fatalf("%s missing from %v", ip, a.IPAddresses)
		}
	}
	if st.MinVersion != "TLS 1.2" || st.Previous != nil || st.PendingCSR != nil || len(st.Hosts) != 2 {
		t.Fatalf("status: %+v", st)
	}
	if servedFingerprint(t, m) != a.Fingerprint {
		t.Fatalf("the served certificate is not the active one")
	}
	if pem := m.CertificatePEM(); !strings.HasPrefix(string(pem), "-----BEGIN CERTIFICATE-----") || strings.Contains(string(pem), "PRIVATE") {
		t.Fatalf("CertificatePEM must be the public chain only")
	}
}

func TestTheCertificateSurvivesARestartAndKeysAreNotWorldReadable(t *testing.T) {
	dir := t.TempDir()
	m1, clk := newManager(t, Config{Dir: dir, Hosts: []string{"qubesight.example"}})
	st := m1.Status()
	if !st.Persistent {
		t.Fatal("must persist")
	}
	m2, _ := newManagerAt(t, Config{Dir: dir}, clk)
	if m2.Status().Active.Fingerprint != st.Active.Fingerprint || m2.Status().Active.ID != st.Active.ID {
		t.Fatalf("a restart must serve the same certificate")
	}
	if runtime.GOOS != "windows" {
		vd := filepath.Join(dir, "v", st.Active.ID)
		for path, want := range map[string]os.FileMode{
			filepath.Join(vd, "key.pem"):      0o600,
			filepath.Join(vd, "cert.pem"):     0o644,
			vd:                                0o700,
			filepath.Join(dir, "active.json"): 0o600,
		} {
			fi, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if fi.Mode().Perm() != want {
				t.Errorf("%s: mode %o, want %o", path, fi.Mode().Perm(), want)
			}
		}
	}
}

func TestAnUnusableStateDirectoryDoesNotStopTheGateway(t *testing.T) {
	file := filepath.Join(t.TempDir(), "afile")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	m, _ := newManager(t, Config{Dir: filepath.Join(file, "tls")})
	if m.Status().Persistent {
		t.Fatalf("a directory below a regular file cannot be used")
	}
	if servedFingerprint(t, m) == "" {
		t.Fatal("must still serve a certificate")
	}
	if _, err := m.CreateCSR("x", []string{"x.example"}, ""); err == nil {
		t.Fatalf("a pending key cannot be kept without a directory")
	}
}

func TestSeedFromTheInstallerIsImportedOnceAndStoredOneWins(t *testing.T) {
	seed, dir := t.TempDir(), t.TempDir()
	certPEM1, keyPEM1, err := GenerateSelfSigned([]string{"seeded.example"}, now0)
	if err != nil {
		t.Fatal(err)
	}
	writeSeed(t, seed, certPEM1, keyPEM1)
	m, clk := newManager(t, Config{Dir: dir, SeedDir: seed})
	a := m.Status().Active
	if a.Source != SourceInstaller || !contains(a.DNSNames, "seeded.example") {
		t.Fatalf("seed not imported: %+v", a)
	}
	if m.Status().Previous != nil {
		t.Fatalf("the first certificate has no predecessor")
	}
	// the seed changes later; the stored (possibly customer-replaced) certificate must not be overwritten at restart
	certPEM2, keyPEM2, _ := GenerateSelfSigned([]string{"other.example"}, now0)
	writeSeed(t, seed, certPEM2, keyPEM2)
	m2, _ := newManagerAt(t, Config{Dir: dir, SeedDir: seed}, clk)
	if m2.Status().Active.Fingerprint != a.Fingerprint {
		t.Fatalf("a stored certificate wins over the seed")
	}
}

// A new HA node's gateway starts with the cluster certificate (seeded by the join job with source "cluster"): it is pinned, so it is not
// re-issued although it does not name this node's own address (the cluster certificate was made before the node existed).
func TestAClusterSeedIsPinnedAndNotReissuedForThisNodesNames(t *testing.T) {
	seed := t.TempDir()
	certPEM1, keyPEM1, err := GenerateSelfSigned([]string{"192.0.2.10", "192.0.2.200"}, now0)
	if err != nil {
		t.Fatal(err)
	}
	writeSeed(t, seed, certPEM1, keyPEM1)
	if err := os.WriteFile(filepath.Join(seed, "source"), []byte("cluster\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m, _ := newManager(t, Config{Dir: t.TempDir(), SeedDir: seed, Hosts: []string{"192.0.2.183", "192.0.2.200"}})
	a := m.Status().Active
	if a.Source != SourceCluster || !contains(a.IPAddresses, "192.0.2.200") || contains(a.IPAddresses, "192.0.2.183") {
		t.Fatalf("the cluster seed must be served as it is: %+v", a)
	}
	// any other value of "source" keeps the installer semantics: the installer's certificate is served as it is, even when it does not
	// name every configured host (the browser accepted exactly this certificate during the installation; a swap breaks new connections)
	if err := os.WriteFile(filepath.Join(seed, "source"), []byte("custom"), 0o644); err != nil {
		t.Fatal(err)
	}
	m2, _ := newManager(t, Config{Dir: t.TempDir(), SeedDir: seed, Hosts: []string{"192.0.2.183"}})
	if a := m2.Status().Active; a.Source != SourceInstaller || contains(a.IPAddresses, "192.0.2.183") {
		t.Fatalf("an installer seed is kept although it does not cover the configured names: %+v", a)
	}
}

// The gateway's own generated certificate is still re-issued when a configured name was added.
func TestOwnSelfSignedCertificateIsReissuedForANewName(t *testing.T) {
	dir := t.TempDir()
	m, clk := newManager(t, Config{Dir: dir, Hosts: []string{"192.0.2.10"}})
	first := m.Status().Active
	m2, _ := newManagerAt(t, Config{Dir: dir, Hosts: []string{"192.0.2.10", "192.0.2.200"}}, clk)
	if a := m2.Status().Active; a.Fingerprint == first.Fingerprint || !contains(a.IPAddresses, "192.0.2.200") {
		t.Fatalf("the gateway's own certificate must be re-issued for a new name: %+v", a)
	}
}

func TestAnUnusableSeedFallsBackToAGeneratedCertificate(t *testing.T) {
	p := newPKI(t, now0)
	good := p.issue(now0, leafOpts{})
	expired := p.issue(now0, leafOpts{notBefore: now0.Add(-400 * 24 * time.Hour), notAfter: now0.Add(-time.Hour)})
	cases := map[string]func(dir string){
		"no files":     func(string) {},
		"garbage":      func(d string) { writeSeed(t, d, []byte("not a cert"), []byte("not a key")) },
		"key mismatch": func(d string) { writeSeed(t, d, certPEM(good.der), keyPKCS8(t, p.issue(now0, leafOpts{}).key)) },
		"expired":      func(d string) { writeSeed(t, d, certPEM(expired.der), keyPKCS8(t, expired.key)) },
		"missing key": func(d string) {
			if err := os.WriteFile(filepath.Join(d, "server.crt"), certPEM(good.der), 0o644); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			seed := t.TempDir()
			setup(seed)
			m, _ := newManager(t, Config{Dir: t.TempDir(), SeedDir: seed})
			if a := m.Status().Active; a.Source != SourceSelfSigned {
				t.Fatalf("expected a generated certificate, got %+v", a)
			}
		})
	}
}

func TestApplyActivatesAtOnceKeepsTheOldOneForRollbackAndSurvivesARestart(t *testing.T) {
	dir := t.TempDir()
	m, clk := newManager(t, Config{Dir: dir, Hosts: []string{"qubesight.test"}})
	orig := m.Status().Active
	p := newPKI(t, now0)
	l := p.issue(now0, leafOpts{})

	info, rep, err := m.Apply(certPEM(l.der, p.inter.Raw), keyPKCS8(t, l.key), []string{"qubesight.test"})
	if err != nil || !rep.OK {
		t.Fatalf("apply: %v %+v", err, rep.Findings)
	}
	if info.Source != SourceCustom || info.SelfSigned || len(info.Chain) != 2 || rep.Info == nil || rep.Info.ID != info.ID {
		t.Fatalf("info: %+v", info)
	}
	if got := servedFingerprint(t, m); got != info.Fingerprint {
		t.Fatalf("the new certificate must be served immediately")
	}
	st := m.Status()
	if st.Previous == nil || st.Previous.Fingerprint != orig.Fingerprint {
		t.Fatalf("the replaced certificate must be kept as the previous one: %+v", st.Previous)
	}

	// a refused certificate changes nothing
	other := p.issue(now0, leafOpts{})
	if _, rep, err := m.Apply(certPEM(l.der, p.inter.Raw), keyPKCS8(t, other.key), nil); !errors.Is(err, ErrInvalid) || !has(rep, "key_mismatch") {
		t.Fatalf("mismatch: %v %v", err, codes(rep, ""))
	}
	if servedFingerprint(t, m) != info.Fingerprint || m.Status().Previous.Fingerprint != orig.Fingerprint {
		t.Fatalf("a refused apply must not change anything")
	}

	// restart
	m2, _ := newManagerAt(t, Config{Dir: dir}, clk)
	if servedFingerprint(t, m2) != info.Fingerprint || m2.Status().Previous == nil || m2.Status().Previous.Fingerprint != orig.Fingerprint {
		t.Fatalf("the active and the previous certificate must survive a restart")
	}

	// rollback: back to the original; a second rollback goes forward again
	clk.Add(time.Minute)
	back, err := m2.Rollback()
	if err != nil || back.Fingerprint != orig.Fingerprint || servedFingerprint(t, m2) != orig.Fingerprint {
		t.Fatalf("rollback: %v %+v", err, back)
	}
	if m2.Status().Previous.Fingerprint != info.Fingerprint {
		t.Fatalf("after a rollback the custom certificate is the previous one")
	}
	m3, _ := newManagerAt(t, Config{Dir: dir}, clk)
	if servedFingerprint(t, m3) != orig.Fingerprint {
		t.Fatalf("a rollback must survive a restart")
	}
	fwd, err := m3.Rollback()
	if err != nil || fwd.Fingerprint != info.Fingerprint {
		t.Fatalf("second rollback: %v", err)
	}
}

func TestRollbackWithoutAPreviousCertificate(t *testing.T) {
	m, _ := newManager(t, Config{})
	if _, err := m.Rollback(); !errors.Is(err, ErrNoPrevious) {
		t.Fatalf("got %v", err)
	}
}

func TestWarningsDoNotBlockApplyButAreReported(t *testing.T) {
	m, _ := newManager(t, Config{})
	p := newPKI(t, now0)
	l := p.issue(now0, leafOpts{notAfter: now0.Add(20 * 24 * time.Hour)})
	_, rep, err := m.Apply(certPEM(l.der, p.inter.Raw), keyPKCS8(t, l.key), []string{"qubesight.test", "not-covered.example"})
	if err != nil || !rep.OK {
		t.Fatalf("%v %+v", err, rep.Findings)
	}
	if !has(rep, "expires_soon") || !has(rep, "host_not_covered") {
		t.Fatalf("expected warnings, got %v", codes(rep, ""))
	}
	if len(rep.Findings) > 1 && rep.Findings[0].Level == LevelInfo {
		t.Fatalf("findings must be sorted most severe first: %+v", rep.Findings)
	}
}

func TestValidateDoesNotChangeAnything(t *testing.T) {
	m, _ := newManager(t, Config{})
	before := servedFingerprint(t, m)
	p := newPKI(t, now0)
	l := p.issue(now0, leafOpts{})
	if rep := m.Validate(certPEM(l.der, p.inter.Raw), keyPKCS8(t, l.key), nil); !rep.OK {
		t.Fatalf("%+v", rep.Findings)
	}
	if rep := m.Validate([]byte("junk"), nil, nil); rep.OK {
		t.Fatal("junk must not validate")
	}
	if servedFingerprint(t, m) != before || m.Status().Previous != nil {
		t.Fatalf("Validate must be read-only")
	}
}

func TestRegenerateReplacesWithAFreshSelfSignedCertificate(t *testing.T) {
	m, clk := newManager(t, Config{Dir: t.TempDir(), Hosts: []string{"old.example"}})
	orig := m.Status().Active
	clk.Add(time.Second)
	info, err := m.Regenerate([]string{"new.example", "192.0.2.99"})
	if err != nil {
		t.Fatal(err)
	}
	if info.Fingerprint == orig.Fingerprint || !contains(info.DNSNames, "new.example") || !contains(info.IPAddresses, "192.0.2.99") || contains(info.DNSNames, "old.example") {
		t.Fatalf("%+v", info)
	}
	if m.Status().Previous == nil || m.Status().Previous.Fingerprint != orig.Fingerprint {
		t.Fatal("the replaced certificate must be rollback-able")
	}
	// no names given: the configured ones
	info2, err := m.Regenerate(nil)
	if err != nil || !contains(info2.DNSNames, "old.example") {
		t.Fatalf("configured hosts: %v %+v", err, info2.DNSNames)
	}
}

func TestSelfSignedCertificatesRenewBeforeTheyExpireButCustomOnesNeverDo(t *testing.T) {
	m, clk := newManager(t, Config{Dir: t.TempDir(), Hosts: []string{"qubesight.example"}})
	orig := m.Status().Active
	if m.RenewIfNeeded() {
		t.Fatal("a fresh certificate must not be renewed")
	}
	clk.Add(380 * 24 * time.Hour) // 17 days left
	if !m.RenewIfNeeded() {
		t.Fatal("a certificate with 17 days left must be renewed")
	}
	st := m.Status()
	if st.Active.Fingerprint == orig.Fingerprint || st.Active.DaysLeft < 390 || !contains(st.Active.DNSNames, "qubesight.example") {
		t.Fatalf("renewed: %+v", st.Active)
	}
	if st.Previous == nil || st.Previous.Fingerprint != orig.Fingerprint {
		t.Fatalf("the old certificate stays available for rollback")
	}
	if m.RenewIfNeeded() {
		t.Fatal("renewal must be idempotent")
	}

	// a customer certificate is the customer's to renew
	p := newPKI(t, clk.Now())
	l := p.issue(clk.Now(), leafOpts{notAfter: clk.Now().Add(10 * 24 * time.Hour)})
	info, _, err := m.Apply(certPEM(l.der, p.inter.Raw), keyPKCS8(t, l.key), nil)
	if err != nil {
		t.Fatal(err)
	}
	clk.Add(5 * 24 * time.Hour)
	if m.RenewIfNeeded() || servedFingerprint(t, m) != info.Fingerprint {
		t.Fatal("a custom certificate must never be replaced automatically")
	}
}

func TestAnExpiredSelfSignedCertificateIsReplacedAtStartup(t *testing.T) {
	dir := t.TempDir()
	m1, clk := newManager(t, Config{Dir: dir, Hosts: []string{"qubesight.example"}})
	old := m1.Status().Active
	clk.Add(500 * 24 * time.Hour) // the gateway was down for more than a year
	m2, _ := newManagerAt(t, Config{Dir: dir}, clk)
	a := m2.Status().Active
	if a.Fingerprint == old.Fingerprint || a.DaysLeft < 390 || !contains(a.DNSNames, "qubesight.example") {
		t.Fatalf("an expired generated certificate must be replaced before serving: %+v", a)
	}
}

func TestAnExpiredCustomCertificateStillLoadsSoTheAdministratorCanReplaceIt(t *testing.T) {
	dir := t.TempDir()
	m1, clk := newManager(t, Config{Dir: dir})
	p := newPKI(t, now0)
	l := p.issue(now0, leafOpts{notAfter: now0.Add(2 * 24 * time.Hour)})
	info, _, err := m1.Apply(certPEM(l.der, p.inter.Raw), keyPKCS8(t, l.key), nil)
	if err != nil {
		t.Fatal(err)
	}
	clk.Add(10 * 24 * time.Hour)
	m2, _ := newManagerAt(t, Config{Dir: dir}, clk)
	st := m2.Status()
	if st.Active.Fingerprint != info.Fingerprint || st.Active.DaysLeft >= 0 {
		t.Fatalf("expired custom certificate: %+v", st.Active)
	}
}

func TestMaintainRenewsInTheBackgroundAndStopsWithItsContext(t *testing.T) {
	m, clk := newManager(t, Config{Hosts: []string{"qubesight.example"}})
	orig := m.Status().Active.Fingerprint
	clk.Add(390 * 24 * time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { m.Maintain(ctx, 5*time.Millisecond); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for servedFingerprint(t, m) == orig {
		if time.Now().After(deadline) {
			t.Fatal("the background loop did not renew")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Maintain must return when its context ends")
	}
}

func TestCSRFlowKeepsTheKeyOnTheServerAndPairsItWithTheSignedCertificate(t *testing.T) {
	dir := t.TempDir()
	m, clk := newManager(t, Config{Dir: dir})
	csr, err := m.CreateCSR("qubesight.test", []string{"qubesight.test", "10.1.2.3"}, "")
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode([]byte(csr.PEM))
	req, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil || req.CheckSignature() != nil {
		t.Fatalf("CSR: %v", err)
	}
	if strings.Join(req.DNSNames, ",") != "qubesight.test" || len(req.IPAddresses) != 1 || req.IPAddresses[0].String() != "10.1.2.3" || req.Subject.CommonName != "qubesight.test" {
		t.Fatalf("CSR content: %+v", req)
	}
	if csr.KeyType != KeyECDSAP256 || strings.Join(csr.Hosts, ",") != "qubesight.test,10.1.2.3" {
		t.Fatalf("csr: %+v", csr)
	}

	// the status shows the request but never a key
	st := m.Status()
	if st.PendingCSR == nil || st.PendingCSR.PEM != csr.PEM {
		t.Fatalf("pending CSR: %+v", st.PendingCSR)
	}
	b, _ := json.Marshal(st)
	if strings.Contains(string(b), "PRIVATE KEY") {
		t.Fatalf("the status must not carry key material: %s", b)
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(filepath.Join(dir, "pending", "key.pem"))
		if err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("pending key: %v %v", err, fi)
		}
	}

	// the CA signs; the pending key is used when the key field is empty
	p := newPKI(t, clk.Now())
	chain := certPEM(signCSR(t, p, csr.PEM, clk.Now()), p.inter.Raw)
	rep := m.Validate(chain, nil, []string{"qubesight.test"})
	if !rep.OK || !has(rep, "key_from_pending_csr") {
		t.Fatalf("validate with the pending key: %+v", rep.Findings)
	}
	info, _, err := m.Apply(chain, nil, []string{"qubesight.test"})
	if err != nil || info.Source != SourceCustom {
		t.Fatalf("apply: %v %+v", err, info)
	}
	if servedFingerprint(t, m) != info.Fingerprint {
		t.Fatal("the signed certificate must be served")
	}
	if m.Status().PendingCSR != nil {
		t.Fatal("the pending request is consumed")
	}
	if _, err := os.Stat(filepath.Join(dir, "pending")); !os.IsNotExist(err) {
		t.Fatalf("the pending key must be deleted once used: %v", err)
	}
	// the key now lives with the stored version, so a restart serves the certificate
	m2, _ := newManagerAt(t, Config{Dir: dir}, clk)
	if servedFingerprint(t, m2) != info.Fingerprint {
		t.Fatal("restart")
	}
	// nothing pending any more: an empty key is an error
	if _, rep, err := m2.Apply(chain, nil, nil); !errors.Is(err, ErrInvalid) || !has(rep, "private_key_missing") {
		t.Fatalf("apply without a key: %v %v", err, codes(rep, ""))
	}
}

func TestACertificateForAnotherKeyDoesNotConsumeThePendingRequest(t *testing.T) {
	m, clk := newManager(t, Config{Dir: t.TempDir()})
	if _, err := m.CreateCSR("", []string{"qubesight.test"}, KeyRSA2048); err != nil {
		t.Fatal(err)
	}
	p := newPKI(t, clk.Now())
	stranger := p.issue(clk.Now(), leafOpts{})
	_, rep, err := m.Apply(certPEM(stranger.der, p.inter.Raw), nil, nil)
	if !errors.Is(err, ErrInvalid) || !has(rep, "key_mismatch") {
		t.Fatalf("%v %v", err, codes(rep, ""))
	}
	if m.Status().PendingCSR == nil {
		t.Fatal("a wrong certificate must leave the request pending so the right one can still be applied")
	}
}

func TestCSRVariants(t *testing.T) {
	m, clk := newManager(t, Config{Dir: t.TempDir()})
	if _, err := m.CreateCSR("x", nil, ""); err == nil {
		t.Fatal("a request without names is refused")
	}
	if _, err := m.CreateCSR("x", []string{"x.example"}, "dsa-512"); err == nil {
		t.Fatal("an unknown key type is refused")
	}
	if _, err := m.CreateCSR(strings.Repeat("a", 65), []string{"x.example"}, ""); err == nil {
		t.Fatal("a common name over 64 characters is refused")
	}
	first, err := m.CreateCSR("", []string{"x.example"}, KeyRSA2048)
	if err != nil || first.CommonName != "x.example" || first.KeyType != KeyRSA2048 {
		t.Fatalf("%v %+v", err, first)
	}
	second, err := m.CreateCSR("y.example", []string{"y.example"}, KeyECDSAP256)
	if err != nil || m.Status().PendingCSR.PEM != second.PEM || second.PEM == first.PEM {
		t.Fatalf("a new request replaces the pending one: %v", err)
	}
	// an RSA request is signed and applied just like an ECDSA one
	r, err := m.CreateCSR("", []string{"rsa.example"}, KeyRSA2048)
	if err != nil {
		t.Fatal(err)
	}
	p := newPKI(t, clk.Now())
	if _, _, err := m.Apply(certPEM(signCSR(t, p, r.PEM, clk.Now()), p.inter.Raw), nil, nil); err != nil {
		t.Fatalf("RSA apply: %v", err)
	}
	m.DiscardPending()
	if _, err := m.CreateCSR("", []string{"z.example"}, ""); err != nil {
		t.Fatal(err)
	}
	m.DiscardPending()
	if m.Status().PendingCSR != nil {
		t.Fatal("DiscardPending must remove the request")
	}
}

func TestOldVersionsArePrunedButTheActiveAndPreviousAreKept(t *testing.T) {
	dir := t.TempDir()
	m, clk := newManager(t, Config{Dir: dir})
	for i := 0; i < 9; i++ {
		clk.Add(time.Minute)
		if _, err := m.Regenerate(nil); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := os.ReadDir(filepath.Join(dir, "v"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2+keepVersions {
		t.Fatalf("%d version directories kept, want %d", len(entries), 2+keepVersions)
	}
	st := m.Status()
	for _, id := range []string{st.Active.ID, st.Previous.ID} {
		if _, err := os.Stat(filepath.Join(dir, "v", id, "key.pem")); err != nil {
			t.Fatalf("the active and the previous version must stay: %v", err)
		}
	}
	if _, err := m.Rollback(); err != nil {
		t.Fatalf("rollback after pruning: %v", err)
	}
}

func TestRecoveryFromDamagedState(t *testing.T) {
	setup := func(t *testing.T) (dir string, clk *fakeClock, ids []string) {
		dir = t.TempDir()
		m, c := newManager(t, Config{Dir: dir})
		ids = append(ids, m.Status().Active.ID)
		for i := 0; i < 2; i++ {
			c.Add(time.Minute)
			info, err := m.Regenerate(nil)
			if err != nil {
				t.Fatal(err)
			}
			ids = append(ids, info.ID)
		}
		return dir, c, ids
	}
	t.Run("active.json lost: the newest stored version is used", func(t *testing.T) {
		dir, clk, ids := setup(t)
		if err := os.Remove(filepath.Join(dir, "active.json")); err != nil {
			t.Fatal(err)
		}
		m, _ := newManagerAt(t, Config{Dir: dir}, clk)
		if got := m.Status().Active.ID; got != ids[2] {
			t.Fatalf("recovered %s, want the newest %s", got, ids[2])
		}
	})
	t.Run("active.json is garbage", func(t *testing.T) {
		dir, clk, ids := setup(t)
		if err := os.WriteFile(filepath.Join(dir, "active.json"), []byte("{{{"), 0o600); err != nil {
			t.Fatal(err)
		}
		m, _ := newManagerAt(t, Config{Dir: dir}, clk)
		if got := m.Status().Active.ID; got != ids[2] {
			t.Fatalf("recovered %s", got)
		}
	})
	t.Run("the active version is damaged: an older readable one is used", func(t *testing.T) {
		dir, clk, ids := setup(t)
		if err := os.WriteFile(filepath.Join(dir, "v", ids[2], "key.pem"), []byte("damaged"), 0o600); err != nil {
			t.Fatal(err)
		}
		m, _ := newManagerAt(t, Config{Dir: dir}, clk)
		if got := m.Status().Active.ID; got != ids[1] {
			t.Fatalf("recovered %s, want %s", got, ids[1])
		}
	})
	t.Run("everything is damaged: a fresh certificate is generated", func(t *testing.T) {
		dir, clk, ids := setup(t)
		for _, id := range ids {
			if err := os.WriteFile(filepath.Join(dir, "v", id, "cert.pem"), []byte("damaged"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		m, _ := newManagerAt(t, Config{Dir: dir}, clk)
		a := m.Status().Active
		if contains(ids, a.ID) || a.Source != SourceSelfSigned {
			t.Fatalf("expected a newly generated certificate, got %+v", a)
		}
	})
	t.Run("a state file cannot point outside the version directory", func(t *testing.T) {
		dir, clk, ids := setup(t)
		if err := os.WriteFile(filepath.Join(dir, "active.json"), []byte(`{"version":1,"active":"../../etc","previous":"../x"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		m, _ := newManagerAt(t, Config{Dir: dir}, clk)
		if got := m.Status().Active.ID; got != ids[2] {
			t.Fatalf("recovered %s", got)
		}
	})
	t.Run("a leftover partial write is ignored and cleaned", func(t *testing.T) {
		dir, clk, ids := setup(t)
		junk := filepath.Join(dir, "v", "99990101T000000Z-aaaaaa.tmp")
		if err := os.MkdirAll(junk, 0o700); err != nil {
			t.Fatal(err)
		}
		m, _ := newManagerAt(t, Config{Dir: dir}, clk)
		if got := m.Status().Active.ID; got != ids[2] {
			t.Fatalf("recovered %s", got)
		}
		if _, err := m.Regenerate(nil); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(junk); !os.IsNotExist(err) {
			t.Fatalf("the partial directory must be removed by the next change: %v", err)
		}
	})
}

func TestAStateDirectoryThatBecomesReadOnlyKeepsTheNewCertificateInMemory(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a user that is subject to file permissions")
	}
	dir := t.TempDir()
	m, _ := newManager(t, Config{Dir: dir})
	if err := os.Chmod(filepath.Join(dir, "v"), 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(dir, "v"), 0o700) })
	p := newPKI(t, now0)
	l := p.issue(now0, leafOpts{})
	info, _, err := m.Apply(certPEM(l.der, p.inter.Raw), keyPKCS8(t, l.key), nil)
	if err != nil {
		t.Fatalf("a storage problem must not refuse a valid certificate: %v", err)
	}
	if servedFingerprint(t, m) != info.Fingerprint {
		t.Fatal("the certificate must be active")
	}
	if m.Status().Persistent {
		t.Fatal("the status must admit the certificate is not stored")
	}
}

func TestHotSwapOverARealTLSListener(t *testing.T) {
	m, clk := newManager(t, Config{Hosts: []string{"qubesight.test"}})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "ok") })}
	go func() { _ = srv.Serve(tls.NewListener(ln, m.TLSConfig())) }()
	t.Cleanup(func() { _ = srv.Close() })
	addr := ln.Addr().String()

	dial := func(cfg *tls.Config) (*tls.Conn, error) {
		d := &net.Dialer{Timeout: 5 * time.Second}
		return tls.DialWithDialer(d, "tcp", addr, cfg)
	}
	peer := func(c *tls.Conn) string { return Fingerprint(c.ConnectionState().PeerCertificates[0].Raw) }

	// the generated certificate, pinned: name and address verify
	pool := x509.NewCertPool()
	cand, _ := Inspect(m.CertificatePEM(), nil, nil, clk.Now())
	pool.AddCert(cand.Leaf)
	for _, name := range []string{"qubesight.test", "localhost"} {
		// the client offers h2 first; the gateway speaks HTTP/2 (one connection per page in a browser)
		c, err := dial(&tls.Config{RootCAs: pool, ServerName: name, NextProtos: []string{"h2", "http/1.1"}})
		if err != nil {
			t.Fatalf("verified handshake as %s: %v", name, err)
		}
		if c.ConnectionState().NegotiatedProtocol != "h2" {
			t.Fatalf("ALPN %q", c.ConnectionState().NegotiatedProtocol)
		}
		c.Close()
	}
	// a client that only speaks HTTP/1.1 still gets it
	if c, err := dial(&tls.Config{RootCAs: pool, ServerName: "localhost", NextProtos: []string{"http/1.1"}}); err != nil || c.ConnectionState().NegotiatedProtocol != "http/1.1" {
		t.Fatalf("HTTP/1.1-only client: %v", err)
	} else {
		c.Close()
	}
	// TLS 1.0/1.1 is refused
	if c, err := dial(&tls.Config{InsecureSkipVerify: true, MaxVersion: tls.VersionTLS11}); err == nil {
		c.Close()
		t.Fatal("TLS 1.1 must be refused")
	}
	// a connection that is open while the certificate is swapped
	before, err := dial(&tls.Config{InsecureSkipVerify: true})
	if err != nil {
		t.Fatal(err)
	}
	defer before.Close()
	origFP := peer(before)

	p := newPKI(t, clk.Now())
	l := p.issue(clk.Now(), leafOpts{})
	info, _, err := m.Apply(certPEM(l.der, p.inter.Raw), keyPKCS8(t, l.key), nil)
	if err != nil {
		t.Fatal(err)
	}
	after, err := dial(&tls.Config{InsecureSkipVerify: true, ServerName: "qubesight.test"})
	if err != nil {
		t.Fatal(err)
	}
	defer after.Close()
	if peer(after) != info.Fingerprint || peer(after) == origFP {
		t.Fatalf("a new connection must see the new certificate immediately")
	}
	if len(after.ConnectionState().PeerCertificates) != 2 {
		t.Fatalf("the intermediate must be sent along with the leaf")
	}
	// the connection that was open during the swap is undisturbed
	_ = before.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(before, "GET / HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n"); err != nil {
		t.Fatalf("existing connection: %v", err)
	}
	body, err := io.ReadAll(before)
	if err != nil || !strings.Contains(string(body), "200 OK") {
		t.Fatalf("existing connection response: %v %q", err, body)
	}
	// and a verified handshake against the customer chain works with the CA as the trust anchor
	roots := x509.NewCertPool()
	roots.AddCert(p.root)
	ver, err := dial(&tls.Config{RootCAs: roots, ServerName: "qubesight.test"})
	if err != nil {
		t.Fatalf("the customer chain must verify against its root: %v", err)
	}
	ver.Close()
}

func TestConcurrentUseIsRaceFree(t *testing.T) {
	m, clk := newManager(t, Config{Dir: t.TempDir(), Hosts: []string{"qubesight.test"}})
	p := newPKI(t, now0)
	chains := make([][2][]byte, 4)
	for i := range chains {
		l := p.issue(now0, leafOpts{})
		chains[i] = [2][]byte{certPEM(l.der, p.inter.Raw), keyPKCS8(t, l.key)}
	}
	var bad atomic.Int32
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				c, err := m.GetCertificate(nil)
				if err != nil || c == nil || len(c.Certificate) == 0 || c.PrivateKey == nil {
					bad.Add(1)
				}
				_ = m.Status()
				_ = m.CertificatePEM()
			}
		}()
	}
	for i := 0; i < 12; i++ {
		clk.Add(time.Second)
		switch i % 4 {
		case 0:
			if _, _, err := m.Apply(chains[i%len(chains)][0], chains[i%len(chains)][1], nil); err != nil {
				t.Errorf("apply: %v", err)
			}
		case 1:
			if _, err := m.Regenerate(nil); err != nil {
				t.Errorf("regenerate: %v", err)
			}
		case 2:
			if _, err := m.Rollback(); err != nil {
				t.Errorf("rollback: %v", err)
			}
		case 3:
			m.RenewIfNeeded()
			_ = m.Validate(chains[0][0], chains[0][1], nil)
		}
	}
	close(stop)
	wg.Wait()
	if bad.Load() != 0 {
		t.Fatalf("%d reads saw no usable certificate while it was being changed", bad.Load())
	}
}

func TestValidIDsRejectPathsAndOddCharacters(t *testing.T) {
	for _, id := range []string{"", "../x", "a/b", "a b", "x\x00y", strings.Repeat("a", 65), "é"} {
		if validID(id) {
			t.Errorf("%q must be refused", id)
		}
	}
	for _, id := range []string{newID(now0), "20260101T000000Z-abcdef"} {
		if !validID(id) {
			t.Errorf("%q must be accepted", id)
		}
	}
}

func TestCoversFollowsTheActiveCertificate(t *testing.T) {
	m, clk := newManager(t, Config{Hosts: []string{"qubesight.example", "192.0.2.7"}})
	for host, want := range map[string]bool{"qubesight.example": true, "QUBESIGHT.example": true, "192.0.2.7": true, "localhost": true, "127.0.0.1": true, "[::1]": true, "other.example": false, "192.0.2.8": false, "": false} {
		if got := m.Covers(host); got != want {
			t.Errorf("Covers(%q) = %v, want %v", host, got, want)
		}
	}
	p := newPKI(t, clk.Now())
	l := p.issue(clk.Now(), leafOpts{dns: []string{"*.corp.example"}, ips: []string{"10.0.0.5"}})
	if _, _, err := m.Apply(certPEM(l.der, p.inter.Raw), keyPKCS8(t, l.key), nil); err != nil {
		t.Fatal(err)
	}
	for host, want := range map[string]bool{"qubesight.corp.example": true, "10.0.0.5": true, "qubesight.example": false, "corp.example": false} {
		if got := m.Covers(host); got != want {
			t.Errorf("after Apply: Covers(%q) = %v, want %v", host, got, want)
		}
	}
}

func TestResetForgetsStoredCertificatesAndLeavesOtherFilesAlone(t *testing.T) {
	dir := t.TempDir()
	m, clk := newManager(t, Config{Dir: dir})
	p := newPKI(t, clk.Now())
	l := p.issue(clk.Now(), leafOpts{})
	custom, _, err := m.Apply(certPEM(l.der, p.inter.Raw), keyPKCS8(t, l.key), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.CreateCSR("", []string{"x.example"}, ""); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(dir, "README")
	if err := os.WriteFile(keep, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Reset(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("Reset must only remove what the manager stores: %v", err)
	}
	for _, name := range []string{"v", "pending", "active.json"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatalf("%s must be gone: %v", name, err)
		}
	}
	m2, _ := newManagerAt(t, Config{Dir: dir}, clk)
	if a := m2.Status().Active; a.Source != SourceSelfSigned || a.Fingerprint == custom.Fingerprint {
		t.Fatalf("after a reset a fresh self-signed certificate is generated: %+v", a)
	}
	if err := Reset(""); err == nil {
		t.Fatal("an empty directory must be refused")
	}
	if err := Reset(filepath.Join(dir, "does-not-exist")); err != nil {
		t.Fatalf("resetting nothing is fine: %v", err)
	}
}

// When a virtual IP (and optionally a DNS name) is added to the cluster GATEWAY_TLS_HOSTS expands: our own certificate is regenerated at startup; a certificate uploaded by the administrator is not touched.
func TestOurCertificateIsReissuedWhenANameIsAddedButAnUploadedOneIsKept(t *testing.T) {
	dir := t.TempDir()
	m1, clk := newManager(t, Config{Dir: dir, Hosts: []string{"192.0.2.183"}})
	old := m1.Status().Active
	m2, _ := newManagerAt(t, Config{Dir: dir, Hosts: []string{"192.0.2.183", "192.0.2.200", "qubesight.corp.example"}}, clk)
	a := m2.Status().Active
	if a.Fingerprint == old.Fingerprint || !contains(a.IPAddresses, "192.0.2.200") || !contains(a.DNSNames, "qubesight.corp.example") || !contains(a.IPAddresses, "192.0.2.183") {
		t.Fatalf("sanal IP ve DNS adı kapsanmalı: %+v", a)
	}
	if m2.Status().Previous == nil || m2.Status().Previous.Fingerprint != old.Fingerprint {
		t.Fatal("eski sertifika geri alınabilir kalmalı")
	}
	// restart with the same names: unchanged
	m3, _ := newManagerAt(t, Config{Dir: dir, Hosts: []string{"192.0.2.183", "192.0.2.200", "qubesight.corp.example"}}, clk)
	if m3.Status().Active.Fingerprint != a.Fingerprint {
		t.Fatal("adlar kapsanıyorken sertifika yenilenmemeli")
	}
	// uploaded certificate: not replaced even if the new name is not covered
	p := newPKI(t, clk.Now())
	l := p.issue(clk.Now(), leafOpts{})
	info, _, err := m3.Apply(certPEM(l.der, p.inter.Raw), keyPKCS8(t, l.key), nil)
	if err != nil {
		t.Fatal(err)
	}
	m4, _ := newManagerAt(t, Config{Dir: dir, Hosts: []string{"192.0.2.183", "192.0.2.201"}}, clk)
	if m4.Status().Active.Fingerprint != info.Fingerprint {
		t.Fatal("yüklenen sertifika kendiliğinden değiştirilmemeli")
	}
}

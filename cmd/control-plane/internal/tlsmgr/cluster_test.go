// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package tlsmgr

import (
	"testing"
	"time"
)

// Cluster certificate: the self-signed certificate of one node (lab10) is set up on another node (node-2) with the "cluster" source. node-2's
// GATEWAY_TLS_HOSTS names (.183) are not in the certificate: it must not be regenerated at startup (2026-10-24 lab incident: node-2 presented its own CN=localhost
// certificate and the browser rejected all requests).
func TestAClusterCertificateIsNeverReissuedAtStartupOrRenewedByTheGateway(t *testing.T) {
	clk := &fakeClock{t: now0}
	lab10, _ := newManagerAt(t, Config{Dir: t.TempDir(), Hosts: []string{"192.0.2.10", "192.0.2.200", "oracle.userb01"}}, clk)
	certPEM, keyPEM, info, err := lab10.Export()
	if err != nil || len(keyPEM) == 0 || info.Source != SourceSelfSigned {
		t.Fatalf("export: %v %+v", err, info)
	}
	if !IsProductSelfSigned(certPEM) {
		t.Fatal("ürünün ürettiği kendinden imzalı sertifika tanınmalı")
	}

	dir := t.TempDir()
	node2, _ := newManagerAt(t, Config{Dir: dir, Hosts: []string{"192.0.2.183", "192.0.2.200"}}, clk)
	own := node2.Status().Active.Fingerprint
	got, rep, err := node2.Install(certPEM, keyPEM)
	if err != nil || !rep.OK {
		t.Fatalf("install: %v %+v", err, rep.Findings)
	}
	if got.Fingerprint != info.Fingerprint || got.Source != SourceCluster || servedFingerprint(t, node2) != info.Fingerprint {
		t.Fatalf("küme sertifikası sunulmalı: %+v", got)
	}
	if p := node2.Status().Previous; p == nil || p.Fingerprint != own {
		t.Fatal("düğümün kendi sertifikası geri alınabilir kalmalı")
	}

	// restart: .183 is not covered but the certificate does not change
	again, _ := newManagerAt(t, Config{Dir: dir, Hosts: []string{"192.0.2.183", "192.0.2.200"}}, clk)
	if a := again.Status().Active; a.Fingerprint != info.Fingerprint || a.Source != SourceCluster {
		t.Fatalf("küme sertifikası açılışta yeniden üretilmemeli: %+v", a)
	}
	// even when it is about to expire the front door does not renew it on its own (the cluster renews, all nodes get the same certificate)
	clk.Add(380 * 24 * time.Hour)
	if again.RenewIfNeeded() || servedFingerprint(t, again) != info.Fingerprint {
		t.Fatal("küme sertifikası ön kapı tarafından yenilenmemeli")
	}
}

// When the same certificate is set up again only its source becomes "cluster": no new version is opened, the previous certificate and fingerprint stay in place
// (on migration lab10's certificate, which the user trusts, is marked as the cluster certificate unchanged).
func TestInstallingTheActiveCertificateOnlyPinsIt(t *testing.T) {
	dir := t.TempDir()
	m, clk := newManager(t, Config{Dir: dir, Hosts: []string{"192.0.2.10"}})
	first := m.Status().Active
	if _, err := m.Regenerate([]string{"192.0.2.10", "192.0.2.200"}); err != nil {
		t.Fatal(err)
	}
	before := m.Status()
	certPEM, keyPEM, _, err := m.Export()
	if err != nil {
		t.Fatal(err)
	}
	got, _, err := m.Install(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	after := m.Status()
	if got.ID != before.Active.ID || after.Active.Fingerprint != before.Active.Fingerprint || after.Active.Source != SourceCluster {
		t.Fatalf("aynı sertifika yalnız işaretlenmeli: önce %+v sonra %+v", before.Active, after.Active)
	}
	if after.Previous == nil || after.Previous.Fingerprint != first.Fingerprint {
		t.Fatal("önceki sertifika korunmalı")
	}
	// the mark is persistent: it is not regenerated at a startup where a new name was added either
	m2, _ := newManagerAt(t, Config{Dir: dir, Hosts: []string{"192.0.2.10", "node.example"}}, clk)
	if a := m2.Status().Active; a.Fingerprint != before.Active.Fingerprint || a.Source != SourceCluster {
		t.Fatalf("işaret yeniden açılışta korunmalı: %+v", a)
	}
}

func TestInstallNeedsAValidCertificateAndItsKey(t *testing.T) {
	m, clk := newManager(t, Config{Hosts: []string{"a.example"}})
	cur := m.Status().Active.Fingerprint
	p := newPKI(t, clk.Now())
	l := p.issue(clk.Now(), leafOpts{})
	if _, rep, err := m.Install(certPEM(l.der, p.inter.Raw), nil); err == nil || !has(rep, "private_key_missing") {
		t.Fatalf("anahtarsız kurulum reddedilmeli: %v %+v", err, rep)
	}
	other := p.issue(clk.Now(), leafOpts{})
	if _, rep, err := m.Install(certPEM(l.der, p.inter.Raw), keyPKCS8(t, other.key)); err == nil || !has(rep, "key_mismatch") {
		t.Fatalf("uyuşmayan anahtar reddedilmeli: %v %+v", err, rep)
	}
	expired := p.issue(clk.Now(), leafOpts{notBefore: clk.Now().Add(-48 * time.Hour), notAfter: clk.Now().Add(-time.Hour)})
	if _, rep, err := m.Install(certPEM(expired.der, p.inter.Raw), keyPKCS8(t, expired.key)); err == nil || !has(rep, "expired") {
		t.Fatalf("süresi dolmuş sertifika kurulmamalı: %v %+v", err, rep)
	}
	if servedFingerprint(t, m) != cur {
		t.Fatal("reddedilen kurulum hiçbir şeyi değiştirmemeli")
	}
	// customer certificate: names are not checked (chosen for the cluster), source "cluster"
	info, _, err := m.Install(certPEM(l.der, p.inter.Raw), keyPKCS8(t, l.key))
	if err != nil || info.Source != SourceCluster || IsProductSelfSigned(certPEM(l.der, p.inter.Raw)) {
		t.Fatalf("%v %+v", err, info)
	}
}

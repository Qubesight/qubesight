// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/secrets"
	"github.com/qubesight/control-plane/internal/tlsmgr"
)

// The installation's root certificate (tlsmgr/productca.go). The root lives in PostgreSQL (system_settings 'gui_ca', key encrypted with GUARDIUM_SECRET_KEY) and
// comes back with the settings backup. If the administrator has not uploaded a certificate, the front door's UI certificate is issued from this root: on a single server by this control-plane,
// in a cluster the shared cluster certificate. Once a browser trusts the root, the installation, renewals, the virtual IP, added nodes and restore from backup
// all open without a warning. The root certificate (not secret) is downloaded without a session from GET /api/v1/tls/ca.crt.

const settingGUICA = "gui_ca"

// GUICAPath is the address from which the root certificate is downloaded without a session.
const GUICAPath = "/api/v1/tls/ca.crt"

type guiCA struct {
	Certificate string    `json:"certificate"`
	KeyEnc      string    `json:"key_enc"`
	Fingerprint string    `json:"fingerprint_sha256"`
	CommonName  string    `json:"common_name"`
	NotAfter    time.Time `json:"not_after"`
	CreatedAt   time.Time `json:"created_at"`
}

// guiCAStore is where the root is kept (nil in tests: old behaviour, self-signed).
type guiCAStore interface {
	loadCA(ctx context.Context) (*guiCA, error)
	insertCAIfAbsent(ctx context.Context, c *guiCA) error
}

type pgGUICAStore struct{ db func() *sql.DB }

func (s pgGUICAStore) conn() (*sql.DB, error) {
	if s.db == nil || s.db() == nil {
		return nil, errNoDB
	}
	return s.db(), nil
}

func (s pgGUICAStore) loadCA(ctx context.Context) (*guiCA, error) {
	db, err := s.conn()
	if err != nil {
		return nil, err
	}
	var raw []byte
	err = db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, settingGUICA).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var c guiCA
	if err := json.Unmarshal(raw, &c); err != nil || c.Certificate == "" || c.KeyEnc == "" {
		return nil, errors.New("kök sertifika kaydı bozuk")
	}
	return &c, nil
}

func (s pgGUICAStore) insertCAIfAbsent(ctx context.Context, c *guiCA) error {
	db, err := s.conn()
	if err != nil {
		return err
	}
	b, _ := json.Marshal(c)
	_, err = db.ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW()) ON CONFLICT (key) DO NOTHING`, settingGUICA, string(b))
	return err
}

// ensureCA loads the root; if there is none (first start) it generates one with the given names. If two control-planes generate at the same time, the first writer wins.
func (t *tlsAdmin) ensureCA(ctx context.Context, hosts []string) (*guiCA, error) {
	if t.ca == nil {
		return nil, nil
	}
	if c, err := t.ca.loadCA(ctx); err != nil || c != nil {
		return c, err
	}
	certPEM, keyPEM, err := tlsmgr.NewProductCA(strings.ToUpper(randHex(3)), hosts, t.now())
	if err != nil {
		return nil, err
	}
	enc, err := secrets.Encrypt(string(keyPEM))
	if err != nil {
		return nil, err
	}
	cs, _ := tlsmgr.ParseCertificates(certPEM)
	c := &guiCA{Certificate: string(certPEM), KeyEnc: enc, Fingerprint: tlsmgr.PEMFingerprint(certPEM), CreatedAt: t.now().UTC()}
	if len(cs) > 0 {
		c.CommonName, c.NotAfter = cs[0].Subject.CommonName, cs[0].NotAfter
	}
	if err := t.ca.insertCAIfAbsent(ctx, c); err != nil {
		return nil, err
	}
	log.Printf("[gui-cert] the installation's root certificate was created: %s", c.Fingerprint)
	return t.ca.loadCA(ctx)
}

// issueFromCA issues a UI certificate from the root (chain + key PEM). Names the root does not allow are skipped and logged.
func (t *tlsAdmin) issueFromCA(ca *guiCA, hosts []string) (string, string, error) {
	key, err := secrets.Decrypt(ca.KeyEnc)
	if err != nil {
		return "", "", errors.New("kök sertifikanın anahtarı çözülemedi (GUARDIUM_SECRET_KEY değişmiş olabilir)")
	}
	chain, keyPEM, skipped, err := tlsmgr.IssueFromProductCA([]byte(ca.Certificate), []byte(key), hosts, t.now())
	if err != nil {
		return "", "", err
	}
	if len(skipped) > 0 {
		log.Printf("[gui-cert] the root certificate cannot issue certificates for these names (name constraint), they are not in the certificate: %s - upload the organization's certificate for them", strings.Join(skipped, ", "))
	}
	return string(chain), string(keyPEM), nil
}

// dnsCompanion returns only the DNS-named companion of a chain issued from the root (tlsmgr/dnsleaf.go: clients that cannot evaluate an IP name
// constraint, such as Bun/BoringSSL, get this companion when they connect by DNS name). If no companion is needed (root without IP constraint, no IP or DNS name in the leaf,
// leaf not from this root) it returns ""; the root key is decrypted only when needed.
func (t *tlsAdmin) dnsCompanion(ca *guiCA, chain string) (string, error) {
	if ca == nil || !tlsmgr.NeedsDNSCompanion([]byte(ca.Certificate), []byte(chain)) {
		return "", nil
	}
	key, err := secrets.Decrypt(ca.KeyEnc)
	if err != nil {
		return "", errors.New("kök sertifikanın anahtarı çözülemedi (GUARDIUM_SECRET_KEY değişmiş olabilir)")
	}
	c, err := tlsmgr.IssueDNSCompanion([]byte(ca.Certificate), []byte(key), []byte(chain))
	return string(c), err
}

// attachDNSCompanion installs the companion on this node's front door: if the front door understands companions (a front door of an older version does not: nothing is sent) and
// the companion it serves (served) is not this one. It returns true if it installed.
func (t *tlsAdmin) attachDNSCompanion(ctx context.Context, supported bool, served *tlsmgr.Info, companion string) (bool, error) {
	if companion == "" || !supported {
		return false, nil
	}
	if served != nil && served.Fingerprint == tlsmgr.PEMFingerprint([]byte(companion)) {
		return false, nil
	}
	status, data, err := t.gw.gwDNSLeaf(ctx, companion)
	if err != nil {
		return false, err
	}
	if status != http.StatusOK {
		return false, fmt.Errorf("ön kapı yalnız DNS adlı sertifikayı kurmadı (%d %s)", status, strings.TrimSpace(string(data)))
	}
	return true, nil
}

// syncSingleDNSCompanion adds the DNS-named companion (if missing) to the front door's certificate issued from the root on a single server. If st is nil the front door's
// state is queried; if chain is empty it is taken from the front door.
func (t *tlsAdmin) syncSingleDNSCompanion(ctx context.Context, ca *guiCA, st *tlsmgr.Status, chain string) (string, error) {
	if st == nil {
		gs, err := t.gw.gwStatus(ctx)
		if err != nil || gs.Status == nil {
			return "", err
		}
		st = gs.Status
	}
	if !st.DNSLeafSupported || st.DNSLeaf != nil || len(st.Active.IPAddresses) == 0 || len(st.Active.DNSNames) == 0 {
		return "", nil
	}
	var err error
	if chain == "" {
		if chain, err = t.gw.gwCertificate(ctx); err != nil {
			return "", err
		}
	}
	if tlsmgr.PEMFingerprint([]byte(chain)) != st.Active.Fingerprint {
		return "", nil // changed in the meantime: next round
	}
	comp, err := t.dnsCompanion(ca, chain)
	if err != nil || comp == "" {
		return "", err
	}
	ok, err := t.attachDNSCompanion(ctx, true, nil, comp)
	if err != nil || !ok {
		return "", err
	}
	return "dns-leaf " + tlsmgr.PEMFingerprint([]byte(comp)), nil
}

// chainHasCA: whether the certificate chain contains this root (whether it was issued from the root).
func chainHasCA(info tlsmgr.Info, caFP string) bool {
	for _, c := range info.Chain {
		if c.Fingerprint == caFP {
			return true
		}
	}
	return false
}

// pemChainHasCA: whether the PEM chain contains this root.
func pemChainHasCA(chainPEM, caFP string) bool {
	certs, _ := tlsmgr.ParseCertificates([]byte(chainPEM))
	for _, c := range certs {
		if tlsmgr.Fingerprint(c.Raw) == caFP {
			return true
		}
	}
	return false
}

// coversHosts: whether the certificate covers all the names the root can issue.
func coversHosts(info tlsmgr.Info, caPEM string, hosts []string) bool {
	have := map[string]bool{}
	for _, d := range info.DNSNames {
		have[strings.ToLower(d)] = true
	}
	for _, ip := range info.IPAddresses {
		if p := net.ParseIP(ip); p != nil {
			have[p.String()] = true
		}
	}
	dns, ips := tlsmgr.NormalizeHosts(hosts)
	for _, d := range dns {
		if tlsmgr.ProductCAPermits([]byte(caPEM), d) && !have[d] {
			return false
		}
	}
	for _, ip := range ips {
		if tlsmgr.ProductCAPermits([]byte(caPEM), ip.String()) && !have[ip.String()] {
			return false
		}
	}
	return true
}

// singleHosts: the names the UI certificate will cover on a single server (the front door's names + virtual IP + the public name in the installation).
func singleHosts(gwHosts []string) []string {
	out := append([]string(nil), gwHosts...)
	for _, k := range []string{"QUBESIGHT_INGEST_VIP", "QUBESIGHT_PUBLIC_HOST"} {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// syncSingleProductCert keeps a UI certificate issued from the root on a single server covering all the names and not expired. Certificates not from the root
// (created at installation, generated by the front door, uploaded by the administrator, corporate certificate restored from backup) are not touched.
func (t *tlsAdmin) syncSingleProductCert(ctx context.Context) (string, error) {
	if t.ca == nil {
		return "", nil
	}
	gs, err := t.gw.gwStatus(ctx)
	if err != nil || !gs.Enabled || gs.Status == nil {
		return "", err
	}
	a := gs.Status.Active
	if a.Source == tlsmgr.SourceCustom {
		return "", nil
	}
	hosts := singleHosts(gs.Status.Hosts)
	ca, err := t.ca.loadCA(ctx) // the root is not generated here: it is renewed only if a certificate issued from the root exists
	if err != nil || ca == nil {
		return "", err
	}
	fromCA := chainHasCA(a, ca.Fingerprint)
	if !fromCA {
		// A certificate created at installation (or generated by the front door) is not replaced on its own: the administrator has already accepted it in the browser; if it changes
		// the browser rejects new connections ("Failed to fetch"). A certificate from the root is obtained only through Settings -> GUI Certificate -> Regenerate;
		// a certificate that was issued from the root is renewed here.
		return "", nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if fromCA && coversHosts(a, ca.Certificate, hosts) && a.NotAfter.Sub(t.now()) > tlsmgr.ExpiringSoonDays*24*time.Hour {
		// The certificate is in place: the DNS-named companion is added only if it is missing (a certificate left over from before 2.0.96).
		return t.syncSingleDNSCompanion(ctx, ca, gs.Status, "")
	}
	chain, key, err := t.issueFromCA(ca, hosts)
	if err != nil {
		return "", err
	}
	status, data, err := t.gw.gwInstall(ctx, chain, key)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", fmt.Errorf("ön kapı kökten verilen sertifikayı kurmadı (%d %s)", status, strings.TrimSpace(string(data)))
	}
	changed := "product-ca " + tlsmgr.PEMFingerprint([]byte(chain))
	if dl, derr := t.syncSingleDNSCompanion(ctx, ca, nil, chain); derr != nil {
		log.Printf("[gui-cert] could not install the DNS-only certificate on the front gate: %v", derr)
	} else if dl != "" {
		changed += " " + dl
	}
	return changed, nil
}

// regenerateProduct: on a single server "regenerate" issues a new certificate from the root (if there is no root it falls back to the front door's self-signed one: false).
func (t *tlsAdmin) regenerateProduct(w http.ResponseWriter, r *http.Request, hosts []string) bool {
	ctx := r.Context()
	gs, err := t.gw.gwStatus(ctx)
	if err != nil || gs.Status == nil {
		return false
	}
	all := singleHosts(append(append([]string(nil), gs.Status.Hosts...), hosts...))
	ca, err := t.ensureCA(ctx, all)
	if err != nil || ca == nil {
		return false
	}
	chain, key, err := t.issueFromCA(ca, all)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, tlsError{Code: "generate_failed", Message: err.Error()})
		return true
	}
	status, data, err := t.gw.gwInstall(ctx, chain, key)
	if err != nil {
		t.unavailable(w, err)
		return true
	}
	if status == http.StatusOK {
		if _, derr := t.syncSingleDNSCompanion(ctx, ca, nil, chain); derr != nil {
			log.Printf("[gui-cert] could not install the DNS-only certificate on the front gate: %v", derr)
		}
	}
	t.auditResult(r, "gui_certificate_regenerate", status, data)
	relayJSON(w, status, data)
	return true
}

// caView is the root certificate section of Settings -> GUI Certificate.
func (t *tlsAdmin) caView(ctx context.Context, active *tlsmgr.Info) map[string]any {
	if t.ca == nil {
		return nil
	}
	ca, err := t.ca.loadCA(ctx)
	if err != nil || ca == nil {
		return nil
	}
	v := map[string]any{"fingerprint_sha256": ca.Fingerprint, "common_name": ca.CommonName, "not_after": ca.NotAfter, "download": GUICAPath}
	if active != nil {
		v["active_from_ca"] = chainHasCA(*active, ca.Fingerprint)
	}
	return v
}

// downloadCA: the root certificate (not secret) is downloaded without a session; it is added once to the browser/operating system as a trusted root.
func (t *tlsAdmin) downloadCA(w http.ResponseWriter, r *http.Request) {
	if t.ca == nil {
		http.NotFound(w, r)
		return
	}
	ca, err := t.ca.loadCA(r.Context())
	if err != nil || ca == nil {
		writeJSONErrorLoc(w, http.StatusNotFound, L("kök sertifika henüz yok", "there is no root certificate yet"))
		return
	}
	w.Header().Set("Content-Type", "application/x-x509-ca-cert")
	w.Header().Set("Content-Disposition", `attachment; filename="qubesight-root-ca.crt"`)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write([]byte(ca.Certificate))
}

// guiOriginProductCA: the origin of a certificate issued from the root in the cluster certificate record (it is the product's own: the cluster renews it itself).
const guiOriginProductCA = "product-ca"

// productClusterCert: the product certificate for the cluster: from the root if there is one, otherwise (tests) self-signed.
func (t *tlsAdmin) productClusterCert(ca *guiCA, hosts []string, now time.Time) (certPEM, keyPEM, origin string, err error) {
	if ca != nil {
		c, k, err := t.issueFromCA(ca, hosts)
		return c, k, guiOriginProductCA, err
	}
	c, k, err := tlsmgr.GenerateSelfSigned(hosts, now)
	return string(c), string(k), tlsmgr.SourceSelfSigned, err
}

// errNoProductCA: the installation's root certificate does not exist yet (the front door generates it on first start).
var errNoProductCA = errors.New("kurulumun kök sertifikası yok (Ayarlar → Web sertifikası (HTTPS); ön kapı ilk açılışta üretir)")

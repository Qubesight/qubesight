// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/testutil"
)

// testGuardiumPKI: a CA and an appliance certificate signed by it WITHOUT an IP SAN (as Guardium presents), plus an unrelated CA.
func testGuardiumPKI(t *testing.T) (caPEM, otherCAPEM string, serverCert tls.Certificate) {
	t.Helper()
	newCA := func(cn string) (*x509.Certificate, *ecdsa.PrivateKey, string) {
		k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		tpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: cn}, NotBefore: time.Now().Add(-time.Hour),
			NotAfter: time.Now().Add(24 * time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
		der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
		if err != nil {
			t.Fatal(err)
		}
		c, _ := x509.ParseCertificate(der)
		return c, k, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	}
	ca, caKey, caPEM := newCA("Guardium Test CA")
	_, _, otherCAPEM = newCA("Unrelated CA")
	lk, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	leaf := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano() + 1), Subject: pkix.Name{CommonName: "guardium-cm.local"},
		DNSNames: []string{"guardium-cm.local"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, leaf, ca, &lk.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	return caPEM, otherCAPEM, tls.Certificate{Certificate: [][]byte{der}, PrivateKey: lk}
}

// Lab, Oct 24: the appliance is addressed by IP and its certificate has no IP SAN. Full verification refuses it; the "ca" mode
// accepts it when (and only when) the administrator's CA signed it; "insecure" accepts anything.
func TestGuardiumTLSModesAgainstApplianceWithoutIPSAN(t *testing.T) {
	caPEM, otherPEM, cert := testGuardiumPKI(t)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	srv.StartTLS()
	defer srv.Close()
	get := func(s GuardiumTLSSettings) error {
		pool, err := s.validate()
		if err != nil {
			return err
		}
		c := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: guardiumTLSConfigFor(s, pool)}}
		resp, err := c.Get(srv.URL)
		if err == nil {
			resp.Body.Close()
		}
		return err
	}
	if err := get(GuardiumTLSSettings{Mode: guardiumTLSVerify}); err == nil {
		t.Fatal("full verification must refuse a certificate without the IP in its names")
	}
	if err := get(GuardiumTLSSettings{Mode: guardiumTLSCA, CAPEM: caPEM}); err != nil {
		t.Fatalf("the CA mode must accept the appliance signed by the trusted CA: %v", err)
	}
	if err := get(GuardiumTLSSettings{Mode: guardiumTLSCA, CAPEM: otherPEM}); err == nil || !strings.Contains(err.Error(), "not signed by the trusted CA") {
		t.Fatalf("the CA mode must refuse a certificate from another CA: %v", err)
	}
	// Lab CM: only the appliance certificate is presented, its issuer ("Guardium Auto-Generated CA") is not. Trusting the appliance
	// certificate itself pins it.
	leafPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]}))
	if err := get(GuardiumTLSSettings{Mode: guardiumTLSCA, CAPEM: leafPEM}); err != nil {
		t.Fatalf("trusting the appliance certificate itself must work without its CA: %v", err)
	}
	if err := get(GuardiumTLSSettings{Mode: guardiumTLSInsecure}); err != nil {
		t.Fatalf("insecure mode accepts anything: %v", err)
	}
	if _, err := (GuardiumTLSSettings{Mode: guardiumTLSCA, CAPEM: "not a pem"}).validate(); err == nil {
		t.Fatal("CA mode without a certificate must be rejected")
	}
	if _, err := (GuardiumTLSSettings{Mode: "maybe"}).validate(); err == nil {
		t.Fatal("unknown mode must be rejected")
	}
}

// The setting lives in PostgreSQL: a legacy installation's .env choice is stored once; a process without the legacy variable (new
// installation, worker) stores nothing and accepts the appliance certificates (default); once stored, the database wins over the environment.
func TestGuardiumTLSSettingIsStoredInPostgresAndSeededOnce(t *testing.T) {
	pg := testutil.Postgres(t)
	ctx := context.Background()
	count := func() int {
		var n int
		_ = pg.QueryRow(`SELECT count(*) FROM system_settings WHERE key = $1`, settingGuardiumTLS).Scan(&n)
		return n
	}
	t.Setenv(guardiumTLSLegacyEnv, "")
	s, err := loadGuardiumTLS(ctx, pg)
	if err != nil || s.Mode != guardiumTLSInsecure || s.FromInstall || count() != 0 {
		t.Fatalf("without the legacy variable: appliance certificates accepted (default), nothing stored: %+v %v rows=%d", s, err, count())
	}
	t.Setenv(guardiumTLSLegacyEnv, "true")
	s, err = loadGuardiumTLS(ctx, pg)
	if err != nil || s.Mode != guardiumTLSInsecure || !s.FromInstall || count() != 1 {
		t.Fatalf("legacy .env choice must be stored once: %+v %v rows=%d", s, err, count())
	}
	caPEM, _, _ := testGuardiumPKI(t)
	if err := saveGuardiumTLS(ctx, pg, GuardiumTLSSettings{Mode: guardiumTLSCA, CAPEM: caPEM, UpdatedBy: "admin"}); err != nil {
		t.Fatal(err)
	}
	s, err = loadGuardiumTLS(ctx, pg)
	if err != nil || s.Mode != guardiumTLSCA || s.CAPEM != caPEM {
		t.Fatalf("the stored setting wins over the environment: %+v %v", s, err)
	}

	// The process-wide cache reads the same row (worker and control plane share it through PostgreSQL).
	setGuardiumTLSSource(func() *sql.DB { return pg })
	defer setGuardiumTLSSource(nil)
	if cur, pool := currentGuardiumTLS(); cur.Mode != guardiumTLSCA || pool == nil {
		t.Fatalf("cache must load the stored CA: %+v", cur)
	}
}

func TestGuardiumTLSHandlerValidatesAndStores(t *testing.T) {
	pg := testutil.Postgres(t)
	t.Setenv(guardiumTLSLegacyEnv, "")
	gm := &GuardiumManager{}
	gm.SetDB(pg)
	defer setGuardiumTLSSource(nil)
	do := func(method, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/api/v1/guardium/tls", strings.NewReader(body))
		req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{Username: "admin", Role: auth.RoleAdmin}))
		w := httptest.NewRecorder()
		gm.GuardiumTLSHandler(w, req)
		return w
	}
	if w := do(http.MethodGet, ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"mode":"insecure"`) {
		t.Fatalf("default: %d %s", w.Code, w.Body.String())
	}
	if w := do(http.MethodPut, `{"mode":"ca","ca_pem":"garbage"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("CA mode without a certificate must be refused: %d %s", w.Code, w.Body.String())
	}
	caPEM, _, _ := testGuardiumPKI(t)
	pemJSON, _ := json.Marshal(caPEM)
	body := `{"mode":"ca","ca_pem":` + string(pemJSON) + `}`
	if w := do(http.MethodPut, body); w.Code != http.StatusOK {
		t.Fatalf("store CA: %d %s", w.Code, w.Body.String())
	}
	if cur, _ := currentGuardiumTLS(); cur.Mode != guardiumTLSCA || cur.UpdatedBy != "admin" {
		t.Fatalf("a change applies at once in this process: %+v", cur)
	}
	if w := do(http.MethodPut, `{"mode":"verify","ca_pem":"ignored"}`); w.Code != http.StatusOK || strings.Contains(w.Body.String(), "ignored") {
		t.Fatalf("verify mode keeps no CA: %d %s", w.Code, w.Body.String())
	}
}

// useGuardiumTLSForTest pins this process's Guardium TLS setting for one test (no PostgreSQL).
func useGuardiumTLSForTest(t *testing.T, s GuardiumTLSSettings) {
	t.Helper()
	pool, err := s.validate()
	if err != nil {
		t.Fatal(err)
	}
	st := &guardiumTLSState
	st.mu.Lock()
	oldSrc, oldAt, oldS, oldPool := st.src, st.at, st.s, st.pool
	st.src, st.at, st.s, st.pool = nil, time.Now().Add(24*time.Hour), s, pool
	st.mu.Unlock()
	t.Cleanup(func() {
		st.mu.Lock()
		st.src, st.at, st.s, st.pool = oldSrc, oldAt, oldS, oldPool
		st.mu.Unlock()
	})
}

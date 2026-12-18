// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/pgdsn"
)

// Setup commands (`setup backup-postgres` etc.) connect in the same container as the service with the same encryption as the service: if POSTGRES_SSLMODE is absent,
// sslmode is taken from the service's DSN, and if a cluster CA (QUBESIGHT_PG_TLS_CA) exists the DSN is upgraded to verify-ca. Previously the command connected with
// sslmode=disable and failed with "no encryption" against a pg_hba that enforces hostssl.
func TestSetupCLIUsesTheServiceSSLMode(t *testing.T) {
	t.Setenv(pgdsn.TLSCAEnv, "")
	t.Setenv("POSTGRES_SSLMODE", "")
	t.Setenv("POSTGRES_ADMIN_DSN", "")
	t.Setenv("POSTGRES_METADATA_DSN", "")
	t.Setenv("POSTGRES_PASSWORD", "x")
	t.Setenv("POSTGRES_PASSWORD_FILE", "/nonexistent")
	t.Setenv("POSTGRES_ADMIN_PASSWORD_FILE", "/nonexistent")
	t.Setenv("POSTGRES_RUNTIME_PASSWORD_FILE", "/nonexistent")

	mode := func() string {
		t.Helper()
		cfg, err := DefaultMetadataConfig()
		if err != nil {
			t.Fatal(err)
		}
		return cfg.SSLMode
	}
	if m := mode(); m != "disable" {
		t.Fatalf("hiçbir ipucu yokken eski varsayılan disable: %q", m)
	}
	t.Setenv("POSTGRES_METADATA_DSN", "postgres://a:b@h:5432/d?sslmode=require")
	if m := mode(); m != "require" {
		t.Fatalf("servis DSN'inin sslmode'u alınmalı: %q", m)
	}
	t.Setenv("POSTGRES_ADMIN_DSN", "host=h user=u sslmode=verify-full sslrootcert=/x")
	if m := mode(); m != "require" {
		t.Fatalf("verify-full (kendi CA dosyasına bağlı) require olarak alınmalı: %q", m)
	}
	t.Setenv("POSTGRES_SSLMODE", "prefer")
	if m := mode(); m != "prefer" {
		t.Fatalf("açık POSTGRES_SSLMODE kazanır: %q", m)
	}

	// Cluster node: service DSN sslmode=disable + cluster CA -> both the service and the command use verify-ca.
	t.Setenv("POSTGRES_SSLMODE", "")
	t.Setenv("POSTGRES_ADMIN_DSN", "host='10.0.0.1' port='5432' user='qubesight_admin' password='p' dbname='qubesight_metadata' sslmode=disable target_session_attrs=read-write connect_timeout=5")
	t.Setenv(pgdsn.TLSCAEnv, setupTestCA(t))
	c := &MetadataConfig{Host: "metadata-db", Port: "5432", Database: "qubesight_metadata", AdminUser: "qubesight_admin", AdminPassword: "p",
		RuntimeUser: "qubesight_app", RuntimePassword: "r", SSLMode: mode()}
	for name, dsn := range map[string]string{"admin": c.AdminDSN(), "runtime": c.RuntimeDSN(), "tool": c.AdminToolDSN(context.Background())} {
		if pgdsn.SSLMode(dsn) != "verify-ca" || !strings.Contains(dsn, "sslrootcert=") {
			t.Fatalf("%s DSN küme CA'sıyla verify-ca olmalı: %s", name, MaskDSN(dsn))
		}
	}
	c.Host = "pg-a,pg-b"
	if dsn := c.AdminDSN(); pgdsn.SSLMode(dsn) != "verify-ca" || strings.Count(dsn, "sslrootcert=") != 1 {
		t.Fatalf("çok sunucu: %s", MaskDSN(dsn))
	}
}

func setupTestCA(t *testing.T) string {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "qs-setup-test-ca"}, NotBefore: time.Now(), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

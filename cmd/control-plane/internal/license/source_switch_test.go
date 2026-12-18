// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package license

import (
	"context"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/capabilities"
	"github.com/qubesight/control-plane/internal/metadata"
)

// 2.0.140 source -> official switch: a licence key entered on a source build is stored and validated, stays stored over the build switch (same
// database), and turns Enterprise on as soon as the official build installs the licence check.
func TestLicenceEnteredOnSourceBuildActivatesAfterTheSwitch(t *testing.T) {
	ctx := context.Background()
	repo := metadata.NewMemoryRepository()
	keys := NewTrustedKeyStore()
	claims := LicenseClaims{LicenseID: "lic-sw", CustomerID: "c1", Edition: "enterprise", ExpiresAt: time.Now().Add(30 * 24 * time.Hour).Unix()}
	tok, priv := generateES256Token(t, claims, "k1")
	_ = keys.AddPublicKey("k1", &priv.PublicKey)

	// Source build: no licence check is ever installed, so nothing Enterprise runs, but the key is accepted and stored.
	capabilities.SetLicenseCheck(nil)
	t.Cleanup(func() { capabilities.SetLicenseCheck(nil) })
	src := NewLicenseManager(repo, keys, "d", "n")
	if err := src.Init(ctx); err != nil {
		t.Fatal(err)
	}
	if st, err := src.UploadLicense(ctx, tok, "admin"); err != nil || !st.Valid {
		t.Fatalf("source build must store and validate the key: %+v %v", st, err)
	}
	if capabilities.Licensed() {
		t.Fatal("a source build without the check must not be Enterprise, key or not")
	}

	// Official build starts on the same database: Init loads the stored key, installing the check flips the gate.
	off := NewLicenseManager(repo, keys, "d", "n")
	if err := off.Init(ctx); err != nil {
		t.Fatal(err)
	}
	capabilities.SetLicenseCheck(off.IsEnterprise)
	if !off.IsEnterprise() || !capabilities.Licensed() {
		t.Fatal("the stored key must activate Enterprise after the switch")
	}
}

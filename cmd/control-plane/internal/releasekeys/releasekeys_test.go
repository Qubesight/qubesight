// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package releasekeys

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The IDs of the embedded keys must match the key files held by the publisher (a wrongly copied constant would make the product accept no patch at all).
func TestEmbeddedKeysAreTheGeneratedReleaseKeys(t *testing.T) {
	if Signing().ID != "6ac4a89bb63b913f" || Recovery().ID != "3932d24bfdf8bcf5" {
		t.Fatalf("gömülü kimlikler: imza %s, kurtarma %s", Signing().ID, Recovery().ID)
	}
	if len(Embedded()) != 2 {
		t.Fatalf("iki gömülü anahtar beklenir: %d", len(Embedded()))
	}
}

// The old key whose private seed sits in the repository is not trusted by any path.
func TestTheOldKeyWhoseSeedIsInTheRepositoryIsRevoked(t *testing.T) {
	raw, _ := base64.StdEncoding.DecodeString("CbrcDbRkkrhMNGFU9ErPePqfZUjuvjOCOTZQE0M1ums=")
	id := ID(ed25519.PublicKey(raw))
	if !IsRevoked(id) || RevocationReason(id) == "" {
		t.Fatalf("eski anahtar (%s) iptal listesinde olmalı", id)
	}
	for _, k := range Embedded() {
		if k.ID == id {
			t.Fatal("eski anahtar gömülü güvenilir anahtarlar arasında olmamalı")
		}
	}
}

func newKey(t *testing.T, name string) (Key, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return Key{Name: name, ID: ID(pub), Pub: pub}, priv
}

func TestRevocationRecordsOnlyFromTheRecoveryKey(t *testing.T) {
	recovery, recoveryPriv := newKey(t, "recovery")
	signing, signingPriv := newKey(t, "signing")

	rec, err := SignRevocation(recoveryPriv, Revocation{KeyID: signing.ID, Reason: "çalındı", RevokedAt: "2026-10-20"})
	if err != nil {
		t.Fatal(err)
	}
	r, err := verifyRevocationWith(rec, recovery)
	if err != nil || r.KeyID != signing.ID {
		t.Fatalf("kurtarma anahtarıyla imzalı kayıt kabul edilmeli: %+v %v", r, err)
	}

	// Someone who steals the signing key cannot revoke the recovery key.
	forged, _ := SignRevocation(signingPriv, Revocation{KeyID: recovery.ID, Reason: "saldırgan"})
	if _, err := verifyRevocationWith(forged, recovery); err == nil {
		t.Fatal("imza anahtarıyla imzalı iptal kaydı reddedilmeli")
	}
	// The recovery key cannot revoke itself.
	self, _ := SignRevocation(recoveryPriv, Revocation{KeyID: recovery.ID})
	if _, err := verifyRevocationWith(self, recovery); err == nil {
		t.Fatal("kurtarma anahtarının kendini iptal etmesi reddedilmeli")
	}
	// If the content is changed the signature does not hold.
	tampered := []byte(strings.Replace(string(rec), signing.ID[:4], "ffff", 1))
	if _, err := verifyRevocationWith(tampered, recovery); err == nil {
		t.Fatal("değiştirilmiş kayıt reddedilmeli")
	}
	// The real embedded recovery key does not accept someone else's record.
	if _, err := VerifyRevocation(rec); err == nil {
		t.Fatal("gömülü kurtarma anahtarıyla imzalanmamış kayıt reddedilmeli")
	}
}

func TestLoadRevocationsReportsInvalidRecords(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "x.revoke"), []byte(`{"revocation":{},"signer_key_id":"0000000000000000","signature":""}`), 0o600); err != nil {
		t.Fatal(err)
	}
	revs, errs := LoadRevocations(dir)
	if len(revs) != 0 || len(errs) != 1 {
		t.Fatalf("geçersiz kayıt hata olarak bildirilmeli: %v %v", revs, errs)
	}
	if revs, errs := LoadRevocations(filepath.Join(dir, "yok")); len(revs) != 0 || errs != nil {
		t.Fatal("olmayan dizin hata değildir")
	}
}

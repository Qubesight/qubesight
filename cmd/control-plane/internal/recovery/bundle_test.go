// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package recovery

import (
	"bytes"
	"crypto/sha256"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/secrets"
)

func TestSealOpenRoundTripAndTamperDetection(t *testing.T) {
	t.Setenv("GUARDIUM_SECRET_KEY", "abc123def456")
	t.Setenv("QUBESIGHT_MFA_KEY", "mfa0011223344")
	t.Setenv("BACKUP_ENCRYPTION_KEY", "")
	b := Current("2.0.13")
	if b.DefaultKey || b.Env["GUARDIUM_SECRET_KEY"] != "abc123def456" || b.Env["QUBESIGHT_MFA_KEY"] != "mfa0011223344" {
		t.Fatalf("etkin anahtarlar pakete girmeli: %+v", b)
	}
	if _, ok := b.Env["BACKUP_ENCRYPTION_KEY"]; ok {
		t.Fatal("boş anahtar pakete girmemeli")
	}
	if _, err := Seal(b, "kısa"); err == nil {
		t.Fatal("kısa parola reddedilmeli")
	}
	sealed, err := Seal(b, "doğru-parola-123")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, []byte("abc123def456")) || bytes.Contains(sealed, []byte("mfa0011223344")) {
		t.Fatal("anahtarlar dosyada açık metin olmamalı")
	}
	got, err := Open(sealed, "doğru-parola-123")
	if err != nil || got.Env["GUARDIUM_SECRET_KEY"] != "abc123def456" || got.SourceVersion != "2.0.13" {
		t.Fatalf("açılmalı: %+v %v", got, err)
	}
	if _, err := Open(sealed, "yanlış-parola-123"); err != ErrWrongPassphrase {
		t.Fatalf("yanlış parola: %v", err)
	}
	tampered := bytes.Replace(sealed, []byte(`"ciphertext": "`), []byte(`"ciphertext": "A`), 1)
	if _, err := Open(tampered, "doğru-parola-123"); err == nil {
		t.Fatal("değiştirilmiş paket reddedilmeli")
	}
	lines, err := got.EnvLines()
	if err != nil || strings.Join(lines, ",") != "GUARDIUM_SECRET_KEY=abc123def456,QUBESIGHT_MFA_KEY=mfa0011223344" {
		t.Fatalf("env satırları: %v %v", lines, err)
	}
}

// If there is no GUARDIUM_SECRET_KEY on the primary the product uses the default key; the bundle explicitly carries and marks that key (so that DR can open the same data).
func TestDefaultKeyIsCarriedAndMatchesTheSecretsPackage(t *testing.T) {
	t.Setenv("GUARDIUM_SECRET_KEY", "")
	b := Current("dev")
	if !b.DefaultKey {
		t.Fatal("varsayılan anahtar işaretlenmeli")
	}
	if sum := sha256.Sum256([]byte(b.Env["GUARDIUM_SECRET_KEY"])); !bytes.Equal(sum[:], secrets.SharedKey()) {
		t.Fatal("paketteki varsayılan anahtar secrets paketinin kullandığıyla aynı olmalı")
	}
}

func TestOnlyAllowedKeysAndSafeValues(t *testing.T) {
	if _, err := Seal(Bundle{Format: Format, Env: map[string]string{"POSTGRES_PASSWORD": "x"}}, "uzun-bir-parola-1"); err == nil {
		t.Fatal("izin verilmeyen anahtar pakete girmemeli")
	}
	if _, err := (Bundle{Env: map[string]string{"GUARDIUM_SECRET_KEY": "a\nEVIL=1"}}).EnvLines(); err == nil {
		t.Fatal("satır sonlu değer .env'ye yazılmamalı")
	}
	if _, err := Open([]byte(`{"format":"qubesight-recovery-v1","kdf":"scrypt","n":2,"r":1,"p":1}`), "uzun-bir-parola-1"); err == nil {
		t.Fatal("zayıf KDF parametreleri reddedilmeli")
	}
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package secrets

import (
	"bytes"
	"crypto/sha256"
	"testing"
)

func TestEncryptWithAndDecryptWithRoundTripAndRejectAWrongKey(t *testing.T) {
	a := sha256.Sum256([]byte("key-a"))
	b := sha256.Sum256([]byte("key-b"))
	enc, err := EncryptWith(a[:], "gizli değer")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := DecryptWith(a[:], enc); err != nil || got != "gizli değer" {
		t.Fatalf("aynı anahtarla açılmalı: %q %v", got, err)
	}
	if _, err := DecryptWith(b[:], enc); err == nil {
		t.Fatal("yanlış anahtar hata vermeli (çöp üretmemeli)")
	}
	if again, _ := EncryptWith(a[:], "gizli değer"); again == enc {
		t.Fatal("her mühür rastgele nonce taşımalı")
	}
	if got, err := EncryptWith(a[:], ""); err != nil || got != "" {
		t.Fatalf("boş değer boş kalır: %q %v", got, err)
	}
	if got, err := DecryptWith(a[:], ""); err != nil || got != "" {
		t.Fatalf("boş değer boş kalır: %q %v", got, err)
	}
	if _, err := EncryptWith([]byte("short"), "x"); err == nil {
		t.Fatal("geçersiz anahtar uzunluğu hata vermeli")
	}
}

// Encrypt/Decrypt are EncryptWith/DecryptWith with the server key: adding a separate key must not break existing sealed values (LDAP/SMTP/Guardium passwords).
func TestEncryptAndDecryptStayCompatibleWithTheServerKey(t *testing.T) {
	t.Setenv("GUARDIUM_SECRET_KEY", "server-key-0123456789")
	key := SharedKey()
	if !bytes.Equal(key, func() []byte { s := sha256.Sum256([]byte("server-key-0123456789")); return s[:] }()) {
		t.Fatal("sunucu anahtarı GUARDIUM_SECRET_KEY'in SHA-256'sıdır")
	}
	enc, err := Encrypt("parola")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := DecryptWith(key, enc); err != nil || got != "parola" {
		t.Fatalf("Encrypt çıktısı sunucu anahtarıyla açılmalı: %q %v", got, err)
	}
	enc2, err := EncryptWith(key, "parola")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := Decrypt(enc2); err != nil || got != "parola" {
		t.Fatalf("EncryptWith(sunucu anahtarı) çıktısı Decrypt ile açılmalı: %q %v", got, err)
	}
}

func TestProductionStartupRejectsThePublishedDevelopmentKey(t *testing.T) {
	flags := []string{"ENVIRONMENT", "NODE_ENV", "DEPLOYMENT_ENV", "REQUIRE_POSTGRES"}
	for _, flag := range flags {
		t.Setenv(flag, "")
	}
	t.Setenv("GUARDIUM_SECRET_KEY", "")
	if err := ValidateProductionKey(); err != nil {
		t.Fatal("development compatibility: ", err)
	}
	for _, flag := range flags {
		value := "production"
		if flag == "REQUIRE_POSTGRES" {
			value = "true"
		}
		t.Setenv(flag, value)
		for _, key := range []string{"", "  ", "qubesight-dev-guardium-secret"} {
			t.Setenv("GUARDIUM_SECRET_KEY", key)
			if ValidateProductionKey() == nil {
				t.Fatalf("%s accepted the public development key", flag)
			}
		}
		t.Setenv("GUARDIUM_SECRET_KEY", "private-deployment-key-retained-across-restarts")
		if err := ValidateProductionKey(); err != nil {
			t.Fatal(err)
		}
		t.Setenv(flag, "")
	}
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package backupkey

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/qubesight/control-plane/internal/backup"
)

func TestPassphraseKeyRoundTrip(t *testing.T) {
	if _, _, err := New("kisa", ""); err == nil {
		t.Fatal("kısa parola reddedilmeli")
	}
	if _, _, err := New(" bosluklu-parola-123", ""); err == nil {
		t.Fatal("boşlukla başlayan parola reddedilmeli")
	}
	d, key, err := New("dogru-at-pil-zımba-42", "kasadaki zarf")
	if err != nil {
		t.Fatal(err)
	}
	// The ID in the archive header (internal/backup) and the descriptor ID are the same computation.
	if d.KeyID != backup.KeyID(key) {
		t.Fatalf("anahtar kimliği arşiv biçimiyle aynı olmalı: %s %s", d.KeyID, backup.KeyID(key))
	}
	raw, _ := json.Marshal(d)
	parsed, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	again, err := Unlock(parsed, "dogru-at-pil-zımba-42")
	if err != nil || string(again) != string(key) {
		t.Fatalf("aynı parola aynı anahtarı vermeli: %v", err)
	}
	if _, err := Unlock(parsed, "yanlis-parola-0000"); !errors.Is(err, ErrWrongPassphrase) {
		t.Fatalf("yanlış parola: %v", err)
	}
	// The same passphrase produces a different key in a new descriptor (random salt).
	d2, key2, _ := New("dogru-at-pil-zımba-42", "")
	if d2.KeyID == d.KeyID || string(key2) == string(key) {
		t.Fatal("her tanımın tuzu farklı olmalı")
	}
}

func TestEscrowIsBoundToTheKey(t *testing.T) {
	_, key, _ := New("emanet-parolasi-123", "")
	_, other, _ := New("emanet-parolasi-123", "")
	env := map[string]string{"GUARDIUM_SECRET_KEY": "sunucu-anahtari"}
	s, err := Seal(key, env)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]string
	if err := Open(key, s, &got); err != nil || got["GUARDIUM_SECRET_KEY"] != "sunucu-anahtari" {
		t.Fatalf("emanet açılmalı: %v %v", got, err)
	}
	if err := Open(other, s, &got); !errors.Is(err, ErrWrongPassphrase) {
		t.Fatalf("başka anahtar açamamalı: %v", err)
	}
	s.Ciphertext = s.Ciphertext[:len(s.Ciphertext)-4] + "AAAA"
	if err := Open(key, s, &got); err == nil {
		t.Fatal("değiştirilmiş emanet açılmamalı")
	}
}

// Default passphrase: it is not subject to the length rule, the descriptor is marked; an empty passphrase or the default passphrase opens it. If another passphrase is entered
// the mark in the descriptor is not looked at: wrong passphrase (a fake "default" descriptor cannot disable the entered passphrase).
func TestDefaultPassphraseKey(t *testing.T) {
	d, key, err := NewDefault()
	if err != nil || !d.Default || d.Hint != "" {
		t.Fatalf("varsayılan anahtar: %+v %v", d, err)
	}
	for _, p := range []string{"", DefaultPassphrase} {
		got, err := Unlock(d, p)
		if err != nil || string(got) != string(key) {
			t.Fatalf("varsayılan tanım %q ile açılmalı: %v", p, err)
		}
	}
	if _, err := Unlock(d, "baska-bir-parola-2026"); err != ErrWrongPassphrase {
		t.Fatalf("girilen parola varsayılanla değiştirilmemeli: %v", err)
	}
	d2, _, err := New("yoneticinin-parolasi-1", "")
	if err != nil || d2.Default {
		t.Fatal(err)
	}
	if _, err := Unlock(d2, ""); err != ErrWrongPassphrase {
		t.Fatalf("yöneticinin tanımı boş parolayla açılmamalı: %v", err)
	}
	if _, _, err := New(DefaultPassphrase, ""); err == nil {
		t.Fatal("yönetici varsayılan (kısa) parolayı kendi parolası olarak kaydedememeli")
	}
}

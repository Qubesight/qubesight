// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package backupkey derives the backup encryption key from the passphrase set by the administrator. Purpose: even if all servers are lost, with only the backup
// location and the passphrase both the PostgreSQL backup (settings) and the encrypted values in the database (integration passwords, MFA secrets) can be opened.
//
// Key = scrypt(passphrase, salt). The salt and parameters are not secret: they are written to every backup target as a "key descriptor" (Descriptor, keys/<id>.json).
// Inside the descriptor the server's secret keys (GUARDIUM_SECRET_KEY, QUBESIGHT_MFA_KEY...) are sealed with the same derived key; someone without the passphrase
// cannot read anything from the descriptor and the backup. So that scheduled backups can be taken without asking for the passphrase, the server keeps the derived key
// encrypted with its own key (PostgreSQL); if the server is lost this copy is not needed.
//
// When the passphrase is changed a new salt and a new key ID are created; old backups continue to be opened with the old passphrase (the old descriptors stay in the target).
package backupkey

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"golang.org/x/crypto/scrypt"
)

// Format is the key descriptor format.
const Format = "qubesight-backup-key-v1"

// MinPassphrase is the minimum length of a backup passphrase set by the administrator.
const MinPassphrase = 12

// DefaultPassphrase: unless the administrator sets a passphrase, backups are encrypted with this publicly known passphrase. The purpose is that the backup can be
// opened even if the server is lost; it provides no confidentiality (whoever gets the file can open it), so the backup panel asks for it to be changed.
const DefaultPassphrase = "qubesight"

const scryptN, scryptR, scryptP = 1 << 15, 8, 1

// Descriptor is the non-secret description of a backup passphrase (salt, parameters, key ID) and the optional sealed server keys.
type Descriptor struct {
	Format    string    `json:"format"`
	KDF       string    `json:"kdf"`
	N         int       `json:"n"`
	R         int       `json:"r"`
	P         int       `json:"p"`
	Salt      string    `json:"salt"`
	KeyID     string    `json:"key_id"`
	CreatedAt time.Time `json:"created_at"`
	// Hint: an optional note written by the administrator to remind of the passphrase (must not contain secret information).
	Hint string `json:"hint,omitempty"`
	// Default: the key was derived from DefaultPassphrase (the administrator did not set a passphrase).
	Default bool `json:"default,omitempty"`
	// Escrow: the server's secret keys, sealed with the derived key using AES-256-GCM (JSON {env: {...}, ...}).
	Escrow *Sealed `json:"escrow,omitempty"`
}

// Sealed is data sealed with AES-256-GCM.
type Sealed struct {
	Nonce      string    `json:"nonce"`
	Ciphertext string    `json:"ciphertext"`
	SealedAt   time.Time `json:"sealed_at"`
}

// KeyIDOf is the short fingerprint of the key. It is the SAME computation as internal/backup.KeyID: the ID in the archive header is the name of the descriptor file.
func KeyIDOf(key []byte) string {
	sum := sha256.Sum256(append([]byte("qsb-keyid:"), key...))
	return hex.EncodeToString(sum[:4])
}

// ValidatePassphrase checks the minimum requirements of the passphrase.
func ValidatePassphrase(p string) error {
	if strings.TrimSpace(p) != p {
		return errors.New("yedek parolası boşlukla başlayıp bitemez")
	}
	if len([]rune(p)) < MinPassphrase {
		return fmt.Errorf("yedek parolası en az %d karakter olmalı", MinPassphrase)
	}
	return nil
}

// New produces a new key and descriptor from the passphrase (random salt).
func New(passphrase, hint string) (Descriptor, []byte, error) {
	if err := ValidatePassphrase(passphrase); err != nil {
		return Descriptor{}, nil, err
	}
	return derive(passphrase, hint)
}

// NewDefault produces the key and descriptor from DefaultPassphrase (the length rule is only for the administrator's passphrase).
func NewDefault() (Descriptor, []byte, error) {
	d, key, err := derive(DefaultPassphrase, "")
	d.Default = true
	return d, key, err
}

func derive(passphrase, hint string) (Descriptor, []byte, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return Descriptor{}, nil, err
	}
	key, err := scrypt.Key([]byte(passphrase), salt, scryptN, scryptR, scryptP, 32)
	if err != nil {
		return Descriptor{}, nil, err
	}
	d := Descriptor{Format: Format, KDF: "scrypt", N: scryptN, R: scryptR, P: scryptP, Salt: base64.StdEncoding.EncodeToString(salt),
		KeyID: KeyIDOf(key), CreatedAt: time.Now().UTC(), Hint: strings.TrimSpace(hint)}
	return d, key, nil
}

// ErrWrongPassphrase: the passphrase does not belong to this descriptor.
var ErrWrongPassphrase = errors.New("yedek parolası yanlış (bu yedeğin anahtarıyla eşleşmiyor)")

// Unlock re-derives the key from the descriptor and the passphrase; if the key ID does not match ErrWrongPassphrase is returned. If the passphrase is empty DefaultPassphrase
// is tried. An entered passphrase is never replaced with the default: if someone who can write to the backup location left a fake backup marked "default", an administrator
// who enters their own passphrase must not open it unknowingly (they get a wrong passphrase error).
func Unlock(d Descriptor, passphrase string) ([]byte, error) {
	if passphrase == "" {
		passphrase = DefaultPassphrase
	}
	if d.Format != Format || d.KDF != "scrypt" {
		return nil, errors.New("geçerli bir QubeSight yedek anahtarı tanımı değil")
	}
	if d.N < 1<<14 || d.N > 1<<20 || d.R < 1 || d.R > 32 || d.P < 1 || d.P > 16 {
		return nil, errors.New("yedek anahtarı tanımının parametreleri geçersiz")
	}
	salt, err := base64.StdEncoding.DecodeString(d.Salt)
	if err != nil || len(salt) < 16 {
		return nil, errors.New("yedek anahtarı tanımı bozuk")
	}
	key, err := scrypt.Key([]byte(passphrase), salt, d.N, d.R, d.P, 32)
	if err != nil {
		return nil, err
	}
	if KeyIDOf(key) != d.KeyID {
		return nil, ErrWrongPassphrase
	}
	return key, nil
}

func aead(key []byte) (cipher.AEAD, error) {
	if len(key) != 32 {
		return nil, errors.New("anahtar 32 bayt olmalı")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// aad: the seal is bound to the descriptor (it cannot be moved to the descriptor of another key ID).
func aad(keyID string) []byte { return []byte(Format + "|escrow|" + keyID) }

// Seal seals the value (JSON) with the derived key.
func Seal(key []byte, v any) (*Sealed, error) {
	g, err := aead(key)
	if err != nil {
		return nil, err
	}
	plain, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, g.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	ct := g.Seal(nil, nonce, plain, aad(KeyIDOf(key)))
	return &Sealed{Nonce: base64.StdEncoding.EncodeToString(nonce), Ciphertext: base64.StdEncoding.EncodeToString(ct), SealedAt: time.Now().UTC()}, nil
}

// Open opens the sealed value.
func Open(key []byte, s *Sealed, v any) error {
	if s == nil {
		return errors.New("mühürlü içerik yok")
	}
	g, err := aead(key)
	if err != nil {
		return err
	}
	nonce, e1 := base64.StdEncoding.DecodeString(s.Nonce)
	ct, e2 := base64.StdEncoding.DecodeString(s.Ciphertext)
	if e1 != nil || e2 != nil || len(nonce) != g.NonceSize() {
		return errors.New("mühürlü içerik bozuk")
	}
	plain, err := g.Open(nil, nonce, ct, aad(KeyIDOf(key)))
	if err != nil {
		return ErrWrongPassphrase
	}
	return json.Unmarshal(plain, v)
}

// FileName is the name of the descriptor in the backup target (under the prefix).
func FileName(keyID string) string { return "keys/" + keyID + ".json" }

// Parse reads the descriptor file.
func Parse(data []byte) (Descriptor, error) {
	var d Descriptor
	if err := json.Unmarshal(data, &d); err != nil || d.Format != Format || d.KeyID == "" {
		return Descriptor{}, errors.New("geçerli bir QubeSight yedek anahtarı tanımı değil")
	}
	return d, nil
}

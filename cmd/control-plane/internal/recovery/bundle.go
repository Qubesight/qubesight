// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package recovery is the disaster recovery (DR) recovery bundle: it carries the primary server's ACTIVE secret keys (GUARDIUM_SECRET_KEY, QUBESIGHT_MFA_KEY,
// BACKUP_ENCRYPTION_KEY) in a single password-encrypted file. The DR server is installed with this bundle (install.sh --recovery-bundle) and so
// can open the primary's backups and the encrypted values in the database (stored integration passwords, MFA secrets).
//
// If GUARDIUM_SECRET_KEY is not defined on the primary (an old lab installation) the product uses the default key in the code; the bundle marks this case
// explicitly (DefaultKey) and gives DR the same (default) key: the data opens but the security level is the same as the primary's.
// The real fix is key rotation (a separate job).
package recovery

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"golang.org/x/crypto/scrypt"
)

// Format is the bundle format.
const Format = "qubesight-recovery-v1"

// MinPassphrase is the minimum length of the bundle passphrase.
const MinPassphrase = 12

// defaultGuardiumSecret: the value internal/secrets uses while GUARDIUM_SECRET_KEY is undefined (must match).
const defaultGuardiumSecret = "qubesight-dev-guardium-secret"

// Bundle is the encrypted content of the bundle.
type Bundle struct {
	Format        string    `json:"format"`
	CreatedAt     time.Time `json:"created_at"`
	SourceVersion string    `json:"source_version"`
	SourceHost    string    `json:"source_host"`
	// Env: the keys to be written to the DR server's .env file (only the allowed names).
	Env map[string]string `json:"env"`
	// DefaultKey: the primary runs with the publicly known default GUARDIUM_SECRET_KEY in the code (key rotation is recommended).
	DefaultKey bool `json:"default_key"`
	// bundleRejoin: the HA "rejoin kit" field (Enterprise: rejoin_kit_ee.go; empty in the Community build, which has no cluster to rejoin).
	bundleRejoin
}

// AllowedEnv: the keys that can go into the bundle and be written to .env on DR.
var AllowedEnv = []string{"GUARDIUM_SECRET_KEY", "QUBESIGHT_MFA_KEY", "BACKUP_ENCRYPTION_KEY"}

// Current builds the bundle from this process's active keys.
func Current(version string) Bundle {
	host, _ := os.Hostname()
	b := Bundle{Format: Format, CreatedAt: time.Now().UTC(), SourceVersion: version, SourceHost: host, Env: map[string]string{}}
	for _, k := range AllowedEnv {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			b.Env[k] = v
		}
	}
	if b.Env["GUARDIUM_SECRET_KEY"] == "" {
		b.Env["GUARDIUM_SECRET_KEY"] = defaultGuardiumSecret
		b.DefaultKey = true
	}
	return b
}

// EnvLines returns the .env lines (KEY=value) in order. The values must consist only of characters that can be safely written in .env.
func (b Bundle) EnvLines() ([]string, error) {
	var out []string
	for _, k := range AllowedEnv {
		v, ok := b.Env[k]
		if !ok {
			continue
		}
		if v == "" || strings.ContainsAny(v, "\n\r\"'`$\\ #") {
			return nil, fmt.Errorf("%s değeri .env'ye güvenle yazılamaz", k)
		}
		out = append(out, k+"="+v)
	}
	sort.Strings(out)
	return out, nil
}

type envelope struct {
	Format     string `json:"format"`
	KDF        string `json:"kdf"`
	N          int    `json:"n"`
	R          int    `json:"r"`
	P          int    `json:"p"`
	Salt       string `json:"salt"`
	Nonce      string `json:"nonce"`
	Ciphertext string `json:"ciphertext"`
}

const scryptN, scryptR, scryptP = 1 << 15, 8, 1

func key(pass string, salt []byte, n, r, p int) ([]byte, error) {
	return scrypt.Key([]byte(pass), salt, n, r, p, 32)
}

// Seal encrypts the bundle with the passphrase (scrypt + AES-256-GCM; the format name is additional authenticated data).
func Seal(b Bundle, passphrase string) ([]byte, error) {
	if len([]rune(passphrase)) < MinPassphrase {
		return nil, fmt.Errorf("paket parolası en az %d karakter olmalı", MinPassphrase)
	}
	for k := range b.Env {
		if !allowed(k) {
			return nil, fmt.Errorf("pakete girmesine izin verilmeyen anahtar: %s", k)
		}
	}
	plain, err := json.Marshal(b)
	if err != nil {
		return nil, err
	}
	salt := make([]byte, 16)
	nonce := make([]byte, 12)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	k, err := key(passphrase, salt, scryptN, scryptR, scryptP)
	if err != nil {
		return nil, err
	}
	block, _ := aes.NewCipher(k)
	gcm, _ := cipher.NewGCM(block)
	ct := gcm.Seal(nil, nonce, plain, []byte(Format))
	return json.MarshalIndent(envelope{Format: Format, KDF: "scrypt", N: scryptN, R: scryptR, P: scryptP,
		Salt: base64.StdEncoding.EncodeToString(salt), Nonce: base64.StdEncoding.EncodeToString(nonce), Ciphertext: base64.StdEncoding.EncodeToString(ct)}, "", "  ")
}

// ErrWrongPassphrase: the passphrase is wrong or the bundle has been tampered with.
var ErrWrongPassphrase = errors.New("kurtarma paketi açılamadı: parola yanlış ya da dosya değiştirilmiş")

// Open opens the bundle with the passphrase and checks the content.
func Open(data []byte, passphrase string) (Bundle, error) {
	var env envelope
	if err := json.Unmarshal(data, &env); err != nil || env.Format != Format || env.KDF != "scrypt" {
		return Bundle{}, errors.New("geçerli bir QubeSight kurtarma paketi değil")
	}
	if env.N < 1<<14 || env.N > 1<<20 || env.R < 1 || env.R > 32 || env.P < 1 || env.P > 16 {
		return Bundle{}, errors.New("kurtarma paketinin anahtar türetme parametreleri geçersiz")
	}
	salt, e1 := base64.StdEncoding.DecodeString(env.Salt)
	nonce, e2 := base64.StdEncoding.DecodeString(env.Nonce)
	ct, e3 := base64.StdEncoding.DecodeString(env.Ciphertext)
	if e1 != nil || e2 != nil || e3 != nil || len(nonce) != 12 {
		return Bundle{}, errors.New("kurtarma paketi bozuk")
	}
	k, err := key(passphrase, salt, env.N, env.R, env.P)
	if err != nil {
		return Bundle{}, err
	}
	block, _ := aes.NewCipher(k)
	gcm, _ := cipher.NewGCM(block)
	plain, err := gcm.Open(nil, nonce, ct, []byte(Format))
	if err != nil {
		return Bundle{}, ErrWrongPassphrase
	}
	var b Bundle
	if err := json.Unmarshal(plain, &b); err != nil || b.Format != Format {
		return Bundle{}, errors.New("kurtarma paketinin içeriği geçersiz")
	}
	for k := range b.Env {
		if !allowed(k) {
			return Bundle{}, fmt.Errorf("kurtarma paketinde izin verilmeyen anahtar: %s", k)
		}
	}
	return b, nil
}

func allowed(k string) bool {
	for _, a := range AllowedEnv {
		if a == k {
			return true
		}
	}
	return false
}

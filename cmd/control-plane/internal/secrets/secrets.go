// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package secrets: credential encryption (AES-256-GCM) in the Guardium/Eventhub
// integrations. The key is derived from the GUARDIUM_SECRET_KEY env; the api and the worker
// encrypt/decrypt in the same format.
package secrets

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"strings"
)

// DefaultKeyInUse says that, because GUARDIUM_SECRET_KEY is not defined, the known development key in the source code is in use (it must not be in production).
func DefaultKeyInUse() bool { return os.Getenv("GUARDIUM_SECRET_KEY") == "" }

// Production services must not encrypt integration credentials or backup keys
// with the development key published in this repository. Do not auto-generate
// a replacement: doing so would make existing ciphertext unreadable.
func ValidateProductionKey() error {
	prod := strings.EqualFold(os.Getenv("ENVIRONMENT"), "production") ||
		strings.EqualFold(os.Getenv("NODE_ENV"), "production") ||
		strings.EqualFold(os.Getenv("DEPLOYMENT_ENV"), "production") || os.Getenv("REQUIRE_POSTGRES") == "true"
	key := strings.TrimSpace(os.Getenv("GUARDIUM_SECRET_KEY"))
	if prod && (key == "" || key == "qubesight-dev-guardium-secret") {
		return fmt.Errorf("GUARDIUM_SECRET_KEY must be configured with a private key before production startup; legacy credentials encrypted with the development key require migration")
	}
	return nil
}

// SharedKey is the api package's compatibility alias.
func SharedKey() []byte { return secretKey() }

func secretKey() []byte {
	secret := os.Getenv("GUARDIUM_SECRET_KEY")
	if secret == "" {
		secret = "qubesight-dev-guardium-secret"
	}
	sum := sha256.Sum256([]byte(secret))
	return sum[:]
}

// Encrypt seals the plain text with the server key (GUARDIUM_SECRET_KEY).
func Encrypt(plain string) (string, error) { return EncryptWith(secretKey(), plain) }

// Decrypt opens the output of Encrypt with the server key.
func Decrypt(enc string) (string, error) { return DecryptWith(secretKey(), enc) }

// EncryptWith applies the same AES-256-GCM format with a 32-byte key given by the caller (for data that uses a separate key: see auth.mfaKey).
func EncryptWith(key []byte, plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	sealed := gcm.Seal(nonce, nonce, []byte(plain), nil)
	return base64.StdEncoding.EncodeToString(sealed), nil
}

// DecryptWith opens the output of EncryptWith with the given key; a wrong key gives an error (it does not silently produce garbage).
func DecryptWith(key []byte, enc string) (string, error) {
	if enc == "" {
		return "", nil
	}
	data, err := base64.StdEncoding.DecodeString(enc)
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	if len(data) < gcm.NonceSize() {
		return "", fmt.Errorf("şifreli veri çok kısa")
	}
	nonce, ciphertext := data[:gcm.NonceSize()], data[gcm.NonceSize():]
	plain, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package license

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"sync"

	"github.com/qubesight/control-plane/internal/releasekeys"
)

const (
	AlgES256 = "ES256"
	AlgEdDSA = "EdDSA"

	DefaultRootKeyID = "qubesight-root-2026"
)

// AllowedAlgorithms contains the strict allowlist of permitted signature algorithms.
var AllowedAlgorithms = map[string]bool{
	AlgES256: true,
	AlgEdDSA: true,
}

// TrustedKeyStore manages verified public keys for offline license validation.
// Producer private keys are strictly forbidden and NEVER included in client builds or images.
type TrustedKeyStore struct {
	mu   sync.RWMutex
	keys map[string]crypto.PublicKey
}

// NewTrustedKeyStore initializes a key store.
func NewTrustedKeyStore() *TrustedKeyStore {
	return &TrustedKeyStore{
		keys: make(map[string]crypto.PublicKey),
	}
}

// AddPublicKey adds a public key with a specific key identifier (kid).
func (s *TrustedKeyStore) AddPublicKey(kid string, pub crypto.PublicKey) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	switch pub.(type) {
	case *ecdsa.PublicKey, ed25519.PublicKey:
		s.keys[kid] = pub
		return nil
	default:
		return fmt.Errorf("unsupported public key type: must be *ecdsa.PublicKey or ed25519.PublicKey")
	}
}

// AddPublicKeyPEM parses and registers a PEM-encoded public key.
func (s *TrustedKeyStore) AddPublicKeyPEM(kid string, pemBytes []byte) error {
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return errors.New("failed to parse PEM block from public key bytes")
	}

	pub, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return fmt.Errorf("failed to parse PKIX public key: %w", err)
	}

	return s.AddPublicKey(kid, pub)
}

// GetPublicKey retrieves a public key by kid.
func (s *TrustedKeyStore) GetPublicKey(kid string) (crypto.PublicKey, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	pub, ok := s.keys[kid]
	return pub, ok
}

// Len is the number of trusted keys.
func (s *TrustedKeyStore) Len() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.keys)
}

// NewEmbeddedTrustedKeyStore is the trust store the product uses: offline licenses are EdDSA-signed JWS made with the RELEASE SIGNING key embedded in the product
// (internal/releasekeys; its private half is not in the repository, it is in the publisher's offline environment, see docs/RELEASING.md).
// The key is recognized by two IDs: DefaultRootKeyID and the key's own ID (releasekeys.ID). A revoked key is not added; the recovery
// key does not sign licenses. It cannot be extended with a key the operator puts on the server (if it could, anyone could write themselves a license).
//
// Previously the store was created empty and every .lic upload was rejected with "unknown kid".
func NewEmbeddedTrustedKeyStore() *TrustedKeyStore {
	s := trustedKeyStoreFrom(releasekeys.Embedded())
	if testLicenseKeys != nil {
		for _, k := range testLicenseKeys() {
			_ = s.AddPublicKey(k.ID, k.Pub)
		}
	}
	return s
}

// testLicenseKeys is defined only in testkeys_e2e.go, which is built only with `-tags qs_testlicense` (a disposable test key used in end-to-end tests to
// sign licenses). Production builds (Dockerfile, Makefile, release script: `-tags production`) do not include this file; the variable stays nil.
var testLicenseKeys func() []releasekeys.Key

func trustedKeyStoreFrom(keys []releasekeys.Key) *TrustedKeyStore {
	s := NewTrustedKeyStore()
	for _, k := range keys {
		if k.Name != releasekeys.Signing().Name || releasekeys.IsRevoked(k.ID) {
			continue
		}
		_ = s.AddPublicKey(DefaultRootKeyID, k.Pub)
		_ = s.AddPublicKey(k.ID, k.Pub)
	}
	return s
}

// RemovePublicKey removes a key from trusted store during rotation.
func (s *TrustedKeyStore) RemovePublicKey(kid string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.keys, kid)
}

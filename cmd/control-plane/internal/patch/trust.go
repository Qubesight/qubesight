// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package patch

import (
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/qubesight/control-plane/internal/releasekeys"
)

// The keys trusted out of the box are the embedded signing and recovery keys in internal/releasekeys (their private halves are not in the repository);
// the operator can add their own keys to the trust directory (LoadTrustDir). Revoked keys (the embedded list or a *.revoke record signed with the
// recovery key) are not trusted by any path.

// ErrRevoked is returned if the signing key has been revoked.
var ErrRevoked = errors.New("patch: signature key has been revoked")

// Signature is the detached signature stored in manifest.sig. The signed message is the exact byte content of
// manifest.json; the key is selected by KeyID from the local trust store, never taken from the package.
type Signature struct {
	Algorithm string `json:"algorithm"`
	KeyID     string `json:"key_id"`
	Signature string `json:"signature"`
}

// TrustedKey is a public key the operator trusts to sign patches.
type TrustedKey struct {
	ID   string
	Name string
	Key  ed25519.PublicKey
}

// TrustStore holds the keys patches may be signed with.
type TrustStore struct {
	keys    map[string]TrustedKey
	revoked map[string]string // ID -> reason (the embedded list + the valid revocation records in the trust directory)
}

// KeyID is the first 16 hex characters of SHA-256 over the raw public key.
func KeyID(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return hex.EncodeToString(sum[:8])
}

// NewTrustStore builds a store from the given keys.
func NewTrustStore(keys ...TrustedKey) *TrustStore {
	t := &TrustStore{keys: make(map[string]TrustedKey, len(keys)), revoked: map[string]string{}}
	for _, k := range keys {
		t.Add(k.Name, k.Key)
	}
	return t
}

// DefaultTrustStore trusts the embedded release keys (signing + recovery), never a revoked one.
func DefaultTrustStore() *TrustStore {
	t := NewTrustStore()
	for _, k := range releasekeys.Embedded() {
		t.Add(k.Name, k.Pub)
	}
	return t
}

// Add registers a key and returns it with its derived ID. A revoked key is not registered.
func (t *TrustStore) Add(name string, pub ed25519.PublicKey) TrustedKey {
	k := TrustedKey{ID: KeyID(pub), Name: name, Key: pub}
	if t.isRevoked(k.ID) {
		return k
	}
	t.keys[k.ID] = k
	return k
}

func (t *TrustStore) isRevoked(id string) bool {
	if releasekeys.IsRevoked(id) {
		return true
	}
	_, ok := t.revoked[id]
	return ok
}

// Revoke removes a key and refuses it from now on (also if it is added again later).
func (t *TrustStore) Revoke(id, reason string) {
	t.revoked[id] = reason
	delete(t.keys, id)
}

// Keys returns the trusted keys sorted by ID (for display; public keys only).
func (t *TrustStore) Keys() []TrustedKey {
	out := make([]TrustedKey, 0, len(t.keys))
	for _, k := range t.keys {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Len is the number of trusted keys.
func (t *TrustStore) Len() int { return len(t.keys) }

// Verify checks sig over message against the trusted key named by keyID.
func (t *TrustStore) Verify(keyID string, message, sig []byte) (TrustedKey, error) {
	if t.isRevoked(keyID) {
		return TrustedKey{}, fmt.Errorf("%w (key %s)", ErrRevoked, keyID)
	}
	k, ok := t.keys[keyID]
	if !ok {
		return TrustedKey{}, fmt.Errorf("%w (key %s)", ErrUntrusted, keyID)
	}
	if len(sig) != ed25519.SignatureSize || !ed25519.Verify(k.Key, message, sig) {
		return TrustedKey{}, ErrBadSignature
	}
	return k, nil
}

// LoadTrustDir adds every "*.pub" file in dir (base64 of a raw 32-byte Ed25519 public key, one per file) and applies every
// "*.revoke" record signed by the embedded recovery key (revocations first, so a revoked key in the same directory is never trusted).
// A missing directory is not an error: it simply contributes no keys. The file name (without extension) is the key label.
// An invalid revocation record is an error (fail closed: the operator put it there to revoke something).
func LoadTrustDir(t *TrustStore, dir string) error {
	revs, errs := releasekeys.LoadRevocations(dir)
	if len(errs) > 0 {
		return fmt.Errorf("revocation record: %w", errors.Join(errs...))
	}
	for id, r := range revs {
		t.Revoke(id, r.Reason)
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".pub") {
			continue
		}
		pub, err := ReadPublicKeyFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return fmt.Errorf("trust key %s: %w", e.Name(), err)
		}
		t.Add(strings.TrimSuffix(e.Name(), ".pub"), pub)
	}
	return nil
}

// ReadPublicKeyFile parses a base64 Ed25519 public key file.
func ReadPublicKeyFile(path string) (ed25519.PublicKey, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(data)))
	if err != nil || len(raw) != ed25519.PublicKeySize {
		return nil, errors.New("not a base64 Ed25519 public key")
	}
	return ed25519.PublicKey(raw), nil
}

// ReadPrivateKeyFile parses a base64 Ed25519 private key file (64-byte key or 32-byte seed).
func ReadPrivateKeyFile(path string) (ed25519.PrivateKey, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(data)))
	if err != nil {
		return nil, errors.New("not a base64 Ed25519 private key")
	}
	switch len(raw) {
	case ed25519.PrivateKeySize:
		return ed25519.PrivateKey(raw), nil
	case ed25519.SeedSize:
		return ed25519.NewKeyFromSeed(raw), nil
	}
	return nil, errors.New("not a base64 Ed25519 private key")
}

// GenerateKeyPair creates a signing key pair and writes <name>.key (0600) and <name>.pub (0644) into dir.
func GenerateKeyPair(dir, name string) (TrustedKey, error) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		return TrustedKey{}, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return TrustedKey{}, err
	}
	keyPath := filepath.Join(dir, name+".key")
	pubPath := filepath.Join(dir, name+".pub")
	if _, err := os.Stat(keyPath); err == nil {
		return TrustedKey{}, fmt.Errorf("%s already exists; refusing to overwrite a signing key", keyPath)
	}
	if err := os.WriteFile(keyPath, []byte(base64.StdEncoding.EncodeToString(priv)+"\n"), 0o600); err != nil {
		return TrustedKey{}, err
	}
	if err := os.WriteFile(pubPath, []byte(base64.StdEncoding.EncodeToString(pub)+"\n"), 0o644); err != nil {
		return TrustedKey{}, err
	}
	return TrustedKey{ID: KeyID(pub), Name: name, Key: pub}, nil
}

// signingContext binds a signature to its purpose. The release key also signs offline install bundles; a signature made
// for one kind of document must never verify as the other, whatever bytes an attacker manages to line up.
const signingContext = "qubesight-patch-manifest-v1\n"

// signedMessage is what is actually signed and verified: the context followed by the exact manifest bytes.
func signedMessage(manifestBytes []byte) []byte {
	msg := make([]byte, 0, len(signingContext)+len(manifestBytes))
	return append(append(msg, signingContext...), manifestBytes...)
}

// Sign produces the detached signature document for manifestBytes.
func Sign(priv ed25519.PrivateKey, manifestBytes []byte) ([]byte, error) {
	pub, ok := priv.Public().(ed25519.PublicKey)
	if !ok {
		return nil, errors.New("invalid private key")
	}
	sig := Signature{
		Algorithm: "ed25519",
		KeyID:     KeyID(pub),
		Signature: base64.StdEncoding.EncodeToString(ed25519.Sign(priv, signedMessage(manifestBytes))),
	}
	return json.MarshalIndent(sig, "", "  ")
}

// parseSignature decodes manifest.sig.
func parseSignature(raw []byte) (Signature, []byte, error) {
	var s Signature
	if len(raw) == 0 {
		return s, nil, ErrUnsigned
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return s, nil, fmt.Errorf("%w: signature file: %v", ErrFormat, err)
	}
	if s.Algorithm != "ed25519" {
		return s, nil, fmt.Errorf("%w: signature algorithm %q", ErrFormat, s.Algorithm)
	}
	sig, err := base64.StdEncoding.DecodeString(s.Signature)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return s, nil, fmt.Errorf("%w: malformed signature value", ErrFormat)
	}
	if len(s.KeyID) != 16 {
		return s, nil, fmt.Errorf("%w: malformed key id", ErrFormat)
	}
	return s, sig, nil
}

// digestEqual compares hex digests without leaking where they differ.
func digestEqual(a, b string) bool {
	return len(a) == len(b) && subtle.ConstantTimeCompare([]byte(strings.ToLower(a)), []byte(strings.ToLower(b))) == 1
}

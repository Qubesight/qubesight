// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package releasekeys is QubeSight's release trust root: the PUBLIC keys embedded in the product and the revoked key IDs. Patch packages (internal/patch) and offline
// setup packages (internal/setup) accept only content signed with these keys (and with the keys the operator puts in the trust directory).
//
// There are two keys (their private halves are NOT in the repository, they are in the publisher's offline environment; see docs/RELEASING.md):
//   - the signing key (SigningKey): signs every release and patch.
//   - the recovery key (RecoveryKey): kept without ever being used. If the signing key is stolen or lost it (1) signs the record (*.revoke) that revokes the signing key
//     and (2) signs the patch that embeds the new signing key. ONLY the recovery key can sign the revocation record: someone who
//     steals the signing key cannot revoke the recovery key.
package releasekeys

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	// SigningKeyBase64: qubesight-release-2026 (key ID 6ac4a89bb63b913f).
	SigningKeyBase64 = "XpqsKWHj9M4Afj6ik6/ohW7jibHO9L9ffPTn8fEnrRI="
	// RecoveryKeyBase64: qubesight-recovery-2026 (key ID 3932d24bfdf8bcf5).
	RecoveryKeyBase64 = "1UBYdQFRwprPh+pLzYRWue3I5Erxs2jQ00ij3WzCsro="
)

// Key is an embedded public key.
type Key struct {
	Name string
	ID   string
	Pub  ed25519.PublicKey
}

// revoked: key IDs and reasons of keys that will not be trusted by any path (embedded or trust directory).
var revoked = map[string]string{
	// Old embedded key: its private seed had entered the repository in a test file (internal/setup/manifest_sign_test.go, found on 2026-10-20).
	"f4175edad34ecd22": "eski geliştirme anahtarı: özel tohumu depoda (2026-10-20)",
}

// ID is the first 16 hex characters of the SHA-256 digest of the raw public key (same as key_id in patch packages).
func ID(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return hex.EncodeToString(sum[:8])
}

func mustKey(name, b64 string) Key {
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil || len(raw) != ed25519.PublicKeySize {
		panic("releasekeys: geçersiz gömülü anahtar " + name)
	}
	pub := ed25519.PublicKey(raw)
	return Key{Name: name, ID: ID(pub), Pub: pub}
}

// Signing is the embedded signing key.
func Signing() Key { return mustKey("qubesight-release-2026", SigningKeyBase64) }

// Recovery is the embedded recovery key.
func Recovery() Key { return mustKey("qubesight-recovery-2026", RecoveryKeyBase64) }

// Embedded are the keys trusted out of the box (excluding revoked ones).
func Embedded() []Key {
	var out []Key
	for _, k := range []Key{Signing(), Recovery()} {
		if !IsRevoked(k.ID) {
			out = append(out, k)
		}
	}
	return out
}

// IsRevoked says whether the ID is in the revocation list embedded in the product.
func IsRevoked(id string) bool { _, ok := revoked[id]; return ok }

// RevocationReason returns the reason for revocation ("" = not revoked).
func RevocationReason(id string) string { return revoked[id] }

// ---- revocation records (*.revoke) ----
//
// A key is revoked in two ways: (1) it is added to the embedded list above in a new product version; (2) to take effect immediately, a revocation record signed with the RECOVERY key
// is copied to the update service's trust directory (it works in an offline environment too; `qubesight-patch revoke` produces it).
// The record is verified only with the embedded recovery key; the recovery key itself cannot be revoked this way (only with a new version).

// Revocation is the signed record announcing that a key has been revoked.
type Revocation struct {
	KeyID     string `json:"key_id"`
	Reason    string `json:"reason"`
	RevokedAt string `json:"revoked_at"`
}

type revocationFile struct {
	Revocation  json.RawMessage `json:"revocation"`
	SignerKeyID string          `json:"signer_key_id"`
	Signature   string          `json:"signature"`
}

const revocationDomain = "qubesight-key-revocation-v1\n"

// SignRevocation produces a revocation record with the recovery key.
func SignRevocation(priv ed25519.PrivateKey, r Revocation) ([]byte, error) {
	if len(r.KeyID) != 16 {
		return nil, errors.New("key_id 16 onaltılık karakter olmalı")
	}
	body, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	pub := priv.Public().(ed25519.PublicKey)
	sig := ed25519.Sign(priv, append([]byte(revocationDomain), body...))
	// Without indentation: MarshalIndent would re-indent the nested raw JSON too and the signed bytes would change.
	out, err := json.Marshal(revocationFile{Revocation: body, SignerKeyID: ID(pub), Signature: base64.StdEncoding.EncodeToString(sig)})
	return append(out, '\n'), err
}

// VerifyRevocation verifies that the record was signed with the embedded recovery key and returns the revoked ID.
func VerifyRevocation(data []byte) (Revocation, error) {
	return verifyRevocationWith(data, Recovery())
}

func verifyRevocationWith(data []byte, recovery Key) (Revocation, error) {
	var f revocationFile
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return Revocation{}, fmt.Errorf("iptal kaydı okunamadı: %w", err)
	}
	if f.SignerKeyID != recovery.ID {
		return Revocation{}, fmt.Errorf("iptal kaydı kurtarma anahtarıyla (%s) imzalanmamış (imzalayan %q)", recovery.ID, f.SignerKeyID)
	}
	sig, err := base64.StdEncoding.DecodeString(f.Signature)
	if err != nil || len(sig) != ed25519.SignatureSize || !ed25519.Verify(recovery.Pub, append([]byte(revocationDomain), f.Revocation...), sig) {
		return Revocation{}, errors.New("iptal kaydının imzası geçersiz")
	}
	var r Revocation
	rd := json.NewDecoder(strings.NewReader(string(f.Revocation)))
	rd.DisallowUnknownFields()
	if err := rd.Decode(&r); err != nil || len(r.KeyID) != 16 {
		return Revocation{}, errors.New("iptal kaydının içeriği geçersiz")
	}
	if r.KeyID == recovery.ID {
		return Revocation{}, errors.New("kurtarma anahtarı iptal kaydıyla iptal edilemez")
	}
	return r, nil
}

// LoadRevocations verifies every *.revoke file in the directory. It returns the IDs of the valid records; invalid files are reported in the error list
// (they are not counted as revoked, but they do not make any key trusted either). If the directory does not exist it returns empty.
func LoadRevocations(dir string) (map[string]Revocation, []error) {
	out := map[string]Revocation{}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return out, []error{err}
	}
	var errs []error
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".revoke") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err == nil && len(data) > 64<<10 {
			err = errors.New("dosya çok büyük")
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", e.Name(), err))
			continue
		}
		r, err := VerifyRevocation(data)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", e.Name(), err))
			continue
		}
		out[r.KeyID] = r
	}
	return out, errs
}

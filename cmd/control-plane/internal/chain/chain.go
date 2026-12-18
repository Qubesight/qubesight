// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package chain contains the common cryptographic building blocks used for tamper-evidence:
// deterministic (canonical) JSON, a SHA-256 hash chain and Ed25519 signatures.
//
// Chain: the hash of every link covers the hash of the previous link and its own content
// (Hash_n = SHA256(Hash_{n-1} "\n" canonical(payload_n))). Modifying, deleting or inserting
// a link breaks all following hashes. In signed links the hash is additionally signed with Ed25519; verification
// can be done with only the public key (third party auditor).
package chain

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"sort"
)

// GenesisHash is the "previous hash" value for the first link of the chain.
const GenesisHash = "0000000000000000000000000000000000000000000000000000000000000000"

// Canonical converts a value to deterministic JSON: object keys sorted, no whitespace, no HTML escaping.
func Canonical(v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var generic any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&generic); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := writeCanonical(&buf, generic); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func writeCanonical(buf *bytes.Buffer, v any) error {
	switch t := v.(type) {
	case nil:
		buf.WriteString("null")
	case bool:
		if t {
			buf.WriteString("true")
		} else {
			buf.WriteString("false")
		}
	case json.Number:
		buf.WriteString(t.String())
	case string:
		b, _ := marshalNoEscape(t)
		buf.Write(b)
	case []any:
		buf.WriteByte('[')
		for i, e := range t {
			if i > 0 {
				buf.WriteByte(',')
			}
			if err := writeCanonical(buf, e); err != nil {
				return err
			}
		}
		buf.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		buf.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				buf.WriteByte(',')
			}
			kb, _ := marshalNoEscape(k)
			buf.Write(kb)
			buf.WriteByte(':')
			if err := writeCanonical(buf, t[k]); err != nil {
				return err
			}
		}
		buf.WriteByte('}')
	default:
		return fmt.Errorf("desteklenmeyen tür: %T", v)
	}
	return nil
}

func marshalNoEscape(s string) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// Hash computes the hash of a link.
func Hash(prev string, payload []byte) string {
	h := sha256.New()
	h.Write([]byte(prev))
	h.Write([]byte("\n"))
	h.Write(payload)
	return hex.EncodeToString(h.Sum(nil))
}

// Signer is the party that signs the hash.
type Signer struct {
	priv  ed25519.PrivateKey
	KeyID string
}

// NewSigner generates a new Ed25519 key.
func NewSigner() (*Signer, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	return &Signer{priv: priv, KeyID: Fingerprint(pub)}, nil
}

// SignerFromPEM builds a signer from a PKCS#8 PEM private key.
func SignerFromPEM(p []byte) (*Signer, error) {
	blk, _ := pem.Decode(p)
	if blk == nil {
		return nil, errors.New("PEM çözülemedi")
	}
	k, err := x509.ParsePKCS8PrivateKey(blk.Bytes)
	if err != nil {
		return nil, err
	}
	priv, ok := k.(ed25519.PrivateKey)
	if !ok {
		return nil, errors.New("anahtar Ed25519 değil")
	}
	pub := priv.Public().(ed25519.PublicKey)
	return &Signer{priv: priv, KeyID: Fingerprint(pub)}, nil
}

// PrivatePEM gives the private key as PKCS#8 PEM (must be encrypted before storing).
func (s *Signer) PrivatePEM() ([]byte, error) {
	der, err := x509.MarshalPKCS8PrivateKey(s.priv)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), nil
}

// PublicPEM gives the public key as PKIX PEM (shared with the auditor).
func (s *Signer) PublicPEM() []byte {
	der, _ := x509.MarshalPKIXPublicKey(s.priv.Public())
	return pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})
}

// Public returns the public key.
func (s *Signer) Public() ed25519.PublicKey { return s.priv.Public().(ed25519.PublicKey) }

// Sign produces the signature of the hash (hex) as base64.
func (s *Signer) Sign(hashHex string) string {
	return base64.StdEncoding.EncodeToString(ed25519.Sign(s.priv, []byte(hashHex)))
}

// Fingerprint is the short fingerprint of the public key (first 16 hex of SHA-256).
func Fingerprint(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return hex.EncodeToString(sum[:8])
}

// ParsePublicPEM reads a PKIX PEM public key.
func ParsePublicPEM(p []byte) (ed25519.PublicKey, error) {
	blk, _ := pem.Decode(p)
	if blk == nil {
		return nil, errors.New("PEM çözülemedi")
	}
	k, err := x509.ParsePKIXPublicKey(blk.Bytes)
	if err != nil {
		return nil, err
	}
	pub, ok := k.(ed25519.PublicKey)
	if !ok {
		return nil, errors.New("anahtar Ed25519 değil")
	}
	return pub, nil
}

// VerifySignature verifies the signature of a hash.
func VerifySignature(pub ed25519.PublicKey, hashHex, sigB64 string) bool {
	sig, err := base64.StdEncoding.DecodeString(sigB64)
	if err != nil {
		return false
	}
	return ed25519.Verify(pub, []byte(hashHex), sig)
}

// Link is a chain link to be verified.
type Link struct {
	Seq       int64
	PrevHash  string
	Payload   []byte // canonical JSON
	Hash      string
	Signature string // may be empty
	KeyID     string
}

// Result is the chain verification result.
type Result struct {
	Checked    int    `json:"checked"`
	OK         bool   `json:"ok"`
	FirstBad   int64  `json:"first_bad_seq,omitempty"`
	Reason     string `json:"reason,omitempty"`
	LastHash   string `json:"last_hash,omitempty"`
	Signatures int    `json:"signatures_verified"`
}

// Verify checks the ordered links. startPrev is the expected "previous hash" of the first link
// (GenesisHash for the head of the chain). If keys is not empty the signatures are verified; an error if the key of a signed link is missing.
// If requireSignature is true an unsigned link is also an error.
func Verify(links []Link, startPrev string, keys map[string]ed25519.PublicKey, requireSignature bool) Result {
	res := Result{OK: true}
	prev := startPrev
	var lastSeq int64
	for i, l := range links {
		res.Checked++
		fail := func(reason string) Result {
			res.OK = false
			res.FirstBad = l.Seq
			res.Reason = reason
			return res
		}
		if i > 0 && l.Seq != lastSeq+1 {
			return fail(fmt.Sprintf("sıra boşluğu: %d sonrası %d (silinmiş kayıt olabilir)", lastSeq, l.Seq))
		}
		if l.PrevHash != prev {
			return fail("önceki hash uyuşmuyor (kayıt araya eklenmiş ya da silinmiş)")
		}
		if got := Hash(l.PrevHash, l.Payload); got != l.Hash {
			return fail("hash uyuşmuyor (kayıt içeriği değiştirilmiş)")
		}
		if l.Signature != "" {
			pub, ok := keys[l.KeyID]
			if !ok {
				return fail("imza anahtarı bilinmiyor: " + l.KeyID)
			}
			if !VerifySignature(pub, l.Hash, l.Signature) {
				return fail("imza geçersiz")
			}
			res.Signatures++
		} else if requireSignature {
			return fail("imza eksik")
		}
		prev = l.Hash
		lastSeq = l.Seq
		res.LastHash = l.Hash
	}
	return res
}

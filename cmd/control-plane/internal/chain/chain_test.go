// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package chain

import (
	"crypto/ed25519"
	"strings"
	"testing"
)

func TestCanonicalDeterministic(t *testing.T) {
	a, _ := Canonical(map[string]any{"b": 1, "a": map[string]any{"z": "<x>", "y": []any{1, "2", nil, true}}})
	b, _ := Canonical(map[string]any{"a": map[string]any{"y": []any{1, "2", nil, true}, "z": "<x>"}, "b": 1})
	if string(a) != string(b) {
		t.Fatalf("sıra bağımlı: %s vs %s", a, b)
	}
	if string(a) != `{"a":{"y":[1,"2",null,true],"z":"<x>"},"b":1}` {
		t.Fatalf("beklenmeyen biçim: %s", a)
	}
}

func build(t *testing.T, n int, s *Signer) []Link {
	t.Helper()
	var links []Link
	prev := GenesisHash
	for i := 1; i <= n; i++ {
		p, _ := Canonical(map[string]any{"i": i, "msg": strings.Repeat("x", i)})
		h := Hash(prev, p)
		l := Link{Seq: int64(i), PrevHash: prev, Payload: p, Hash: h}
		if s != nil {
			l.Signature, l.KeyID = s.Sign(h), s.KeyID
		}
		links = append(links, l)
		prev = h
	}
	return links
}

func TestVerifyIntactChain(t *testing.T) {
	s, _ := NewSigner()
	keys := map[string]ed25519.PublicKey{s.KeyID: s.Public()}
	r := Verify(build(t, 20, s), GenesisHash, keys, true)
	if !r.OK || r.Checked != 20 || r.Signatures != 20 {
		t.Fatalf("sağlam zincir reddedildi: %+v", r)
	}
}

func TestVerifyDetectsTamper(t *testing.T) {
	s, _ := NewSigner()
	keys := map[string]ed25519.PublicKey{s.KeyID: s.Public()}

	// 1) content change
	l := build(t, 10, s)
	l[4].Payload = []byte(`{"i":5,"msg":"HACKED"}`)
	if r := Verify(l, GenesisHash, keys, true); r.OK || r.FirstBad != 5 || !strings.Contains(r.Reason, "değiştirilmiş") {
		t.Fatalf("içerik değişikliği yakalanmadı: %+v", r)
	}
	// 2) link deletion (sequence gap)
	l = build(t, 10, s)
	l = append(l[:3], l[4:]...)
	if r := Verify(l, GenesisHash, keys, true); r.OK || r.FirstBad != 5 {
		t.Fatalf("silme yakalanmadı: %+v", r)
	}
	// 3) insertion / recomputed hash but no signature (the attacker cannot sign)
	l = build(t, 10, s)
	l[6].Payload = []byte(`{"i":7,"msg":"forged"}`)
	l[6].Hash = Hash(l[6].PrevHash, l[6].Payload)
	if r := Verify(l, GenesisHash, keys, true); r.OK || r.FirstBad != 7 {
		t.Fatalf("sahte halka yakalanmadı: %+v", r)
	}
	// 4) rewriting the whole chain: the hashes are consistent but the signature is invalid
	other, _ := NewSigner()
	forged := build(t, 10, other)
	for i := range forged {
		forged[i].KeyID = s.KeyID
	}
	if r := Verify(forged, GenesisHash, keys, true); r.OK || !strings.Contains(r.Reason, "imza") {
		t.Fatalf("yeniden yazılmış zincir yakalanmadı: %+v", r)
	}
	// 5) unsigned link, when a signature is required
	l = build(t, 3, nil)
	if r := Verify(l, GenesisHash, nil, true); r.OK {
		t.Fatal("imzasız halka kabul edildi")
	}
	if r := Verify(l, GenesisHash, nil, false); !r.OK {
		t.Fatalf("imza zorunlu değilken reddedildi: %+v", r)
	}
}

func TestKeyPEMRoundTrip(t *testing.T) {
	s, _ := NewSigner()
	priv, _ := s.PrivatePEM()
	s2, err := SignerFromPEM(priv)
	if err != nil || s2.KeyID != s.KeyID {
		t.Fatalf("PEM turu: %v", err)
	}
	pub, err := ParsePublicPEM(s.PublicPEM())
	if err != nil || Fingerprint(pub) != s.KeyID {
		t.Fatalf("açık anahtar: %v", err)
	}
	h := Hash(GenesisHash, []byte("x"))
	if !VerifySignature(pub, h, s2.Sign(h)) {
		t.Fatal("imza doğrulanamadı")
	}
	if VerifySignature(pub, h+"0", s2.Sign(h)) {
		t.Fatal("farklı hash için imza geçerli sayıldı")
	}
}

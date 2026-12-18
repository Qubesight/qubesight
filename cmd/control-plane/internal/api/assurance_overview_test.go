// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"

	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"

	"strings"
	"testing"
)

func scoreStatuses(sc Scorecard) map[string]string {
	out := map[string]string{}
	for _, it := range sc.Items {
		out[it.ID] = it.Status
	}
	return out
}

func scoreItem(sc Scorecard, id string) ScoreItem {
	for _, it := range sc.Items {
		if it.ID == id {
			return it
		}
	}
	return ScoreItem{}
}

// turkishLeak says whether a Turkish letter or unit remains in an English text (leaks like "1 dk önce").
func turkishLeak(s string) bool {
	if strings.ContainsAny(s, "çğıöşüÇĞİÖŞÜ") {
		return true
	}
	for _, m := range []string{" dk", " sa ", " gün", " önce"} {
		if strings.Contains(s, m) {
			return true
		}
	}
	return false
}

// assertEnglishClean verifies that no Turkish unit/letter remains in the English fields of the scorecard.
func assertEnglishClean(t *testing.T, sc Scorecard) {
	t.Helper()
	check := func(id, what, v string) {
		if turkishLeak(v) {
			t.Errorf("%s: İngilizce %s Türkçe içeriyor: %q", id, what, v)
		}
	}
	for _, it := range sc.Items {
		check(it.ID, "soru", it.Question.EN)
		check(it.ID, "cevap", it.Answer.EN)
		for _, g := range it.Gaps {
			check(it.ID, "eksik", g.EN)
		}
		for _, f := range it.Facts {
			check(it.ID, "olgu etiketi", f.Label.EN)
			if f.ValueEN != "" {
				check(it.ID, "olgu değeri", f.ValueEN)
			}
		}
	}
}

// verifyEvidenceIndependently verifies the bundle with only the standard library (the documented algorithm).
func verifyEvidenceIndependently(raw []byte) string {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		return err.Error()
	}
	hash, _ := doc["pack_sha256"].(string)
	sig, _ := doc["signature"].(string)
	pemStr, _ := doc["public_key_pem"].(string)
	for _, k := range []string{"pack_sha256", "signature", "key_id", "public_key_pem", "how_to_verify"} {
		delete(doc, k)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(doc); err != nil {
		return err.Error()
	}
	canon := bytes.TrimRight(buf.Bytes(), "\n")
	sum := sha256.Sum256(canon)
	if hex.EncodeToString(sum[:]) != hash {
		return "özet uyuşmuyor"
	}
	blk, _ := pem.Decode([]byte(pemStr))
	if blk == nil {
		return "PEM çözülemedi"
	}
	pub, err := x509.ParsePKIXPublicKey(blk.Bytes)
	if err != nil {
		return err.Error()
	}
	sb, err := base64.StdEncoding.DecodeString(sig)
	if err != nil || !ed25519.Verify(pub.(ed25519.PublicKey), []byte(hash), sb) {
		return "imza geçersiz"
	}
	return ""
}

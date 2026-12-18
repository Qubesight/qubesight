// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"net/url"
	"strings"
	"testing"
	"time"
)

// RFC 4226 Appendix D and RFC 6238 Appendix B official test vectors: shared key ASCII "12345678901234567890" (SHA-1).
var rfcSecret = []byte("12345678901234567890")

func rfcSecretB32() string { return totpB32.EncodeToString(rfcSecret) }

func TestHOTPMatchesRFC4226AppendixD(t *testing.T) {
	want := []string{"755224", "287082", "359152", "969429", "338314", "254676", "287922", "162583", "399871", "520489"}
	for i, w := range want {
		if got := hotp(rfcSecret, uint64(i), 6); got != w {
			t.Errorf("sayaç %d: %s, beklenen %s", i, got, w)
		}
	}
}

func TestTOTPMatchesRFC6238AppendixB(t *testing.T) {
	// 8-digit vectors (RFC 6238 Appendix B, SHA-1); the six-digit one is the last six digits.
	cases := []struct {
		unix  int64
		eight string
	}{
		{59, "94287082"}, {1111111109, "07081804"}, {1111111111, "14050471"}, {1234567890, "89005924"}, {2000000000, "69279037"}, {20000000000, "65353130"},
	}
	for _, c := range cases {
		step := uint64(c.unix / totpPeriodSecs)
		if got := hotp(rfcSecret, step, 8); got != c.eight {
			t.Errorf("T=%d: 8 hane %s, beklenen %s", c.unix, got, c.eight)
		}
		got6, err := TOTPCodeAt(rfcSecretB32(), time.Unix(c.unix, 0))
		if err != nil || got6 != c.eight[2:] {
			t.Errorf("T=%d: 6 hane %s (%v), beklenen %s", c.unix, got6, err, c.eight[2:])
		}
	}
}

func TestMatchTOTPWindowAndReplay(t *testing.T) {
	sec := rfcSecretB32()
	now := time.Unix(1111111111, 0) // step 37037037
	cur := TOTPStepAt(now)
	codeAt := func(step int64) string {
		c, _ := TOTPCodeAt(sec, time.Unix(step*totpPeriodSecs, 0))
		return c
	}
	for d := int64(-1); d <= 1; d++ {
		step, ok := MatchTOTP(sec, codeAt(cur+d), now, 0)
		if !ok || step != cur+d {
			t.Errorf("adım %+d kabul edilmeliydi: ok=%v step=%d", d, ok, step)
		}
	}
	for _, d := range []int64{-2, 2, 5, -10} {
		if _, ok := MatchTOTP(sec, codeAt(cur+d), now, 0); ok {
			t.Errorf("adım %+d (pencere dışı) reddedilmeliydi", d)
		}
	}
	// replay protection: the accepted step and older ones do not pass again; a newer one does
	if _, ok := MatchTOTP(sec, codeAt(cur), now, cur); ok {
		t.Error("aynı adımın kodu ikinci kez kabul edilmemeli")
	}
	if _, ok := MatchTOTP(sec, codeAt(cur-1), now, cur); ok {
		t.Error("eski adımın kodu, daha yeni bir adım kabul edildikten sonra geçmemeli")
	}
	if step, ok := MatchTOTP(sec, codeAt(cur+1), now, cur); !ok || step != cur+1 {
		t.Errorf("daha yeni adım kabul edilmeli: ok=%v step=%d", ok, step)
	}
	// invalid inputs
	for _, bad := range []string{"", "12345", "1234567", "12345a", "abcdef", "١٢٣٤٥٦"} {
		if _, ok := MatchTOTP(sec, bad, now, 0); ok {
			t.Errorf("%q reddedilmeli", bad)
		}
	}
	if _, ok := MatchTOTP("***", codeAt(cur), now, 0); ok {
		t.Error("geçersiz gizli anahtar hiçbir kodu kabul etmemeli")
	}
}

func TestNormalizeTOTPCode(t *testing.T) {
	for in, want := range map[string]string{"123456": "123456", "123 456": "123456", " 123-456 ": "123456", "000000": "000000"} {
		if got, ok := NormalizeTOTPCode(in); !ok || got != want {
			t.Errorf("%q → %q,%v; beklenen %q", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "12345", "1234567", "12 34 5", "12345x", "１２３４５６"} {
		if _, ok := NormalizeTOTPCode(in); ok {
			t.Errorf("%q reddedilmeli", in)
		}
	}
}

func TestNewTOTPSecret(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 50; i++ {
		s, err := NewTOTPSecret()
		if err != nil {
			t.Fatal(err)
		}
		if len(s) != 32 || strings.ToUpper(s) != s || strings.ContainsAny(s, "=01 89") {
			t.Fatalf("biçim: %q", s)
		}
		b, err := decodeTOTPSecret(s)
		if err != nil || len(b) != totpSecretBytes {
			t.Fatalf("çözüm: %v len=%d", err, len(b))
		}
		if seen[s] {
			t.Fatal("aynı gizli anahtar iki kez üretildi")
		}
		seen[s] = true
	}
	// the user may paste lowercase/spaces/dashes
	if _, err := decodeTOTPSecret(strings.ToLower("JBSW Y3DP-EHPK 3PXP")); err != nil {
		t.Errorf("biçimlendirilmiş anahtar çözülmeli: %v", err)
	}
	if _, err := decodeTOTPSecret("AAAA"); err == nil {
		t.Error("çok kısa anahtar reddedilmeli")
	}
}

func TestOTPAuthURI(t *testing.T) {
	u, err := url.Parse(OTPAuthURI("Qube Sight", "ali@corp.example", "JBSWY3DPEHPK3PXP"))
	if err != nil {
		t.Fatal(err)
	}
	if u.Scheme != "otpauth" || u.Host != "totp" {
		t.Fatalf("şema/ana makine: %s %s", u.Scheme, u.Host)
	}
	if !strings.HasPrefix(u.EscapedPath(), "/Qube%20Sight:") || !strings.Contains(u.Path, "ali@corp.example") {
		t.Fatalf("etiket: %s", u.EscapedPath())
	}
	q := u.Query()
	for k, v := range map[string]string{"secret": "JBSWY3DPEHPK3PXP", "issuer": "Qube Sight", "algorithm": "SHA1", "digits": "6", "period": "30"} {
		if q.Get(k) != v {
			t.Errorf("%s=%q, beklenen %q", k, q.Get(k), v)
		}
	}
	if strings.Contains(OTPAuthURI("Qube Sight", "a", "S"), "+") {
		t.Error("boşluk %20 olmalı, '+' değil")
	}
}

func TestMFAIssuerEnv(t *testing.T) {
	t.Setenv("QUBESIGHT_MFA_ISSUER", "")
	if MFAIssuer() != "QubeSight" {
		t.Fatal("varsayılan sağlayıcı adı QubeSight olmalı")
	}
	t.Setenv("QUBESIGHT_MFA_ISSUER", "Acme Bank - SOC")
	if MFAIssuer() != "Acme Bank - SOC" {
		t.Fatal("ortam değişkeni uygulanmalı")
	}
	t.Setenv("QUBESIGHT_MFA_ISSUER", strings.Repeat("x", 65))
	if MFAIssuer() != "QubeSight" {
		t.Fatal("aşırı uzun ad yok sayılmalı")
	}
}

func TestRecoveryCodeFormatAndUniqueness(t *testing.T) {
	codes, err := GenerateRecoveryCodes()
	if err != nil {
		t.Fatal(err)
	}
	if len(codes) != recoveryCodeCount {
		t.Fatalf("%d kod, beklenen %d", len(codes), recoveryCodeCount)
	}
	seen := map[string]bool{}
	for _, c := range codes {
		if len(c) != recoveryCodeLength+1 || c[5] != '-' {
			t.Fatalf("biçim: %q", c)
		}
		canon, ok := NormalizeRecoveryCode(c)
		if !ok || len(canon) != recoveryCodeLength {
			t.Fatalf("normalleşmeli: %q", c)
		}
		if seen[canon] {
			t.Fatal("kodlar birbirinden farklı olmalı")
		}
		seen[canon] = true
	}
}

func TestRecoveryCodeAlphabetIsUnambiguousAndUniform(t *testing.T) {
	if strings.ContainsAny(recoveryAlphabet, "01OIL U") || len(recoveryAlphabet) != 30 {
		t.Fatalf("alfabe karışan karakter içermemeli: %q", recoveryAlphabet)
	}
	counts := map[byte]int{}
	total := 0
	for i := 0; i < 3000; i++ {
		c, err := randomRecoveryCode()
		if err != nil {
			t.Fatal(err)
		}
		for j := 0; j < len(c); j++ {
			counts[c[j]]++
			total++
		}
	}
	for ch := range counts {
		if strings.IndexByte(recoveryAlphabet, ch) < 0 {
			t.Fatalf("alfabe dışı karakter: %q", ch)
		}
	}
	expect := float64(total) / float64(len(recoveryAlphabet)) // 1000
	for i := 0; i < len(recoveryAlphabet); i++ {
		n := float64(counts[recoveryAlphabet[i]])
		if n < expect*0.80 || n > expect*1.20 { // with a modulo bias some symbols would come out ~6% more often; this is only a rough sanity check
			t.Errorf("%q dağılımı eşit değil: %v (beklenen ≈%v)", recoveryAlphabet[i], n, expect)
		}
	}
}

func TestNormalizeRecoveryCode(t *testing.T) {
	for _, in := range []string{"abcde-fghjk", "ABCDE FGHJK", " abcdefghjk ", "ABCDEFGHJK"} {
		got, ok := NormalizeRecoveryCode(in)
		if !ok || got != "ABCDEFGHJK" {
			t.Errorf("%q → %q,%v", in, got, ok)
		}
	}
	for _, in := range []string{"", "ABCDE-FGHJ", "ABCDE-FGHJKM", "ABCDE-FGHJ0", "ABCDE-FGHJO", "ABCDE-FGHJI", "ABCDE-FGHJ!", "123456"} {
		if _, ok := NormalizeRecoveryCode(in); ok {
			t.Errorf("%q reddedilmeli", in)
		}
	}
}

func TestRecoveryCodeHashIsKeyedAndUserBound(t *testing.T) {
	t.Setenv("GUARDIUM_SECRET_KEY", "key-one")
	a := recoveryCodeHash("user-1", "ABCDEFGHJK")
	if a != recoveryCodeHash("user-1", "ABCDEFGHJK") {
		t.Fatal("özet belirleyici olmalı")
	}
	if a == recoveryCodeHash("user-2", "ABCDEFGHJK") {
		t.Fatal("aynı kod başka hesapta aynı özeti vermemeli")
	}
	if a == recoveryCodeHash("user-1", "ABCDEFGHJM") {
		t.Fatal("farklı kod farklı özet vermeli")
	}
	if len(a) != 64 {
		t.Fatalf("özet uzunluğu %d", len(a))
	}
	t.Setenv("GUARDIUM_SECRET_KEY", "key-two")
	if a == recoveryCodeHash("user-1", "ABCDEFGHJK") {
		t.Fatal("özet sunucu anahtarına bağlı olmalı (anahtarsız çevrimdışı deneme olmasın)")
	}
	if strings.Contains(a, "ABCDEFGHJK") {
		t.Fatal("özet düz kodu içermemeli")
	}
}

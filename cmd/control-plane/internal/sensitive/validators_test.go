// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package sensitive

import "testing"

func TestLuhnAndCardNumber(t *testing.T) {
	valid := []string{"4111111111111111", "5500005555555559", "378282246310005", "6011111111111117", "4012888888881881", "4111 1111 1111 1111", "4111-1111-1111-1111", "2223000048400011"}
	for _, v := range valid {
		if !CardNumber(v) {
			t.Errorf("geçerli kart reddedildi: %q", v)
		}
	}
	invalid := []string{"4111111111111112", "4111 1111 1111 111a", "0000000000000000", "123", "", "4111  1111", "41111111111111111111", "1234567890123456", "4111/1111/1111/1111"}
	for _, v := range invalid {
		if CardNumber(v) {
			t.Errorf("geçersiz kart kabul edildi: %q", v)
		}
	}
	if !Luhn("79927398713") || Luhn("79927398710") || Luhn("") || Luhn("12a4") {
		t.Fatal("Luhn temel vektörleri")
	}
	if !Validate(ValidatorLuhn, "490154203237518") || Validate(ValidatorLuhn, "123") { // IMEI example
		t.Fatal("luhn doğrulayıcısı")
	}
}

func TestTCKN(t *testing.T) {
	for _, v := range []string{"10000000146", "12345678950", "11111111110"} {
		if !TCKN(v) {
			t.Errorf("geçerli T.C. kimlik no reddedildi: %s", v)
		}
	}
	for _, v := range []string{"10000000147", "01234567890", "1234567890", "123456789501", "abcdefghijk", "", "12345678951"} {
		if TCKN(v) {
			t.Errorf("geçersiz T.C. kimlik no kabul edildi: %q", v)
		}
	}
}

// The VKN check digit is unique for every 9-digit prefix; the algorithm is also verified with an independent rewrite.
func TestVKN(t *testing.T) {
	ref := func(prefix string) int { // independent writing: the power 2^(9-i) is computed directly
		sum := 0
		for i := 0; i < 9; i++ {
			d := int(prefix[i] - '0')
			tmp := (d + (9 - i)) % 10
			pow := 1
			for k := 0; k < 9-i; k++ {
				pow *= 2
			}
			v := (tmp * pow) % 9
			if tmp != 0 && v == 0 {
				v = 9
			}
			sum += v
		}
		return (10 - sum%10) % 10
	}
	for _, prefix := range []string{"123456789", "000000001", "999999999", "480123456", "106521398", "755000212"} {
		valid := 0
		for c := 0; c < 10; c++ {
			v := prefix + string(rune('0'+c))
			if VKN(v) {
				valid++
				if c != ref(prefix) {
					t.Fatalf("%s: kontrol hanesi %d, bağımsız hesap %d", prefix, c, ref(prefix))
				}
			}
		}
		if valid != 1 {
			t.Fatalf("%s: tam olarak bir geçerli kontrol hanesi beklenir, %d", prefix, valid)
		}
	}
	if VKN("123456789") || VKN("12345678901") || VKN("abcdefghij") {
		t.Fatal("uzunluk/karakter denetimi")
	}
}

func TestIBAN(t *testing.T) {
	for _, v := range []string{"TR330006100519786457841326", "TR33 0006 1005 1978 6457 8413 26", "GB82 WEST 1234 5698 7654 32", "DE89370400440532013000", "tr330006100519786457841326"} {
		if !IBAN(v) {
			t.Errorf("geçerli IBAN reddedildi: %q", v)
		}
	}
	for _, v := range []string{"TR330006100519786457841327", "TR3300061005197864578413", "XX00", "", "TR33000610051978645784132A", "1234567890123456"} {
		if IBAN(v) {
			t.Errorf("geçersiz IBAN kabul edildi: %q", v)
		}
	}
}

func TestValidatorRegistry(t *testing.T) {
	if !ValidatorKnown("") || !ValidatorKnown("tckn") || ValidatorKnown("nope") {
		t.Fatal("ValidatorKnown")
	}
	if !Validate("", "anything") || !Validate("unknown", "x") {
		t.Fatal("boş/bilinmeyen doğrulayıcı her değeri geçirir")
	}
}

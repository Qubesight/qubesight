// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package sensitive

import "strings"

// Validators test a regular expression match with a check digit/algorithm: "an 11-digit number" is not an ID
// number, but an 11-digit number that passes the T.C. ID algorithm has a very low probability of being a false positive. The validator
// name is kept in the rule's `validator` field.
const (
	ValidatorLuhn = "luhn" // payment card / IMEI (Luhn mod 10)
	ValidatorTCKN = "tckn" // T.C. ID number
	ValidatorVKN  = "vkn"  // Tax ID number
	ValidatorIBAN = "iban" // IBAN (ISO 13616 mod 97)
	ValidatorCard = "card" // Luhn + 13-19 digits + known card scheme prefix
	// Clinical code systems: SNOMED CT identifier (Verhoeff check digit + partition code), LOINC code (NNNNN-N, mod 10 check digit).
	ValidatorSNOMED = "snomed"
	ValidatorLOINC  = "loinc"
)

// Validators are the usable validator names (for the UI selection list).
func Validators() []string {
	return []string{ValidatorCard, ValidatorLuhn, ValidatorTCKN, ValidatorVKN, ValidatorIBAN, ValidatorSNOMED, ValidatorLOINC}
}

// ValidatorKnown says whether the name is a defined validator (an empty name means "no validator").
func ValidatorKnown(name string) bool {
	if name == "" {
		return true
	}
	for _, v := range Validators() {
		if v == name {
			return true
		}
	}
	return false
}

// Validate tests the value with the named validator. An unknown or empty name passes every value.
func Validate(name, value string) bool {
	switch name {
	case ValidatorLuhn:
		d := digitsOnly(value)
		return len(d) >= 8 && Luhn(d)
	case ValidatorCard:
		return CardNumber(value)
	case ValidatorTCKN:
		return TCKN(value)
	case ValidatorVKN:
		return VKN(value)
	case ValidatorIBAN:
		return IBAN(value)
	case ValidatorSNOMED:
		return SNOMED(value)
	case ValidatorLOINC:
		return LOINC(value)
	}
	return true
}

// Verhoeff says whether a digit string passes the Verhoeff check (the last digit is the check digit).
func Verhoeff(digits string) bool {
	if digits == "" {
		return false
	}
	c := 0
	for i := 0; i < len(digits); i++ {
		r := digits[len(digits)-1-i]
		if r < '0' || r > '9' {
			return false
		}
		c = verhoeffD[c][verhoeffP[i%8][r-'0']]
	}
	return c == 0
}

var verhoeffD = [10][10]int{
	{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}, {1, 2, 3, 4, 0, 6, 7, 8, 9, 5}, {2, 3, 4, 0, 1, 7, 8, 9, 5, 6}, {3, 4, 0, 1, 2, 8, 9, 5, 6, 7},
	{4, 0, 1, 2, 3, 9, 5, 6, 7, 8}, {5, 9, 8, 7, 6, 0, 4, 3, 2, 1}, {6, 5, 9, 8, 7, 1, 0, 4, 3, 2}, {7, 6, 5, 9, 8, 2, 1, 0, 4, 3},
	{8, 7, 6, 5, 9, 3, 2, 1, 0, 4}, {9, 8, 7, 6, 5, 4, 3, 2, 1, 0},
}
var verhoeffP = [8][10]int{
	{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}, {1, 5, 7, 6, 2, 8, 3, 0, 9, 4}, {5, 8, 0, 3, 7, 9, 6, 1, 4, 2}, {8, 9, 1, 6, 0, 4, 3, 5, 2, 7},
	{9, 4, 5, 3, 1, 2, 6, 8, 7, 0}, {4, 2, 8, 6, 5, 7, 3, 9, 0, 1}, {2, 7, 9, 3, 8, 0, 6, 4, 1, 5}, {7, 0, 4, 6, 9, 1, 3, 2, 5, 8},
}

// SNOMED tests a SNOMED CT identifier: 6-18 digits, the Verhoeff check and the partition code (2nd-3rd digits from the right) 00/01/02/10/11/12.
func SNOMED(value string) bool {
	v := strings.TrimSpace(value)
	if len(v) < 6 || len(v) > 18 || v[0] == '0' {
		return false
	}
	for i := 0; i < len(v); i++ {
		if v[i] < '0' || v[i] > '9' {
			return false
		}
	}
	switch v[len(v)-3 : len(v)-1] {
	case "00", "01", "02", "10", "11", "12":
	default:
		return false
	}
	return Verhoeff(v)
}

// LOINC tests a LOINC code: 1-5 digits, a hyphen, the check digit (mod 10 / Luhn: all the digits together pass the Luhn check).
func LOINC(value string) bool {
	v := strings.TrimSpace(value)
	i := strings.IndexByte(v, '-')
	if i < 1 || i > 5 || len(v) != i+2 {
		return false
	}
	d := v[:i] + v[i+1:]
	for j := 0; j < len(d); j++ {
		if d[j] < '0' || d[j] > '9' {
			return false
		}
	}
	return Luhn(d)
}

func digitsOnly(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// Luhn says whether a string consisting only of digits passes the Luhn (mod 10) check.
func Luhn(digits string) bool {
	if digits == "" {
		return false
	}
	sum, double := 0, false
	for i := len(digits) - 1; i >= 0; i-- {
		c := digits[i]
		if c < '0' || c > '9' {
			return false
		}
		n := int(c - '0')
		if double {
			n *= 2
			if n > 9 {
				n -= 9
			}
		}
		sum += n
		double = !double
	}
	return sum%10 == 0
}

// CardNumber accepts a number of 13-19 digits (separators -- space, hyphen -- dropped) that passes Luhn and starts with a known card scheme.
// A separator can only be between groups of digits; a value containing a letter or another character is not a card number.
func CardNumber(value string) bool {
	v := strings.TrimSpace(value)
	if v == "" {
		return false
	}
	for _, r := range v {
		if !(r >= '0' && r <= '9') && r != ' ' && r != '-' {
			return false
		}
	}
	d := digitsOnly(v)
	if len(d) < 13 || len(d) > 19 || !Luhn(d) {
		return false
	}
	return cardSchemePrefix(d)
}

// cardSchemePrefix: Visa 4, Mastercard 51-55 / 2221-2720, Amex 34/37, Discover 6011/65/644-649, JCB 3528-3589, Diners 300-305/36/38,
// UnionPay 62, Troy (Turkey) 9792, Maestro 50/56-69.
func cardSchemePrefix(d string) bool {
	p := func(n int) int {
		if len(d) < n {
			return -1
		}
		v := 0
		for i := 0; i < n; i++ {
			v = v*10 + int(d[i]-'0')
		}
		return v
	}
	switch {
	case d[0] == '4':
		return true
	case p(2) >= 51 && p(2) <= 55, p(4) >= 2221 && p(4) <= 2720:
		return true
	case p(2) == 34, p(2) == 37:
		return true
	case p(4) == 6011, p(2) == 65, p(3) >= 644 && p(3) <= 649:
		return true
	case p(4) >= 3528 && p(4) <= 3589:
		return true
	case p(3) >= 300 && p(3) <= 305, p(2) == 36, p(2) == 38:
		return true
	case p(2) == 62:
		return true
	case p(4) == 9792:
		return true
	case p(2) == 50, p(2) >= 56 && p(2) <= 69:
		return true
	}
	return false
}

// TCKN applies the T.C. ID number algorithm: 11 digits, the first digit is not 0,
// the 10th digit = ((sum of the odd positions 1-9)*7 - (sum of the even positions 2-8)) mod 10, the 11th digit = the sum of the first 10 digits mod 10.
func TCKN(value string) bool {
	v := strings.TrimSpace(value)
	if len(v) != 11 || v[0] == '0' {
		return false
	}
	var d [11]int
	for i := 0; i < 11; i++ {
		if v[i] < '0' || v[i] > '9' {
			return false
		}
		d[i] = int(v[i] - '0')
	}
	odd := d[0] + d[2] + d[4] + d[6] + d[8]
	even := d[1] + d[3] + d[5] + d[7]
	if ((odd*7-even)%10+10)%10 != d[9] {
		return false
	}
	sum := 0
	for i := 0; i < 10; i++ {
		sum += d[i]
	}
	return sum%10 == d[10]
}

// VKN applies the 10-digit tax ID number algorithm (GIB): for each digit t=(d+(9-i)) mod 10, t*2^(9-i) mod 9 (if t is not 0 and the result is 0 then 9),
// the check digit from the sum (10 - sum mod 10) mod 10.
func VKN(value string) bool {
	v := strings.TrimSpace(value)
	if len(v) != 10 {
		return false
	}
	var d [10]int
	for i := 0; i < 10; i++ {
		if v[i] < '0' || v[i] > '9' {
			return false
		}
		d[i] = int(v[i] - '0')
	}
	sum := 0
	for i := 0; i < 9; i++ {
		t := (d[i] + (9 - i)) % 10
		pow := 1
		for k := 0; k < 9-i; k++ {
			pow = (pow * 2) % 9
		}
		t2 := (t * pow) % 9
		if t != 0 && t2 == 0 {
			t2 = 9
		}
		sum += t2
	}
	return (10-sum%10)%10 == d[9]
}

// IBAN tests the country length and the ISO 13616 mod 97 check of an IBAN with spaces removed.
func IBAN(value string) bool {
	v := strings.ToUpper(strings.ReplaceAll(strings.ReplaceAll(strings.TrimSpace(value), " ", ""), "-", ""))
	if len(v) < 15 || len(v) > 34 {
		return false
	}
	if want, ok := ibanLength[v[:2]]; ok && len(v) != want {
		return false
	}
	for i, r := range v {
		switch {
		case i < 2 && !(r >= 'A' && r <= 'Z'):
			return false
		case i >= 2 && i < 4 && !(r >= '0' && r <= '9'):
			return false
		case !(r >= '0' && r <= '9') && !(r >= 'A' && r <= 'Z'):
			return false
		}
	}
	rem := 0
	for _, r := range v[4:] + v[:4] {
		if r >= 'A' {
			rem = (rem*100 + int(r-'A') + 10) % 97
		} else {
			rem = (rem*10 + int(r-'0')) % 97
		}
	}
	return rem == 1
}

// ibanLength are the IBAN lengths of commonly seen countries (an unknown country is tested only with mod 97).
var ibanLength = map[string]int{
	"TR": 26, "DE": 22, "GB": 22, "FR": 27, "ES": 24, "IT": 27, "NL": 18, "BE": 16, "AT": 20, "CH": 21, "SE": 24, "NO": 15, "DK": 18,
	"FI": 18, "PL": 28, "PT": 25, "IE": 22, "GR": 27, "CZ": 24, "HU": 28, "RO": 24, "BG": 22, "SA": 24, "AE": 23, "AZ": 28, "LU": 20,
}

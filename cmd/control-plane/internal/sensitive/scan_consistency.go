// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package sensitive

import "strings"

// Consistency between name and data (2.0.80). A column name says a sensitive data type but the sample data does not support it, so the name evidence must not
// keep the same confidence. In the lab trial cluster (graybench) "sifre_uzunlugu" (numbers between 8 and 16) was counted as a password, "dogum_tarihi_indirimi" (5/10/15) as birth information, and
// "kart_no" carrying random 16-digit tokens as a critical card column. The rules:
//
//   - Small number: if all the sample values are integers of at most three digits, the name evidence of types whose value can never look like that drops (password, card,
//     ID/tax/account number, e-mail, phone, person name, birth date, IP, license plate). Types that can be small numbers, such as place of birth (province code), age, gender code, health measurement,
//     are not in this list.
//   - Unverifiable name: in a column whose name says card or e-mail, if there is sample data but none of the value rules that verify that type matches (Luhn and card
//     scheme, e-mail format) the name evidence is not deleted but drops to a low level with the note "sample data did not verify". Masked
//     (411111******1111) or tokenized card numbers are not counted as full card numbers under PCI DSS; the column still stays visible.
//
// The rules are applied only when there are enough samples (consistencyMinValues); an empty table or a few values does not change the name evidence.

const consistencyMinValues = 5

// unverifiedWeight: the weight of unverifiable name evidence (level: low).
const unverifiedWeight = 35

const unverifiedNote = " · örnek veri doğrulamadı"

// notSmallNumber: name rules of types whose value cannot be an integer of at most three digits.
var notSmallNumber = map[string]bool{
	"col_card": true, "col_national_id": true, "col_tax_id": true, "col_bank_account": true, "col_credential": true, "col_token_hash": true,
	"col_email": true, "col_phone": true, "col_person_name": true, "col_birth": true, "col_ip": true, "col_plate": true,
}

// nameVerifiers: name rule -> value rules that verify that type (checksum or exact format). Only card and e-mail: masking/tokens are common in card
// columns and the verifier covers the whole type. The verifiers for ID (passport, driver's license, foreign ID), tax and account numbers
// recognize only part of the type (T.C. ID, SSN, VKN, IBAN); dropping a real ID column as "not verified"
// (2.0.80 bench: Synthea's passport/drivers/ssn columns) costs more than a false alarm.
var nameVerifiers = map[string][]string{
	"col_card":  {"val_card"},
	"col_email": {"val_email"},
}

// needsConsistencySample: if the name evidence is on a column that will enter the consistency check, a sample value must be read.
func needsConsistencySample(ev []ColumnEvidence) bool {
	for _, e := range ev {
		if e.How == "name" && (notSmallNumber[e.RuleID] || nameVerifiers[e.RuleID] != nil) {
			return true
		}
	}
	return false
}

func allSmallIntegers(vals []string) bool {
	for _, v := range vals {
		v = strings.TrimSpace(v)
		if v == "" || len(v) > 3 {
			return false
		}
		for _, r := range v {
			if r < '0' || r > '9' {
				return false
			}
		}
	}
	return true
}

// isBirthPlace: a place-of-birth column (a province/country code can be a small number; the small-number rule is not applied to place of birth).
func isBirthPlace(colName string) bool {
	toks, _ := nameTokens(colName)
	for _, t := range toks {
		switch t {
		case "yer", "yeri", "place", "il", "ili", "sehir", "sehri", "city", "ulke", "country":
			return true
		}
	}
	return false
}

// applyConsistency compares the name evidence with the sample data (Evaluate, after value evidence). vals: the non-empty sample values.
func applyConsistency(colName string, ev []ColumnEvidence, vals []string) []ColumnEvidence {
	if len(vals) < consistencyMinValues {
		return ev
	}
	small := allSmallIntegers(vals)
	byValue := map[string]bool{}
	for _, e := range ev {
		if e.How == "value" {
			byValue[e.RuleID] = true
		}
	}
	out := ev[:0]
	for _, e := range ev {
		if e.How == "name" {
			if small && notSmallNumber[e.RuleID] && !(e.RuleID == "col_birth" && isBirthPlace(colName)) && !isCardNonPAN(e) {
				continue
			}
			if vs := nameVerifiers[e.RuleID]; vs != nil && !isCardNonPAN(e) {
				verified := false
				for _, id := range vs {
					verified = verified || byValue[id]
				}
				if !verified && e.Weight > unverifiedWeight {
					e.Weight = unverifiedWeight
					e.Matched += unverifiedNote
				}
			}
		}
		out = append(out, e)
	}
	return out
}

// isCardNonPAN: a column where the name matches the card rule with card data other than the card number (CVV/CVC, cardholder, expiry date). Its value is not a card
// number: Luhn verification must not drop it as "not verified", a 3-4 digit CVV or a month value 1-12 must not be deleted by the small-number rule.
// "expiry date" / "son kullanma" without the word card is not here: it can also be a product expiry date, the verification drop remains
// (2.0.111: a cvv column with only 3-digit values produced no finding at all; the verification code, which must not be stored, is PCI DSS 3.3.1.2).
func isCardNonPAN(e ColumnEvidence) bool {
	if e.RuleID != "col_card" {
		return false
	}
	switch strings.ToLower(e.Matched) {
	case "cvv", "cvv2", "cvc", "cardholder", "card holder", "kart sahibi", "card expiry", "card expiration", "card exp", "cc exp", "cc expiry":
		return true
	}
	return false
}

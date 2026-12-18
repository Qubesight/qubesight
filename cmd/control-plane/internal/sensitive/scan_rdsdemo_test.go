// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package sensitive

import (
	"strings"
	"testing"
)

// 2.0.111 pre-release check against the RDS/Aurora PostgreSQL demo schema (scripts/demo/rds-pg): regressions for the misclassifications found.

// A stored CVV is the worst PCI finding; with only 3-digit values the small-number rule used to delete the name evidence and the Luhn check
// downgraded it, so the column produced no finding at all. Expiry columns named after the card are not PANs either.
func TestRDSDemoCardSecurityCodeAndExpiryAreFound(t *testing.T) {
	s := consistencyScanner(t)
	cvv := []string{"583", "201", "143", "907", "044", "318", "752", "660"}
	for _, typ := range []string{"text", "varchar(4)", "smallint"} {
		for _, name := range []string{"cvv", "card_cvv", "cvc2"} {
			r := evalCol(s, name, typ, cvv)
			if LevelRank(r.Level) < LevelRank(LevelHigh) || !hasLabel(r, LabelPCI) {
				t.Errorf("%s %s with 3-digit values: %s %v", name, typ, r.Level, r.Evidence)
			}
		}
	}
	exp := []string{"02/28", "03/29", "04/30", "05/31", "06/27", "07/28"}
	for _, name := range []string{"card_expiry", "card_expiration", "cc_exp"} {
		if r := evalCol(s, name, "text", exp); LevelRank(r.Level) < LevelRank(LevelHigh) || !hasLabel(r, LabelPCI) {
			t.Errorf("%s: %s %v", name, r.Level, r.Evidence)
		}
	}
	if r := evalCol(s, "cardholder_name", "text", []string{"MARY HERNANDEZ", "JOHN JACKSON", "PATRICIA WALKER", "ROBERT FOSTER", "JENNIFER MILLER", "LINDA KING"}); LevelRank(r.Level) < LevelRank(LevelHigh) || !hasLabel(r, LabelPCI) {
		t.Errorf("cardholder_name: %s %v", r.Level, r.Evidence)
	}
	for _, name := range []string{"mrn", "medical_record_number", "patient_mrn"} {
		if r := evalCol(s, name, "text", []string{"MRN01000037", "MRN01000074", "MRN01000111", "MRN01000148", "MRN01000185", "MRN01000222"}); LevelRank(r.Level) < LevelRank(LevelHigh) || !hasLabel(r, LabelPHI) {
			t.Errorf("%s: %s %v", name, r.Level, r.Evidence)
		}
	}
	if r := evalCol(s, "card_exp_month", "smallint", []string{"1", "2", "3", "4", "5", "6", "7", "8"}); r.Level == LevelNone {
		t.Errorf("card_exp_month with month numbers must stay a finding: %v", r.Evidence)
	}
	// Unchanged: a card-number column whose values are not card numbers is still downgraded, a small-number "kart_no" still drops, and a
	// product expiry date is not a card field.
	if r := evalCol(s, "card_number", "text", []string{"tok_1", "tok_2", "tok_3", "tok_4", "tok_5", "tok_6"}); r.Level != LevelLow {
		t.Errorf("tokenised card_number must stay low: %s", r.Level)
	}
	if r := evalCol(s, "kart_no", "integer", []string{"8", "12", "16", "10", "9", "14"}); r.Level != LevelNone {
		t.Errorf("small-number kart_no must still drop: %s %v", r.Level, r.Evidence)
	}
	for _, name := range []string{"expiry", "expiration_date", "best_before"} {
		if r := evalCol(s, name, "text", exp); hasLabel(r, LabelPCI) {
			t.Errorf("%s is not a card column: %v", name, r.Evidence)
		}
	}
}

// Flag / attribute columns named after an identifier: email_verified, email_enabled (boolean), phone_model, address_type are not the data itself.
func TestRDSDemoFlagAndAttributeColumnsAreNotIdentifiers(t *testing.T) {
	s := consistencyScanner(t)
	bools := []string{"true", "false", "true", "true", "false", "false"}
	for _, c := range []struct{ name, typ string }{{"email_verified", "boolean"}, {"email_enabled", "boolean"}, {"sms_enabled", "boolean"}, {"has_ssn", "bool"},
		{"phone_verified", "bit"}, {"password_set", "boolean"}} {
		if r := evalCol(s, c.name, c.typ, bools); r.Level != LevelNone {
			t.Errorf("%s %s: %s %v", c.name, c.typ, r.Level, r.Evidence)
		}
	}
	for _, c := range []struct {
		name string
		vals []string
	}{{"phone_model", []string{"iPhone 15", "Galaxy S24", "Pixel 8", "iPhone 14", "Galaxy A55", "Pixel 8a"}},
		{"address_type", []string{"home", "work", "billing", "shipping", "home", "work"}},
		{"email_status", []string{"bounced", "ok", "ok", "unsubscribed", "ok", "ok"}},
		{"password_length", []string{"8", "12", "16", "10", "9", "14"}},
		{"card_count", []string{"120", "1097", "2074", "3051", "4028", "5005"}}} {
		if r := evalCol(s, c.name, "text", c.vals); r.Level != LevelNone {
			t.Errorf("%s: %s %v", c.name, r.Level, r.Evidence)
		}
	}
	// The data columns themselves and health / special-category booleans keep their evidence.
	for _, c := range []struct{ name, typ string }{{"email", "text"}, {"phone", "text"}, {"address_line", "text"}, {"ssn", "text"}} {
		if r := evalCol(s, c.name, c.typ, nil); r.Level == LevelNone {
			t.Errorf("%s must stay sensitive by name", c.name)
		}
	}
	for _, name := range []string{"smoker", "pregnant", "disabled"} {
		if r := evalCol(s, name, "boolean", bools); !hasLabel(r, LabelPHI) {
			t.Errorf("health flag %s must stay PHI: %v", name, r.Evidence)
		}
	}
}

// Journal approvers are user names (SOX segregation of duties); ledger / journal tables are financial reporting (SOX), and FIN columns
// (IBAN, salary) are not PCI DSS data.
func TestRDSDemoLedgerApproverAndFinancialRegulations(t *testing.T) {
	s := consistencyScanner(t)
	users := []string{"jsmith", "mjohnson", "pwilliams", "rbrown", "jjones", "mgarcia"}
	for _, name := range []string{"posted_by", "approved_by", "approver", "reviewed_by"} {
		if r := evalCol(s, name, "text", users); !hasLabel(r, LabelPII) {
			t.Errorf("%s: %v", name, r.Evidence)
		}
	}
	for _, obj := range []string{"general_ledger", "billing.journal_entries", "GL_JE_LINES", "yevmiye_fisleri", "muhasebe_kayit"} {
		r := Classify(obj, BuiltinRules(), nil)
		if LevelRank(r.Level) < LevelRank(LevelHigh) || !anyPrefix(r.Regulations, "SOX") {
			t.Errorf("%s: %s %v", obj, r.Level, r.Regulations)
		}
	}
	for _, obj := range []string{"journald_settings", "products", "glass_types"} {
		if r := Classify(obj, BuiltinRules(), nil); r.Level != LevelNone {
			t.Errorf("%s must not be a ledger: %v", obj, r.Basis)
		}
	}
	for _, c := range []struct{ name, typ string }{{"gross_salary", "numeric"}, {"bank_iban", "text"}, {"bank_account_number", "text"}, {"tax_id", "text"}} {
		r := evalCol(s, c.name, c.typ, nil)
		if !anyPrefix(r.Regulations, "SOX") || anyPrefix(r.Regulations, "PCI DSS") {
			t.Errorf("%s regulations: %v", c.name, r.Regulations)
		}
	}
	if r := evalCol(s, "card_number", "text", nil); !anyPrefix(r.Regulations, "PCI DSS") {
		t.Errorf("card_number must stay PCI DSS: %v", r.Regulations)
	}
}

func hasLabel(r ColumnResult, l string) bool {
	for _, x := range r.Labels {
		if x == l {
			return true
		}
	}
	return false
}

func anyPrefix(l []string, p string) bool {
	for _, x := range l {
		if strings.HasPrefix(x, p) {
			return true
		}
	}
	return false
}

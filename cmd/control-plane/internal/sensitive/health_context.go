// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package sensitive

import "strings"

// HIPAA health record context. In HIPAA, PHI is a property of the record, not of a column alone: the date (other than the year), geographic
// unit, patient number and payment for health care inside a health record are PHI (45 CFR section 160.103 "PHI", section 164.514(b)(2) Safe Harbor identifiers). The same date or
// amount is not sensitive in a product table. So first the table is recognized as a "health record", then context evidence is added to these columns.
//
// Health record table: (1) at least one column has health (PHI) evidence or the table name matches a health rule AND (2) the table is tied to a person
// (a patient/member/ID column or person identifier evidence). Context evidence is added only to columns that have no other evidence and is of the "context" kind.

var regHIPAA = []string{"HIPAA §164.514(b)(2)", "KVKK Md.6 (özel nitelikli)", "GDPR Art.9"}

const ctxWeight = 56 // medium level: context evidence alone is not counted as "critical"

var (
	auditDateTokens = map[string]bool{"update": true, "updated": true, "modified": true, "sync": true, "etl": true, "load": true, "loaded": true, "inserted": true,
		"guncelleme": true, "degisiklik": true}
	payTokens = []string{"cost", "amount", "payment", "paid", "coverage", "charge", "price", "fee", "outstanding", "adjust", "transfer", "tutar", "ucret", "odeme", "borc", "bedel", "expense", "harcama"}
	useTokens = map[string]bool{"units": true, "unit": true, "quantity": true, "qty": true, "dispenses": true, "adet": true, "miktar": true, "doz": true, "dose": true}
	geoTokens = map[string]bool{"city": true, "county": true, "district": true, "ilce": true, "il": true, "sehir": true, "semt": true, "fips": true, "zip": true, "posta": true, "mahalle": true,
		"lat": true, "lon": true, "lng": true, "latitude": true, "longitude": true, "enlem": true, "boylam": true}
	dateTokens = map[string]bool{"date": true, "tarih": true, "tarihi": true, "trh": true, "start": true, "stop": true, "end": true, "begin": true, "baslangic": true, "bitis": true}
	devTokens  = map[string]bool{"udi": true, "serial": true, "seri": true, "imei": true}
	codeTokens = map[string]bool{"code": true, "kod": true, "kodu": true, "reasoncode": true, "class": true, "encounterclass": true, "modality": true, "bodysite": true}
	recTokens  = map[string]bool{"id": true, "no": true, "number": true, "num": true}
)

func anyToken(toks []string, set map[string]bool) bool {
	for _, t := range toks {
		if set[t] {
			return true
		}
	}
	return false
}

func hasEvidenceLabel(r ColumnResult, label string) bool {
	for _, e := range r.Evidence {
		if e.Label == label {
			return true
		}
	}
	return false
}

// TableContext is a table's name, columns and results for database-level context rules (Results is updated in place).
type TableContext struct {
	Name    string
	Metas   []ColumnMeta
	Results map[string]ColumnResult
	TableEv Result
}

var (
	// Person key words: subject_id (MIMIC), person_id (OMOP), patient (Synthea), hasta_no, member_id, mrn.
	personKeyTokens  = map[string]bool{"patient": true, "hasta": true, "subject": true, "person": true, "individual": true, "beneficiary": true, "kisi": true, "member": true, "mrn": true}
	personMasterToks = map[string]bool{"patient": true, "patients": true, "hasta": true, "hastalar": true, "person": true, "persons": true, "people": true, "subject": true, "subjects": true}
	// Health record table names (searched within a compound name: labevents, icustays, chartevents).
	clinicalTableParts = []string{"admission", "encounter", "visit", "diagnos", "procedure", "prescription", "medication", "pharmac", "laborator", "labevent", "chartevent",
		"icustay", "emar", "vital", "observation", "allerg", "immuniz", "careplan", "condition", "microbiolog", "specimen", "randevu", "muayene", "yatis", "recete", "tahlil",
		"epikriz", "klinik", "clinical", "patient", "hasta"}
	// A key that goes to a dictionary/concept table = a clinical code (itemid, condition_concept_id, drg_code).
	conceptRefTokens = map[string]bool{"item": true, "itemid": true, "concept": true, "code": true, "icd": true, "drg": true, "hcpcs": true, "loinc": true, "snomed": true, "ndc": true, "atc": true}
	// "number" is not counted as a record key suffix: value_as_number, lot_number are values (the person/record no is recognized separately in isPersonKey and isMemberID).
	keyEndTokens = map[string]bool{"id": true, "no": true, "num": true, "seq": true, "ordinal": true, "key": true, "uid": true}
	techTokens   = map[string]bool{"version": true, "surum": true, "system": true, "sistem": true, "status": true, "durum": true, "state": true, "country": true, "ulke": true, "eyalet": true}
)

// isPersonKey: a key column that points to the person (subject_id, person_id, patient_id, hasta_no, member_id; "patient" in Synthea).
func isPersonKey(table string, m ColumnMeta) bool {
	toks, compact := nameTokens(m.Name)
	if len(toks) == 0 {
		return false
	}
	if personKeyTokens[compact] || compact == "patientid" || compact == "subjectid" || compact == "personid" || compact == "hastano" || isMemberID(toks, compact) {
		return true
	}
	if len(toks) > 1 && keyEndTokens[toks[len(toks)-1]] && anyToken(toks[:len(toks)-1], personKeyTokens) {
		return true
	}
	ttoks, _ := nameTokens(table)
	return anyToken(ttoks, personMasterToks) && (compact == "id" || (len(toks) > 1 && keyEndTokens[toks[len(toks)-1]] && anyToken(toks[:1], personMasterToks)))
}

func hasPersonEvidence(results map[string]ColumnResult) bool {
	for _, r := range results {
		for _, e := range r.Evidence {
			switch e.RuleID {
			case "col_national_id", "val_tckn", "col_person_name", "val_person_name", "col_birth", birthRuleID:
				return true
			}
		}
	}
	return false
}

func healthSignal(t *TableContext) bool {
	for _, l := range t.TableEv.Labels {
		if l == LabelPHI {
			return true
		}
	}
	for _, r := range t.Results {
		if hasEvidenceLabel(r, LabelPHI) {
			return true
		}
	}
	_, compact := nameTokens(t.Name)
	return containsAny(compact, clinicalTableParts)
}

func hasDateColumn(metas []ColumnMeta) bool {
	for _, m := range metas {
		if m.Kind == ColDate {
			return true
		}
		if toks, compact := nameTokens(m.Name); m.Kind == ColText && (anyToken(toks, dateTokens) || dateSuffix(compact)) {
			return true
		}
	}
	return false
}

func dateSuffix(compact string) bool {
	for _, s := range []string{"time", "date", "tarih", "tarihi", "zaman", "zamani"} {
		if strings.HasSuffix(compact, s) && len(compact) > len(s) {
			return true
		}
	}
	return false
}

// IsHealthRecordTable says whether a single table is a person-linked health record in the HIPAA sense (without database-wide propagation).
func IsHealthRecordTable(metas []ColumnMeta, results map[string]ColumnResult, tableEv Result) bool {
	t := &TableContext{Metas: metas, Results: results, TableEv: tableEv}
	return healthSignal(t) && personLinked(t)
}

func personLinked(t *TableContext) bool {
	if hasPersonEvidence(t.Results) {
		return true
	}
	for _, m := range t.Metas {
		if isPersonKey(t.Name, m) {
			return true
		}
	}
	return false
}

// ApplyHealthContext applies the HIPAA context to the tables of a database:
//  1. A table that has a health marker (health evidence or a clinical table name) and is tied to a person (a person key or person identifier) is a health record.
//  2. The person key of health record tables (subject_id, person_id, patient...) propagates in the database: every table carrying the same key is also a health
//     record (all the event tables that carry subject_id in MIMIC).
//  3. Every non-technical column in a health record is PHI (in HIPAA, PHI is a property of the record): date (H3), geographic unit (H2), person key (H8/H9),
//     device number (H13), payment, clinical code and other fields. Excluding unit of measure, version, system, status, system record time and a non-person record key.
//  4. In a table that is not tied to a person and has no date column (code dictionary, insurance company statistics) the health evidence is removed: HIPAA protects
//     the health information of an identifiable person.
func ApplyHealthContext(tables []*TableContext) {
	health := make([]bool, len(tables))
	keys := map[string]bool{}
	for i, t := range tables {
		if healthSignal(t) && personLinked(t) {
			health[i] = true
			for _, m := range t.Metas {
				if isPersonKey(t.Name, m) {
					if _, c := nameTokens(m.Name); c != "id" {
						keys[c] = true
					}
				}
			}
		}
	}
	for i, t := range tables {
		if health[i] {
			continue
		}
		for _, m := range t.Metas {
			if _, c := nameTokens(m.Name); keys[c] {
				health[i] = true
				break
			}
		}
	}
	for i, t := range tables {
		switch {
		case health[i]:
			recordContext(t)
		case !personLinked(t) && !hasDateColumn(t.Metas):
			dropPHI(t)
		}
	}
}

func dropPHI(t *TableContext) {
	for c, r := range t.Results {
		kept := r.Evidence[:0:0]
		for _, e := range r.Evidence {
			if e.Label != LabelPHI {
				kept = append(kept, e)
			}
		}
		if len(kept) == len(r.Evidence) {
			continue
		}
		if len(kept) == 0 {
			delete(t.Results, c)
			continue
		}
		r.Evidence = kept
		finalize(&r)
		t.Results[c] = r
	}
}

// recordContext adds HIPAA record context evidence to the evidence-less columns of a health record table.
func recordContext(t *TableContext) {
	for _, m := range t.Metas {
		if r, ok := t.Results[m.Name]; ok && len(r.Evidence) > 0 {
			continue
		}
		toks, compact := nameTokens(m.Name)
		mk := func(id, rule, why string) ColumnEvidence {
			return ColumnEvidence{RuleID: id, Rule: rule, Label: LabelPHI, How: "context", Weight: ctxWeight, Matched: why, Regulations: regHIPAA}
		}
		var ev ColumnEvidence
		last := ""
		if len(toks) > 0 {
			last = toks[len(toks)-1]
		}
		isDate := m.Kind == ColDate || (m.Kind == ColText && (anyToken(toks, dateTokens) || dateSuffix(compact)))
		switch {
		case isPersonKey(t.Name, m):
			ev = mk("ctx_hipaa_mrn", "Bağlam: hasta / kişi kayıt numarası (HIPAA H8/H9)", "sağlık kaydının kişi anahtarı")
		case isMemberID(toks, compact):
			ev = mk("ctx_hipaa_member", "Bağlam: sigorta üye numarası (HIPAA H9)", "sağlık kaydı tablosunda üye no")
		case isDate && (anyToken(toks, auditDateTokens) || strings.HasPrefix(compact, "store") || strings.HasPrefix(compact, "lastupdate")):
			continue // system record/update time: not an event date belonging to the person
		case isDate:
			ev = mk("ctx_hipaa_date", "Bağlam: sağlık kaydında kişiye ait tarih (HIPAA H3)", "sağlık kaydı tablosunda tarih")
		case anyToken(toks, techTokens):
			continue // version, code system, status, state/country
		case strings.Contains(compact, "uom") || anyToken(toks, map[string]bool{"unit": true, "unitname": true, "birim": true}) || (m.Kind == ColText && anyToken(toks, map[string]bool{"units": true})):
			continue // unit of measure (unit_concept_id, valueuom, dose_unit_rx); a numeric "units" is a service quantity
		case anyToken(toks, geoTokens):
			ev = mk("ctx_hipaa_geo", "Bağlam: hastanın coğrafi birimi (HIPAA H2)", "sağlık kaydı tablosunda il/ilçe/posta kodu")
		case anyToken(toks, devTokens) || devTokens[compact] || (anyToken(toks, map[string]bool{"device": true, "cihaz": true}) && keyEndTokens[last]):
			ev = mk("ctx_hipaa_device", "Bağlam: tıbbi cihaz tanımlayıcısı (HIPAA H13)", "sağlık kaydı tablosunda cihaz no")
		case (keyEndTokens[last] || strings.HasSuffix(compact, "id")) && (anyToken(toks, conceptRefTokens) || strings.HasSuffix(compact, "itemid") || strings.Contains(compact, "concept")):
			ev = mk("ctx_hipaa_code", "Bağlam: sağlık kaydındaki klinik kod (HIPAA PHI)", "klinik kavram / öğe kodu")
		case keyEndTokens[last] || (len(compact) > 2 && strings.HasSuffix(compact, "id")):
			continue // non-person record key (admission, order, record no)
		case (m.Kind == ColNumber && (containsAny(compact, payTokens) || anyToken(toks, useTokens))) || (m.Kind == ColText && containsAny(compact, payTokens)):
			ev = mk("ctx_hipaa_payment", "Bağlam: sağlık hizmeti ve ödemesi (HIPAA PHI)", "sağlık kaydı tablosunda tutar/miktar")
		case anyToken(toks, codeTokens) || codeTokens[compact]:
			ev = mk("ctx_hipaa_code", "Bağlam: sağlık kaydındaki klinik kod (HIPAA PHI)", "sağlık kaydı tablosunda kod")
		default:
			ev = mk("ctx_hipaa_record", "Bağlam: sağlık kaydı alanı (HIPAA PHI)", "kişiye bağlı sağlık kaydının alanı")
		}
		r := ColumnResult{Column: m.Name, Type: m.Type, Evidence: []ColumnEvidence{ev}}
		finalize(&r)
		t.Results[m.Name] = r
	}
}

// HealthContext is ApplyHealthContext for a single table (without database propagation); results is updated in place.
func HealthContext(table string, metas []ColumnMeta, results map[string]ColumnResult, tableEv Result) map[string]ColumnResult {
	ApplyHealthContext([]*TableContext{{Name: table, Metas: metas, Results: results, TableEv: tableEv}})
	return results
}

// isMemberID: a member / insurance number column (memberid, member_id, member_no).
func isMemberID(toks []string, compact string) bool {
	if compact == "memberid" || compact == "memberno" {
		return true
	}
	for i := 0; i+1 < len(toks); i++ {
		if toks[i] == "member" && recTokens[toks[i+1]] {
			return true
		}
	}
	return false
}

func containsAny(s string, subs []string) bool {
	for _, x := range subs {
		if strings.Contains(s, x) {
			return true
		}
	}
	return false
}

// Legal entity context. GDPR/KVKK protect only the data of natural persons: the address, phone, e-mail and
// postal code in an institution, company, insurance company or branch table are not personal data. If the table name suggests an institution and the table has no person identifier (name surname, ID, birth), the
// contact/address evidence of these columns is removed. A column left with no evidence stops being a finding.
var orgTableTokens = map[string]bool{"organization": true, "organizations": true, "organisation": true, "company": true, "companies": true, "firma": true,
	"firmalar": true, "payer": true, "payers": true, "insurer": true, "insurers": true, "supplier": true, "suppliers": true, "tedarikci": true, "tedarikciler": true,
	"vendor": true, "vendors": true, "hospital": true, "hospitals": true, "hastane": true, "hastaneler": true, "branch": true, "branches": true, "sube": true, "subeler": true,
	"kurum": true, "kurumlar": true, "bank": true, "banks": true, "banka": true}

var contactRules = map[string]bool{"col_address": true, "col_phone": true, "col_email": true, "val_phone_tr": true, "val_phone_intl": true, "val_email": true}

// OrganizationContext removes the contact evidence in an institution table (results is changed in place).
func OrganizationContext(table string, results map[string]ColumnResult) map[string]ColumnResult {
	toks, _ := nameTokens(table)
	if !anyToken(toks, orgTableTokens) {
		return results
	}
	for _, r := range results {
		for _, e := range r.Evidence {
			if e.RuleID == "col_person_name" || e.RuleID == "val_person_name" || e.RuleID == "col_national_id" || e.RuleID == "val_tckn" || e.RuleID == "col_birth" || e.RuleID == birthRuleID {
				return results // the table has a person (e.g. a contact person): left alone
			}
		}
	}
	for c, r := range results {
		kept := r.Evidence[:0:0]
		for _, e := range r.Evidence {
			if !contactRules[e.RuleID] {
				kept = append(kept, e)
			}
		}
		if len(kept) == len(r.Evidence) {
			continue
		}
		if len(kept) == 0 {
			delete(results, c)
			continue
		}
		r.Evidence = kept
		finalize(&r)
		results[c] = r
	}
	return results
}

// Person context (GDPR Art.4(1) "location data"): in a table that identifies a person (with name surname, e-mail, ID, birth date evidence) a city/district column
// is the person's location. The same name is not personal data in a city dictionary or an institution table; so it is a context rule, not a name rule.
var personCityTokens = map[string]bool{"city": true, "town": true, "sehir": true, "il": true, "ilce": true, "semt": true}

// PersonContext adds location evidence to the evidence-less city/district columns in a person table; removes the name evidence in version columns (results in place).
func PersonContext(table string, metas []ColumnMeta, results map[string]ColumnResult) map[string]ColumnResult {
	for c, r := range results { // a version column like icd_version: even if "icd" appears in its name, its value is a version number
		if toks, _ := nameTokens(c); anyToken(toks, map[string]bool{"version": true, "surum": true}) {
			onlyName := true
			for _, e := range r.Evidence {
				if e.How != "name" {
					onlyName = false
				}
			}
			if onlyName {
				delete(results, c)
			}
		}
	}
	person := false
	for _, r := range results {
		for _, e := range r.Evidence {
			switch e.RuleID {
			case "col_person_name", "val_person_name", "col_email", "val_email", "col_national_id", "val_tckn", "col_birth", birthRuleID:
				person = true
			}
		}
	}
	ttoks, _ := nameTokens(table)
	if !person || anyToken(ttoks, orgTableTokens) {
		return results
	}
	for _, m := range metas {
		if _, ok := results[m.Name]; ok {
			continue
		}
		if toks, _ := nameTokens(m.Name); anyToken(toks, personCityTokens) {
			r := ColumnResult{Column: m.Name, Type: m.Type, Evidence: []ColumnEvidence{{RuleID: "ctx_person_city", Rule: "Bağlam: kişinin şehri / ilçesi (GDPR konum verisi)",
				Label: LabelPII, How: "context", Weight: 52, Matched: "kişi tablosunda şehir", Regulations: regPII}}}
			finalize(&r)
			results[m.Name] = r
		}
	}
	return results
}

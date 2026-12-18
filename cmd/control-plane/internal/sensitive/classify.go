// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package sensitive determines the sensitivity of database objects (table/collection/procedure) with name-based,
// explainable rules. Every result contains which rule matched which word (the evidence) and
// the related regulations (PCI DSS, KVKK/GDPR, HIPAA...), so that the answer to "on what basis was this table's
// sensitivity found?" can be audited. Manual labels come before the rules.
package sensitive

import (
	"regexp"
	"sort"
	"strings"
	"unicode"
)

// Seviyeler.
const (
	LevelCritical = "critical"
	LevelHigh     = "high"
	LevelMedium   = "medium"
	LevelLow      = "low"
	LevelNone     = "none"
)

// Labels (data classes).
const (
	LabelPCI  = "PCI"  // payment card data
	LabelPII  = "PII"  // personal data (KVKK/GDPR)
	LabelPHI  = "PHI"  // health data (HIPAA/KVKK special category)
	LabelFIN  = "FIN"  // finansal veri
	LabelCRED = "CRED" // kimlik bilgisi / gizli anahtar
)

// Rule targets and kinds. Table name rules (the default) apply to the object name, column rules to the column name, value rules to
// the column values sampled in the scan.
const (
	TargetTable  = "table"
	TargetColumn = "column"
	TargetValue  = "value"

	KindTokens = "tokens" // word/prefix list (name-based)
	KindRegex  = "regex"  // regular expression (value-based), optionally with a validator
	KindList   = "list"   // value list (value-based)
)

// Rule is a classification rule. Matching is done by splitting the object name into words (tokens);
// so that short words such as "pan" do not wrongly match inside "panel", only a whole word or a
// specified prefix matches. Scan rules (Target=column|value) use extra fields; if the fields are empty the
// rule works in its old meaning (table name, word list).
type Rule struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Label       string   `json:"label"`
	Weight      int      `json:"weight"` // 1-100
	Tokens      []string `json:"tokens"` // whole word
	Prefixes    []string `json:"prefixes"`
	Regulations []string `json:"regulations"`
	Description string   `json:"description"`

	Target     string   `json:"target"`      // table (default) | column | value
	Kind       string   `json:"kind"`        // tokens (default) | regex | list
	Pattern    string   `json:"pattern"`     // kind=regex: regular expression (Go RE2)
	Values     []string `json:"values"`      // kind=list: value list
	Validator  string   `json:"validator"`   // tests the regex match with a checksum algorithm (luhn, tckn, vkn, iban, card)
	MinRatio   int      `json:"min_ratio"`   // at least what percentage of the sampled non-empty values must match (default 20)
	MinMatches int      `json:"min_matches"` // at least how many values must match (default 3)
	NameHints  []string `json:"name_hints"`  // if set, the rule applies only to columns whose name contains one of these words
	Match      string   `json:"match"`       // kind=list: exact (default) | token (all words in the value are in the list)
}

// EffectiveTarget treats an empty target as "table".
func (r Rule) EffectiveTarget() string {
	if r.Target == "" {
		return TargetTable
	}
	return r.Target
}

// EffectiveKind treats an empty kind as "tokens".
func (r Rule) EffectiveKind() string {
	if r.Kind == "" {
		return KindTokens
	}
	return r.Kind
}

// Normalize turns an empty target/kind into explicit values (every rule's target and kind are visible in the API output).
func (r Rule) Normalize() Rule {
	r.Target, r.Kind = r.EffectiveTarget(), r.EffectiveKind()
	return r
}

// IsTableRule: is it an object (table/collection) name word rule (Reclassify and ClassifyTyped use only these).
func (r Rule) IsTableRule() bool {
	return r.EffectiveTarget() == TargetTable && r.EffectiveKind() == KindTokens
}

// Evidence is the evidence of a match.
type Evidence struct {
	RuleID  string `json:"rule_id"`
	Rule    string `json:"rule"`
	Matched string `json:"matched"` // matching word
	Weight  int    `json:"weight"`
	Source  string `json:"source"` // auto | manual
}

// Result is the classification of an object.
type Result struct {
	Object      string     `json:"object"`
	Level       string     `json:"level"`
	Score       int        `json:"score"`
	Labels      []string   `json:"labels"`
	Regulations []string   `json:"regulations"`
	Basis       []Evidence `json:"basis"`
	System      bool       `json:"system"`
}

// BuiltinRules is the default (Turkish + English) rule library.
func BuiltinRules() []Rule {
	return []Rule{
		{ID: "pci_card", Name: "Ödeme kartı verisi", Label: LabelPCI, Weight: 95,
			Tokens:      []string{"card", "cards", "kart", "kartlar", "creditcard", "debitcard", "cardholder", "pan", "cvv", "cvc", "kredikarti", "bankakarti", "carddata", "ccnum"},
			Regulations: []string{"PCI DSS 3.x/4.0 (Req. 3, 10)", "ISO 27001 A.8.11"},
			Description: "Kart numarası/kart sahibi verisi içerdiği anlaşılan nesne adı."},
		{ID: "pii_identity", Name: "Kimlik numarası / kimlik belgesi", Label: LabelPII, Weight: 90,
			Tokens:      []string{"tckn", "tc", "kimlik", "identity", "ssn", "nationalid", "nid", "passport", "pasaport", "ehliyet", "vkn", "sicil"},
			Regulations: []string{"KVKK Md.12", "GDPR Art.32", "ISO 27001 A.5.34"},
			Description: "Ulusal kimlik, pasaport, vergi numarası gibi doğrudan tanımlayıcı veri."},
		{ID: "phi_health", Name: "Sağlık verisi", Label: LabelPHI, Weight: 90,
			Tokens:      []string{"patient", "patients", "hasta", "hastalar", "diagnosis", "tani", "medical", "saglik", "health", "prescription", "recete", "lab", "laboratory", "muayene", "ilac", "medication", "clinic", "klinik"},
			Regulations: []string{"KVKK Md.6 (özel nitelikli)", "HIPAA 164.312", "GDPR Art.9"},
			Description: "Hasta/tanı/reçete gibi sağlık verisi."},
		{ID: "cred_secret", Name: "Parola / gizli anahtar", Label: LabelCRED, Weight: 85,
			Tokens:      []string{"password", "passwords", "passwd", "pwd", "sifre", "parola", "secret", "secrets", "token", "tokens", "apikey", "credential", "credentials", "salt", "hash", "otp"},
			Regulations: []string{"PCI DSS 8", "ISO 27001 A.5.17", "OWASP ASVS"},
			Description: "Kimlik doğrulama sırlarını tutan nesne."},
		{ID: "fin_bank", Name: "Banka hesabı / bakiye", Label: LabelFIN, Weight: 80,
			Tokens:      []string{"iban", "swift", "account", "accounts", "hesap", "hesaplar", "balance", "bakiye", "loan", "kredi", "payment", "payments", "odeme", "odemeler", "transaction", "transactions", "islem", "islemler", "transfer", "havale", "eft"},
			Regulations: []string{"BDDK Bilgi Sistemleri Yönetmeliği", "SOX ITGC", "PCI DSS 3"},
			Description: "Hesap, bakiye, ödeme ve para hareketi verisi."},
		{ID: "fin_ledger", Name: "Muhasebe defteri / yevmiye", Label: LabelFIN, Weight: 75,
			Tokens:      []string{"ledger", "ledgers", "generalledger", "gl", "journal", "journals", "yevmiye", "muhasebe", "accounting"},
			Regulations: []string{"SOX ITGC", "SOX 404"},
			Description: "Genel muhasebe defteri, yevmiye kaydı (finansal raporlama, SOX)."},
		{ID: "fin_payroll", Name: "Maaş / bordro", Label: LabelFIN, Weight: 75,
			Tokens:      []string{"salary", "salaries", "maas", "maaslar", "payroll", "bordro", "wage", "compensation", "bonus", "prim"},
			Regulations: []string{"KVKK Md.12", "GDPR Art.32"},
			Description: "Çalışan ücret verisi."},
		{ID: "pii_person", Name: "Müşteri / kişi kaydı", Label: LabelPII, Weight: 70,
			Tokens:      []string{"customer", "customers", "musteri", "musteriler", "client", "clients", "person", "persons", "people", "kisi", "kisiler", "employee", "employees", "personel", "calisan", "calisanlar", "member", "members", "uye", "citizen", "vatandas", "applicant", "aday", "student", "ogrenci"},
			Regulations: []string{"KVKK Md.12", "GDPR Art.30/32"},
			Description: "Gerçek kişilere ait kayıt tutan nesne."},
		{ID: "pii_contact", Name: "İletişim bilgisi", Label: LabelPII, Weight: 60,
			Tokens:      []string{"email", "emails", "eposta", "phone", "phones", "telefon", "tel", "gsm", "mobile", "cep", "address", "addresses", "adres", "adresler", "contact", "contacts", "iletisim", "birthdate", "dob", "dogum"},
			Regulations: []string{"KVKK Md.12", "GDPR Art.32"},
			Description: "E-posta, telefon, adres gibi iletişim/doğum bilgisi."},
		{ID: "acct_users", Name: "Kullanıcı hesabı kaydı", Label: LabelCRED, Weight: 55,
			Tokens:      []string{"user", "users", "kullanici", "kullanicilar", "login", "logins", "account_user", "auth", "authentication", "session", "sessions", "role", "roles", "rol", "permission", "permissions", "yetki"},
			Regulations: []string{"ISO 27001 A.5.15-5.18", "PCI DSS 7/8"},
			Description: "Kullanıcı/rol/oturum kaydı tutan nesne; yetki ve hesap yönetimi için kritik."},
	}
}

// System (internal) object detection: schema, name and engine dictionary patterns. These are not sensitive data, they are
// the database engine's own dictionary views, functions and settings.
var systemSchemas = map[string]bool{
	"sys": true, "information_schema": true, "pg_catalog": true, "pg_toast": true, "performance_schema": true, "mysql": true,
	"system": true, "sysman": true, "outln": true, "dbsnmp": true, "ctxsys": true, "mdsys": true, "xdb": true, "wmsys": true,
	"ordsys": true, "exfsys": true, "appqossys": true, "audsys": true, "lbacsys": true, "olapsys": true, "orddata": true,
	"guardium": true, "gdmmonitor": true, "sqlguard": true, "master": true, "msdb": true, "tempdb": true, "model": true,
}

var systemNameRE = regexp.MustCompile(`(?i)^(` +
	`sys[a-z_]*|information_schema|pg_[a-z_]+|performance_schema|sqlite_[a-z_]+|` + // system tables
	`(all|dba|user|cdb)_(tables|tab_columns|tab_cols|users|objects|views|indexes|ind_columns|constraints|cons_columns|sequences|synonyms|source|procedures|` +
	`triggers|tab_privs|sys_privs|role_privs|roles|profiles|db_links|segments|extents|tablespaces|data_files|free_space|jobs|scheduler_[a-z_]+|audit_[a-z_]+|` +
	`policies|dependencies|errors|mviews|catalog|col_comments|tab_comments|tab_partitions|lobs|directories|libraries|java_[a-z_]+|queues|registry|` +
	`sessions|parameters|objects_ae|arguments|identifiers|statements)|g?v\$[a-z_$]*|x\$[a-z_$]*|nls_[a-z_]+|dbms_[a-z_]+|utl_[a-z_]+|dual|` + // Oracle dictionary
	`xp_[a-z_]+|sp_[a-z_]+|fn_[a-z_]+|dm_[a-z_]+|` + // SQL Server system procedures
	`is_member|is_srvrolemember|suser_[a-z_]+|user_name|user_id|db_name|db_id|object_id|object_name|serverproperty|databasepropertyex|` +
	`getdate|getutcdate|newid|scope_identity|@@[a-z_]+|` + // SQL Server functions
	`current_[a-z_]+|client_[a-z_]+|set_config|version|` + // PostgreSQL settings/functions
	`session_started|session_user|` + // session helpers
	`#{1,2}[a-z0-9_]*|[@][a-z0-9_]+|` + // temporary table / variable
	`guardium[a-z_0-9]*|g_[0-9a-f]{16,}` + // Guardium's own objects / generated names
	`)$`)

// objectTypesData are the object types that hold data (Guardium GDM_OBJECT.OBJECT_TYPE). If the type is known
// those other than these (PROCEDURE, FUNCTION, USER, DATABASE...) are not counted as sensitive data stores.
var objectTypesData = map[string]bool{"TABLE": true, "VIEW": true, "COLLECTION": true, "OBJECT": true, "MATERIALIZED VIEW": true, "": true}

// IsDataObjectType says that the object type holds data; if the type is unknown (empty) it is treated as data.
func IsDataObjectType(objectType string) bool {
	return objectTypesData[strings.ToUpper(strings.TrimSpace(objectType))]
}

// SplitQualified splits a name in the "db.schema.table" form into parts (the [..], "..", `..` marks are dropped).
func SplitQualified(name string) []string {
	var parts []string
	var cur strings.Builder
	inQuote := rune(0)
	for _, r := range name {
		switch {
		case inQuote != 0:
			if r == inQuote || (inQuote == '[' && r == ']') {
				inQuote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '[' || r == '"' || r == '`':
			inQuote = r
		case r == '.':
			parts = append(parts, cur.String())
			cur.Reset()
		default:
			cur.WriteRune(r)
		}
	}
	parts = append(parts, cur.String())
	out := parts[:0]
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// IsSystemObject says whether an object name is the engine's own (system/dictionary) object.
func IsSystemObject(name string) bool {
	parts := SplitQualified(strings.TrimSpace(name))
	if len(parts) == 0 {
		return true
	}
	last := strings.ToLower(parts[len(parts)-1])
	for _, p := range parts[:len(parts)-1] {
		if systemSchemas[strings.ToLower(p)] {
			return true
		}
	}
	// single-part names starting with "sys" (sysobjects, syscolumns...)
	return systemNameRE.MatchString(last)
}

// Tokenize splits an object name into lowercase words: separators, camelCase boundaries, digit transitions.
// Turkish characters fold to ASCII (ş->s, ı->i ...) so that "müşteri" and "musteri" match the same rule.
func Tokenize(name string) []string {
	var tokens []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			tokens = append(tokens, strings.ToLower(string(cur)))
			cur = cur[:0]
		}
	}
	runes := []rune(foldTR(name))
	for i, r := range runes {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			flush()
			continue
		}
		if len(cur) > 0 {
			prev := runes[i-1]
			// camelCase: lower->UPPER or LETTERS->Word (ABCDef -> ABC, Def)
			if unicode.IsLower(prev) && unicode.IsUpper(r) {
				flush()
			} else if unicode.IsUpper(prev) && unicode.IsUpper(r) && i+1 < len(runes) && unicode.IsLower(runes[i+1]) {
				flush()
			} else if unicode.IsDigit(prev) != unicode.IsDigit(r) {
				flush()
			}
		}
		cur = append(cur, r)
	}
	flush()
	return tokens
}

// trFolder reduces Turkish letters to their ASCII counterparts (a single package-level instance: hundreds of calls are made per column rule).
var trFolder = strings.NewReplacer("ş", "s", "Ş", "S", "ı", "i", "İ", "I", "ğ", "g", "Ğ", "G", "ü", "u", "Ü", "U", "ö", "o", "Ö", "O", "ç", "c", "Ç", "C")

func foldTR(s string) string { return trFolder.Replace(s) }

// Override is a manual label (it comes before the rules).
type Override struct {
	Level  string
	Labels []string
	By     string
	Note   string
}

// ClassifyTyped classifies with the object type (if known; e.g. Guardium GDM_OBJECT.OBJECT_TYPE).
// Types that are not data stores (PROCEDURE, FUNCTION, USER, DATABASE) are not counted as sensitive.
func ClassifyTyped(object, objectType string, rules []Rule, override *Override) Result {
	res := Result{Object: object, Level: LevelNone, Labels: []string{}, Regulations: []string{}, Basis: []Evidence{}}
	if override != nil && override.Level != "" {
		res.Level = override.Level
		res.Labels = append(res.Labels, override.Labels...)
		res.Score = levelScore(override.Level)
		res.Basis = append(res.Basis, Evidence{RuleID: "manual", Rule: "Elle etiketlendi" + noteSuffix(override), Matched: override.By, Weight: res.Score, Source: "manual"})
		return res
	}
	if !objectTypesData[strings.ToUpper(strings.TrimSpace(objectType))] || IsSystemObject(object) {
		res.System = true
		return res
	}
	// Only the object name (the last part) is evaluated: words in the database/schema name do not make the table sensitive.
	parts := SplitQualified(object)
	toks := Tokenize(parts[len(parts)-1])
	labelSet := map[string]bool{}
	regSet := map[string]bool{}
	maxW := 0
	seenRule := map[string]bool{}
	for _, r := range rules {
		if !r.IsTableRule() {
			continue
		}
		matched := ""
		for _, t := range toks {
			if contains(r.Tokens, t) {
				matched = t
				break
			}
			for _, p := range r.Prefixes {
				if strings.HasPrefix(t, p) {
					matched = t
					break
				}
			}
			if matched != "" {
				break
			}
		}
		if matched == "" || seenRule[r.ID] {
			continue
		}
		seenRule[r.ID] = true
		res.Basis = append(res.Basis, Evidence{RuleID: r.ID, Rule: r.Name, Matched: matched, Weight: r.Weight, Source: "auto"})
		labelSet[r.Label] = true
		for _, reg := range r.Regulations {
			regSet[reg] = true
		}
		if r.Weight > maxW {
			maxW = r.Weight
		}
	}
	if len(res.Basis) == 0 {
		return res
	}
	// More than one distinct label increases confidence (like card + customer).
	score := maxW + 5*(len(labelSet)-1)
	if score > 100 {
		score = 100
	}
	res.Score = score
	res.Level = levelFor(score)
	for l := range labelSet {
		res.Labels = append(res.Labels, l)
	}
	for r := range regSet {
		res.Regulations = append(res.Regulations, r)
	}
	sort.Strings(res.Labels)
	sort.Strings(res.Regulations)
	sort.Slice(res.Basis, func(i, j int) bool { return res.Basis[i].Weight > res.Basis[j].Weight })
	return res
}

func noteSuffix(o *Override) string {
	if o.Note == "" {
		return ""
	}
	return ": " + o.Note
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func levelFor(score int) string {
	switch {
	case score >= 85:
		return LevelCritical
	case score >= 70:
		return LevelHigh
	case score >= 50:
		return LevelMedium
	case score > 0:
		return LevelLow
	}
	return LevelNone
}

func levelScore(level string) int {
	switch level {
	case LevelCritical:
		return 95
	case LevelHigh:
		return 75
	case LevelMedium:
		return 55
	case LevelLow:
		return 30
	}
	return 0
}

// LevelRank gives an order for comparing levels (larger = more sensitive).
func LevelRank(level string) int {
	switch level {
	case LevelCritical:
		return 4
	case LevelHigh:
		return 3
	case LevelMedium:
		return 2
	case LevelLow:
		return 1
	}
	return 0
}

// SplitObjects splits the "objects" field in an event record (a comma-separated object list) into object names.
func SplitObjects(objects string) []string {
	var out []string
	for _, p := range strings.Split(objects, ",") {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

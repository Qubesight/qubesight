// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package sensitive

// Default scan rules: column name rules (Target=column) and value rules (Target=value; regex or list,
// mostly with a checksum algorithm). The user can turn off the built-in rules; can add their own rules.

var (
	regPCI   = []string{"PCI DSS 3.x/4.0 (Req. 3, 4)", "ISO 27001 A.8.11"}
	regPII   = []string{"KVKK Md.12", "GDPR Art.32", "ISO 27001 A.5.34"}
	regPIIID = []string{"KVKK Md.12", "GDPR Art.32", "ISO 27001 A.5.34", "BDDK Bilgi Sistemleri Yönetmeliği"}
	regSpec  = []string{"KVKK Md.6 (özel nitelikli)", "GDPR Art.9", "ISO 27001 A.5.34"}
	regPHI   = []string{"KVKK Md.6 (özel nitelikli)", "HIPAA 164.312", "GDPR Art.9"}
	// FIN columns (IBAN, account no, salary, balance, tax no) are not card data: they are outside PCI DSS scope (2.0.111; previously "PCI DSS 3" was there and
	// payroll tables fell into the "Regulation - PCI DSS" group, and so into the scope of the alarms tied to that group).
	regFIN  = []string{"BDDK Bilgi Sistemleri Yönetmeliği", "SOX ITGC"}
	regCRED = []string{"PCI DSS 8", "ISO 27001 A.5.17", "OWASP ASVS"}
)

func colRule(id, name, label string, weight int, regs []string, desc string, tokens ...string) Rule {
	return Rule{ID: id, Name: name, Label: label, Weight: weight, Tokens: tokens, Regulations: regs, Description: desc, Target: TargetColumn, Kind: KindTokens}
}

// BuiltinScanRules are the default column name and value rules.
func BuiltinScanRules() []Rule {
	rules := []Rule{
		// ---- column name rules ----
		colRule("col_card", "Sütun adı: ödeme kartı", LabelPCI, 95, regPCI, "Kart numarası, CVV, son kullanma tarihi ya da kart sahibi sütunu.",
			"pan", "cvv", "cvv2", "cvc", "ccnum", "card number", "card no", "card num", "credit card", "debit card", "cardholder", "card holder", "kart no", "kart numarasi",
			"kredi karti", "banka karti", "kart sahibi", "expiry date", "exp date", "son kullanma",
			// Card expiry date (card_expiry, card_exp_month): "expiry"/"expiration" alone gets confused with product/subscription dates, only together with card.
			"card expiry", "card expiration", "card exp", "cc exp", "cc expiry"),
		colRule("col_national_id", "Sütun adı: kimlik numarası", LabelPII, 92, regPIIID, "T.C. kimlik no, SSN, pasaport, ehliyet gibi ulusal kimlik sütunu.",
			"tckn", "tc kimlik", "tc no", "tcno", "kimlik no", "kimlikno", "kimlik numarasi", "identity number", "identity value", "national id", "nationalid", "ssn", "passport", "pasaport", "ehliyet", "driver license",
			"drivers license", "driving licence", "=drivers"),
		colRule("col_tax_id", "Sütun adı: vergi numarası", LabelFIN, 80, regFIN, "Vergi kimlik numarası sütunu.",
			"vkn", "vergi no", "vergi kimlik", "vergino", "tax id", "taxid", "tax no", "taxno", "tin"),
		colRule("col_bank_account", "Sütun adı: banka hesabı", LabelFIN, 90, regFIN, "IBAN, SWIFT/BIC ya da hesap numarası sütunu.",
			"iban", "swift", "bic", "account number", "account no", "hesap no", "hesap numarasi", "routing number"),
		colRule("col_credential", "Sütun adı: parola / gizli anahtar", LabelCRED, 92, regCRED, "Parola, gizli anahtar, API anahtarı ya da tek kullanımlık kod sütunu.",
			"password", "passwd", "pwd", "sifre", "parola", "secret", "api key", "apikey", "private key", "client secret", "otp", "passphrase"),
		colRule("col_token_hash", "Sütun adı: belirteç / özet", LabelCRED, 72, regCRED, "Oturum belirteci, parola özeti ya da tuz sütunu.",
			"token", "hash", "salt", "access token", "refresh token", "session id"),
		colRule("col_email", "Sütun adı: e-posta", LabelPII, 66, regPII, "E-posta adresi sütunu.", "email", "e mail", "eposta", "e posta", "mail address"),
		colRule("col_phone", "Sütun adı: telefon", LabelPII, 66, regPII, "Telefon / GSM / faks sütunu.", "phone", "telefon", "gsm", "cep", "mobile", "mobil", "tel no", "telno", "cell phone", "fax", "faks"),
		colRule("col_address", "Sütun adı: adres", LabelPII, 62, regPII, "Posta adresi ya da posta kodu sütunu.",
			"address", "adres", "street", "sokak", "cadde", "mahalle", "post code", "postcode", "postal code", "zip code", "zipcode", "posta kodu", "=zip", "district", "=ilce", "=semt"),
		colRule("col_person_name", "Sütun adı: kişi adı", LabelPII, 62, regPII, "Ad, soyad ya da yakın adı sütunu.",
			"first name", "firstname", "last name", "lastname", "surname", "soyad", "soyadi", "full name", "fullname", "ad soyad", "adsoyad", "mother name", "anne adi", "baba adi", "father name", "maiden name", "kizlik soyadi",
			"given name", "middle name", "ikinci ad", "customer name", "musteri adi", "hasta adi", "patient name", "owner name", "contact name", "employee name", "personel adi",
			// Words that are ambiguous alone only when it is the column's WHOLE name (= prefix): "urun_adi", "first_seen" do not match.
			"=ad", "=adi", "=isim", "=first", "=last", "=middle", "=maiden", "=given"),
		colRule("col_birth", "Sütun adı: doğum bilgisi", LabelPII, 62, regPII, "Doğum tarihi ya da yeri sütunu.",
			"birthdate", "birth date", "date of birth", "dob", "dogum", "dogum tarihi", "dogum yeri", "birthplace", "deathdate", "death date", "date of death", "olum tarihi", "vefat tarihi"),
		colRule("col_demographic", "Sütun adı: cinsiyet / medeni hal", LabelPII, 50, regPII, "Cinsiyet ya da medeni hal sütunu.", "gender", "cinsiyet", "marital status", "medeni hal", "medeni durum", "=marital", "=sex"),
		colRule("col_health", "Sütun adı: sağlık verisi", LabelPHI, 85, regPHI, "Tanı, hasta, kan grubu, ilaç ya da alerji sütunu.",
			"diagnosis", "tani", "icd", "patient", "hasta", "blood type", "blood group", "kan grubu", "medication", "ilac", "allergy", "alerji", "disease", "hastalik", "lab result", "prescription", "recete",
			"smoker", "smoking", "sigara", "disabled", "disability", "engelli", "pregnant", "hamile", "epikriz", "anamnez", "vaccine", "immunization", "atc", "bmi",
			"mrn", "medical record", "hasta dosya no",
			"=boy", "=kilo", "=height", "=weight", "=kan", "=asi"),
		colRule("col_finance", "Sütun adı: maaş / bakiye", LabelFIN, 76, regFIN, "Maaş, gelir, bakiye ya da kredi limiti sütunu.",
			"salary", "maas", "net salary", "income", "gelir", "balance", "bakiye", "credit limit", "kredi limiti", "payroll", "bordro"),
		colRule("col_biometric", "Sütun adı: biyometrik veri", LabelPII, 90, regSpec, "Parmak izi, yüz ya da retina verisi sütunu.",
			"fingerprint", "parmak izi", "biometric", "biyometrik", "face template", "faceid", "retina"),
		colRule("col_special_category", "Sütun adı: özel nitelikli kişisel veri", LabelPII, 85, regSpec, "Din, ırk, siyasi görüş, sendika üyeliği, sabıka gibi özel nitelikli veri sütunu.",
			"religion", "mezhep", "ethnicity", "etnik", "political view", "siyasi gorus", "sendika", "union membership", "criminal record", "sabika", "adli sicil", "=race", "=irk"),
		colRule("col_username", "Sütun adı: kullanıcı adı", LabelPII, 58, regPII, "Kullanıcı / oturum adı ya da işlemi yapan kişinin adı.",
			"username", "user name", "kullanici adi", "login name", "created by", "modified by", "updated by", "changed by", "executed by",
			// The person who approves / posts (accounting voucher, SOX segregation of duties): posted_by, approved_by, approver.
			"posted by", "approved by", "approver", "authorized by", "authorised by", "reviewed by", "entered by", "onaylayan", "=kullanici", "=login", "=user"),
		colRule("col_ip", "Sütun adı: IP adresi", LabelPII, 52, regPII, "İstemci / kullanıcı IP adresi (GDPR'de kişisel veri).",
			"ip address", "ip adresi", "ip adr", "client ip", "remote addr", "source ip", "src ip", "=ip"),
		colRule("col_plate", "Sütun adı: araç plakası", LabelPII, 55, regPII, "Araç plakası sütunu.", "plaka", "plate no", "license plate", "arac plaka"),
		colRule("col_photo", "Sütun adı: fotoğraf", LabelPII, 60, regPII, "Kişi fotoğrafı / vesikalık sütunu.", "photo", "picture", "foto", "fotograf", "resim", "avatar", "vesikalik", "portrait"),

		// ---- value rules ----
		{ID: "val_card", Name: "Değer: ödeme kartı numarası (Luhn)", Label: LabelPCI, Weight: 97, Regulations: regPCI, Target: TargetValue, Kind: KindRegex,
			Pattern: `^\d(?:[ -]?\d){12,18}$`, Validator: ValidatorCard, MinRatio: 20, MinMatches: 3,
			Description: "13-19 haneli, Luhn sağlamasını geçen ve bilinen bir kart şemasıyla (Visa, Mastercard, Amex, Troy…) başlayan sayı."},
		{ID: "val_tckn", Name: "Değer: T.C. kimlik numarası", Label: LabelPII, Weight: 92, Regulations: regPIIID, Target: TargetValue, Kind: KindRegex,
			Pattern: `^[1-9]\d{10}$`, Validator: ValidatorTCKN, MinRatio: 20, MinMatches: 3,
			Description: "11 haneli ve T.C. kimlik algoritmasını (10. ve 11. hane sağlaması) geçen sayı."},
		{ID: "val_iban", Name: "Değer: IBAN", Label: LabelFIN, Weight: 88, Regulations: regFIN, Target: TargetValue, Kind: KindRegex,
			Pattern: `^[A-Za-z]{2}\d{2}(?: ?[A-Za-z0-9]){11,30}$`, Validator: ValidatorIBAN, MinRatio: 20, MinMatches: 3,
			Description: "Ülke uzunluğuna uyan ve ISO 13616 mod 97 sağlamasını geçen IBAN (TR dahil)."},
		{ID: "val_vkn", Name: "Değer: vergi kimlik numarası", Label: LabelFIN, Weight: 72, Regulations: regFIN, Target: TargetValue, Kind: KindRegex,
			Pattern: `^\d{10}$`, Validator: ValidatorVKN, MinRatio: 40, MinMatches: 3, NameHints: []string{"vkn", "vergi", "tax", "vno", "vergino", "taxno", "taxid", "tin"},
			Description: "10 haneli ve VKN algoritmasını geçen sayı; yalnızca adı vergi numarasını çağrıştıran sütunlarda aranır (aksi halde yanlış pozitif çok olur)."},
		{ID: "val_ssn_us", Name: "Değer: ABD sosyal güvenlik numarası", Label: LabelPII, Weight: 85, Regulations: regPIIID, Target: TargetValue, Kind: KindRegex,
			Pattern: `^(?:00[1-9]|0[1-9]\d|[1-578]\d{2}|6[0-57-9]\d|66[0-57-9])-(?:0[1-9]|[1-9]\d)-(?:000[1-9]|00[1-9]\d|0[1-9]\d{2}|[1-9]\d{3})$`, MinRatio: 20, MinMatches: 3,
			Description: "NNN-NN-NNNN biçiminde, geçerli aralıklardaki SSN."},
		{ID: "val_email", Name: "Değer: e-posta adresi", Label: LabelPII, Weight: 60, Regulations: regPII, Target: TargetValue, Kind: KindRegex,
			Pattern: `^[A-Za-z0-9._%+\-]{1,64}@[A-Za-z0-9.\-]{1,255}\.[A-Za-z]{2,24}$`, MinRatio: 30, MinMatches: 3,
			Description: "Yerel@alan.uzantı biçiminde e-posta adresi."},
		{ID: "val_phone_tr", Name: "Değer: telefon numarası (TR)", Label: LabelPII, Weight: 58, Regulations: regPII, Target: TargetValue, Kind: KindRegex,
			Pattern: `^(?:\+?90|0)?[\s\-]?\(?[2-5]\d{2}\)?[\s\-]?\d{3}[\s\-]?\d{2}[\s\-]?\d{2}$`, MinRatio: 40, MinMatches: 3,
			NameHints:   []string{"tel", "telefon", "phone", "gsm", "cep", "mobile", "mobil", "telno", "phoneno", "cell"},
			Description: "Türkiye numarası (5xx, 2xx-4xx); yalnızca adı telefonu çağrıştıran sütunlarda aranır."},
		{ID: "val_phone_intl", Name: "Değer: telefon numarası (E.164)", Label: LabelPII, Weight: 55, Regulations: regPII, Target: TargetValue, Kind: KindRegex,
			Pattern: `^\+[1-9]\d{9,14}$`, MinRatio: 40, MinMatches: 3,
			Description: "Ülke kodlu uluslararası telefon numarası (+905321234567)."},
		{ID: "val_private_key", Name: "Değer: özel anahtar (PEM)", Label: LabelCRED, Weight: 95, Regulations: regCRED, Target: TargetValue, Kind: KindRegex,
			Pattern: `-----BEGIN (?:RSA |EC |DSA |OPENSSH |ENCRYPTED |PGP )?PRIVATE KEY`, MinRatio: 1, MinMatches: 1,
			Description: "PEM biçiminde özel anahtar bloğu."},
		{ID: "val_conn_string", Name: "Değer: kimlik bilgisi içeren bağlantı adresi", Label: LabelCRED, Weight: 85, Regulations: regCRED, Target: TargetValue, Kind: KindRegex,
			Pattern: `://[^/\s:@]+:[^/\s@]{3,}@`, MinRatio: 5, MinMatches: 1,
			Description: "user:parola@sunucu biçiminde parola gömülü bağlantı adresi."},
		{ID: "val_aws_key", Name: "Değer: AWS erişim anahtarı", Label: LabelCRED, Weight: 90, Regulations: regCRED, Target: TargetValue, Kind: KindRegex,
			Pattern: `^(?:AKIA|ASIA)[0-9A-Z]{16}$`, MinRatio: 5, MinMatches: 1,
			Description: "AKIA/ASIA ile başlayan 20 karakterli AWS erişim anahtarı kimliği."},
		{ID: "val_jwt", Name: "Değer: JWT belirteci", Label: LabelCRED, Weight: 80, Regulations: regCRED, Target: TargetValue, Kind: KindRegex,
			Pattern: `^eyJ[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]*$`, MinRatio: 10, MinMatches: 1,
			Description: "Üç parçalı JSON Web Token."},
		{ID: "val_password_hash", Name: "Değer: parola özeti (bcrypt/argon2/crypt)", Label: LabelCRED, Weight: 90, Regulations: regCRED, Target: TargetValue, Kind: KindRegex,
			Pattern: `^(?:\$2[abxy]?\$\d{2}\$[./A-Za-z0-9]{53}|\$argon2(?:id|i|d)\$.{20,}|\$[156]\$[./A-Za-z0-9$]{8,}|pbkdf2[:_$].{20,}|\{SSHA\}[A-Za-z0-9+/=]{20,})$`, MinRatio: 30, MinMatches: 2,
			Description: "Tanınan parola özeti biçimleri: bcrypt, argon2, md5/sha256/sha512-crypt, PBKDF2, SSHA."},
		{ID: "val_hex_hash", Name: "Değer: onaltılık özet (parola alanında)", Label: LabelCRED, Weight: 75, Regulations: regCRED, Target: TargetValue, Kind: KindRegex,
			Pattern: `^(?:[A-Fa-f0-9]{32}|[A-Fa-f0-9]{40}|[A-Fa-f0-9]{64})$`, MinRatio: 50, MinMatches: 3,
			NameHints:   []string{"pass", "pwd", "parola", "sifre", "hash", "secret", "password"},
			Description: "MD5/SHA-1/SHA-256 uzunluğunda onaltılık özet; yalnızca adı parola/özet çağrıştıran sütunlarda aranır."},
		{ID: "val_plate_tr", Name: "Değer: araç plakası (TR)", Label: LabelPII, Weight: 45, Regulations: regPII, Target: TargetValue, Kind: KindRegex,
			Pattern: `^(?:0[1-9]|[1-7]\d|8[01])\s?[A-Z]{1,3}\s?\d{2,4}$`, MinRatio: 40, MinMatches: 3, NameHints: []string{"plaka", "plate", "arac", "vehicle", "licenseplate"},
			Description: "İl koduyla başlayan Türkiye plakası; yalnızca adı plaka/araç çağrıştıran sütunlarda aranır."},
		{ID: "val_icd10", Name: "Değer: ICD-10 tanı kodu", Label: LabelPHI, Weight: 65, Regulations: regPHI, Target: TargetValue, Kind: KindRegex,
			Pattern: `^[A-TV-Z]\d{2}(?:\.\d{1,4})?$`, MinRatio: 50, MinMatches: 3, NameHints: []string{"icd", "tani", "diagnosis", "diag", "hastalik", "disease"},
			Description: "A00-Z99 biçiminde tanı kodu; yalnızca adı tanı/hastalık çağrıştıran sütunlarda aranır."},
		{ID: "val_atc", Name: "Değer: ATC ilaç kodu", Label: LabelPHI, Weight: 70, Regulations: regPHI, Target: TargetValue, Kind: KindRegex,
			Pattern: `^[A-DGHJLMNPRSV]\d{2}[A-Z]{2}\d{2}$`, MinRatio: 60, MinMatches: 3,
			Description: "WHO ATC ilaç sınıflandırma kodu (ör. N02BE01); biçimi ayırt edici olduğu için sütun adı şartı yoktur."},
		{ID: "val_snomed", Name: "Değer: SNOMED CT klinik kodu", Label: LabelPHI, Weight: 66, Regulations: regPHI, Target: TargetValue, Kind: KindRegex,
			Pattern: `^\d{6,18}$`, Validator: ValidatorSNOMED, MinRatio: 60, MinMatches: 5,
			Description: "SNOMED CT kavram kimliği (tanı, işlem, bulgu); Verhoeff sağlama hanesi ve bölüm kodu doğrulanır. Rastgele bir sayının geçme olasılığı ~%0,6 olduğundan örneklerin çoğunun geçmesi gerekir."},
		{ID: "val_loinc", Name: "Değer: LOINC laboratuvar kodu", Label: LabelPHI, Weight: 66, Regulations: regPHI, Target: TargetValue, Kind: KindRegex,
			Pattern: `^\d{1,5}-\d$`, Validator: ValidatorLOINC, MinRatio: 60, MinMatches: 3,
			Description: "LOINC laboratuvar / gözlem kodu (ör. 2345-7); mod 10 sağlama hanesi doğrulanır."},
		{ID: "val_blood_group", Name: "Değer: kan grubu (liste)", Label: LabelPHI, Weight: 70, Regulations: regPHI, Target: TargetValue, Kind: KindList,
			Values: []string{"A+", "A-", "B+", "B-", "AB+", "AB-", "0+", "0-", "O+", "O-", "A Rh+", "A Rh-", "B Rh+", "B Rh-", "AB Rh+", "AB Rh-", "0 Rh+", "0 Rh-", "O Rh+", "O Rh-",
				"A Rh(+)", "A Rh(-)", "B Rh(+)", "B Rh(-)", "AB Rh(+)", "AB Rh(-)", "0 Rh(+)", "0 Rh(-)"}, Match: "exact", MinRatio: 60, MinMatches: 3,
			Description: "ABO/Rh kan grubu değerleri."},
		{ID: "val_gender", Name: "Değer: cinsiyet (liste)", Label: LabelPII, Weight: 40, Regulations: regPII, Target: TargetValue, Kind: KindList,
			Values: []string{"E", "K", "Erkek", "Kadın", "Kadin", "Bay", "Bayan", "M", "F", "Male", "Female"}, Match: "exact", MinRatio: 70, MinMatches: 5,
			NameHints: []string{"cinsiyet", "gender", "sex", "cins"}, Description: "Cinsiyet değerleri; yalnızca adı cinsiyeti çağrıştıran sütunlarda aranır."},
		{ID: "val_person_name", Name: "Değer: kişi adı / soyadı (liste)", Label: LabelPII, Weight: 55, Regulations: regPII, Target: TargetValue, Kind: KindList,
			Values: personNameList(), Match: "token", MinRatio: 40, MinMatches: 5,
			// Not searched in columns whose name does not suggest a person: ordinary values such as color (White, Green, Brown), material (Iron, Steel) collide with the surname list.
			NameHints: []string{"ad", "adi", "soyad", "soyadi", "isim", "name", "fullname", "firstname", "lastname", "surname", "givenname", "musteri", "customer", "client", "kisi", "person",
				"contact", "owner", "sahip", "yetkili", "personel", "calisan", "employee", "hasta", "patient", "holder", "cardholder", "author", "yazar", "temsilci", "ogrenci", "student",
				"uye", "member", "kullanici", "user", "mudur", "manager", "reporter", "sender", "recipient", "alici", "gonderen"},
			Description: "Yaygın Türkçe ve uluslararası ad/soyad listesi; değerdeki tüm sözcükler (en çok 5) listedeyse eşleşir (\"Ali Yılmaz\" eşleşir, \"serbest metin\" eşleşmez); yalnızca adı kişi/ad çağrıştıran sütunlarda aranır."},
	}
	for i := range rules {
		if rules[i].Target == "" {
			rules[i].Target = TargetColumn
		}
	}
	return rules
}

// personNameList are common first names and surnames (comparison is case and Turkish-character insensitive).
func personNameList() []string {
	return []string{
		// Turkish male names
		"Ahmet", "Mehmet", "Mustafa", "Ali", "Hasan", "Hüseyin", "İbrahim", "İsmail", "Yusuf", "Murat", "Ömer", "Emre", "Burak", "Can", "Cem", "Kemal", "Fatih", "Serkan",
		"Osman", "Hakan", "Volkan", "Onur", "Barış", "Kerem", "Orhan", "Tolga", "Uğur", "Selim", "Berk", "Eren", "Enes", "Furkan", "Gökhan", "Halil", "Kaan", "Mert", "Oğuz",
		"Recep", "Sinan", "Tuncay", "Yasin", "Yiğit", "Alper", "Arda", "Bora", "Deniz", "Efe", "Erdem", "Erkan", "Ferhat", "Kadir", "Levent", "Metin", "Necati", "Okan", "Özgür",
		"Ramazan", "Samet", "Taner", "Turgut", "Umut", "Vedat", "Yunus", "Zafer", "Adem", "Abdullah", "Bülent", "Cengiz", "Doğan", "Ercan", "Faruk", "Gürkan", "Harun", "İlker",
		"Koray", "Mahmut", "Nihat", "Orkun", "Süleyman", "Tayfun", "Ufuk", "Veli", "Tamer", "Mesut", "Salih", "Niyazi", "Bekir", "Selçuk", "Savaş", "Rıza", "Cihan", "Kenan",
		// Turkish female names
		"Ayşe", "Fatma", "Emine", "Hatice", "Zeynep", "Elif", "Merve", "Esra", "Büşra", "Özlem", "Sevgi", "Seda", "Selin", "Sibel", "Songül", "Tuğba", "Yasemin", "Zehra", "Aslı",
		"Aylin", "Burcu", "Ceren", "Derya", "Dilara", "Ebru", "Gamze", "Gizem", "Gülsüm", "Hülya", "İrem", "Kübra", "Leyla", "Meltem", "Melek", "Meryem", "Neslihan", "Pınar",
		"Rabia", "Sena", "Sevda", "Şeyma", "Tülay", "Yeliz", "Zeliha", "Nazlı", "Nesrin", "Gönül", "Havva", "Hacer", "Ayten", "Aysel", "Banu", "Berna", "Canan", "Damla", "Duygu",
		"Ece", "Filiz", "Figen", "Handan", "Hilal", "İpek", "Kader", "Lale", "Müge", "Nilüfer", "Oya", "Perihan", "Rukiye", "Sema", "Şule", "Tuba", "Vildan", "Yıldız", "Zühal",
		// Turkish surnames
		"Yılmaz", "Kaya", "Demir", "Şahin", "Çelik", "Yıldırım", "Öztürk", "Aydın", "Özdemir", "Arslan", "Kılıç", "Aslan", "Çetin", "Koç", "Kurt", "Özkan", "Şimşek", "Polat",
		"Korkmaz", "Özçelik", "Çakır", "Erdoğan", "Yavuz", "Acar", "Şen", "Aksoy", "Aktaş", "Güneş", "Tekin", "Karaca", "Bulut", "Güler", "Keskin", "Ateş", "Kaplan", "Ünal",
		"Tunç", "Işık", "Bozkurt", "Avcı", "Duman", "Köse", "Uçar", "Yalçın", "Özer", "Bayram", "Karakaya", "Karaman", "Çiftçi", "Akın", "Başaran", "Taşdemir", "Gündüz", "Sönmez",
		// International names and surnames
		"John", "James", "Robert", "Michael", "William", "David", "Richard", "Joseph", "Thomas", "Charles", "Mary", "Patricia", "Jennifer", "Linda", "Elizabeth", "Barbara", "Susan",
		"Jessica", "Sarah", "Karen", "Daniel", "Matthew", "Anthony", "Mark", "Paul", "Steven", "Andrew", "Kevin", "Brian", "George", "Emma", "Olivia", "Sophia", "Anna", "Maria",
		"Laura", "Julia", "Peter", "Hans", "Jean", "Pierre", "Marie", "Giovanni", "Mario", "Carlos", "Jose", "Juan", "Smith", "Johnson", "Williams", "Brown", "Jones", "Garcia",
		"Miller", "Davis", "Rodriguez", "Martinez", "Hernandez", "Lopez", "Wilson", "Anderson", "Taylor", "Moore", "Martin", "Jackson", "Thompson", "White", "Harris", "Clark",
		"Lewis", "Robinson", "Walker", "Young", "Allen", "King", "Wright", "Scott", "Hill", "Green", "Adams", "Baker", "Nelson", "Mueller", "Schmidt", "Schneider", "Fischer",
		"Weber", "Meyer",
	}
}

// AllBuiltinRules is all of the table name rules together with the scan rules.
func AllBuiltinRules() []Rule {
	out := BuiltinRules()
	for i := range out {
		out[i] = out[i].Normalize()
	}
	return append(out, BuiltinScanRules()...)
}

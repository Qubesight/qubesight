// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"regexp"
	"strings"
)

// 2.0.133: English of the Turkish error texts of the other packages (auth, backup, recovery, lifecycle, license, updateauth, apidocs, setup, worker) that reach the user.
// These packages cannot depend on api; their texts are shown through api and the "<field>_en" counterpart is added from here.
// Texts with format verbs (%s %d %w %v %q) are mapped as patterns: in both languages the verbs must be in the same order.
// zz_static_pair_test.go checks that every Turkish text found by the locaudit static scan has a counterpart here.
var pkgTextEN = [][2]string{
	{"%s: ilk parça (00-base.yaml) openapi başlığını taşımalı", "%s: the first part (00-base.yaml) must carry the openapi header"},
	{"openapi parçası yok", "there is no openapi part"},
	{"%s: %s %s iki kez tanımlı", "%s: %s %s is defined twice"},
	{"%s: components.%s.%s iki kez tanımlı", "%s: components.%s.%s is defined twice"},
	{"%s: alan parçasında yalnız paths, components ve tags olabilir (%q)", "%s: a part may only contain paths, components and tags (%q)"},
	{"%q: geçerli bir adres değil", "%q is not a valid address"},
	{"bu işlem yerel parolalı bir yönetici hesabı ister", "this action needs an administrator account with a local password"},
	{"en az uzunluk 8-128 arasında olmalı", "the minimum length must be 8-128"},
	{"karakter sınıfı sayısı 1-4 arasında olmalı", "the number of character classes must be 1-4"},
	{"parola geçmişi 0-24 arasında olmalı", "the password history must be 0-24"},
	{"azami parola yaşı 0-730 gün olmalı", "the maximum password age must be 0-730 days"},
	{"asgari parola yaşı 0-720 saat olmalı", "the minimum password age must be 0-720 hours"},
	{"kilitleme eşiği 0 (devre dışı) ya da 3-50 olmalı", "the lockout threshold must be 0 (off) or 3-50"},
	{"kilitleme süresi 1-1440 dakika olmalı", "the lockout duration must be 1-1440 minutes"},
	{"boşta kalma zaman aşımı 0 (devre dışı) ya da 1-480 dakika olmalı", "the idle timeout must be 0 (off) or 1-480 minutes"},
	{"azami oturum süresi 0 (sınırsız) ya da 1-168 saat olmalı", "the maximum session length must be 0 (unlimited) or 1-168 hours"},
	{"asgari parola yaşı azami yaştan büyük olamaz", "the minimum password age cannot exceed the maximum age"},
	{"uygun parola üretilemedi", "a suitable password could not be generated"},
	{"hesap okunamadı: %w", "the account could not be read: %w"},
	{"SSO kullanıcısı kaydedilemedi: %w", "the SSO user could not be saved: %w"},
	{"SSO kullanıcısı güncellenemedi: %w", "the SSO user could not be updated: %w"},
	{"%s adresine bağlanılamaz: bağlantı-yerel ve çok noktalı yayın adresleri engellenir (link-local and multicast addresses are blocked)", "cannot connect to %s: link-local and multicast addresses are blocked"},
	{"çok fazla yönlendirme (too many redirects)", "too many redirects"},
	{"yönlendirme başka bir şemaya/ana makineye gidiyor (the redirect goes to another scheme or host)", "the redirect goes to another scheme or host"},
	{"%s geçersiz (%q): aws-secrets-manager ya da azure-key-vault olmalı", "%s is invalid (%q): it must be aws-secrets-manager or azure-key-vault"},
	{"kurulum yöneticisi işaretlenemedi: %w", "the setup administrator could not be marked: %w"},
	{"kurulum yöneticisine ilk girişte parola değişikliği zorunluluğu konamadı: %w", "the forced password change at first sign-in could not be set for the setup administrator: %w"},
	{"giriş sayfası ipucu yazılamadı: %w", "the sign-in page hint could not be written: %w"},
	{"bootstrap admin secret dosyası okunamadı veya üretilemedi (%s): %w (güvenli startup engellendi)", "the bootstrap admin secret file could not be read or generated (%s): %w (secure start-up blocked)"},
	{"bootstrap admin şifre hashleme başarısız: %w", "hashing the bootstrap admin password failed: %w"},
	{"LDAP etkinken yalnızca yönetici ve hesap yöneticisi rolünde yerel hesap oluşturulabilir; diğer kullanıcılar dizin hesabıyla giriş yapar (rolü dizin gruplarından/varsayılan rolden gelir)", "While LDAP is enabled only the administrator and access manager roles can have local accounts; other users sign in with their directory account (the role comes from the directory groups / the default role)"},
	{"parola şifrelenemedi: %w", "the password could not be encrypted: %w"},
	{"dizin kullanıcısı kaydedilemedi: %w", "the directory user could not be saved: %w"},
	{"parola kaydedilemedi: %w", "the password could not be saved: %w"},
	{"dizin hesaplarının parolası dizinde değiştirilir", "the password of directory accounts is changed in the directory"},
	{"mevcut parola hatalı", "the current password is wrong"},
	{"son %d parola yeniden kullanılamaz", "the last %d passwords cannot be reused"},
	{"parola en erken %d saat sonra değiştirilebilir", "the password can be changed after %d hours at the earliest"},
	{"kullanıcı adı 3-64 karakter olmalı (harf, rakam, . _ @ -)", "the user name must be 3-64 characters (letters, digits, . _ @ -)"},
	{"geçersiz rol: %q", "invalid role: %q"},
	{"%s kullanıcısı zaten var", "user %s already exists"},
	{"hesap kaydedilemedi: %w", "the account could not be saved: %w"},
	{"hesap güncellenemedi: %w", "the account could not be updated: %w"},
	{"hesap silinemedi: %w", "the account could not be deleted: %w"},
	{"parola politikası siz düzenlerken başka bir yerden değiştirildi; güncel değerleri yükleyip yeniden deneyin", "the password policy was changed elsewhere while you were editing; load the current values and try again"},
	{"geçersiz politika değeri: %w", "invalid policy value: %w"},
	{"yedek anahtarı 32 bayt olmalı", "the backup key must be 32 bytes"},
	{"yedek başka bir anahtarla şifrelenmiş", "the backup was encrypted with another key"},
	{"yedek başlığı okunamadı: %w", "the backup header could not be read: %w"},
	{"yedek biçimi tanınmadı (QSB1 değil)", "the backup format is not recognised (not QSB1)"},
	{"yedek kesilmiş (son parça yok)", "the backup is truncated (the last chunk is missing)"},
	{"yedek bozuk (geçersiz parça uzunluğu)", "the backup is corrupt (invalid chunk length)"},
	{"yedek kesilmiş (parça eksik)", "the backup is truncated (a chunk is missing)"},
	{"yedek bozulmuş ya da kurcalanmış (kimlik doğrulama başarısız)", "the backup is corrupt or tampered with (authentication failed)"},
	{"sıkıştırma çözülemedi: %w", "decompression failed: %w"},
	{"arşiv okunamadı: %w", "the archive could not be read: %w"},
	{"manifest çözülemedi: %w", "the manifest could not be decoded: %w"},
	{"geçersiz tablo adı: %q", "invalid table name: %q"},
	{"manifest bulunamadı (yedek eksik)", "the manifest was not found (the backup is incomplete)"},
	{"geçersiz JSON satırı", "invalid JSON line"},
	{"tablo bulunamadı", "table not found"},
	{"şema yok", "there is no schema"},
	{"geçersiz şema adı", "invalid schema name"},
	{"prova şeması hazırlanamadı (%s): %w", "the drill schema could not be prepared (%s): %w"},
	{"geçici şema oluşturulamadı (yetki?): %w", "the temporary schema could not be created (permission?): %w"},
	{"tablo oluşturulamadı: %w", "the table could not be created: %w"},
	{"sütunlar okunamadı: %w", "the columns could not be read: %w"},
	{"yedek bozulmuş ya da kurcalanmış", "the backup is corrupt or tampered with"},
	{"%w (yedek kesilmiş: başlık eksik)", "%w (the backup is truncated: the header is missing)"},
	{"%w: yedek biçimi tanınmadı (QSB1 değil)", "%w: the backup format is not recognised (not QSB1)"},
	{"%w (yedek kesilmiş ya da sonuna bayt eklenmiş: geçersiz parça uzunluğu)", "%w (the backup is truncated or has bytes appended: invalid chunk length)"},
	{"yedek parçası %d okunamadı: %w", "backup chunk %d could not be read: %w"},
	{"%w (parça %d: geçersiz parça uzunluğu)", "%w (chunk %d: invalid chunk length)"},
	{"%w (parça %d: kimlik doğrulama başarısız)", "%w (chunk %d: authentication failed)"},
	{"%w (şemada şu an %d tablo var, bu geri yükleme %d tablo oluşturdu; 0 ise aynı şemayı başka bir geri yükleme/prova siliyor olabilir)", "%w (the schema currently holds %d tables, this restore created %d; 0 means another restore or drill may be dropping the same schema)"},
	{"ayar veritabanı yok", "there is no settings database"},
	{"saklama süresi 0 (süresiz) ile 36500 gün arasında olmalı", "the retention period must be 0 (unlimited) to 36500 days"},
	{"disk koruma eşiği %50 ile %98 arasında olmalı", "the disk guard threshold must be between 50% and 98%"},
	{"disk dolunca davranış pause_new, drop_new ya da free_oldest olmalı", "the behaviour when the disk is full must be pause_new, drop_new or free_oldest"},
	{"disk %s ölçümü tutarsız (toplam %d, boş %d)", "the disk %s measurement is inconsistent (total %d, free %d)"},
	{"yerel ClickHouse diski bulunamadı", "the local ClickHouse disk was not found"},
	{"yönetilmeyen tablo ya da geçersiz bölüm: %s/%s", "unmanaged table or invalid partition: %s/%s"},
	{"%s değeri .env'ye güvenle yazılamaz", "the value of %s cannot be written to .env safely"},
	{"paket parolası en az %d karakter olmalı", "the bundle password must be at least %d characters"},
	{"kurtarma paketi açılamadı: parola yanlış ya da dosya değiştirilmiş", "the recovery bundle could not be opened: the password is wrong or the file was modified"},
	{"geçerli bir QubeSight kurtarma paketi değil", "not a valid QubeSight recovery bundle"},
	{"kurtarma paketinin anahtar türetme parametreleri geçersiz", "the recovery bundle's key derivation parameters are invalid"},
	{"kurtarma paketinin içeriği geçersiz", "the recovery bundle's content is invalid"},
	{"yedek bulunamadı: %s", "backup not found: %s"},
	{"yedek yerinde ayar yedeği yok (postgres/*.qsb)", "there is no configuration backup in the backup location (postgres/*.qsb)"},
	{"anahtar tanımı (%s) yedek yerinde yok: bu yedek parola belirlenmeden alınmış olabilir (eski sunucunun anahtarı gerekir)", "the key definition (%s) is not in the backup location: this backup may have been taken without a passphrase (the old server's key is needed)"},
	{"sunucu anahtarları açılamadı: %w", "the server keys could not be opened: %w"},
	{"%s tetikleyicileri kapatılamadı (yönetici hesabı mı?): %w", "the %s triggers could not be disabled (administrator account?): %w"},
	{"DR veritabanı boşaltılamadı: %w", "the DR database could not be emptied: %w"},
	{"yedek geri yüklenemedi: %w", "the backup could not be restored: %w"},
	{"DR'de zamanlanmış yedekleme kapatılamadı: %w", "scheduled backup could not be disabled on the DR node: %w"},
	{"%s tetikleyicileri açılamadı: %w", "the %s triggers could not be enabled: %w"},
	{"geri yükleme işlemi tamamlanamadı: %w", "the restore could not be completed: %w"},
	{"S3'te PostgreSQL yedeği yok (%s)", "there is no PostgreSQL backup in S3 (%s)"},
	{"S3'te tamamlanmış ClickHouse yedeği yok (%s)", "there is no completed ClickHouse backup in S3 (%s)"},
	{"yedeğin içerik dosyası okunamadı: %w", "the backup's content file could not be read: %w"},
	{"yedeğin içerik dosyasında tablo tanımı yok (%s)", "there is no table definition in the backup's content file (%s)"},
	{"yarım bölüm silinemedi: %w", "the partial partition could not be dropped: %w"},
	{"parça %s, satır %d: %w", "chunk %s, line %d: %w"},
	{"tablo adı çok uzun", "the table name is too long"},
	{"ortak sütun yok", "there is no common column"},
	{"bölüm %s: %w", "partition %s: %w"},
	{"bölüm %s (dilimli kopya): %w", "partition %s (sliced copy): %w"},
	{"TTL uygulanamadı: %w", "TTL could not be applied: %w"},
	{"satır sayısı uyuşmuyor: yedekte %d, geri yüklenen %d%s", "row count mismatch: %d in the backup, %d restored%s"},
	{"yedekte %s.%s tanımı bulunamadı: %v", "the definition of %s.%s was not found in the backup: %v"},
	{"geçici tablo oluşturulamadı: %w", "the temporary table could not be created: %w"},
	{"%s adresini taşıyan ağ arayüzü bulunamadı", "no network interface carries the address %s"},
	{"sanal IP geçerli bir IPv4 adresi değil: %q", "the virtual IP is not a valid IPv4 address: %q"},
	{"sanal IP için sunucunun IPv4 adresi gerekli (genel adres %q bir IPv4 değil)", "the server's IPv4 address is needed for the virtual IP (the public address %q is not an IPv4)"},
	{"sanal IP ön eki 8 ile 30 arasında olmalı", "the virtual IP prefix must be between 8 and 30"},
	{"sanal IP %s/%d sunucunun alt ağında değil (%s, %s)", "the virtual IP %s/%d is not in the server's subnet (%s, %s)"},
	{"sanal IP sunucunun kendi adresi olamaz", "the virtual IP cannot be the server's own address"},
	{"ağ ya da yayın adresi sanal IP olamaz", "a network or broadcast address cannot be the virtual IP"},
	{"çevrimdışı pakette %s imajı yok: sanal IP için paket bu imajla yeniden üretilmeli", "the offline bundle has no %s image: the bundle must be regenerated with this image for the virtual IP"},
	{"VRRP parola dosyası yazılamadı: %w", "the VRRP password file could not be written: %w"},
	{"sanal IP %s üzerinden log portuna ulaşılamadı (docker logs qs-keepalived): %v", "the log port could not be reached through the virtual IP %s (docker logs qs-keepalived): %v"},
	{"izin verilmeyen AIA adresi", "disallowed AIA address"},
	{"AIA sertifikası okunamadı", "the AIA certificate could not be read"},
	{"olay okunamadı: %w", "the event could not be read: %w"},
	{"desteklenmeyen özet algoritması %v", "unsupported digest algorithm %v"},
	{"PKCS#7 okunamadı", "PKCS#7 could not be read"},
	{"PKCS#7 SignedData değil", "not PKCS#7 SignedData"},
	{"SignedData okunamadı: %w", "SignedData could not be read: %w"},
	{"PKCS#7 içerik türü data değil", "the PKCS#7 content type is not data"},
	{"PKCS#7 içeriği yok (ayrık imza desteklenmez)", "the PKCS#7 has no content (detached signatures are not supported)"},
	{"PKCS#7 imzalayan sertifikası yok", "the PKCS#7 has no signer certificate"},
	{"PKCS#7: tam bir imzalayan beklenir (%d)", "PKCS#7: exactly one signer is expected (%d)"},
	{"PKCS#7 imzalayan sertifikası bulunamadı", "the PKCS#7 signer certificate was not found"},
	{"PKCS#7 imzalayanı RSA değil", "the PKCS#7 signer is not RSA"},
	{"imzalı öznitelikler okunamadı: %w", "the signed attributes could not be read: %w"},
	{"messageDigest okunamadı", "messageDigest could not be read"},
	{"PKCS#7 içerik özeti imzalı öznitelikle uyuşmuyor", "the PKCS#7 content digest does not match the signed attribute"},
	{"PKCS#7 imzası doğrulanamadı", "the PKCS#7 signature could not be verified"},
	{"Signature okunamadı", "the signature could not be read"},
	{"imza geçersiz", "the signature is invalid"},
	{"politika okunamadı", "the policy could not be read"},
	{"imzalı adresin süresi dolmuş", "the signed address has expired"},
	{"adres politikanın kapsamında değil", "the address is outside the policy scope"},
	{"PEM özel anahtar okunamadı", "the PEM private key could not be read"},
	{"anahtar RSA değil", "the key is not RSA"},
	{"CloudWatch Logs: tanınmayan satır (MySQL/MariaDB denetim, pgaudit ya da QubeSight JSON değil)", "CloudWatch Logs: unrecognised line (not MySQL/MariaDB audit, pgaudit or QubeSight JSON)"},
	{"filebeat-db-logs konusunda Filebeat zarfı olmayan ileti", "a message without a Filebeat envelope on the filebeat-db-logs topic"},
	{"Vector: hiçbir ayrıştırıcı (yerleşik LEEF/JSON ya da ayrıştırma kuralı) satırı tanımadı", "Vector: no parser (built-in LEEF/JSON or a parse rule) recognised the line"},
	{"Örnek LEEF %s trap'i dinleyiciye gönderildi; akış Vector → Kafka → ClickHouse hattıyla devam eder.", "A sample LEEF %s trap was sent to the listener; the flow continues through the Vector → Kafka → ClickHouse pipeline."},
}

type pkgPattern struct {
	re  *regexp.Regexp
	fmt string
}

var pkgVerbRE = regexp.MustCompile(`%[-+# 0-9.]*[wsdvqxXtfgT]`)

// pkgPatternsFrom converts the pairs with format verbs into patterns; puts the ones without verbs into the exact-match table.
func pkgPatternsFrom(pairs [][2]string, exact map[string]string) []pkgPattern {
	var out []pkgPattern
	for _, p := range pairs {
		if p[0] == p[1] {
			continue
		}
		if !strings.Contains(p[0], "%") {
			exact[p[0]] = p[1]
			continue
		}
		parts := pkgVerbRE.Split(p[0], -1)
		var b strings.Builder
		b.WriteString("^")
		for i, s := range parts {
			b.WriteString(regexp.QuoteMeta(s))
			if i < len(parts)-1 {
				b.WriteString("(.+?)")
			}
		}
		b.WriteString("$")
		n := 0
		tmpl := pkgVerbRE.ReplaceAllStringFunc(p[1], func(string) string { n++; return "${" + string(rune('0'+n)) + "}" })
		out = append(out, pkgPattern{regexp.MustCompile(b.String()), tmpl})
	}
	return out
}

func init() {
	pats := pkgPatternsFrom(pkgTextEN, valEN)
	// These are tried first: so that more general patterns ("... silinemedi: (.*)") do not make a partial translation and shadow them.
	front := make([]struct {
		re  *regexp.Regexp
		fmt string
	}, 0, len(pats)+len(valENPatterns))
	for _, p := range pats {
		front = append(front, struct {
			re  *regexp.Regexp
			fmt string
		}{p.re, p.fmt})
	}
	valENPatterns = append(front, valENPatterns...)
}

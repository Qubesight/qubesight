// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"regexp"
)

// 2.0.133: Turkish of the English-written error texts of the other packages (auth, license, tlsmgr, setup) that reach the user. If "error"/"detail"/"message" in the response body is English and
// "<field>_en" is missing, pairWalk replaces the text with its Turkish counterpart and writes the English to "<field>_en".
// Texts with verbs (%s %d %q) are mapped as patterns (verbs in the same order in both languages). Wrapped technical errors ("failed to ...: %w") and JWT/cryptography details are not
// translated (the raw internal error text stays as is in both languages; locaudit/allow.go).
var pkgTextTR = [][2]string{
	{"AWS License Manager is not set up in this account (open the License Manager console once and grant its permissions, or accept the AWS Marketplace license grant): %w", "AWS License Manager bu hesapta kurulu değil (License Manager konsolunu bir kez açıp izinlerini verin ya da AWS Marketplace lisans iznini kabul edin): %w"},
	{"account is not a local account", "hesap yerel bir hesap değil"},
	{"recovery needs the PostgreSQL connection", "kurtarma için PostgreSQL bağlantısı gerekir"},
	{"two-step verification could not be reset: %w", "iki adımlı doğrulama sıfırlanamadı: %w"},
	{"auth tables are missing and the database role may not create them (run the migrations): %w", "kimlik doğrulama tabloları yok ve veritabanı rolü bunları oluşturamıyor (göçleri çalıştırın): %w"},
	{"the companion certificate does not verify under the active certificate's issuer: %w", "eşlik eden sertifika etkin sertifikanın düzenleyicisiyle doğrulanamıyor: %w"},
	{"capability %q not found", "yetenek %q bulunamadı"},
	{"capability %q is required and cannot be disabled", "yetenek %q zorunludur ve kapatılamaz"},
	{"invalid API key", "geçersiz API anahtarı"},
	{"no such local account", "böyle bir yerel hesap yok"},
	{"invalid username", "geçersiz kullanıcı adı"},
	{"unknown credentials location: %s", "bilinmeyen kimlik bilgisi konumu: %s"},
	{"two-step verification is temporarily unavailable", "iki adımlı doğrulama geçici olarak kullanılamıyor"},
	{"invalid MFA policy: required must be none, admins or all", "geçersiz MFA politikası: zorunluluk none, admins ya da all olmalı"},
	{"the MFA policy would lock your own account out: enable two-step verification for your account first", "bu MFA politikası kendi hesabınızı kilitler: önce kendi hesabınız için iki adımlı doğrulamayı açın"},
	{"invalid verification code", "geçersiz doğrulama kodu"},
	{"verification session expired or invalid", "doğrulama oturumunun süresi dolmuş ya da geçersiz"},
	{"two-step verification for this account is managed by your identity provider", "bu hesabın iki adımlı doğrulaması kimlik sağlayıcınız tarafından yönetilir"},
	{"two-step verification is turned off by the administrator", "iki adımlı doğrulama yönetici tarafından kapatılmış"},
	{"two-step verification is not enabled for this account", "bu hesapta iki adımlı doğrulama etkin değil"},
	{"a verification code is required", "doğrulama kodu gerekli"},
	{"the enrollment session is invalid or expired: start again", "kayıt oturumu geçersiz ya da süresi dolmuş: baştan başlayın"},
	{"two-step verification is required for this account and cannot be turned off; use 'replace device' instead", "bu hesapta iki adımlı doğrulama zorunlu ve kapatılamaz; bunun yerine 'cihazı değiştir' kullanın"},
	{"two-step verification cannot be enrolled in production until GUARDIUM_SECRET_KEY (or QUBESIGHT_MFA_KEY) is set", "GUARDIUM_SECRET_KEY (ya da QUBESIGHT_MFA_KEY) ayarlanana kadar üretimde iki adımlı doğrulama kaydedilemez"},
	{"invalid TOTP secret", "geçersiz TOTP sırrı"},
	{"unauthenticated: user is required", "kimlik doğrulanmadı: kullanıcı gerekli"},
	{"production mode prohibits default, weak, or insecure admin passwords (minimum 8 chars required, default 'admin' rejected)", "üretim kipi varsayılan, zayıf ya da güvensiz yönetici parolalarını yasaklar (en az 8 karakter gerekir, varsayılan 'admin' reddedilir)"},
	{"invalid username or password too short", "geçersiz kullanıcı adı ya da parola çok kısa"},
	{"user %s already exists", "%s kullanıcısı zaten var"},
	{"invalid username or password", "kullanıcı adı ya da parola hatalı"},
	{"account is disabled", "hesap devre dışı"},
	{"sign-in is temporarily unavailable", "oturum açma geçici olarak kullanılamıyor"},
	{"directory user has no mapped role", "dizin kullanıcısının eşlenmiş bir rolü yok"},
	{"user not found", "kullanıcı bulunamadı"},
	{"local sign-in is disabled while LDAP is enabled: sign in with your directory account", "LDAP etkinken yerel oturum açma devre dışıdır: dizin hesabınızla giriş yapın"},
	{"forbidden: action requires administrator privileges", "yasak: bu işlem yönetici yetkisi ister"},
	{"forbidden: action requires explicit special permission grant", "yasak: bu işlem açıkça verilmiş özel izin ister"},
	{"forbidden: auditor role is read-only", "yasak: denetçi rolü salt okunurdur"},
	{"token has expired", "belirtecin süresi dolmuş"},
	{"untrusted or invalid token issuer", "güvenilmeyen ya da geçersiz belirteç düzenleyicisi"},
	{"cryptographic signature verification failed", "kriptografik imza doğrulaması başarısız"},
	{"sso: flow is unknown, expired, already used, or bound to another browser", "SSO akışı bilinmiyor, süresi dolmuş, zaten kullanılmış ya da başka bir tarayıcıya bağlı"},
	{"sso: too many pending sign-in flows", "SSO: bekleyen oturum açma akışı çok fazla"},
	{"sso: the username belongs to an existing non-SSO account", "SSO: bu kullanıcı adı SSO olmayan mevcut bir hesaba ait"},
	{"A verification code from your authenticator app is required to finish signing in", "Oturum açmayı bitirmek için doğrulayıcı uygulamanızdaki kod gerekli"},
	{"QUBESIGHT_AWS_PRODUCT_SKU is not set (AWS Marketplace product id)", "QUBESIGHT_AWS_PRODUCT_SKU ayarlı değil (AWS Marketplace ürün kimliği)"},
	{"this VM was not deployed from a QubeSight Enterprise plan", "bu sanal makine bir QubeSight Enterprise planından dağıtılmamış"},
	{"provider mismatch: expected %s, got %s", "sağlayıcı uyuşmuyor: beklenen %s, gelen %s"},
	{"offline provider utilizes cryptographically signed .lic files; direct cloud marketplace validation is not supported", "çevrimdışı sağlayıcı imzalı .lic dosyaları kullanır; doğrudan bulut pazaryeri doğrulaması desteklenmez"},
	{"license_id, customer_id and edition are required", "license_id, customer_id ve edition zorunlu"},
	{"unknown trial source (azure-marketplace | aws-marketplace)", "bilinmeyen deneme kaynağı (azure-marketplace | aws-marketplace)"},
	{"trial days must be 1-90", "deneme günü 1-90 olmalı"},
	{"invalid license token format: expected RFC 7515 3-part JWS compact token", "geçersiz lisans belirteci biçimi: RFC 7515 üç parçalı JWS beklenir"},
	{"unsupported or disallowed algorithm in license header: only allowlisted algorithms are permitted", "lisans başlığında desteklenmeyen ya da izin verilmeyen algoritma: yalnız izinli algoritmalar kullanılabilir"},
	{"algorithm 'none' is strictly prohibited", "'none' algoritması kesinlikle yasaktır"},
	{"unknown or untrusted public key ID (kid) in license token", "lisans belirtecinde bilinmeyen ya da güvenilmeyen açık anahtar kimliği (kid)"},
	{"this build has no trusted licence signing key: offline licence files cannot be verified", "bu sürümde güvenilen lisans imza anahtarı yok: çevrimdışı lisans dosyaları doğrulanamaz"},
	{"cryptographic signature verification failed for license token", "lisans belirtecinin kriptografik imza doğrulaması başarısız"},
	{"license token is not yet valid (not_before time is in the future)", "lisans belirteci henüz geçerli değil (not_before zamanı gelecekte)"},
	{"license token has expired and grace period has elapsed", "lisans belirtecinin süresi dolmuş ve ek süre bitmiş"},
	{"system clock rollback detected: current time is behind previously recorded time", "sistem saatinin geri alındığı algılandı: şimdiki zaman kaydedilmiş zamanın gerisinde"},
	{"license deployment_id does not match target deployment", "lisansın deployment_id değeri hedef kurulumla eşleşmiyor"},
	{"current node is not permitted by license node_bindings", "bu düğüme lisansın node_bindings kuralı izin vermiyor"},
	{"monitored database asset count exceeds licence limit", "izlenen veritabanı sayısı lisans sınırını aşıyor"},
	{"unauthorized or unrecognized marketplace plan ID", "yetkisiz ya da tanınmayan pazaryeri plan kimliği"},
	{"marketplace authentication or customer token verification failed", "pazaryeri kimlik doğrulaması ya da müşteri belirteci doğrulaması başarısız"},
	{"duplicate metering record: usage already recorded for this hour", "yinelenen ölçüm kaydı: bu saatin kullanımı zaten kayıtlı"},
	{"product CA: certificate and key do not belong together", "ürün CA'sı: sertifika ve anahtar birbirine ait değil"},
	{"no certificate is active", "etkin sertifika yok"},
	{"the companion certificate is unreadable", "eşlik eden sertifika okunamıyor"},
	{"the companion certificate has another key than the active certificate", "eşlik eden sertifikanın anahtarı etkin sertifikadan farklı"},
	{"the companion certificate must carry DNS names only", "eşlik eden sertifika yalnız DNS adları taşımalı"},
	{"the companion certificate names %s, which the active certificate does not", "eşlik eden sertifika %s adını taşıyor, etkin sertifika taşımıyor"},
	{"the active certificate carries no issuer to check the companion against", "etkin sertifikada eşlik edeni doğrulayacak bir düzenleyici yok"},
	{"the certificate or key is not acceptable", "sertifika ya da anahtar kabul edilemez"},
	{"there is no previous certificate", "önceki sertifika yok"},
	{"the generated certificate did not validate: %+v", "üretilen sertifika doğrulanamadı: %+v"},
	{"it did not validate: %s", "doğrulanamadı: %s"},
	{"the state directory is not writable, so a pending key cannot be kept", "durum dizini yazılabilir değil, bu yüzden bekleyen anahtar saklanamıyor"},
	{"invalid version identifier", "geçersiz sürüm kimliği"},
	{"no state directory configured", "durum dizini yapılandırılmamış"},
	{"product CA: not an ECDSA CA", "ürün CA'sı: ECDSA CA değil"},
	{"at most %d names are allowed", "en çok %d ad verilebilir"},
	{"the certificate is not usable: %s", "sertifika kullanılamıyor: %s"},
	{"at least one host name or IP address is required", "en az bir sunucu adı ya da IP adresi gerekli"},
	{"the common name is longer than 64 characters", "ortak ad 64 karakterden uzun"},
	{"SFTP backup server must be a valid IP address or host name (no underscores)", "SFTP yedek sunucusu geçerli bir IP adresi ya da sunucu adı olmalı (alt çizgi olamaz)"},
	{"SFTP backup port must be between 1 and 65535", "SFTP yedek bağlantı noktası 1 ile 65535 arasında olmalı"},
	{"SFTP backup user is invalid", "SFTP yedek kullanıcısı geçersiz"},
	{"SFTP backup directory must be an absolute, plain path (e.g. /srv/qubesight-backup: not the root, no trailing slash, spaces, quotes, . or .. segments)", "SFTP yedek dizini mutlak ve sade bir yol olmalı (ör. /srv/qubesight-backup: kök olmaz; sondaki bölü, boşluk, tırnak, . ya da .. parçası olmaz)"},
	{"SFTP server key fingerprint must look like SHA256:… (ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub)", "SFTP sunucu anahtarı parmak izi SHA256:… biçiminde olmalı (ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub)"},
	{"confirm the SFTP server's key fingerprint first (Check connection shows the key the server presents)", "önce SFTP sunucusunun anahtar parmak izini onaylayın (Bağlantıyı denetle sunucunun sunduğu anahtarı gösterir)"},
	{"SFTP backup location needs a password or a private key", "SFTP yedek konumu için parola ya da özel anahtar gerekli"},
	{"SFTP backup password is invalid", "SFTP yedek parolası geçersiz"},
	{"SFTP private key is too large", "SFTP özel anahtarı çok büyük"},
	{"SFTP private key could not be read (an unencrypted OpenSSH/PEM private key is required)", "SFTP özel anahtarı okunamadı (şifresiz bir OpenSSH/PEM özel anahtarı gerekir)"},
	{"backup location 'locked store' needs cold storage (local or external): choose SFTP or set up cold storage", "'kilitli depo' yedek konumu soğuk depolama ister (yerel ya da harici): SFTP seçin ya da soğuk depolamayı kurun"},
	{"the SFTP backup location is set up by the single-host install; in a distributed deployment choose it in Backup settings after installation", "SFTP yedek konumu tek sunuculu kurulumla ayarlanır; dağıtık kurulumda kurulumdan sonra Yedek ayarlarından seçilir"},
	{"invalid backup location %q (expected minio, sftp or none)", "geçersiz yedek konumu %q (minio, sftp ya da none beklenir)"},
	{"invalid JSON", "geçersiz JSON"},
	{"expected events per second must be between 1 and %d (or empty)", "beklenen saniyelik olay sayısı 1 ile %d arasında olmalı (ya da boş)"},
	{"invalid ingest path %q (expected syslog or kafka)", "geçersiz alım yolu %q (syslog ya da kafka beklenir)"},
	{"invalid SQL profile %q (expected simple or heavy)", "geçersiz SQL profili %q (simple ya da heavy beklenir)"},
	{"invalid cold storage mode %q (expected local, external or off)", "geçersiz soğuk depolama kipi %q (local, external ya da off beklenir)"},
	{"local cold storage (MinIO) is part of the single-host stack; a distributed deployment needs an external Object Lock store or off", "yerel soğuk depolama (MinIO) tek sunuculu yığının parçasıdır; dağıtık kurulum harici bir Object Lock deposu ister ya da devre dışı olmalı"},
	{"hot data must be kept between 7 and 3650 days", "sıcak veri 7 ile 3650 gün arasında tutulmalı"},
	{"invalid hot data mode %q (expected days or disk)", "geçersiz sıcak veri kipi %q (days ya da disk beklenir)"},
	{"hot data disk limit must be between 50 and 95 percent", "sıcak veri disk sınırı yüzde 50 ile 95 arasında olmalı"},
	{"configuration backup lock must be between 1 and 3650 days", "ayar yedeği kilidi 1 ile 3650 gün arasında olmalı"},
	{"cold storage lock period must be between 1 and 30 years", "soğuk depolama kilit süresi 1 ile 30 yıl arasında olmalı"},
	{"cold storage bucket must be 3-63 characters: lowercase letters, digits, '.' and '-', starting and ending with a letter or digit", "soğuk depolama bucket adı 3-63 karakter olmalı: küçük harf, rakam, '.' ve '-'; harf ya da rakamla başlayıp bitmeli"},
	{"cold storage access key must be 3-128 characters without spaces, quotes, $, # or backslash", "soğuk depolama erişim anahtarı 3-128 karakter olmalı; boşluk, tırnak, $, # ya da ters bölü içermemeli"},
	{"cold storage secret key must be 8-128 characters without spaces, quotes, $, # or backslash", "soğuk depolama gizli anahtarı 8-128 karakter olmalı; boşluk, tırnak, $, # ya da ters bölü içermemeli"},
	{"cold storage endpoint must be host:port (e.g. 192.0.2.183:9100), got %q", "soğuk depolama adresi host:port olmalı (ör. 192.0.2.183:9100), gelen %q"},
	{"cold storage endpoint port is invalid: %q", "soğuk depolama adresinin bağlantı noktası geçersiz: %q"},
	{"cold storage endpoint host cannot contain an underscore (S3 addressing rule): use an IP or a valid DNS name", "soğuk depolama adresinin sunucu adında alt çizgi olamaz (S3 adres kuralı): IP ya da geçerli bir DNS adı kullanın"},
	{"invalid cold storage endpoint host: %q", "geçersiz soğuk depolama adresi sunucusu: %q"},
	{"external cold storage needs a secret key", "harici soğuk depolama için gizli anahtar gerekli"},
	{"file line without a time zone in the record (the shipper's zone is not known here)", "kayıtta saat dilimi olmayan dosya satırı (gönderici saat dilimi burada bilinmiyor)"},
	{"source is not syslog or Filebeat", "kaynak syslog ya da Filebeat değil"},
}

var pkgENtoTR = map[string]string{}
var pkgENtoTRPatterns []pkgPattern

func init() {
	// The patterns and exact mappings are set up with the helper in loc_pkgs_en.go (English key -> Turkish value).
	pkgENtoTRPatterns = pkgPatternsFrom(pkgTextTR, pkgENtoTR)
}

var _ = regexp.MustCompile

// trOfEnglish: the Turkish of a known English package message.
func trOfEnglish(s string) (string, bool) {
	if tr, ok := pkgENtoTR[s]; ok {
		return tr, true
	}
	for _, p := range pkgENtoTRPatterns {
		if p.re.MatchString(s) {
			return p.re.ReplaceAllString(s, p.fmt), true
		}
	}
	return "", false
}

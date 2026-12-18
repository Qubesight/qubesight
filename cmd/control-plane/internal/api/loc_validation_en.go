// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"regexp"
	"strings"
)

// 2.0.131: The validation and operation errors of the data sources (scan target) flow are written in Turkish (the dbscan package cannot depend on this package); so that Turkish does not show in the English
// UI, the known messages are translated to English here (the first step of textEN). When a new message is added it is also written here:
// loc_validation_en_test.go checks that every Turkish errors.New message in assurance_scan*.go and dbscan is translated.
var valEN = map[string]string{
	"tarama aralığı 1-720 saat olmalı":                                    "scan interval must be 1-720 hours",
	"tarama aralığı 1-720 saat olmalı (0: genel ayar)":                    "scan interval must be 1-720 hours (0: global setting)",
	"örnek satır sayısı 10-1000 olmalı":                                   "sample row count must be 10-1000",
	"örnek satır sayısı 10-1000 olmalı (0: genel ayar)":                   "sample row count must be 10-1000 (0: global setting)",
	"eşzamanlı tarama 1-8 olmalı":                                         "concurrent scans must be 1-8",
	"içeriği örneklenen tablo sınırı 0 (sınırsız) ya da 10-100000 olmalı": "the sampled-table limit must be 0 (unlimited) or 10-100000",
	"keşif aralığı 1-168 saat olmalı":                                     "discovery interval must be 1-168 hours",
	"hassas veri taraması için PostgreSQL gerekli":                        "sensitive-data scanning needs PostgreSQL",
	"TLS kipi disable, prefer, require ya da verify olmalı":               "TLS mode must be disable, prefer, require or verify",
	"bu sunucu/bağlantı noktası için zaten bir hedef var":                 "a data source already exists for this server/port",
	"bu sunucu/bağlantı noktası için başka bir hedef var":                 "another data source exists for this server/port",
	"bağlantı noktası 1-65535 arasında olmalı":                            "the port must be between 1 and 65535",
	"otomatik keşfedilen hedef silinemez; yok sayabilirsiniz":             "an automatically discovered data source cannot be deleted; you can ignore it",
	"kullanıcı adı zorunlu (en çok 128 karakter)":                         "user name is required (at most 128 characters)",
	"parola zorunlu (en çok 512 karakter)":                                "password is required (at most 512 characters)",
	"bu veritabanı motoru için tarama desteklenmiyor":                     "scanning is not supported for this database engine",
	"önce sunucu adresini (uç nokta) girin: bu veritabanı yalnızca CloudWatch günlüklerinden görüldü, bağlanılacak adresi yok": "enter the server address (endpoint) first: this database was only seen in CloudWatch logs and has no address to connect to",
	"kimlik doğrulamasız bağlantı yalnızca MongoDB için seçilebilir":                                                           "a connection without authentication can only be chosen for MongoDB",
	"kimlik bilgisi girilmemiş": "no credentials have been entered",
	"kayıtlı parola çözülemedi (şifreleme anahtarı değişmiş olabilir); kimlik bilgisini yeniden girin":                                        "the stored password could not be decrypted (the encryption key may have changed); enter the credentials again",
	"bu adres taranamaz (belirtilmemiş, çok noktalı yayın ya da bağlantı-yerel)":                                                              "this address cannot be scanned (unspecified, multicast or link-local)",
	"sunucu adresi geçersiz: yalnızca sunucu adı ya da IP yazın (adres:port, boşluk ve özel karakter olmaz; bağlantı noktası ayrı alandadır)": "the server address is invalid: enter only a host name or IP (no address:port, spaces or special characters; the port has its own field)",
	"sunucu adı bir harfle bitmeli (sayı biçimli adresler kabul edilmez); IP adresini noktalı biçimde yazın":                                  "the host name must end with a letter (numeric-looking addresses are not accepted); write the IP address in dotted form",
	"servis/veritabanı adı en çok 128 karakter olabilir":                                                                                      "the service/database name can be at most 128 characters",
	"Oracle servis adı yalnızca harf, rakam, . _ - $ içerebilir":                                                                              "the Oracle service name can only contain letters, digits, . _ - $",
	"bu hedefte tarama zaten çalışıyor":                                                                                                       "a scan is already running on this data source",
	"çalışan bir tarama yok":                                                                                                                  "there is no running scan",
	"hedef yok sayılıyor":                                                                                                                     "the data source is ignored",
	"önce kimlik bilgisi girilmeli":                                                                                                           "credentials must be entered first",
	"kip off, local ya da external olmalı":                                                                                                    "mode must be off, local or external",
	"sıcak veri süresi 7 ile 3650 gün arasında olmalı":                                                                                        "the hot-data period must be 7 to 3650 days",
	"sıcak veri kipi days (gün) ya da disk (doluluk) olmalı":                                                                                  "the hot-data mode must be days or disk (fill level)",
	"sıcak veri disk sınırı %50 ile %95 arasında olmalı":                                                                                      "the hot-data disk limit must be between 50% and 95%",
	"yerleşim boş ya da witness (tanık düğüm) olmalı":                                                                                         "the placement must be empty or witness (witness node)",
	"CA sertifikası yalnız https (güvenli) bağlantıda anlamlıdır: güvenli bağlantıyı açın":                                                    "a CA certificate only makes sense with an https (secure) connection: turn the secure connection on",
	"tanık düğümdeki arşiv için kip external, https ve küme CA sertifikası (ca_pem) gerekir":                                                  "an archive on the witness node needs mode external, https and the cluster CA certificate (ca_pem)",
	"tanık düğümdeki arşivin adresi IP:port olmalı (küme IP tabanlıdır)":                                                                      "the address of the archive on the witness node must be IP:port (the cluster is IP-based)",
	"CA sertifikası çok büyük (en çok 64 KB)":                                                                                                 "the CA certificate is too large (at most 64 KB)",
	"CA alanına yalnız genel sertifika (CERTIFICATE) konabilir; özel anahtar kabul edilmez":                                                   "only a public certificate (CERTIFICATE) can go into the CA field; a private key is not accepted",
	"CA sertifikası okunamadı":                                                                                                                "the CA certificate could not be read",
	"CA sertifikası PEM biçiminde olmalı (-----BEGIN CERTIFICATE-----)":                                                                       "the CA certificate must be in PEM format (-----BEGIN CERTIFICATE-----)",
	"CA sertifikası havuza eklenemedi":                                                                                                        "the CA certificate could not be added to the pool",
	"soğuk saklama süresi 1 ile 30 yıl arasında olmalı":                                                                                       "the cold retention period must be 1 to 30 years",
	"canlı satır kesinleşme süresi 12 saat ile 14 gün arasında olmalı":                                                                        "the live-row finalisation period must be 12 hours to 14 days",
	"depo adresi host:port biçiminde olmalı (ör. 192.0.2.183:9400)":                                                                           "the store address must be host:port (e.g. 192.0.2.183:9400)",
	"depo portu geçersiz": "the store port is invalid",
	"depo adresinde alt çizgi olamaz (S3 adres kuralı): IP ya da geçerli bir DNS adı kullanın": "the store address cannot contain an underscore (S3 address rule): use an IP or a valid DNS name",
	"bucket adı 3-63 karakter, küçük harf, rakam, nokta ve tire olmalı":                        "the bucket name must be 3-63 characters: lower-case letters, digits, dots and hyphens",
	"erişim anahtarı gerekli": "the access key is required",
	"bulut kimliğiyle (iam) erişim yalnız harici depoda (external) kullanılır": "access with a cloud identity (iam) is only used with an external store",
	"bulut kimliğiyle (iam) erişimde erişim anahtarı verilmez":                 "no access key is given with cloud identity (iam) access",
	"depo erişimi keys ya da iam olmalı":                                       "store access must be keys or iam",
	"kilit kipi COMPLIANCE ya da GOVERNANCE olmalı":                            "the lock mode must be COMPLIANCE or GOVERNANCE",
	"depo gizli anahtarı gerekli":                                              "the store secret key is required",
	"anahtarlarda tırnak, ters bölü ya da satır sonu olamaz":                   "keys cannot contain quotes, backslashes or line breaks",
	"hedef bulunamadı": "data source not found",
	// 2.0.132: Assistant review queue action errors (SensAIKeyError.error_en).
	"geçersiz bulgu anahtarı":                             "invalid finding key",
	"bu bulgu henüz analiz edilmedi":                      "this finding has not been assessed yet",
	"önerilen grup bulunamadı":                            "the suggested group was not found",
	"karar yazılamadı":                                    "the decision could not be saved",
	"yanlış pozitif işaretli: 'Yine de ekle' ile eklenir": "marked as a false positive: use 'Add anyway' to add it",
	"geçersiz geri alma türü":                             "invalid undo type",
	"geri yükleme verisi bulguyla eşleşmiyor":             "the restore data does not match the finding",
	"geri yükleme verisi geçersiz":                        "the restore data is invalid",
	"kaynak scan ya da log olmalı":                        "source must be scan or log",
	"kapsam column ya da table olmalı":                    "scope must be column or table",
	"nesne, sütun ve kural zorunlu":                       "object, column and rule are required",
	"nesnesi '*' olan bulgu işaretlenemez":                "a finding whose object is '*' cannot be marked",
	// 2.0.132: storage lifecycle settings (lifecycle package, cannot depend on api).
	"saklama süresi 0 (süresiz) ile 36500 gün arasında olmalı":           "the retention period must be 0 (unlimited) to 36500 days",
	"disk koruma eşiği %50 ile %98 arasında olmalı":                      "the disk guard threshold must be between 50% and 98%",
	"disk dolunca davranış pause_new, drop_new ya da free_oldest olmalı": "the behaviour when the disk is full must be pause_new, drop_new or free_oldest",
}

var valENPatterns = []struct {
	re  *regexp.Regexp
	fmt string
}{
	{regexp.MustCompile(`^bu ad taranamayan bir adrese çözülüyor \((.+)\): belirtilmemiş, çok noktalı yayın ya da bağlantı-yerel adresler taranamaz$`), "this name resolves to an address that cannot be scanned ($1): unspecified, multicast and link-local addresses cannot be scanned"},
	{regexp.MustCompile(`^hedef keşfi: (.*)$`), "target discovery: $1"},
	{regexp.MustCompile(`^içerik örneklemesi art arda başarısız oldu: (.*)$`), "content sampling failed repeatedly: $1"},
	{regexp.MustCompile(`^Couchbase yanıtı çözülemedi \(HTTP (\d+)\): (.*)$`), "the Couchbase response could not be parsed (HTTP $1): $2"},
}

// valTextEN is the English of a known Turkish validation/operation message; if it is unknown it returns s as it is.
func valTextEN(s string) string {
	t := strings.TrimSpace(s)
	if en, ok := valEN[t]; ok {
		return en
	}
	if en, ok := lit133Match(t); ok {
		return en
	}
	for _, p := range valENPatterns {
		if p.re.MatchString(t) {
			return p.re.ReplaceAllString(t, p.fmt)
		}
	}
	return s
}

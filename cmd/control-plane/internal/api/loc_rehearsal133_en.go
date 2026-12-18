// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"regexp"
	"strings"
	"sync"
)

// 2.0.133 rehearsal round 1: translations of the Turkish-only (or English-only) responses seen when Community/Enterprise was brought up and every operation in the OpenAPI
// was called with empty, wrong and malformed bodies. Same mechanism as loc_auto_en.go: if "error"/"detail"/"message" in the response body is Turkish and "<field>_en"
// is missing, pairWalk adds the counterpart. When a new message is added it is written here; zz_loc_rehearsal133_test.go checks the table.

// locRegistry: Turkish -> English registry of the fixed bilingual messages produced with errL. Even if an endpoint writes the error as err.Error() into a plain body (and the bilingual
// identity is lost), the response writer finds the English here. Only errL (unformatted, fixed text) is registered; if the limit is exceeded no new one is added.
var (
	locRegMu  sync.RWMutex
	locReg    = map[string]string{}
	locRegMax = 4096
)

func locRegister(tr, en string) {
	if tr == "" || en == "" || tr == en {
		return
	}
	locRegMu.RLock()
	_, ok := locReg[tr]
	n := len(locReg)
	locRegMu.RUnlock()
	if ok || n >= locRegMax {
		return
	}
	locRegMu.Lock()
	if len(locReg) < locRegMax {
		locReg[tr] = en
	}
	locRegMu.Unlock()
}

func locRegistered(tr string) (string, bool) {
	locRegMu.RLock()
	en, ok := locReg[tr]
	locRegMu.RUnlock()
	return en, ok
}

var valEN133 = map[string]string{
	// status/error texts stored in the database as Turkish constants (SQL UPDATE ... error='...')
	"hız sınırı":       "rate limited",
	"kanal bulunamadı": "channel not found",
	// stored before 2.0.139: names the old menu path; the current text is errMailServerNotConfigured
	"giden e-posta sunucusu yapılandırılmamış: Alarmlar ve Bildirim → Bildirim → Giden e-posta sunucusu (SMTP) kartında SMTP sunucusunu ve gönderen adresini girin": "the outgoing mail server is not configured: enter the SMTP server and sender address in Settings → Notifications → Outgoing mail server (SMTP)",
	"değerlendirme yarıda kaldı (control-plane yeniden başladı)":         "the evaluation was interrupted (the control plane restarted)",
	"tarama sonuçlandırılamadı":                                          "the scan could not be finalised",
	"gönderim yarıda kaldı (control-plane yeniden başladı)":              "the delivery was interrupted (the control plane restarted)",
	"uygulama yarıda kaldı; yeniden denenebilir":                         "the apply was interrupted; it can be retried",
	"uzun süredir tespit edilmediği ve karara bağlanmadığı için kapandı": "closed because it has not been detected for a long time and no decision was made",
	"uygulama yarıda kaldı: Guardium durumu doğrulanıp geri alınacak":    "the apply was interrupted: the Guardium state will be verified and reverted",
	"analiz kesintiye uğradı (denetim düzlemi yeniden başladı)":          "the analysis was interrupted (the control plane restarted)",
	"koşu kesintiye uğradı":                                              "the run was interrupted",
	// noise (ignore) proposal decision notes written by the system (guardium_ignore_store.go closeStale / the mail-link approval)
	"etkinlik normale döndü ya da demet başka yoldan ignore edildi": "activity returned to normal or the bucket was ignored another way",
	"posta bağlantısından": "from the mail link",
	// fixed messages written directly into the response body (outside the write gate)
	"LDAP bağlantı sınaması başarısız; ayar kaydedilmedi":                                              "the LDAP connection test failed; the setting was not saved",
	"SSO bağlantı sınaması başarısız; ayar kaydedilmedi":                                               "the SSO connection test failed; the setting was not saved",
	"otomatik kipe geçmeden önce bir önizleme çalıştırın (son 24 saat için ne göndereceği gösterilir)": "run a preview before switching to automatic mode (it shows what would be sent for the last 24 hours)",
	"otomatik kip kişilere insansız posta gönderir; önizleme sayılarını onaylayın":                     "automatic mode sends mail to people without a human in the loop; confirm the preview counts",
	"Entegrasyon silindi — worker okumayı bırakır (okuma imleçleri ve alınan loglar silinmez)":         "The integration was deleted; the worker stops reading (read cursors and ingested logs are kept)",
	"Entegrasyon silindi — worker dinlemeyi bırakır (alınan loglar silinmez)":                          "The integration was deleted; the worker stops listening (ingested logs are kept)",
	"Entegrasyon silindi — worker dinlemeyi bırakır (checkpoint'ler ve alınan loglar silinmez)":        "The integration was deleted; the worker stops listening (checkpoints and ingested logs are kept)",
	"Sağlık taraması tamamlandı":           "Health check completed",
	"Grup senkronizasyonu zaten çalışıyor": "Group synchronisation is already running",
	"Guardium grupları (isim/tip/üyeler) arka planda birebir kopyalanıyor; Gruplar sayfası ilerlemeyi gösterir": "Guardium groups (name/type/members) are being copied one to one in the background; the Groups page shows the progress",
	"Kolektörlerde restart inspection-core çalıştırmak için CLI parolası gerekli":                               "a CLI password is required to run restart inspection-core on the collectors",
	"etkin (ya da geri alınamamış) ignore kayıtları varken politika değiştirilemez: önce hepsini geri alın":     "the policy cannot be changed while active (or not yet reverted) ignore records exist: revert them all first",
	"çok fazla istek":       "too many requests",
	"geçersiz süre seçimi":  "invalid duration choice",
	"geçersiz hedef seçimi": "invalid target choice",
	"bağlantı tüketilemedi": "the connection could not be consumed",
	"Canlı kaynaklar ve arşiv işleri bağımsız çalışır. Kaynak ayarlarını kullanın.": "Live sources and archive jobs run independently. Use the source settings.",
	"Kural sırası başarıyla güncellendi":                                            "Rule order updated successfully",
	"Kural başarıyla güncellendi":                                                   "Rule updated successfully",
	"Kural başarıyla oluşturuldu":                                                   "Rule created successfully",
	"Kural başarıyla silindi":                                                       "Rule deleted successfully",
	"Aksiyon başarıyla eklendi":                                                     "Action added successfully",
	"Aksiyon başarıyla güncellendi":                                                 "Action updated successfully",
	"Aksiyon başarıyla silindi":                                                     "Action deleted successfully",
	"denetçi rolü sistem altyapı günlüklerini akıtamaz":                             "the auditor role cannot stream the system infrastructure logs",
	"Otomatik güncelleme Enterprise özelliğidir":                                    "Automatic updates are an Enterprise feature",
	"vekil parolası çok uzun":                                                       "the proxy password is too long",
	"tatbikat türü restore, failover ya da tabletop olmalı":                         "the drill type must be restore, failover or tabletop",
	"policy off|notify|download|auto olmalı":                                        "policy must be off, notify, download or auto",
	"Guardium entegrasyonu bulunamadı":                                              "Guardium integration not found",
	"takvim türü daily, weekly ya da monthly olmalı":                                "the schedule kind must be daily, weekly or monthly",
	// data scan rules (sensitive/scan.go)
	"hedef table, column ya da value olmalı":                             "the target must be table, column or value",
	"tür tokens, regex ya da list olmalı":                                "the kind must be tokens, regex or list",
	"değer kuralı regex ya da list olmalı":                               "a value rule must be regex or list",
	"en az bir sözcük ya da önek zorunlu":                                "at least one word or prefix is required",
	"tablo ve sütun adı kuralları sözcük listesiyle (tokens) tanımlanır": "table and column name rules are defined with a word list (tokens)",
	"en az oran 1-100 arasında olmalı":                                   "the minimum ratio must be between 1 and 100",
	"düzenli ifade boş":                                                  "the regular expression is empty",
	// groups, alarm rules
	"grup adı zorunlu":                          "the group name is required",
	"kural bulunamadı":                          "rule not found",
	"yerleşik kural bulunamadı":                 "built-in rule not found",
	"kural türü değiştirilemez":                 "the rule type cannot be changed",
	"geçersiz işlem":                            "invalid action",
	"min_level critical|high|medium|low olmalı": "min_level must be critical, high, medium or low",
	"groups yalnız hassas veri grubu kimliklerinden (sayı) oluşmalı": "groups must consist only of sensitive-data group ids (numbers)",
	"bir kurala en çok 50 grup":                                      "at most 50 groups per rule",
	"mesai saatleri geçersiz (0-23 / 1-24, başlangıç < bitiş)":       "working hours are invalid (0-23 / 1-24, start < end)",
	"threshold >= 1 olmalı":                                          "threshold must be >= 1",
	"exclude_users_regex geçersiz":                                   "exclude_users_regex is invalid",
	"severity info|low|medium|high|critical olmalı":                  "severity must be info, low, medium, high or critical",
	"alarm motoru için PostgreSQL gerekli":                           "the alert engine needs PostgreSQL",
	// log analizi, benchmark
	"log analizi zaten çalışıyor":                          "log analysis is already running",
	"bir benchmark zaten çalışıyor":                        "a benchmark is already running",
	"benchmarktan vazgeçildi":                              "the benchmark was cancelled",
	"istek gövdesi çözülemedi":                             "the request body could not be parsed",
	"\"custom\" profili için en az bir SQL örneği gerekir": "the \"custom\" profile needs at least one SQL sample",
	// yedek hedefleri
	"SFTP sunucu adresi geçersiz":                                            "the SFTP server address is invalid",
	"SFTP portu 1-65535 olmalı":                                              "the SFTP port must be 1-65535",
	"SFTP kullanıcı adı gerekli":                                             "the SFTP user name is required",
	"SFTP için parola ya da özel anahtar gerekli":                            "a password or a private key is required for SFTP",
	"SFTP klasörü mutlak ve sade bir yol olmalı (ör. /srv/qubesight-backup)": "the SFTP folder must be an absolute, plain path (e.g. /srv/qubesight-backup)",
	"kilitli depo ayarı eksik (adres, bucket, erişim anahtarı)":              "the locked-store setting is incomplete (address, bucket, access key)",
	"nesne kilitli (kilit süresi dolmadan silinemez)":                        "the object is locked (it cannot be deleted before the lock expires)",
	"dosya bulunamadı":                                                       "file not found",
	"geçersiz yedek dosya adı":                                               "invalid backup file name",
	// Guardium
	"Eksik bilgi":                         "Missing information",
	"Geçersiz istek gövdesi":              "Invalid request body",
	"Guardium CM entegrasyonu bulunamadı": "Guardium CM integration not found",
	"geçersiz politika değeri":            "invalid policy value",
	// other
	"örnek satır boş":                     "the sample line is empty",
	"LDAP URL zorunlu (ldaps://host:636)": "the LDAP URL is required (ldaps://host:636)",
}

var valENPatterns133 = []struct {
	re  *regexp.Regexp
	fmt string
}{
	{regexp.MustCompile(`^yük çözülemedi: (.*)$`), "the payload could not be decoded: $1"},
	{regexp.MustCompile(`^motor (\S*) desteklenmiyor \(desteklenenler: (.*)\)$`), "engine $1 is not supported (supported: $2)"},
	{regexp.MustCompile(`^takvim türü daily, weekly ya da monthly olmalı: (.*)$`), "the schedule kind must be daily, weekly or monthly: $1"},
	{regexp.MustCompile(`^AWS yapılandırma hatası: (.*)$`), "AWS configuration error: $1"},
	{regexp.MustCompile(`^Guardium REST API bağlantı hatası: (.*)$`), "Guardium REST API connection error: $1"},
	{regexp.MustCompile(`^ClickHouse sorgu hatası: (.*)$`), "ClickHouse query error: $1"},
	{regexp.MustCompile(`^Politika senkronizasyonu başarısız: (.*)$`), "Policy sync failed: $1"},
	{regexp.MustCompile(`^düzenli ifade en çok (\d+) karakter olabilir$`), "the regular expression can be at most $1 characters"},
	{regexp.MustCompile(`^liste en çok (\d+) değer içerebilir$`), "the list can contain at most $1 values"},
	{regexp.MustCompile(`^liste değeri en çok (\d+) karakter olabilir$`), "a list value can be at most $1 characters"},
	{regexp.MustCompile(`^ölçüm süresi (\d+)-(\d+) sn olmalı$`), "the measurement duration must be $1-$2 s"},
	{regexp.MustCompile(`^en çok (\d+) SQL ifadesi ve (\d+) bayt verilebilir$`), "at most $1 SQL statements and $2 bytes can be given"},
	{regexp.MustCompile(`^bilinmeyen politika alanı: (.*)$`), "unknown policy field: $1"},
	{regexp.MustCompile(`^geçersiz politika değeri: (.*)$`), "invalid policy value: $1"},
	{regexp.MustCompile(`^kural bulunamadı: (.*)$`), "rule not found: $1"},
	{regexp.MustCompile(`^SSH bağlantısı kurulamadı: (.*)$`), "SSH connection could not be established: $1"},
	{regexp.MustCompile(`^Bağlantı hatası: SSH bağlantısı kurulamadı: (.*)$`), "Connection error: SSH connection could not be established: $1"},
	{regexp.MustCompile(`^Bağlantı hatası: (.*)$`), "Connection error: $1"},
	{regexp.MustCompile(`^SFTP sunucusuna bağlanılamadı \((.*)\): (.*)$`), "could not connect to the SFTP server ($1): $2"},
	{regexp.MustCompile(`^SFTP oturumu açılamadı \(sunucuda SFTP alt sistemi devre dışı olabilir\): (.*)$`), "could not open an SFTP session (the SFTP subsystem may be off on the server): $1"},
	{regexp.MustCompile(`^SFTP klasörü oluşturulamadı \((.*)\): (.*)$`), "the SFTP folder could not be created ($1): $2"},
	{regexp.MustCompile(`^SFTP özel anahtarı okunamadı: (.*)$`), "the SFTP private key could not be read: $1"},
}

// apiTextTR133b: Turkish of the English-written / raw internal error messages (pairWalk writes the Turkish to the field and the English to "<field>_en"). encoding/json parse
// errors are raw technical text; on the Turkish side "geçersiz istek gövdesi:" is put in front (the raw detail stays as is in both languages).
var apiTextTR133b = [][2]string{
	{"invalid character %s", "geçersiz istek gövdesi: invalid character %s"},
	{"unexpected end of JSON input", "geçersiz istek gövdesi: unexpected end of JSON input"},
	{"json: cannot unmarshal %s", "geçersiz istek gövdesi: json: cannot unmarshal %s"},
	{"EOF", "geçersiz istek gövdesi: gövde boş (EOF)"},
	{"unknown mode %q (verify, ca or insecure)", "bilinmeyen kip %q (verify, ca ya da insecure)"},
	{"certificate %d cannot be read: %s", "%d. sertifika okunamadı: %s"},
}

func init() {
	pkgENtoTRPatterns = append(pkgENtoTRPatterns, pkgPatternsFrom(apiTextTR133b, pkgENtoTR)...)
	for k, v := range valEN133 {
		valEN[k] = v
	}
	valENPatterns = append(valENPatterns, valENPatterns133...)
}

// knownTR: whether this is a Turkish message whose translation is known even though it uses only ASCII letters ("Eksik bilgi", "benchmarktan vazgeçildi"); messages that the Turkish-letter search cannot see.
func knownTR(s string) bool {
	t := strings.TrimSpace(s)
	if _, ok := valEN[t]; ok {
		return true
	}
	if _, ok := locRegistered(t); ok {
		return true
	}
	return false
}

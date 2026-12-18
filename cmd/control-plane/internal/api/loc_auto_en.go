// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"encoding/json"
	"github.com/qubesight/control-plane/internal/locaudit"
	"regexp"
	"strings"
)

// 2.0.132: English mapping safety net of the JSON response writer. If an "error" / "detail" / "message" field in a response body contains Turkish characters and
// has no "<field>_en" counterpart, known messages (valEN / valENPatterns, including the table below) are translated to English and added as "<field>_en"; pairs
// written as a single "TR / EN" string are split. The Turkish fields do not change (old clients). A message without a translation stays Turkish-only in the response and the
// audit in the package tests (zz_loc_audit_test.go) finds it: for a new message a counterpart is added here or in loc_validation_en.go.

// turkishRE: a Turkish character or a common Turkish word (so that messages written only in ASCII are also caught: "sunucu adresi zorunlu").
var turkishRE = locaudit.TurkishRE

func init() {
	for k, v := range valEN2 {
		valEN[k] = v
	}
	valENPatterns = append(valENPatterns, valENPatterns2...)
}

// pairEN: returns the (Turkish, English) pair of a message; if there is no translation, en == "".
func pairEN(s string) (tr, en string) {
	t := strings.TrimSpace(s)
	if i := strings.LastIndex(t, " / "); i > 0 && !turkishRE.MatchString(t[i+3:]) {
		return t[:i], t[i+3:]
	}
	if e := textEN(t); e != t {
		if turkishRE.MatchString(e) {
			e = fragEN.Replace(e)
		}
		if !turkishRE.MatchString(e) {
			return s, e
		}
	}
	return s, ""
}

// autoPairBody: adds the missing English fields to the response body; if nothing changes it returns the body as it is.
func autoPairBody(v any) any {
	b, err := json.Marshal(v)
	if err != nil || (!turkishRE.Match(b) && !bytes.Contains(b, []byte(`"error"`)) && !bytes.Contains(b, []byte(`"detail"`)) && !bytes.Contains(b, []byte(`"message"`))) {
		return v
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var m map[string]any
	if dec.Decode(&m) != nil || m == nil {
		return v
	}
	if !pairWalk(m) {
		return v
	}
	return m
}

// pairWalk: adds the missing "<field>_en" fields in the object and in the objects/arrays inside it; reports whether anything changed.
func pairWalk(x any) bool {
	changed := false
	switch t := x.(type) {
	case map[string]any:
		for _, f := range []string{"error", "detail", "message"} {
			s, ok := t[f].(string)
			if ok && !turkishRE.MatchString(s) && !knownTR(s) {
				// 2.0.133: package message written in English (auth, license, tlsmgr, setup): the Turkish counterpart goes to the field, the English to "<field>_en".
				if _, has := t[f+"_en"].(string); !has {
					if tr, found := trOfEnglish(s); found {
						t[f], t[f+"_en"] = tr, s
						changed = true
					}
				}
				continue
			}
			if !ok {
				continue
			}
			if en, has := t[f+"_en"].(string); has && en != "" && !turkishRE.MatchString(en) {
				continue
			}
			if tr, en := pairEN(s); en != "" {
				t[f], t[f+"_en"] = tr, en
				changed = true
			}
		}
		for k, c := range t {
			if k == "error" || k == "detail" || k == "message" {
				continue
			}
			if pairWalk(c) {
				changed = true
			}
		}
	case []any:
		for _, c := range t {
			if pairWalk(c) {
				changed = true
			}
		}
	}
	return changed
}

// fragEN: known Turkish fragments left in a pattern's output (internal error chains).
var fragEN = strings.NewReplacer(
	"politika yeniden yüklenemedi", "the policy could not be reloaded",
	"tuple grubu oluşturulamadı", "the tuple group could not be created",
	"Guardium hatası", "Guardium error",
	"sunucunun SSH host anahtarı onaylanan parmak iziyle eşleşmiyor", "the server's SSH host key does not match the confirmed fingerprint",
	"beklenen", "expected", "gelen", "got", "(tür ", "(type ",
	"yapılandırmadaki gizli iç iletim belirteci geri konamadı", "the secret internal forwarding token in the configuration could not be restored",
	"şu anki dosyada belirteç yok", "there is no token in the current file",
)

var valEN2 = map[string]string{
	"ignore politikası seçilmemiş (ayarlardan kurulu bir politika seçin)": "no ignore policy is selected (choose an installed policy in the settings)",
	"sunucu adresi zorunlu":                   "the server address is required",
	"HEC belirteci (token) zorunlu":           "the HEC token is required",
	"address ya da hostname gerekli":          "an address or hostname is required",
	"category ve action zorunlu":              "category and action are required",
	"en az bir ileti gerekli":                 "at least one message is required",
	"en az bir nesne gerekli":                 "at least one object is required",
	"from ve to birlikte gerekli":             "from and to are required together",
	"temel rapor (base_report) gerekli":       "a base report (base_report) is required",
	"yerel yedek dizini zorunlu":              "the local backup directory is required",
	"kural adı zorunlu":                       "the rule name is required",
	"nesne adı zorunlu":                       "the object name is required",
	"nesne adı zorunlu (en çok 255 karakter)": "the object name is required (at most 255 characters)",
	"kanal adı zorunlu":                       "the channel name is required",
	"desen boş olamaz":                        "the pattern cannot be empty",
	"desen boş olamaz: yeniden işlenecek kayıtları seçen bir desen gerekli": "the pattern cannot be empty: a pattern that selects the records to reprocess is required",
	"bilinmeyen kural türü": "unknown rule type",
	"Bu düğümde canlı log yok: güncelleme servisi bu düğümde kurulu değil.":                   "There is no live log on this node: the update service is not installed on this node.",
	"Bu düğümde canlı log yok; kaynak düğüme ulaşılamadı.":                                    "There is no live log on this node; the source node could not be reached.",
	"Guardium CM entegrasyonu ve API belirteci hazır":                                         "The Guardium CM integration and API token are ready",
	"Güncelleme servisi control-plane'in belirtecini reddetti (UPDATER_API_TOKEN uyuşmuyor).": "The update service rejected the control plane's token (UPDATER_API_TOKEN does not match).",
	"Güncelleme servisine ulaşılamıyor; canlı loglar şu an gösterilemiyor.":                   "The update service is not reachable; live logs cannot be shown now.",
	"LDAP etkinken yalnızca yönetici ve hesap yöneticisi rolünde yerel hesap oluşturulabilir; diğer kullanıcılar dizin hesabıyla giriş yapar (rolü dizin gruplarından/varsayılan rolden gelir)": "While LDAP is enabled only the administrator and access manager roles can have local accounts; other users sign in with their directory account (the role comes from the directory groups / the default role)",
	"SHA-256 değeri 64 onaltılık karakter olmalı":            "the SHA-256 value must be 64 hexadecimal characters",
	"TCP bağlantısı kuruldu":                                 "TCP connection established",
	"analiz aralığı 1-168 saat olmalı":                       "the analysis interval must be 1-168 hours",
	"bildirim servisi için PostgreSQL bağlantısı gerekli":    "the notification service needs a PostgreSQL connection",
	"bilinmeyen politika alanı: idle_minutes":                "unknown policy field: idle_minutes",
	"desen her satırı eşliyor; bütün kuyruk silinemez":       "the pattern matches every line; the whole queue cannot be deleted",
	"değer listesi boş":                                      "the value list is empty",
	"dizin hesaplarının parolası dizinde yönetilir":          "the password of directory accounts is managed in the directory",
	"en az 1, en çok 12 bölge tanımlı olmalı":                "between 1 and 12 regions must be defined",
	"en az oran 0-100, en az eşleşme 0-1000 arasında olmalı": "the minimum ratio must be 0-100 and the minimum matches 0-1000",
	"en az uzunluk 8-128 arasında olmalı":                    "the minimum length must be between 8 and 128",
	"etiket PCI, PII, PHI, FIN veya CRED olmalı":             "the label must be PCI, PII, PHI, FIN or CRED",
	"eşleşme türü exact ya da token olmalı":                  "the match type must be exact or token",
	"geçersiz imleç":                                         "invalid cursor",
	"geçersiz ofset":                                         "invalid offset",
	"geçersiz sıralama: sort (score, level, source, location, object, column, label, rule, how, first_seen, last_seen) ve dir (asc, desc)": "invalid sort: sort (score, level, source, location, object, column, label, rule, how, first_seen, last_seen) and dir (asc, desc)",
	"geçersiz yama kimliği":       "invalid patch id",
	"geçersiz yükleme kimliği":    "invalid upload id",
	"geçersiz çalıştırma kimliği": "invalid run id",
	"geçici grup silindi":         "the temporary group was deleted",
	"grup adı öneki 3-80 karakter olmalı ve , % ya da denetim karakteri içermemeli":                    "the group name prefix must be 3-80 characters and must not contain a comma, % or a control character",
	"içerir koşulu en az 3 karakter olmalı (bütün kuyruğu silmesin)":                                   "the contains condition must be at least 3 characters (it must not delete the whole queue)",
	"korumalı kullanıcı deseni en çok 500 karakter olabilir":                                           "the protected-user pattern can be at most 500 characters",
	"kural + tuple grubu ölçütü + eylem (ölçütten sonra) + 1. sıra doğrulandı (her iki ignore düzeyi)": "rule + tuple group criterion + action (after the criterion) + position 1 verified (both ignore levels)",
	"match exact, contains ya da regex olmalı":                                                         "match must be exact, contains or regex",
	"metin boş olamaz":                          "the text cannot be empty",
	"paket izin verilen en büyük boyutu aşıyor": "the package exceeds the largest allowed size",
	"parola politikası siz düzenlerken başka bir yerden değiştirildi; güncel değerleri yükleyip yeniden deneyin":                          "the password policy was changed elsewhere while you were editing; load the current values and try again",
	"parola politikaya uymuyor: en az 12 karakter olmalı; büyük harf, küçük harf, rakam ve simge sınıflarından en az 3 tanesini içermeli": "the password does not meet the policy: at least 12 characters and at least 3 of the classes upper case, lower case, digit and symbol",
	"sağlayıcı yapılandırması eksik: Host başlığı ek başlık olarak verilemez":                                                             "the provider configuration is incomplete: the Host header cannot be given as an extra header",
	"sözcük ya da ön ek listesi boş olamaz (kuralı kapatmak için devre dışı bırakın)":                                                     "the word or prefix list cannot be empty (disable the rule to turn it off)",
	"taban çizgisine oran 2-10000 olmalı":                                                      "the ratio to the baseline must be 2-10000",
	"tablo ve sütun adı kuralları sözcük listesiyle (tokens) tanımlanır":                       "table and column name rules are defined with a word list (tokens)",
	"threshold >= 1 ve window_minutes 1-1440 olmalı":                                           "threshold must be >= 1 and window_minutes 1-1440",
	"max_alerts_per_day 1-10000 olmalı":                                                        "max_alerts_per_day must be 1-10000",
	"threshold >= 2 ve window_minutes >= 1 olmalı":                                             "threshold must be >= 2 and window_minutes >= 1",
	"tuple üyesi silindi":                                                                      "the tuple member was deleted",
	"yedek parolası en az 12 karakter olmalı":                                                  "the backup password must be at least 12 characters",
	"yeniden işlenmedi, satırlar kuyrukta: Vector yeni yapılandırmayı yükleyemedi":             "not reprocessed, the lines stay in the queue: Vector could not load the new configuration",
	"yükleme verisi gelmiyor; yükleme duraklatıldı, aynı dosya seçilince kaldığı yerden sürer": "no upload data is arriving; the upload was paused and resumes where it stopped when the same file is chosen",
	"yapılandırma reddedildi: yapılandırma boş":                                                "configuration rejected: the configuration is empty",
	"izin listesi boşken uygulama açılamaz: bütün loglar reddedilirdi. Önce log gönderen kaynakları (ör. Guardium cihazları) listeye ekleyin; \"Önerileri getir\" son 30 günde log gönderen adresleri listeler": "enforcement cannot be turned on while the allow-list is empty: every log would be rejected. Add the sources that send logs (for example Guardium appliances) first; \"Get suggestions\" lists the addresses that sent logs in the last 30 days",
}

var valENPatterns2 = []struct {
	re  *regexp.Regexp
	fmt string
}{
	{regexp.MustCompile(`^politika okundu: (.*) \((\d+) kural\)$`), "policy read: $1 ($2 rules)"},
	{regexp.MustCompile(`^kurulu cihazlar \((.*)\): (.*)$`), "installed appliances ($1): $2"},
	{regexp.MustCompile(`^seçilen politika \((.*)\) Politikalar listesinde bulunamadı: önce Guardium → Politikalar'dan eşitleyin$`), "the selected policy ($1) was not found in the Policies list: synchronise it first from Guardium > Policies"},
	{regexp.MustCompile(`^seçilen politika \((.*)\) bir cihazda kurulu: kural yolu yalnızca kurulu OLMAYAN bir politikada denenir$`), "the selected policy ($1) is installed on an appliance: the rule path is only tried on a policy that is NOT installed"},
	{regexp.MustCompile(`^geçici politika oluşturulamadı \((.*)\); kural yolu kurulu olmayan (.*) politikasında denenecek \(içinde geçici bir kural yaratılıp silinir\)$`), "the temporary policy could not be created ($1); the rule path will be tried on the not-installed policy $2 (a temporary rule is created and deleted in it)"},
	{regexp.MustCompile(`^motor (\S+) desteklenmiyor \(desteklenenler: (.*)\)$`), "engine $1 is not supported (supported: $2)"},
	{regexp.MustCompile(`^(.+) silinemedi: (.*)$`), "$1 could not be deleted: $2"},
	{regexp.MustCompile(`^(.*)dizin listelenemedi \((.*)\): (.*)$`), "$1directory could not be listed ($2): $3"},
	{regexp.MustCompile(`^kaydedilemedi: (.*)$`), "could not be saved: $1"},
	{regexp.MustCompile(`^parola ile yetkilendirilemedi: (.*)$`), "authorisation with the password failed: $1"},
	{regexp.MustCompile(`^bilinmeyen kanal türü: (.*)$`), "unknown channel type: $1"},
	{regexp.MustCompile(`^bilinmeyen kural türü: (.*)$`), "unknown rule type: $1"},
	{regexp.MustCompile(`^Guardium REST erişilebilir \((\d+) grup\)$`), "Guardium REST is reachable ($1 groups)"},
	{regexp.MustCompile(`^SFTP sunucusunun anahtarı henüz onaylanmadı: parmak izi (.+)$`), "the SFTP server's key has not been confirmed yet: fingerprint $1"},
	{regexp.MustCompile(`^(.+) SSH host anahtarı henüz onaylanmadı \(sunulan parmak izi (.+)\); parola gönderilmedi\. Parmak izini cihazdakiyle karşılaştırıp onaylayın$`), "the SSH host key of $1 has not been confirmed yet (presented fingerprint $2); the password was not sent. Compare the fingerprint with the device's and confirm it"},
	{regexp.MustCompile(`^bilinmeyen doğrulayıcı "(.*)"$`), `unknown validator "$1"`},
	{regexp.MustCompile(`^düzenli ifade geçersiz: (.*)$`), "the regular expression is invalid: $1"},
	{regexp.MustCompile(`^geçersiz düzenli ifade: (.*)$`), "invalid regular expression: $1"},
	{regexp.MustCompile(`^geçerli bir AWS bölgesi gerekli: (.*)$`), "a valid AWS region is required: $1"},
	{regexp.MustCompile(`^geçersiz mod "(.*)" \(off ya da enforce olmalı\)$`), `invalid mode "$1" (must be off or enforce)`},
	{regexp.MustCompile(`^geçici tuple grubu oluşturuldu: (.*)$`), "temporary tuple group created: $1"},
	{regexp.MustCompile(`^tuple üyesi eklendi: (.*)$`), "tuple member added: $1"},
	{regexp.MustCompile(`^üye geri okundu: (.*)$`), "member read back: $1"},
	{regexp.MustCompile(`^grup şu alarm kurallarında kapsam olarak kullanılıyor; önce kurallardan çıkarın: (.*)$`), "the group is used as a scope in these alert rules; remove it from the rules first: $1"},
	{regexp.MustCompile(`^gönderimler okunamadı: (.*)$`), "the deliveries could not be read: $1"},
	{regexp.MustCompile(`^güncelleme servisi kümenin kaynak düğümünde \((.*)\); oraya ulaşılamadı: (.*)$`), "the update service is on the cluster's source node ($1); it could not be reached: $2"},
	{regexp.MustCompile(`^günlük grubu: (.*)$`), "log group: $1"},
	{regexp.MustCompile(`^geçersiz günlük grubu adı: (.*)$`), "invalid log group name: $1"},
	{regexp.MustCompile(`^görev ayrılığı politikası: (.*)$`), "separation-of-duties policy: $1 (details in the Turkish text)"},
	{regexp.MustCompile(`^parolayla bağlanılamadı: (.*)$`), "could not connect with the password: $1"},
	{regexp.MustCompile(`^sunucunun SSH host anahtarı onaylanan parmak iziyle eşleşmiyor \(beklenen (.*), gelen (.*)\)$`), "the server's SSH host key does not match the confirmed fingerprint (expected $1, got $2)"},
	{regexp.MustCompile(`^"(.+)" her adresi kapsar; izin listesi ancak belirli kaynakları açabilir$`), `"$1" covers every address; the allow-list can only open specific sources`},
	{regexp.MustCompile(`^"(.+)" bir ağ adresi değil: tek adres için (\S+), bütün ağ için (\S+) yazın$`), `"$1" is not a network address: write $2 for a single address, $3 for the whole network`},
	{regexp.MustCompile(`^tanımlı Guardium cihazlarının hiçbiri \((.*)\) izin listesinde değil: uygulama açılırsa bu cihazların logları reddedilirdi\. Cihaz adreslerini listeye ekleyin ya da "Önerileri getir" ile seçin$`), `none of the defined Guardium appliances ($1) is on the allow-list: their logs would be rejected if enforcement were turned on. Add the appliance addresses to the list or choose them with "Get suggestions"`},
	{regexp.MustCompile(`^Guardium'a yazılamadı \(Guardium eski haline döndürüldü\): (.*)$`), "could not write to Guardium (Guardium was restored to its previous state): $1"},
	{regexp.MustCompile(`^yapılandırma reddedildi: (.*)$`), "configuration rejected: $1"},
	{regexp.MustCompile(`^geçersiz YAML: (.*)$`), "invalid YAML: $1"},
	{regexp.MustCompile(`^izin verilmeyen üst anahtar "(.*)" \(izinli: (.*)\)$`), `top-level key "$1" is not allowed (allowed: $2)`},
	{regexp.MustCompile(`^(\S+): prometheus_exporter yalnız internal_metrics kaynağını okuyabilir \((.*) değil\)$`), "$1: prometheus_exporter can only read the internal_metrics source (not $2)"},
	{regexp.MustCompile(`^(\S+): izin verilmeyen bileşen türü "(.*)" \(izinli: (.*)\)$`), `$1: component type "$2" is not allowed (allowed: $3)`},
	{regexp.MustCompile(`^(\S+) bir nesne olmalı$`), "$1 must be an object"},
	{regexp.MustCompile(`^yapılandırmadaki gizli iç iletim belirteci geri konamadı \((.*)\)$`), "the secret internal forwarding token in the configuration could not be restored ($1)"},
	{regexp.MustCompile(`^şu anki dosyada belirteç yok$`), "there is no token in the current file"},
}

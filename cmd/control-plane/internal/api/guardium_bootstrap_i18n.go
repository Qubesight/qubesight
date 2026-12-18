// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import "regexp"

// The Guardium integration setup (BootstrapHandler) step names and descriptions are produced in Turkish; the Turkish text is the step's identity
// (the UI joins the rows in the flow with the step field). When the UI is in English the *_en fields are shown; here, for an unknown text
// (a Guardium/SSH error output etc.) *_en stays empty and the UI shows the original text.

var bootstrapTextEN = map[string]string{
	// Step names
	"1. CLI SSH Bağlantısı (Port 22)": "1. CLI SSH connection (port 22)",
	"2. OAuth Client Kaydı (grdapi)":  "2. OAuth client registration (grdapi)",
	"3. Token Süresi Yapılandırma":    "3. Token lifetime configuration",
	"4. REST API Token Talebi":        "4. REST API token request",
	"5. Kalıcı Yapılandırma":          "5. Persistent configuration",
	"6. Guardium SNMP → Kafka Akışı":  "6. Guardium SNMP → Kafka stream",

	// Step descriptions
	"Central Manager'a SSH bağlantısı deneniyor...":                    "Trying the SSH connection to the Central Manager...",
	"Central Manager'ın SSH host anahtarı onay bekliyor.":              "The Central Manager's SSH host key is awaiting confirmation.",
	"Central Manager CLI bağlantısı kurulamadı.":                       "Could not open the Central Manager CLI connection.",
	"Guardium CLI promptu ('>') belirlenen sürede alınamadı.":          "The Guardium CLI prompt ('>') did not arrive in time.",
	"Guardium CLI oturumu başarıyla açıldı (Tek oturum kullanılacak).": "Guardium CLI session opened (a single session will be used).",
	"Bağlantı aktif": "Connection active",
	"Açık olan session üzerinde komut çalıştırılıyor...":                                                                       "Running the command on the open session...",
	"OAuth Client Secret alınamadı.":                                                                                           "Could not obtain the OAuth client secret.",
	"OAuth client oluşturuldu ve UUID elde edildi.":                                                                            "OAuth client created and UUID obtained.",
	"Aynı session üzerinde token süresi güncelleniyor...":                                                                      "Updating the token lifetime on the same session...",
	"Token süresi kalıcı (2035) olarak ayarlandı.":                                                                             "Token lifetime set to permanent (2035).",
	"Guardium Web sunucusuna HTTPS POST isteği gönderiliyor...":                                                                "Sending an HTTPS POST request to the Guardium web server...",
	"Kalıcı Bearer Token başarıyla üretildi.":                                                                                  "Permanent bearer token generated.",
	"Sertifikalar ve API bilgileri şifrelenerek kaydediliyor...":                                                               "Saving certificates and API credentials encrypted...",
	"Ayarlar veritabanına kaydedilemedi.":                                                                                      "Settings could not be saved to the database.",
	"Bilgiler ClickHouse üzerine şifrelenerek (AES-256-GCM) kaydedildi.":                                                       "Credentials saved to ClickHouse encrypted (AES-256-GCM).",
	"Guardium bağlantısı kaydedildi, ancak SNMP alıcı IP'si belirlenemedi.":                                                    "Guardium connection saved, but the SNMP receiver IP could not be determined.",
	"Guardium bağlantısı kaydedildi, ancak SNMP alıcı ayarı saklanamadı.":                                                      "Guardium connection saved, but the SNMP receiver setting could not be stored.",
	"Guardium bağlantısı kaydedildi, ancak SNMP akışı tamamlanamadı.":                                                          "Guardium connection saved, but the SNMP stream setup could not be completed.",
	"Guardium'un HTTPS sertifikası kabul edilmedi (şifre değil): Guardium → Ayarlar → Guardium sertifika doğrulaması.":         "Guardium's HTTPS certificate was not accepted (not a password problem): Stream Sources → Guardium → Guardium certificate verification.",
	"Guardium'un HTTPS sertifikası kabul edilmedi (şifre değil): Akış Kaynakları → Guardium → Guardium sertifika doğrulaması.": "Guardium's HTTPS certificate was not accepted (not a password problem): Stream Sources → Guardium → Guardium certificate verification.",
	"Guardium Web sunucusuna (8443) ulaşılamadı: adresi ve ağ erişimini denetleyin.":                                           "The Guardium web server (8443) could not be reached: check the address and network access.",
	"REST API üzerinden token alınamadı: Web GUI admin kullanıcı adı ya da şifresi hatalı olabilir.":                           "Could not obtain a token via the REST API: the web GUI admin user name or password may be wrong.",

	// Last line (GuardiumBootstrapResponse.Detail)
	"Geçersiz istek gövdesi": "Invalid request body",
	"Central Manager adresi geçerli bir IP adresi ya da ana makine adı değil":                                      "The Central Manager address is not a valid IP address or host name",
	"Yönetici kullanıcı adı ve parolası satır sonu, denetim karakteri, çift tırnak ya da ters eğik çizgi içeremez": "The administrator user name and password cannot contain line breaks, control characters, double quotes or backslashes",
	"SSH Hatası":                  "SSH error",
	"SSH Session Hatası":          "SSH session error",
	"PTY Hatası":                  "PTY error",
	"Shell Hatası":                "Shell error",
	"Prompt Hatası ('>' gelmedi)": "Prompt error ('>' not received)",
	"Secret alınamadı":            "Secret could not be obtained",
	"DB kayıt hatası":             "Database save error",
	"Bağlantı ve API Token oluşturma işlemi başarıyla tamamlandı.": "Connection and API token created successfully.",
	// Step 6: the SNMP receiver IP could not be determined (chooseQubeSightSNMPHost). Common in a Docker install; no Turkish must remain in the English UI.
	snmpHostInContainerMsgTR: "The trap receiver IP could not be determined automatically: QubeSight runs in a container and the container's own address cannot be reached by Guardium. " +
		"Enter the host's IP address that Guardium can reach in the receiver IP field of Guardium → Live data (SNMP), or set the QUBESIGHT_PUBLIC_HOST environment variable",
}

// Formatted (variable-containing) texts.
var bootstrapPatternsEN = []struct {
	re *regexp.Regexp
	en string
}{
	{regexp.MustCompile(`^Guardium alerter (.+):162 adresine yapılandırıldı; trap'ler Vector üzerinden Kafka akışına aktarılıyor\.$`), "Guardium alerter configured to ${1}:162; traps flow through Vector into the Kafka stream."},
	{regexp.MustCompile(`^API Token alınamadı: (.*)$`), "Could not obtain the API token: ${1}"},
	{regexp.MustCompile(`^QUBESIGHT_PUBLIC_HOST geçerli, erişilebilir bir IP olmalı: (.*)$`), "QUBESIGHT_PUBLIC_HOST must be a valid, reachable IP address: ${1}"},
	{regexp.MustCompile(`^QUBESIGHT_PUBLIC_HOST geçerli, erişilebilir bir IP ya da ana makine adı olmalı: (.*)$`), "QUBESIGHT_PUBLIC_HOST must be a valid, reachable IP address or host name: ${1}"},
	{regexp.MustCompile(`^Guardium rotası üzerinden QubeSight IP'si belirlenemedi: (.*)$`), "The QubeSight IP could not be determined on the route to Guardium: ${1}"},
}

// bootstrapEN returns the English of the setup text; "" if unknown.
func bootstrapEN(tr string) string {
	if tr == "" {
		return ""
	}
	if en, ok := bootstrapTextEN[tr]; ok {
		return en
	}
	if en, ok := valEN[tr]; ok { // general table (short ASCII-heavy messages such as "Eksik bilgi", "Geçersiz istek gövdesi")
		return en
	}
	for _, p := range bootstrapPatternsEN {
		if p.re.MatchString(tr) {
			return p.re.ReplaceAllString(tr, p.en)
		}
	}
	// The SNMP apply lines of step 6 ("alerter_snmp: ...") and the apply error.
	return snmpApplyLineEN(tr)
}

// localizeBootstrapStep fills in the step's English fields.
func localizeBootstrapStep(s GuardiumBootstrapStep) GuardiumBootstrapStep {
	s.StepEN = bootstrapEN(s.Step)
	s.DescriptionEN = bootstrapEN(s.Description)
	s.DetailEN = bootstrapEN(s.Detail)
	return s
}

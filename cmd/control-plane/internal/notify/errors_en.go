// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package notify

import (
	"regexp"
	"strings"
)

// This package's error messages are in Turkish (Error(): log, audit record, queue row last_error, old clients). TextEN is used when the UI
// shows English. The server's own response ("530 5.7.1 Authentication required", a Go network error) stays as is;
// only the phrases this package writes are translated. Stored texts (last_test_error) are translated the same way.
// When a new error text is added it must be added here too (TestErrorTextENCoversPackageMessages scans the Turkish phrases in the source).
var errPhrasesEN = []struct{ tr, en string }{
	{"Message-ID geçersiz (satır sonu, boşluk ya da açılı parantez olamaz)", "the Message-ID is invalid (no line breaks, spaces or angle brackets)"},
	{"istek başarısız", "request failed"},
	// Long phrases first (they may contain a shorter one as a part).
	{"CA sertifikası PEM biçiminde değil ya da geçerli sertifika içermiyor", "the CA certificate is not PEM or contains no valid certificate"},
	{"syslog CA sertifikasında (PEM) geçerli sertifika yok", "no valid certificate in the syslog CA certificate (PEM)"},
	{"SMTP CA sertifikasında (PEM) geçerli sertifika yok", "no valid certificate in the SMTP CA certificate (PEM)"},
	{"syslog CA dosyasında geçerli sertifika yok", "no valid certificate in the syslog CA file"},
	{"SMTP CA dosyasında geçerli sertifika yok", "no valid certificate in the SMTP CA file"},
	{"CA dosyasında geçerli sertifika yok", "no valid certificate in the CA file"},
	{"syslog CA dosyası okunamadı", "could not read the syslog CA file"},
	{"SMTP CA dosyası okunamadı", "could not read the SMTP CA file"},
	{"CA dosyası okunamadı", "could not read the CA file"},
	{"syslog adresi host:port biçiminde olmalı", "the syslog address must be host:port"},
	{"syslog adresi (host:port) zorunlu", "the syslog address (host:port) is required"},
	{"syslog network udp, tcp veya tls olmalı", "the syslog network must be udp, tcp or tls"},
	{"syslog format rfc5424 veya cef olmalı", "the syslog format must be rfc5424 or cef"},
	{"bilinmeyen syslog facility", "unknown syslog facility"},
	{"syslog bağlantısı kurulamadı", "could not connect to syslog"},
	{"syslog yazılamadı", "could not write to syslog"},
	{"SMTP güvenlik none, starttls veya tls olmalı", "SMTP security must be none, starttls or tls"},
	{"SMTP sunucusu zorunlu", "the SMTP server is required"},
	{"gönderen adresinde satır sonu olamaz", "the sender address cannot contain a line break"},
	{"gönderen adresi geçersiz", "invalid sender address"},
	{"alıcı adresinde satır sonu olamaz", "a recipient address cannot contain a line break"},
	{"Reply-To değerinde satır sonu olamaz", "the Reply-To value cannot contain a line break"},
	{"Reply-To adresi geçersiz", "the Reply-To address is invalid"},
	{"Message-ID geçersiz", "the Message-ID is invalid"},
	{"başlık adı geçersiz", "the header name is invalid"},
	{"başlık ürün tarafından yönetilir", "the header is managed by the product"},
	{"başlık değerinde satır sonu olamaz", "a header value cannot contain a line break"},
	{"alıcı adresi geçersiz", "invalid recipient address"},
	{"SMTP bağlantısı kurulamadı", "could not connect to the SMTP server"},
	{"SMTP karşılama hatası", "SMTP greeting failed"},
	{"sunucu STARTTLS desteklemiyor", "the server does not support STARTTLS"},
	{"STARTTLS başarısız", "STARTTLS failed"},
	{"sunucu kimlik doğrulama (AUTH) sunmuyor", "the server does not offer authentication (AUTH)"},
	{"SMTP kimlik doğrulama başarısız", "SMTP authentication failed"},
	{"MAIL FROM reddedildi", "MAIL FROM rejected"},
	{"RCPT TO reddedildi", "RCPT TO rejected"},
	{"DATA başlatılamadı", "could not start DATA"},
	{"ileti yazılamadı", "could not write the message"},
	{"sunucu iletiyi kabul etmedi", "the server did not accept the message"},
	{"beklenmeyen sunucu yanıtı", "unexpected server response"},
	{"webhook URL'si http(s) olmalı", "the webhook URL must be http(s)"},
	{"PagerDuty routing key zorunlu", "the PagerDuty routing key is required"},
	{"PagerDuty URL'si geçersiz", "invalid PagerDuty URL"},
	{"şablon çıktısı sınırı aştı", "the template output exceeded the limit"},
	{"alıcı yok", "no recipients"},
}

// TextEN translates a text containing this package's Turkish error phrases into English; the server's response and addresses stay as is.
// If there is no phrase to translate the text is returned unchanged.
// targetReturnedRE: HTTPError.Error() ("hedef 500 döndürdü: gövde"); it does not fit the table because the status code sits in the middle.
var targetReturnedRE = regexp.MustCompile(`hedef (\d+) döndürdü`)

func TextEN(s string) string {
	s = targetReturnedRE.ReplaceAllString(s, "target returned $1")
	for _, p := range errPhrasesEN {
		if strings.Contains(s, p.tr) {
			s = strings.ReplaceAll(s, p.tr, p.en)
		}
	}
	return s
}

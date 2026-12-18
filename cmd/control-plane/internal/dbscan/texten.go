// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package dbscan

import "strings"

// The connection errors of this package are Turkish (Error(): log, audit record, old clients). For the English UI TextEN: translates the package's own
// constant phrases; the driver's / server's own message and addresses stay as they are. When a new constant phrase is added it must be added here too
// (TestTextENCoversPackageMessages scans the Msg: "..." phrases in the source).
var errPhrasesEN = []struct{ tr, en string }{
	{"sunucu TLS desteklemiyor: parola düz (şifresiz) bağlantıyla gönderilmez; sunucuda TLS'i etkinleştirin",
		"the server does not support TLS: the password is not sent over a plain (unencrypted) connection; enable TLS on the server"},
	{"sunucu TLS el sıkışmasını kabul etmiyor (TLS etkin değil ya da başka bir protokol): kimlik doğrulamasız bağlantıda gönderilecek parola yok; şifresiz bağlanmak için Ayarlar'da bağlantı şifrelemesini \"prefer\" ya da \"disable\" yapın (örneklenen değerler ağda açık gider) ya da sunucuda TLS'i etkinleştirin",
		"the server does not accept the TLS handshake (TLS is not enabled, or it speaks another protocol): there is no password to protect on a connection without authentication; to connect unencrypted set the connection encryption to \"prefer\" or \"disable\" in Settings (sampled values travel in the clear) or enable TLS on the server"},
	{"sunucu TLS el sıkışmasını kabul etmiyor (TLS etkin değil ya da başka bir protokol): parola düz (şifresiz) bağlantıyla gönderilmez; sunucuda TLS'i etkinleştirin",
		"the server does not accept the TLS handshake (TLS is not enabled, or it speaks another protocol): the password is not sent over a plain (unencrypted) connection; enable TLS on the server"},
	{"CA sertifikası PEM biçiminde değil ya da geçerli sertifika içermiyor", "the CA certificate is not PEM or contains no valid certificate"},
	{"CA sertifikası (PEM) çok uzun (en çok 512 KiB)", "the CA certificate (PEM) is too long (512 KiB at most)"},
	{"Couchbase kimlik doğrulaması başarısız (kullanıcı adı/parola)", "Couchbase authentication failed (username/password)"},
	{"anahtar uzayında birincil indeks yok (CREATE PRIMARY INDEX gerekir)", "the keyspace has no primary index (CREATE PRIMARY INDEX is needed)"},
	{"yetki yok", "not permitted"},
	{"sunucu adresi boş", "the server address is empty"},
	{"bu veritabanı motoru için tarama desteklenmiyor", "scanning is not supported for this database engine"},
	{"bu veritabanı motoru için sorgu çalıştırma desteklenmiyor", "running queries is not supported for this database engine"},
	{"bu motor için SQL yazma bağlantısı yok", "there is no SQL write connection for this engine"},
	{"Oracle servis adı gerekli", "the Oracle service name is required"},
	{"Oracle sürücüsü beklenmedik bağlayıcı döndürdü", "the Oracle driver returned an unexpected connector"},
	{"MongoDB oturumu beklenmedik türde", "the MongoDB session is of an unexpected type"},
	{"MongoDB değil", "not MongoDB"},
	{"yalnız giriş kipinde oturum kullanılamaz", "the session cannot be used in login-only mode"},
}

// TextEN translates a text containing this package's Turkish error phrases into English; if there is no phrase the text returns unchanged.
func TextEN(s string) string {
	for _, p := range errPhrasesEN {
		if strings.Contains(s, p.tr) {
			s = strings.ReplaceAll(s, p.tr, p.en)
		}
	}
	return s
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package llm

import (
	"regexp"
	"strings"
)

// This package's error messages are in Turkish (Error()); EN is used when the UI shows English. The provider's own text (HTTP body,
// field names, model names) stays as is, only the phrases this package writes are translated. When a new error text is added it must be added here too
// (TestErrorENCoversPackageMessages scans the package source for Turkish error phrases).
var errPhrasesEN = []struct{ tr, en string }{
	// Long phrases first (they may contain a shorter one as a part).
	{"Entra ID için tenant ID, client ID ve client secret gerekli", "Entra ID needs a tenant ID, client ID and client secret"},
	{"Entra ID belirteç yanıtı çözülemedi", "the Entra ID token response could not be decoded"},
	{"Entra ID belirteci alınamadı", "could not get a Microsoft Entra ID token"},
	{"Entra adresi https:// ile başlamalı", "the Entra address must start with https://"},
	{"model listesi bu sağlayıcıda desteklenmiyor", "this provider does not list models"},
	{"sağlayıcı yapılandırması eksik", "the provider configuration is incomplete"},
	{"cevap jeton sınırına takıldı (boş)", "the reply hit the token limit (empty)"},
	{"modelin cevabı okunamadı", "the model's reply could not be read"},
	{"model yanıtlamayı reddetti", "the model refused to answer"},
	{"model listesi çözülemedi", "the model list could not be decoded"},
	{"adres ve dağıtım/model adı gerekli", "the address and the deployment/model name are required"},
	{"bilinmeyen Azure kimlik doğrulaması", "unknown Azure authentication"},
	{"CA sertifikası PEM olarak okunamadı", "the CA certificate could not be read as PEM"},
	{"başlığı ek başlık olarak verilemez", "header cannot be set as an extra header"},
	{"başlığının değeri geçersiz", "header has an invalid value"},
	{"başlığı iki kez verildi", "header is given twice"},
	{"başlık adı geçersiz", "invalid header name"},
	{"AWS kimliği yüklenemedi", "AWS credentials could not be loaded"},
	{"AWS kimliği alınamadı", "AWS credentials could not be retrieved"},
	{"bölge (region) gerekli", "the region is required"},
	{"bilinmeyen sağlayıcı", "unknown provider"},
	{"API anahtarı gerekli", "an API key is required"},
	{"taban adres gerekli", "the base URL is required"},
	{"yanıtta seçenek yok", "no choices in the response"},
	{"yanıtta aday yok", "no candidates in the response"},
	{"yanıt çözülemedi", "the response could not be decoded"},
	{"istem engellendi", "the prompt was blocked"},
	{"SigV4 imzası", "SigV4 signing"},
	{"biçimi geçersiz", "has an invalid format"},
	{"model gerekli", "the model is required"},
	{"bloklar=", "blocks="},
}

var reMaxHeaders = regexp.MustCompile(`en çok (\d+) ek başlık`)

// ErrorEN is the English text of the error (this package's Turkish phrases translated; the provider's text as is).
func ErrorEN(err error) string {
	if err == nil {
		return ""
	}
	return TextEN(err.Error())
}

// TextEN translates a text containing this package's Turkish error phrases into English (for cases where only the text remains, such as a stored last error).
func TextEN(s string) string {
	s = reMaxHeaders.ReplaceAllString(s, "at most $1 extra headers")
	for _, p := range errPhrasesEN {
		s = strings.ReplaceAll(s, p.tr, p.en)
	}
	return s
}

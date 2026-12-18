// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/qubesight/control-plane/internal/locerr"
	"github.com/qubesight/control-plane/internal/secrets"
)

// 2.0.133: auth handlers write responses directly to the client (they do not go through the api mapping tables); the Turkish of the "message" texts written in English is here.
// In the response "message" stays English (old clients), "message_en" and "message_tr" are added; the UI shows one according to the selected language (ui/src/lib/apiError.ts).
var msgTR = map[string]string{
	"Method not allowed": "Yöntem desteklenmiyor",
	"The verification code is incorrect or already used":                                                       "Doğrulama kodu yanlış ya da daha önce kullanılmış",
	"The verification session expired. Sign in again with your password.":                                      "Doğrulama oturumunun süresi doldu. Parolanızla yeniden giriş yapın.",
	"Two-step verification is temporarily unavailable. Try again shortly.":                                     "İki adımlı doğrulama geçici olarak kullanılamıyor. Kısa süre sonra yeniden deneyin.",
	"Account temporarily locked after repeated failed attempts. Try again later or contact an access manager.": "Hesap, art arda başarısız denemelerden sonra geçici olarak kilitlendi. Daha sonra yeniden deneyin ya da bir erişim yöneticisine başvurun.",
	"This account is disabled":                               "Bu hesap devre dışı",
	"Sign-in is temporarily unavailable. Try again shortly.": "Oturum açma geçici olarak kullanılamıyor. Kısa süre sonra yeniden deneyin.",
	"Directory service is unavailable":                       "Dizin hizmeti kullanılamıyor",
	"LDAP sign-in is required: while LDAP is enabled only the admin and access manager accounts can sign in with a local password. Sign in with your directory account.": "LDAP ile giriş gerekli: LDAP etkinken yalnız yönetici ve erişim yöneticisi hesapları yerel parolayla giriş yapabilir. Dizin hesabınızla giriş yapın.",
	"Your directory account is not mapped to any QubeSight role":                       "Dizin hesabınız hiçbir QubeSight rolüne eşlenmemiş",
	"Invalid username or password":                                                     "Kullanıcı adı ya da parola hatalı",
	"Invalid JSON payload":                                                             "Geçersiz JSON gövdesi",
	"Too many failed sign-in attempts from this address. Try again later.":             "Bu adresten çok fazla başarısız oturum açma denemesi yapıldı. Daha sonra yeniden deneyin.",
	"Not authenticated":                                                                "Kimlik doğrulanmadı",
	"Failed to revoke session":                                                         "Oturum iptal edilemedi",
	"Internal error":                                                                   "İç hata",
	"The password is incorrect":                                                        "Parola yanlış",
	"Account not found":                                                                "Hesap bulunamadı",
	"Valid internal service token required for direct worker access":                   "Doğrudan işçi erişimi için geçerli bir iç servis belirteci gerekir",
	"Auth bypass flags strictly prohibited in production mode":                         "Kimlik doğrulamayı atlama bayrakları üretim kipinde kesinlikle yasaktır",
	"Cross-site sign-in submission rejected":                                           "Siteler arası oturum açma gönderimi reddedildi",
	"Valid internal service token required":                                            "Geçerli bir iç servis belirteci gerekir",
	"Internal service credentials cannot access user APIs":                             "İç servis kimlik bilgileri kullanıcı API'lerine erişemez",
	"Authentication required":                                                          "Kimlik doğrulama gerekli",
	"API keys are accepted only on the MCP endpoint":                                   "API anahtarları yalnız MCP uç noktasında kabul edilir",
	"Invalid, expired or revoked API key":                                              "API anahtarı geçersiz, süresi dolmuş ya da iptal edilmiş",
	"Temporarily unavailable while the database fails over. Retry shortly.":            "Veritabanı yük devri sırasında geçici olarak kullanılamıyor. Kısa süre sonra yeniden deneyin.",
	"Invalid or expired session":                                                       "Oturum geçersiz ya da süresi dolmuş",
	"CSRF token missing or invalid for cookie-authenticated mutation":                  "Çerezle doğrulanan değişiklik için CSRF belirteci eksik ya da geçersiz",
	"Password change required before continuing":                                       "Devam etmeden önce parola değişikliği gerekli",
	"Two-step verification must be set up before continuing":                           "Devam etmeden önce iki adımlı doğrulama kurulmalı",
	"Insufficient role privileges":                                                     "Rol yetkisi yetersiz",
	"A verification code from your authenticator app is required to finish signing in": "Oturum açmayı bitirmek için doğrulayıcı uygulamanızdaki kod gerekli",
	// MFA sentinel errors (err.Error() is returned as "message")
	"invalid verification code":                                                                                      "geçersiz doğrulama kodu",
	"a verification code is required":                                                                                "doğrulama kodu gerekli",
	"the enrollment session is invalid or expired: start again":                                                      "kayıt oturumu geçersiz ya da süresi dolmuş: baştan başlayın",
	"two-step verification for this account is managed by your identity provider":                                    "bu hesabın iki adımlı doğrulaması kimlik sağlayıcınız tarafından yönetilir",
	"two-step verification is turned off by the administrator":                                                       "iki adımlı doğrulama yönetici tarafından kapatılmış",
	"two-step verification is not enabled for this account":                                                          "bu hesapta iki adımlı doğrulama etkin değil",
	"two-step verification is required for this account and cannot be turned off; use 'replace device' instead":      "bu hesapta iki adımlı doğrulama zorunlu ve kapatılamaz; bunun yerine 'cihazı değiştir' kullanın",
	"two-step verification is temporarily unavailable":                                                               "iki adımlı doğrulama geçici olarak kullanılamıyor",
	"two-step verification cannot be enrolled in production until GUARDIUM_SECRET_KEY (or QUBESIGHT_MFA_KEY) is set": "GUARDIUM_SECRET_KEY (ya da QUBESIGHT_MFA_KEY) ayarlanana kadar üretimde iki adımlı doğrulama kaydedilemez",
	"verification session expired or invalid":                                                                        "doğrulama oturumunun süresi dolmuş ya da geçersiz",
}

// TextTR gives the Turkish of a known auth message written in English.
func TextTR(en string) (string, bool) { s, ok := msgTR[en]; return s, ok }

// writeJSONErrorLoc, a bilingual error response: "message" is English (old clients), "message_tr" and "message_en" are the two languages. A message whose Turkish is unknown goes only as "message"
// (the local audit hook counts this as single-language).
func writeJSONErrorLoc(w http.ResponseWriter, statusCode int, errCode, tr, en string) {
	body := map[string]string{"error": errCode, "message": secrets.RedactString(en)}
	if tr != "" {
		body["message_tr"] = secrets.RedactString(tr)
		body["message_en"] = secrets.RedactString(en)
	}
	b, _ := json.Marshal(body)
	locerr.Audit(statusCode, b)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(statusCode)
	_, _ = w.Write(append(b, '\n'))
}

// writeJSONErrorFromErr: a bilingual error (carrying Loc()), a known English message or (Turkish/unknown) raw text.
func writeJSONErrorFromErr(w http.ResponseWriter, statusCode int, errCode string, err error) {
	var lt interface{ Loc() LocText }
	if errors.As(err, &lt) {
		t := lt.Loc()
		body := map[string]string{"error": errCode, "message": secrets.RedactString(t.TR), "message_en": secrets.RedactString(t.EN)}
		b, _ := json.Marshal(body)
		locerr.Audit(statusCode, b)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(statusCode)
		_, _ = w.Write(append(b, '\n'))
		return
	}
	tr, _ := TextTR(err.Error())
	writeJSONErrorLoc(w, statusCode, errCode, tr, err.Error())
}

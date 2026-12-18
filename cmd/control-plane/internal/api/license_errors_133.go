// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"

	"github.com/qubesight/control-plane/internal/license"
)

// 2.0.133 rehearsal finding: a licence/marketplace activation error returned only raw English text and the screen displayed the JSON itself.
// The response is now bilingual: {"error": code, "message": EN, "message_en": EN, "message_tr": TR} (same format as the auth.* responses). Only this
// package's fixed phrases are translated; the raw internal error (network, signature details) stays as is in both languages.

// licenseSentinelTR: Turkish renderings of the known error values of the license package (order does not matter; each is looked up by its Error() text).
var licenseSentinelTR = []struct {
	err error
	tr  string
}{
	{license.ErrInvalidTokenFormat, "geçersiz lisans belirteci biçimi: RFC 7515 uyumlu 3 parçalı JWS belirteci bekleniyordu"},
	{license.ErrUnsupportedAlgorithm, "lisans başlığında desteklenmeyen ya da izin verilmeyen algoritma: yalnız izin listesindeki algoritmalar kabul edilir"},
	{license.ErrAlgorithmNoneForbidden, "'none' algoritması kesinlikle yasaktır"},
	{license.ErrUnknownKeyID, "lisans belirtecinde bilinmeyen ya da güvenilmeyen ortak anahtar kimliği (kid)"},
	{license.ErrNoTrustedKeys, "bu sürümde güvenilen bir lisans imza anahtarı yok: çevrimdışı lisans dosyaları doğrulanamaz"},
	{license.ErrInvalidSignature, "lisans belirtecinin kriptografik imza doğrulaması başarısız"},
	{license.ErrLicenseNotYetValid, "lisans belirteci henüz geçerli değil (not_before zamanı gelecekte)"},
	{license.ErrLicenseExpired, "lisans belirtecinin süresi doldu ve ek süre de bitti"},
	{license.ErrClockRollbackDetected, "sistem saatinin geri alındığı algılandı: geçerli zaman daha önce kaydedilen zamanın gerisinde"},
	{license.ErrDeploymentMismatch, "lisansın deployment_id değeri bu kurulumla eşleşmiyor"},
	{license.ErrNodeBindingMismatch, "bu düğüme lisansın node_bindings listesi izin vermiyor"},
	{license.ErrAssetLimitExceeded, "izlenen veritabanı sayısı lisans sınırını aşıyor"},
	{license.ErrInvalidMarketplacePlan, "yetkisiz ya da tanınmayan pazaryeri plan kimliği"},
	{license.ErrMarketplaceAuthFailed, "pazaryeri kimlik doğrulaması ya da müşteri belirteci doğrulaması başarısız"},
	{license.ErrDuplicateMeteringRecord, "yinelenen ölçüm kaydı: bu saat için kullanım zaten kaydedilmiş"},
	{license.ErrMarketplaceNetworkOffline, "pazaryeri ağ uç noktasına ulaşılamıyor"},
	{license.ErrUnsupportedProvider, "desteklenmeyen pazaryeri sağlayıcısı"},
	{license.ErrMarketplaceNoEntitlement, "bu ürün için etkin bir AWS Marketplace yetkisi yok"},
	{license.ErrAzureNotEnterprisePlan, "bu sanal makine bir QubeSight Enterprise planından dağıtılmadı"},
}

// licenseFragTR: fixed phrases written by this package that are not sentinels (prefixes and suffix fragments).
var licenseFragTR = [][2]string{
	{"licence validation failed: ", "lisans doğrulanamadı: "},
	{"failed to persist active licence in metadata", "etkin lisans üst veriye kaydedilemedi"},
	{"failed to persist marketplace licence", "pazaryeri lisansı kaydedilemedi"},
	{"failed to persist marketplace entitlement", "pazaryeri yetkisi kaydedilemedi"},
	{"failed to count monitored databases for licence verification", "lisans doğrulaması için izlenen veritabanları sayılamadı"},
	{"failed to count monitored databases for marketplace validation", "pazaryeri doğrulaması için izlenen veritabanları sayılamadı"},
	{"failed to count monitored databases for usage metering", "kullanım ölçümü için izlenen veritabanları sayılamadı"},
	{"failed to save metering record to outbox", "ölçüm kaydı giden kutusuna yazılamadı"},
	{"failed to list undelivered metering records", "iletilmemiş ölçüm kayıtları listelenemedi"},
	{"offline provider utilizes cryptographically signed .lic files; direct cloud marketplace validation is not supported", "çevrimdışı sağlayıcı kriptografik imzalı .lic dosyalarını kullanır; doğrudan bulut pazaryeri doğrulaması desteklenmez"},
	{"AWS License Manager is not set up in this account (open the License Manager console once and grant its permissions, or accept the AWS Marketplace license grant)", "AWS License Manager bu hesapta kurulu değil (License Manager konsolunu bir kez açıp izinlerini verin ya da AWS Marketplace lisans iznini kabul edin)"},
	{"QUBESIGHT_AWS_PRODUCT_SKU is not set (AWS Marketplace product id)", "QUBESIGHT_AWS_PRODUCT_SKU ayarlı değil (AWS Marketplace ürün kimliği)"},
	{"Azure IMDS unreachable", "Azure IMDS'ye ulaşılamıyor"},
	{"Azure IMDS response unreadable", "Azure IMDS yanıtı okunamadı"},
	{"provider mismatch: expected", "sağlayıcı uyuşmuyor: beklenen"},
	{"missing subscription_id", "subscription_id eksik"},
	{"license_id is required", "license_id zorunlu"},
	{"customer_id is required", "customer_id zorunlu"},
	{"edition is required", "edition zorunlu"},
	{"failed to decode JWS header", "JWS başlığı çözülemedi"},
	{"failed to parse JWS header", "JWS başlığı ayrıştırılamadı"},
	{"failed to decode signature", "imza çözülemedi"},
	{"failed to decode payload", "yük çözülemedi"},
	{"failed to parse claims", "talepler ayrıştırılamadı"},
	{"effective from", "geçerlilik başlangıcı"},
	{"(grace period:", "(ek süre:"},
	{"no AVAILABLE licence", "KULLANILABİLİR lisans yok"},
	{"licence ended", "lisans sona erdi"},
}

var licenseUnrecognizedPlanRE = regexp.MustCompile(`unrecognized (AWS|Azure|GCP) plan`)

// licenseErrMessages is the (English, Turkish) text of an error.
func licenseErrMessages(err error) (en, tr string) {
	en = err.Error()
	tr = en
	for _, s := range licenseSentinelTR {
		tr = strings.ReplaceAll(tr, s.err.Error(), s.tr)
	}
	for _, f := range licenseFragTR {
		tr = strings.ReplaceAll(tr, f[0], f[1])
	}
	tr = licenseUnrecognizedPlanRE.ReplaceAllString(tr, "tanınmayan $1 planı")
	return en, tr
}

// writeLicenseErr writes a licence/marketplace error bilingually; adds the extra fields (e.g. delivered) to the body.
func writeLicenseErr(w http.ResponseWriter, status int, code string, err error, extra map[string]any) {
	en, tr := licenseErrMessages(err)
	body := map[string]any{"error": code, "message": en, "message_en": en, "message_tr": tr}
	for k, v := range extra {
		body[k] = v
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

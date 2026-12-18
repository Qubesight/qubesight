// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import "regexp"

// English of the step details of the Guardium SNMP apply (alerter + policy actions + reinstall). The details are produced in Turkish;
// detail_en is added to the response and the same texts land in step 7 of the integration wizard ("alerter_snmp: ..."), where bootstrapEN
// translates them as well. Guardium's own error message or a rule/policy name stays as it is.

var guardiumSNMPTextTable = &enTable{
	exact: map[string]string{
		"SNMPv3 alıcı bilgileri kaydedildi; Guardium Alerter v3 trap hedefi bu işlemle yapılandırılmıyor": "SNMPv3 receiver settings saved; the Guardium Alerter v3 trap target is not configured by this action",
		"Guardium Alerter SNMPv3 trap kurulumu doğrulanmadı":                                              "Guardium Alerter SNMPv3 trap setup not verified",
		"public_host (Guardium cihazlarının göreceği QubeSight IP) boş olamaz":                            "public_host (the QubeSight IP the Guardium appliances will see) cannot be empty",
		"trap alıcısı adresi Guardium tarafından erişilemez görünüyor":                                    "the trap receiver address appears unreachable from Guardium",
	},
	patterns: []enPattern{
		enPat(`^politika senkronu başarısız: (?P<rest>.*)$`, "policy sync failed: ${rest}"),
		enPat(`^alerter SNMP ayarı gönderilemedi: (.*)$`, "the alerter SNMP setting could not be sent: ${1}"),
		enPat(`^alerter SNMP hatası: (.*)$`, "alerter SNMP error: ${1}"),
		enPat(`^trap alıcısı (\S+), community ayarlı \(tüm üniteler\)$`, "trap receiver ${1}, community set (all units)"),
		enPat(`^trap alıcısı (\S+), community ürün varsayılanı \(tüm üniteler\)$`, "trap receiver ${1}, community is the product default (all units)"),
		enPat(`^(.*): kuralda zaten ALERT ONLY var \((\S+) bildirimi\); SNMP'ye çevirmek için Guardium GUI'den aksiyonu düzenleyin$`,
			"${1}: the rule already has ALERT ONLY (${2} notification); edit the action in the Guardium GUI to switch it to SNMP"),
		enPat(`^(\d+) politika tarandı, (\d+) LOG FULL DETAILS kuralı bulundu, (\d+) aksiyon eklendi, (\d+) zaten hazır$`,
			"${1} policies scanned, ${2} LOG FULL DETAILS rules found, ${3} actions added, ${4} already in place"),
		enPat(`^Kayıtlı trap alıcısı adresi (\S+) Guardium tarafından erişilemez \(([^)]*)\)\. Guardium → (?:Canlı Akış|Canlı veri) \(SNMP\) ekranında ana makinenin Guardium'dan erişilebilen IP'sini girip kaydedin\. QubeSight host-network ile çalışıyorsa ve bu adres gerçekten ana makinenin adresiyse "Yine de uygula" kullanılabilir\.$`,
			"The saved trap receiver address ${1} is not reachable from Guardium (${2}). Enter and save the host's IP that Guardium can reach on the Guardium → Live data (SNMP) screen. If QubeSight runs with host networking and this really is the host's address, \"Apply anyway\" can be used."),
		enPat(`^Kayıtlı trap alıcısı adresi (\S+) Guardium tarafından erişilemez \(([^)]*)\)\. Guardium → (?:Canlı Akış|Canlı veri) \(SNMP\) ekranında ana makinenin Guardium'dan erişilebilen IP'sini girip kaydedin\.$`,
			"The saved trap receiver address ${1} is not reachable from Guardium (${2}). Enter and save the host's IP that Guardium can reach on the Guardium → Live data (SNMP) screen."),
		enPat(`^trap alıcısı adresi Guardium tarafından erişilemez görünüyor: (?P<rest>.*)$`, "the trap receiver address appears unreachable from Guardium: ${rest}"),
		enPat(`^trap alıcısı adresi: (?P<rest>.*)$`, "trap receiver address: ${rest}"),
	},
}

// guardiumSNMPTextEN is the English of the SNMP apply text; "" if unknown.
func guardiumSNMPTextEN(tr string) string { return guardiumSNMPTextTable.translate(tr) }

// localizeApplyResults adds the English detail to the step results.
func localizeApplyResults(rs []smtpApplyResult) []smtpApplyResult {
	for i := range rs {
		rs[i].DetailEN = guardiumSNMPTextEN(rs[i].Detail)
	}
	return rs
}

// snmpApplyStepRe: the "step: detail" line that lands in step 6 of the wizard (guardium.go).
var snmpApplyStepRe = regexp.MustCompile(`^(alerter_snmp|policy_scan|rule_action|reinstall_policy): (.*)$`)

// snmpApplyLineEN is the English of the "step: detail" line; "" if the detail is unknown.
func snmpApplyLineEN(tr string) string {
	m := snmpApplyStepRe.FindStringSubmatch(tr)
	if m == nil {
		return guardiumSNMPTextEN(tr)
	}
	if en := guardiumSNMPTextEN(m[2]); en != "" {
		return m[1] + ": " + en
	}
	return ""
}

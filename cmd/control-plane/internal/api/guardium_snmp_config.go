// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"
)

type guardiumSNMPCommunityRequest struct {
	CMIP            string `json:"cm_ip"`
	Host            string `json:"host"`
	IP              string `json:"ip"`
	Version         string `json:"version,omitempty"`
	Community       string `json:"community,omitempty"`
	Reset           bool   `json:"reset,omitempty"`
	V3Username      string `json:"v3_username,omitempty"`
	V3AuthProto     string `json:"v3_auth_proto,omitempty"`
	V3AuthPass      string `json:"v3_auth_password,omitempty"`
	V3PrivProto     string `json:"v3_priv_proto,omitempty"`
	V3PrivPass      string `json:"v3_priv_password,omitempty"`
	ApplyToDevice   bool   `json:"apply_to_device,omitempty"`
	UseSavedProfile bool   `json:"use_saved_profile,omitempty"`
	CLIPassword     string `json:"cli_password,omitempty"`
	// HostKeyFingerprint: the fingerprint of the device SSH host key approved by the administrator for apply_to_device.
	HostKeyFingerprint string `json:"host_key_fingerprint,omitempty"`
}

var validSNMPCommunity = regexp.MustCompile(`^[A-Za-z0-9._-]{1,32}$`)

// GuardiumSNMPCommunityHandler stores device-specific polling credentials after
// a real GET. apply_to_device additionally configures only that appliance's
// SNMP agent through Guardium CLI, never its Alerter trap settings.
func (gm *GuardiumManager) GuardiumSNMPCommunityHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		gm.guardiumSNMPDeviceSettingsHandler(w, r)
		return
	}
	if r.Method != http.MethodPost {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("GET/POST gerekli", "GET/POST required"))
		return
	}
	var req guardiumSNMPCommunityRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("Geçersiz SNMP ayar isteği", "Invalid SNMP settings request"))
		return
	}
	req.CMIP, req.Host, req.IP = strings.TrimSpace(req.CMIP), strings.TrimSpace(req.Host), strings.TrimSpace(req.IP)
	req.V3Username = strings.TrimSpace(req.V3Username)
	if req.CMIP == "" || (req.IP == "" && req.Host == "") {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("Central Manager ve cihaz adresi gerekli", "Central Manager and device address are required"))
		return
	}
	if req.Reset {
		writeJSONErrorLoc(w, http.StatusConflict, L("Eski reset işlemi kaldırıldı. Kayıtlı QubeSight SNMP profilini seçip cihaza CLI ile uygula seçeneğini kullanın", "The old reset operation was removed. Select the saved QubeSight SNMP profile and use the apply-to-device-via-CLI option"))
		return
	}
	if req.UseSavedProfile {
		profile, err := gm.GetSMTPSettingsWithDecryptedPasswords(r.Context())
		if err != nil {
			writeJSONErrorLoc(w, http.StatusServiceUnavailable, L("Kayıtlı QubeSight SNMP profili okunamadı", "Saved QubeSight SNMP profile could not be read"))
			return
		}
		req.Version = profile.SnmpVersion
		req.Community = profile.SnmpCommunity
		req.V3Username = profile.SnmpV3User
		req.V3AuthProto = profile.SnmpV3AuthProto
		req.V3AuthPass = profile.SnmpV3AuthPass
		req.V3PrivProto = profile.SnmpV3PrivProto
		req.V3PrivPass = profile.SnmpV3PrivPass
	}
	if req.Version == "" {
		req.Version = "v2c"
	}
	if req.Version == "v2c" && strings.TrimSpace(req.Community) == "" {
		req.Community = guardiumSNMPCommunity
	}
	if req.Version != "v2c" && req.Version != "v3" {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("SNMP sürümü v2c veya v3 olmalı", "SNMP version must be v2c or v3"))
		return
	}
	if req.Version == "v2c" && !validSNMPCommunity.MatchString(req.Community) {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("Community 1–32 karakter olmalı; yalnız harf, rakam, nokta, alt çizgi ve tire kullanılabilir", "Community must be 1–32 characters; only letters, digits, dot, underscore and hyphen are allowed"))
		return
	}
	if req.Version == "v3" && (!validSNMPCommunity.MatchString(req.V3Username) || len(req.V3AuthPass) < 8 || len(req.V3AuthPass) > 12 || len(req.V3PrivPass) < 8 || len(req.V3PrivPass) > 20) {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("Guardium SNMPv3 kullanıcı adı, 8–12 karakter Auth ve 8–20 karakter Priv şifresi gerekli", "Guardium SNMPv3 user name, an 8–12 character Auth password and an 8–20 character Priv password are required"))
		return
	}
	if req.Version == "v3" && (!guardiumCLIInputSafe(req.V3AuthPass) || !guardiumCLIInputSafe(req.V3PrivPass)) {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("SNMPv3 Auth ve Priv şifresi satır sonu ya da denetim karakteri içeremez", "SNMPv3 Auth and Priv passwords cannot contain line breaks or control characters"))
		return
	}
	if req.Version == "v3" {
		req.V3AuthProto = strings.ToUpper(strings.TrimSpace(req.V3AuthProto))
		req.V3PrivProto = strings.ToUpper(strings.TrimSpace(req.V3PrivProto))
		if req.V3AuthProto == "" {
			req.V3AuthProto = "SHA"
		}
		if req.V3PrivProto == "" {
			req.V3PrivProto = "AES"
		}
		if (req.V3AuthProto != "SHA" && req.V3AuthProto != "MD5") || (req.V3PrivProto != "AES" && req.V3PrivProto != "DES") {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("SNMPv3 GET için Auth SHA/MD5 ve Priv AES/DES seçilmeli", "For SNMPv3 GET, Auth SHA/MD5 and Priv AES/DES must be selected"))
			return
		}
	}
	if gm.Repo == nil || gm.Repo.Conn == nil {
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, L("SNMP ayar deposu kullanılamıyor", "SNMP settings store is unavailable"))
		return
	}
	if err := gm.ensureGuardiumSNMPHistoryTable(r.Context()); err != nil {
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, L("SNMP ayar deposu hazırlanamadı", "SNMP settings store could not be prepared"))
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Minute)
	defer cancel()
	setting, err := gm.getHealthSettings(ctx, req.CMIP)
	if err != nil || setting == nil || setting.APITokenEnc == "" {
		writeJSONErrorLoc(w, http.StatusNotFound, L("Guardium entegrasyonu bulunamadı", "Guardium integration not found"))
		return
	}
	token, err := decryptPassword(setting.APITokenEnc)
	if err != nil || token == "" {
		writeJSONErrorLoc(w, http.StatusInternalServerError, L("Guardium API token çözülemedi", "Guardium API token could not be decrypted"))
		return
	}

	deviceIP, deviceHost, unitType, err := gm.resolveGuardiumSNMPDevice(ctx, req, token)
	if err != nil {
		writeJSONErrorFrom(w, http.StatusBadRequest, err)
		return
	}
	cliPassword := req.CLIPassword
	cliUser := strings.TrimSpace(setting.CliUsername)
	if cliUser == "" {
		cliUser = "cli"
	}
	if req.ApplyToDevice {
		if cliPassword == "" && setting.CliPasswordEnc != "" {
			cliPassword, err = decryptPassword(setting.CliPasswordEnc)
			if err != nil {
				writeJSONErrorLoc(w, http.StatusInternalServerError, L("Saklı Guardium CLI parolası çözülemedi", "Saved Guardium CLI password could not be decrypted"))
				return
			}
		}
		if cliPassword == "" {
			writeJSONErrorLoc(w, http.StatusConflict, L("Guardium CLI parolası gerekli; cihaz için kayıtlı parola yok", "Guardium CLI password is required; no password is saved for the device"))
			return
		}
		if err := gm.configureGuardiumSNMPAgentCLI(ctx, deviceIP, cliUser, cliPassword, req, interactiveSSHTrust(r, sshPurposeCLI, req.HostKeyFingerprint)); err != nil {
			if writeSSHHostKeyConflict(w, err) {
				return
			}
			details := snmpSettingsAuditDetails(req, deviceIP, deviceHost, unitType)
			details["error"] = err.Error()
			auditGuardiumHealthChange(r, "guardium_snmp_settings", "failure", "", http.StatusBadGateway, "guardium_device", deviceIP, details)
			writeJSONErrorFrom(w, http.StatusBadGateway, err)
			return
		}
	}
	var v3Config *guardiumSNMPv3Config
	if req.Version == "v3" {
		v3Config = &guardiumSNMPv3Config{Username: req.V3Username, AuthProto: req.V3AuthProto, AuthPass: req.V3AuthPass, PrivProto: req.V3PrivProto, PrivPass: req.V3PrivPass, State: "active"}
	}

	target := guardiumSNMPTarget{CMIP: req.CMIP, Host: deviceHost, IP: deviceIP, UnitType: unitType, Community: req.Community, V3: v3Config}
	var sample GuardiumSNMPSample
	if gm.snmpTargetPoll != nil {
		sample = gm.snmpTargetPoll(ctx, target)
	} else {
		sample = gm.pollGuardiumSNMPTarget(ctx, target)
	}
	if sample.Status != "up" {
		if cliPassword == "" && setting.CliPasswordEnc != "" {
			cliPassword, _ = decryptPassword(setting.CliPasswordEnc)
		}
		gm.annotateSNMPP230Timeout(ctx, &sample, guardiumSNMPCLICredentials{username: cliUser, password: cliPassword}, true)
		if !req.ApplyToDevice {
			message := L(snmpGETFailureMessage(req.Version, sample.Error), snmpGETFailureMessageEN(req.Version, sample.Error))
			if warning := sample.Details["warning"]; warning != "" {
				message.TR += ". " + warning
				message.EN += ". " + warning
			}
			writeJSONErrorLoc(w, http.StatusUnprocessableEntity, message)
			return
		}
		if sample.Details == nil {
			sample.Details = make(map[string]string)
		}
		sample.Details["snmp_config_applied"] = "true"
	}
	appliedPrefix, appliedPrefixEN := "", ""
	if req.ApplyToDevice {
		appliedPrefix, appliedPrefixEN = "Guardium CLI işlemi tamamlandı; ", "The Guardium CLI operation completed; "
	}
	if req.Version == "v3" {
		if err := gm.saveGuardiumSNMPv3Config(ctx, req.CMIP, deviceIP, v3Config); err != nil {
			writeJSONErrorLoc(w, http.StatusInternalServerError, L(appliedPrefix+"SNMPv3 GET bilgileri QubeSight'a kaydedilemedi", appliedPrefixEN+"SNMPv3 GET credentials could not be saved to QubeSight"))
			return
		}
	} else {
		if err := gm.saveGuardiumSNMPCommunity(ctx, req.CMIP, deviceIP, req.Community); err != nil {
			writeJSONErrorLoc(w, http.StatusInternalServerError, L(appliedPrefix+"SNMP community QubeSight'a kaydedilemedi", appliedPrefixEN+"SNMP community could not be saved to QubeSight"))
			return
		}
		existing, loadErr := gm.getGuardiumSNMPv3Config(ctx, req.CMIP, deviceIP)
		if loadErr != nil {
			writeJSONErrorLoc(w, http.StatusInternalServerError, L("Eski SNMPv3 sorgu ayarı okunamadı", "The previous SNMPv3 query setting could not be read"))
			return
		}
		if existing != nil && existing.State != "inactive" {
			existing.State = "inactive"
			if err := gm.saveGuardiumSNMPv3Config(ctx, req.CMIP, deviceIP, existing); err != nil {
				writeJSONErrorLoc(w, http.StatusInternalServerError, L("v2c okuması doğrulandı; eski v3 sorgu ayarı devre dışı bırakılamadı", "the v2c read was verified; the previous v3 query setting could not be disabled"))
				return
			}
		}
	}
	if err := gm.persistGuardiumSNMPSamples(ctx, []GuardiumSNMPSample{sample}); err != nil {
		writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix(appliedPrefix+"SNMP örneği kaydedilemedi: ", appliedPrefixEN+"SNMP sample could not be saved: ", err))
		return
	}
	auditDetails := snmpSettingsAuditDetails(req, deviceIP, deviceHost, unitType)
	auditDetails["get_verified"] = sample.Status == "up"
	auditSeverity := ""
	if req.ApplyToDevice {
		auditSeverity = "medium" // the device's SNMP agent setting was changed via the CLI
	}
	auditGuardiumHealthChange(r, "guardium_snmp_settings", "success", auditSeverity, http.StatusOK, "guardium_device", deviceIP, auditDetails)
	w.Header().Set("Content-Type", "application/json")
	message := L(snmpConfigResultMessage(sample), snmpConfigResultMessageEN(sample))
	if req.Version == "v3" {
		message = L("SNMPv3 GET doğrulandı; cihazın kullanıcı bilgileri QubeSight sorgusu için şifreli kaydedildi.",
			"SNMPv3 GET verified; the device's user credentials were saved encrypted for QubeSight polling.")
	}
	if req.ApplyToDevice {
		message = L("Seçilen Guardium cihazının SNMP agent ayarı CLI ile güncellendi; QubeSight GET doğrulandı ve cihaz ayarı şifreli kaydedildi.",
			"The SNMP agent setting of the selected Guardium appliance was updated via CLI; the QubeSight GET was verified and the device setting was saved encrypted.")
		if sample.Status != "up" {
			message = L("SNMP GET ayarları Guardium CLI ile uygulandı ve QubeSight'a kaydedildi; ancak cihazdan SNMP GET yanıtı alınamadı. "+snmpGETFailureMessage(req.Version, sample.Error),
				"The SNMP GET settings were applied via Guardium CLI and saved to QubeSight, but no SNMP GET response was received from the device. "+snmpGETFailureMessageEN(req.Version, sample.Error))
			if warning := sample.Details["warning"]; warning != "" {
				message.TR += ". " + warning
				message.EN += ". " + warning
			}
		}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"status": sample.Status, "version": req.Version, "applied_to_device": req.ApplyToDevice, "get_verified": sample.Status == "up", "device": sample,
		"message": message.TR, "message_en": message.EN})
}

// snmpSettingsAuditDetails is the self-audit detail of an SNMP setting change. The community and SNMPv3 passwords are never included.
func snmpSettingsAuditDetails(req guardiumSNMPCommunityRequest, deviceIP, deviceHost, unitType string) map[string]any {
	return map[string]any{"cm_ip": req.CMIP, "device_ip": deviceIP, "device_host": deviceHost, "unit_type": unitType, "version": req.Version,
		"applied_to_device": req.ApplyToDevice, "use_saved_profile": req.UseSavedProfile}
}

func (gm *GuardiumManager) guardiumSNMPDeviceSettingsHandler(w http.ResponseWriter, r *http.Request) {
	cmIP, deviceIP := strings.TrimSpace(r.URL.Query().Get("cm_ip")), strings.TrimSpace(r.URL.Query().Get("ip"))
	if cmIP == "" || deviceIP == "" || net.ParseIP(deviceIP) == nil {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("Central Manager ve cihaz IP adresi gerekli", "Central Manager and device IP address are required"))
		return
	}
	setting, err := gm.getHealthSettings(r.Context(), cmIP)
	if err != nil || setting == nil || setting.APITokenEnc == "" {
		writeJSONErrorLoc(w, http.StatusNotFound, L("Guardium entegrasyonu bulunamadı", "Guardium integration not found"))
		return
	}
	if err := gm.ensureGuardiumSNMPHistoryTable(r.Context()); err != nil {
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, L("SNMP ayar deposu hazırlanamadı", "SNMP settings store could not be prepared"))
		return
	}
	config, err := gm.getGuardiumSNMPv3Config(r.Context(), cmIP, deviceIP)
	if err != nil {
		writeJSONErrorLoc(w, http.StatusInternalServerError, L("Cihaz SNMP ayarı okunamadı", "Device SNMP setting could not be read"))
		return
	}
	response := map[string]any{"cm_ip": cmIP, "ip": deviceIP, "version": "v2c", "community_default": guardiumSNMPCommunity}
	if config != nil && config.State == "active" {
		response["version"] = "v3"
		response["username"] = config.Username
		response["auth_proto"] = config.AuthProto
		response["priv_proto"] = config.PrivProto
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(response)
}

func snmpGETFailureMessage(version, detail string) string {
	if strings.Contains(strings.ToLower(detail), "timeout") {
		return fmt.Sprintf("SNMP %s GET doğrulanamadı: cihaz UDP/161 isteğine yanıt vermedi (%s). Agent erişimi, ağ yolu veya GET kimlik bilgileri kontrol edilmeli. Canlı Akış trap ayarları GET hesabını yapılandırmaz", version, detail)
	}
	return fmt.Sprintf("SNMP %s ile cihazdan veri okunamadı: %s. Cihazın agent sürümü ve GET kimlik bilgileri eşleşmeli; trap alıcı bilgileri ayrıdır", version, detail)
}

// snmpGETFailureMessageEN is the English of snmpGETFailureMessage.
func snmpGETFailureMessageEN(version, detail string) string {
	if strings.Contains(strings.ToLower(detail), "timeout") {
		return fmt.Sprintf("SNMP %s GET could not be verified: the device did not answer the UDP/161 request (%s). Check agent access, the network path or the GET credentials. Live Stream trap settings do not configure the GET account", version, detail)
	}
	return fmt.Sprintf("Could not read data from the device with SNMP %s: %s. The device agent version and the GET credentials must match; trap receiver settings are separate", version, detail)
}

// snmpConfigResultMessageEN is the English of snmpConfigResultMessage.
func snmpConfigResultMessageEN(sample GuardiumSNMPSample) string {
	if sample.Status == "up" {
		return "SNMP community verified and saved in QubeSight for this device only."
	}
	return "Could not read data from the device with the SNMP community: " + sample.Error
}

func snmpConfigResultMessage(sample GuardiumSNMPSample) string {
	if sample.Status == "up" {
		return "SNMP community doğrulandı ve yalnız bu cihaz için QubeSight'ta kaydedildi."
	}
	return "SNMP community ile cihazdan veri okunamadı: " + sample.Error
}

func (gm *GuardiumManager) resolveGuardiumSNMPDevice(ctx context.Context, req guardiumSNMPCommunityRequest, token string) (string, string, string, error) {
	if strings.EqualFold(req.IP, req.CMIP) || strings.EqualFold(req.Host, req.CMIP) {
		return req.CMIP, req.CMIP, "Central Manager", nil
	}
	data, status, err := gm.callHealthREST(ctx, req.CMIP, token, "/restAPI/managed_units?verbose=1", http.MethodGet, nil)
	if err != nil || status >= http.StatusBadRequest {
		return "", "", "", fmt.Errorf("cihazın bu Central Manager'a bağlı olduğu doğrulanamadı")
	}
	for _, row := range parseManagedUnitRows(data) {
		host := managedUnitString(row, "Unit Host", "Host", "Name")
		ip := managedUnitString(row, "IP", "Unit IP")
		if !strings.EqualFold(req.IP, ip) && !strings.EqualFold(req.Host, host) && !strings.EqualFold(req.Host, ip) && !strings.EqualFold(req.IP, host) {
			continue
		}
		address := ip
		if address == "" {
			address = host
		}
		if net.ParseIP(address) == nil {
			resolved, resolveErr := net.LookupIP(address)
			if resolveErr != nil || len(resolved) == 0 {
				return "", "", "", fmt.Errorf("Guardium cihaz adresi çözümlenemedi")
			}
			address = resolved[0].String()
		}
		unitType := managedUnitString(row, "Type", "Unit Type")
		return address, host, unitType, nil
	}
	return "", "", "", fmt.Errorf("cihaz bu Central Manager'ın managed_units listesinde yok")
}

func (gm *GuardiumManager) getGuardiumSNMPCommunity(ctx context.Context, cmIP, ip string) (string, error) {
	if gm.snmpCommunityLoad != nil {
		return gm.snmpCommunityLoad(ctx, cmIP, ip)
	}
	pg := gm.getDB()
	if pg == nil {
		return "", nil
	}
	var encrypted string
	err := pg.QueryRowContext(ctx, `SELECT community_enc FROM guardium_snmp_device_communities WHERE cm_ip = $1 AND ip = $2`, cmIP, ip).Scan(&encrypted)
	if err != nil || encrypted == "" {
		return "", nil
	}
	return decryptPassword(encrypted)
}

func (gm *GuardiumManager) saveGuardiumSNMPCommunity(ctx context.Context, cmIP, ip, community string) error {
	if gm.snmpCommunitySave != nil {
		return gm.snmpCommunitySave(ctx, cmIP, ip, community)
	}
	encrypted, err := encryptPassword(community)
	if err != nil {
		return err
	}
	pg := gm.getDB()
	if pg == nil {
		return errNoConfigDB
	}
	_, err = pg.ExecContext(ctx, `INSERT INTO guardium_snmp_device_communities (cm_ip, ip, community_enc, updated_at) VALUES ($1, $2, $3, NOW())
		ON CONFLICT (cm_ip, ip) DO UPDATE SET community_enc = EXCLUDED.community_enc, updated_at = NOW()`, cmIP, ip, encrypted)
	return err
}

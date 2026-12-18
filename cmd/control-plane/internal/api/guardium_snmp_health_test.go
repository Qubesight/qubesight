// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gosnmp/gosnmp"
	_ "github.com/lib/pq"
	"github.com/qubesight/control-plane/internal/db"
)

func TestGuardiumSNMPCounterDeltaHandlesCounter32WrapAndCounterReset(t *testing.T) {
	if got := deltaCounter(4, math.MaxUint32-3); got != 8 {
		t.Fatalf("32-bit wrap delta=%d, want 8", got)
	}
	if got := deltaCounter(200, 150); got != 50 {
		t.Fatalf("monotonic delta=%d, want 50", got)
	}
	if got := deltaCounter(100, 150); got != 100 {
		t.Fatalf("counter reset delta=%d, want current counter 100", got)
	}
	if got := deltaCounter(10, uint64(math.MaxUint32)+100); got != 10 {
		t.Fatalf("counter reset delta=%d, want current counter 10", got)
	}
}

func TestGuardiumSNMPCommunityValidationAndMessage(t *testing.T) {
	for _, community := range []string{"guardiumsnmp", "QubeSight_2", "site-community.1"} {
		if !validSNMPCommunity.MatchString(community) {
			t.Errorf("valid SNMP community rejected: %q", community)
		}
	}
	for _, community := range []string{"", "has space", "shell;command", "way-too-long-community-name-value"} {
		if validSNMPCommunity.MatchString(community) {
			t.Errorf("invalid SNMP community accepted: %q", community)
		}
	}
	got := snmpConfigResultMessage(GuardiumSNMPSample{Status: "down", Error: "timeout"})
	if !strings.Contains(got, "okunamadı") || !strings.Contains(got, "timeout") {
		t.Fatalf("community timeout must report a failed read: %q", got)
	}
}

func TestSNMPGETTimeoutMessageSeparatesTrapFromQuery(t *testing.T) {
	message := snmpGETFailureMessage("v3", "SNMP GET başarısız: request timeout (after 0 retries)")
	for _, part := range []string{"UDP/161", "ağ yolu", "trap ayarları GET hesabını yapılandırmaz"} {
		if !strings.Contains(strings.ToLower(message), strings.ToLower(part)) {
			t.Fatalf("GET timeout detail missing %q: %s", part, message)
		}
	}
}

func TestGuardiumSNMPv3ProtocolsFollowDeviceConfig(t *testing.T) {
	tests := []struct {
		config   guardiumSNMPv3Config
		wantAuth gosnmp.SnmpV3AuthProtocol
		wantPriv gosnmp.SnmpV3PrivProtocol
	}{
		{guardiumSNMPv3Config{AuthProto: "MD5", PrivProto: "AES"}, gosnmp.MD5, gosnmp.AES},
		{guardiumSNMPv3Config{AuthProto: "SHA", PrivProto: "DES"}, gosnmp.SHA, gosnmp.DES},
		{guardiumSNMPv3Config{}, gosnmp.SHA, gosnmp.AES},
	}
	for _, tc := range tests {
		auth, priv, err := guardiumSNMPv3Protocols(&tc.config)
		if err != nil || auth != tc.wantAuth || priv != tc.wantPriv {
			t.Fatalf("protocols for %+v = %v/%v, %v", tc.config, auth, priv, err)
		}
	}
	if _, _, err := guardiumSNMPv3Protocols(&guardiumSNMPv3Config{AuthProto: "BAD", PrivProto: "AES"}); err == nil {
		t.Fatal("unsupported auth protocol accepted")
	}
}

func TestGuardiumSNMPCLIFieldRecognizesExistingAndNullUser(t *testing.T) {
	for _, tc := range []struct {
		output string
		want   string
	}{
		{"SNMP v3 user:\tqubesight\r\n\tauthentication protocol:\tSHA\r\nok\r\n", "qubesight"},
		{"SNMP v3 user:\tNULL\r\nok\r\n", "NULL"},
		{"SNMP v3 user is not set\r\nok\r\n", ""},
	} {
		if got := guardiumSNMPCLIField(tc.output, "SNMP v3 user"); got != tc.want {
			t.Fatalf("SNMP user field = %q, want %q", got, tc.want)
		}
	}
}

func TestGuardiumSNMPLegacyResetCannotChangeAppliance(t *testing.T) {
	gm := NewGuardiumManager(nil)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/guardium/health/snmp/community", strings.NewReader(`{"cm_ip":"192.0.2.1","ip":"192.0.2.1","reset":true}`))
	w := httptest.NewRecorder()
	gm.GuardiumSNMPCommunityHandler(w, req)
	if w.Code != http.StatusConflict {
		t.Fatalf("legacy reset returned HTTP %d: %s", w.Code, w.Body.String())
	}
	var response struct {
		Error string `json:"error"`
	}
	if err := json.NewDecoder(w.Body).Decode(&response); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(response.Error, "Eski reset") {
		t.Fatalf("unexpected legacy reset response: %#v", response)
	}
}

func TestGuardiumSNMPv3RequiresExistingUserCredentials(t *testing.T) {
	gm := NewGuardiumManager(nil)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/guardium/health/snmp/community", strings.NewReader(`{"cm_ip":"192.0.2.1","ip":"192.0.2.1","version":"v3","v3_username":"qubesight"}`))
	w := httptest.NewRecorder()
	gm.GuardiumSNMPCommunityHandler(w, req)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "Auth") {
		t.Fatalf("missing v3 credentials returned HTTP %d: %s", w.Code, w.Body.String())
	}
}

func TestGuardiumSNMPProfileRejectsGuardiumInvalidAuthLength(t *testing.T) {
	req := GuardiumSMTPSettings{SnmpVersion: "v3", SnmpV3User: "qubesight", SnmpV3AuthPass: "fifteen-char-pw", SnmpV3PrivPass: "guardium"}
	if err := validateGuardiumSNMPProfile(req, GuardiumSMTPSettings{}); err == nil || !strings.Contains(err.Error(), "8–12") {
		t.Fatalf("invalid Guardium SNMPv3 Auth length accepted: %v", err)
	}
}

func TestGuardiumSNMPLiveAppliance(t *testing.T) {
	host := os.Getenv("GUARDIUM_SNMP_TEST_HOST")
	if host == "" {
		t.Skip("GUARDIUM_SNMP_TEST_HOST ayarlanmadı")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	manager := NewGuardiumManager(nil)
	sample := manager.pollGuardiumSNMPTarget(ctx, guardiumSNMPTarget{CMIP: host, Host: host, IP: host, UnitType: "live-test"})
	if sample.Status != "up" {
		t.Fatalf("SNMP status=%q error=%q", sample.Status, sample.Error)
	}
	for _, metric := range []string{"root_disk_free_kb", "memory_total_bytes", "open_sessions"} {
		if _, ok := sample.Metrics[metric]; !ok {
			t.Errorf("live sample is missing %s: %#v", metric, sample.Metrics)
		}
	}
}

func TestGuardiumSNMPHistoryLiveClickHouse(t *testing.T) {
	addr := os.Getenv("QUBESIGHT_TEST_CLICKHOUSE_ADDR")
	if addr == "" {
		t.Skip("QUBESIGHT_TEST_CLICKHOUSE_ADDR ayarlanmadı")
	}
	// Looks at real Guardium SNMP samples in the lab (192.0.2.134/135): runs only against the lab ClickHouse.
	if os.Getenv("QUBESIGHT_TEST_LAB_GUARDIUM") != "1" {
		t.Skip("lab Guardium SNMP geçmişi gerekir (QUBESIGHT_TEST_LAB_GUARDIUM=1)")
	}
	// There is no default ClickHouse password in product code: the test server's password is given explicitly.
	t.Setenv("CLICKHOUSE_PASSWORD", os.Getenv("QUBESIGHT_TEST_CLICKHOUSE_PASSWORD"))
	repo, err := db.NewClickHouseRepo(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var samples uint64
	if err := repo.Conn.QueryRow(ctx, `SELECT count() FROM guardium_snmp_health_history WHERE ip IN ('192.0.2.134', '192.0.2.135')`).Scan(&samples); err != nil {
		t.Fatal(err)
	}
	if samples == 0 {
		t.Fatal("live SNMP samples for .134/.135 were not persisted")
	}
}

func TestGuardiumSNMPLiveCLIReadQueryCommunity(t *testing.T) {
	host := os.Getenv("GUARDIUM_SNMP_CLI_TEST_HOST")
	dsn := os.Getenv("QUBESIGHT_TEST_POSTGRES_DSN")
	if host == "" || dsn == "" {
		t.Skip("GUARDIUM_SNMP_CLI_TEST_HOST ve QUBESIGHT_TEST_POSTGRES_DSN gerekli")
	}
	store, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal("PostgreSQL test bağlantısı açılamadı")
	}
	defer store.Close()
	manager := NewGuardiumManager(nil)
	manager.DB = store
	setting, err := manager.getFullSettingsRowByIP(context.Background(), host)
	if err != nil {
		t.Fatal("Guardium CLI ayarları bulunamadı")
	}
	password, err := decryptPassword(setting.CliPasswordEnc)
	if err != nil || password == "" {
		t.Fatal("Guardium CLI parolası çözülemedi")
	}
	started := time.Now()
	versionOutput, versionErr := manager.ExecuteSSHCommand(host, setting.CliUsername, password, "show system snmp version")
	version := "unknown"
	if versionErr == nil {
		lowerVersion := strings.ToLower(versionOutput)
		if strings.Contains(lowerVersion, "v2c") {
			version = "v2c"
		} else if strings.Contains(lowerVersion, "v3") {
			version = "v3"
		}
	}
	t.Logf("Guardium SNMP version CLI check: %s", version)
	if version == "v2c" {
		output, err := manager.ExecuteSSHCommand(host, setting.CliUsername, password, "show system snmp query community")
		if err != nil || !strings.Contains(strings.ToLower(output), guardiumSNMPCommunity) {
			lower := strings.ToLower(output)
			t.Fatalf("read-only Guardium CLI query failed (elapsed=%s, ssh_error=%t, output_bytes=%d, has_snmp=%t, has_denied=%t, has_default=%t, has_ok=%t, has_error=%t)", time.Since(started).Round(time.Millisecond), err != nil, len(output), strings.Contains(lower, "snmp"), strings.Contains(lower, "denied"), strings.Contains(lower, guardiumSNMPCommunity), strings.Contains(lower, "ok"), strings.Contains(lower, "error"))
		}
	}
	userOutput, userErr := manager.ExecuteSSHCommand(host, setting.CliUsername, password, "show system snmp user")
	if userErr == nil {
		user := guardiumSNMPCLIField(userOutput, "SNMP v3 user")
		t.Logf("Guardium SNMP user configured: %t", user != "" && !strings.EqualFold(user, "NULL"))
	}
	t.Log("Guardium CLI read-only check passed; SNMPv3 provisioning requires a fresh CLI password through the API")
}

func TestGuardiumSNMPProfileLengthsLive(t *testing.T) {
	addr := os.Getenv("QUBESIGHT_TEST_CLICKHOUSE_ADDR")
	if addr == "" {
		t.Skip("QUBESIGHT_TEST_CLICKHOUSE_ADDR gerekli")
	}
	repo, err := db.NewClickHouseRepo(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Conn.Close()
	settings, err := NewGuardiumManager(repo).GetSMTPSettingsWithDecryptedPasswords(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("SNMP profile version=%s auth_proto=%s auth_len=%d priv_proto=%s priv_len=%d", settings.SnmpVersion, settings.SnmpV3AuthProto, len(settings.SnmpV3AuthPass), settings.SnmpV3PrivProto, len(settings.SnmpV3PrivPass))
	if dsn := os.Getenv("QUBESIGHT_TEST_POSTGRES_DSN"); dsn != "" {
		store, err := sql.Open("postgres", dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		postgresManager := NewGuardiumManager(repo)
		postgresManager.DB = store
		pgSettings, err := postgresManager.GetSMTPSettingsWithDecryptedPasswords(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("PostgreSQL-backed profile version=%s auth_len=%d priv_len=%d", pgSettings.SnmpVersion, len(pgSettings.SnmpV3AuthPass), len(pgSettings.SnmpV3PrivPass))
	}
}

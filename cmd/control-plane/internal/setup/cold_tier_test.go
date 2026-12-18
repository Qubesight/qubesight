// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/coldtier"
)

func coldPlan(t *testing.T, mode DeploymentMode, cold ColdTierSpec) (*DetailedSetupPlan, error) {
	t.Helper()
	p := DefaultDetailedSetupPlan()
	p.AdminPassword = "Str0ng!Passw0rd"
	p.DeploymentMode = mode
	if mode == DeploymentDistributed {
		p.Hosts = []HostSpec{{ID: "cp", IPAddress: "10.0.0.1", Roles: []string{"control-plane", "clickhouse"}}, {ID: "w", IPAddress: "10.0.0.2", Roles: []string{"worker"}}}
	}
	p.ColdTier = cold
	return p, p.Normalize()
}

func TestPlanNormalizesColdTier(t *testing.T) {
	p, err := coldPlan(t, DeploymentSingleHost, ColdTierSpec{Endpoint: "ignored:1", AccessKey: "x", SecretKey: "ignored-secret"})
	if err != nil {
		t.Fatal(err)
	}
	if want := (ColdTierSpec{Mode: ColdModeLocal, HotDays: 365, HotMode: "disk", HotDiskPercent: 85, BackupLockDays: 30, ColdYears: 5, Bucket: "qubesight-worm"}); p.ColdTier != want {
		t.Fatalf("tek host varsayılanı yerel MinIO olmalı (adres/anahtar yığından gelir): %+v", p.ColdTier)
	}
	if p, err = coldPlan(t, DeploymentDistributed, ColdTierSpec{}); err != nil || p.ColdTier.Mode != ColdModeOff {
		t.Fatalf("dağıtık kurulumda varsayılan kapalı: %+v %v", p.ColdTier, err)
	}
	if _, err = coldPlan(t, DeploymentDistributed, ColdTierSpec{Mode: "local"}); err == nil {
		t.Fatal("dağıtık kurulumda yerel MinIO reddedilmeli")
	}
	p, err = coldPlan(t, DeploymentSingleHost, ColdTierSpec{Mode: " External ", HotDays: 14, ColdYears: 7, Endpoint: "https://worm.example.local:9100/", AccessKey: " qs-writer ", SecretKey: "Ext-Secret/0123+="})
	if err != nil {
		t.Fatal(err)
	}
	if want := (ColdTierSpec{Mode: ColdModeExternal, HotDays: 14, HotMode: "disk", HotDiskPercent: 85, BackupLockDays: 30, ColdYears: 7, Endpoint: "worm.example.local:9100", Secure: true, Bucket: "qubesight-worm", AccessKey: "qs-writer", SecretKey: "Ext-Secret/0123+="}); p.ColdTier != want {
		t.Fatalf("harici depo normalleştirmesi: %+v", p.ColdTier)
	}
	ext := func(mod func(*ColdTierSpec)) ColdTierSpec {
		c := ColdTierSpec{Mode: ColdModeExternal, Endpoint: "10.0.0.9:9100", AccessKey: "qs-writer", SecretKey: "Ext-Secret-0123"}
		mod(&c)
		return c
	}
	for name, c := range map[string]ColdTierSpec{
		"bilinmeyen kip":      {Mode: "cloud"},
		"sıcak gün az":        {HotDays: 6},
		"sıcak gün çok":       {HotDays: 3651},
		"yıl çok":             {ColdYears: 31},
		"yıl negatif":         {ColdYears: -1},
		"bucket":              {Bucket: "Bad_Bucket"},
		"alt çizgili adres":   ext(func(c *ColdTierSpec) { c.Endpoint = "qubesight_minio:9000" }),
		"portsuz adres":       ext(func(c *ColdTierSpec) { c.Endpoint = "10.0.0.9" }),
		"geçersiz port":       ext(func(c *ColdTierSpec) { c.Endpoint = "10.0.0.9:70000" }),
		"boşluklu erişim":     ext(func(c *ColdTierSpec) { c.AccessKey = "a b" }),
		"kısa gizli anahtar":  ext(func(c *ColdTierSpec) { c.SecretKey = "kisa" }),
		"$ içeren gizli":      ext(func(c *ColdTierSpec) { c.SecretKey = "Gizli$Anahtar123" }),
		"gizli anahtar eksik": ext(func(c *ColdTierSpec) { c.SecretKey = "" }),
		"erişim anahtarı yok": ext(func(c *ColdTierSpec) { c.AccessKey = "" }),
		"adres yok":           ext(func(c *ColdTierSpec) { c.Endpoint = "" }),
	} {
		if _, err := coldPlan(t, DeploymentSingleHost, c); err == nil {
			t.Errorf("%s: reddedilmeliydi (%+v)", name, c)
		}
	}
}

func TestColdTierSecretStaysOutOfDigestAndPreview(t *testing.T) {
	secret := "Ext-Secret-0123456789"
	p, err := coldPlan(t, DeploymentSingleHost, ColdTierSpec{Mode: ColdModeExternal, Endpoint: "10.0.0.9:9100", AccessKey: "qs-writer", SecretKey: secret})
	if err != nil {
		t.Fatal(err)
	}
	canonical, err := p.CanonicalBytes()
	if err != nil || strings.Contains(string(canonical), secret) {
		t.Fatalf("plan özeti gizli anahtarı içermemeli: %v", err)
	}
	other := p.Clone()
	other.ColdTier.SecretKey = "Baska-Gizli-0123456789"
	if again, _ := other.CanonicalBytes(); string(again) != string(canonical) {
		t.Fatal("gizli anahtar plan özetini değiştirmemeli")
	}
	preview := p.SanitizedPreview()
	cold, _ := preview["cold_tier"].(map[string]interface{})
	if cold["has_secret_key"] != true || cold["mode"] != ColdModeExternal || cold["endpoint"] != "10.0.0.9:9100" {
		t.Fatalf("önizleme: %v", cold)
	}
	for _, v := range cold {
		if s, ok := v.(string); ok && strings.Contains(s, secret) {
			t.Fatal("önizleme gizli anahtarı göstermemeli")
		}
	}
	p.ZeroizeCredentials()
	if p.ColdTier.SecretKey != "" {
		t.Fatal("gizli anahtar iş bitince silinmeli")
	}
}

// What is written to .env must match exactly the contract the control-plane reads (internal/coldtier.FromEnv + Validate).
func coldEnvContract(t *testing.T, env map[string]string) coldtier.Config {
	t.Helper()
	cfg, ok := coldtier.FromEnv(func(k string) string { return env[k] })
	if !ok {
		t.Fatal("QUBESIGHT_COLD_MODE yazılmamış")
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("control-plane bu ayarı reddeder: %v (%+v)", err, cfg)
	}
	return cfg
}

func TestRenderStackEnvColdTier(t *testing.T) {
	render := func(cold ColdTierSpec, existing map[string]string) (map[string]string, error) {
		rerun := cold.Mode == ColdModeExternal && cold.SecretKey == ""
		if rerun {
			cold.SecretKey = "gecici-0123456789" // Normalize requires a secret key; it is then deleted (as the server deletes it at the end of the job)
		}
		p, err := coldPlan(t, DeploymentSingleHost, cold)
		if err != nil {
			t.Fatal(err)
		}
		if rerun {
			p.ColdTier.SecretKey = ""
		}
		out, err := RenderStackEnv(StackEnvParams{Plan: p, SecretsDir: "/opt/qs/secrets", HostDir: "/opt/qs", PublicHost: "10.1.2.3", Existing: existing, Random: deterministicRandom()})
		if err != nil {
			return nil, err
		}
		return ParseEnvFile([]byte(out)), nil
	}

	// Hot-data disk mode and the lock duration of the settings backup: written under the names the control-plane reads.
	disk, err := render(ColdTierSpec{Mode: ColdModeLocal, HotMode: "disk", HotDiskPercent: 88, BackupLockDays: 45}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if c := coldEnvContract(t, disk); c.HotMode != coldtier.HotModeDisk || c.HotDiskPercent != 88 {
		t.Fatalf("disk kipi aktarılmalı: %+v", c)
	}
	if disk["QUBESIGHT_BACKUP_METHOD"] != "minio" || disk["QUBESIGHT_BACKUP_LOCK_DAYS"] != "45" {
		t.Fatalf("ayar yedeği kilitli depoya, verilen kilit süresiyle: %q %q", disk["QUBESIGHT_BACKUP_METHOD"], disk["QUBESIGHT_BACKUP_LOCK_DAYS"])
	}
	env, err := render(ColdTierSpec{Mode: ColdModeLocal, HotDays: 45, ColdYears: 3, Bucket: "qs-arsiv"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(env["MINIO_ROOT_USER"], "qsminio") || len(env["MINIO_ROOT_PASSWORD"]) != 32 {
		t.Fatalf("MinIO kök kimliği rastgele üretilmeli: %q", env["MINIO_ROOT_USER"])
	}
	if env["QUBESIGHT_COLD_S3_ACCESS_KEY"] != env["MINIO_ROOT_USER"] || env["QUBESIGHT_COLD_S3_SECRET_KEY"] != env["MINIO_ROOT_PASSWORD"] {
		t.Fatal("yerel kipte soğuk depo anahtarları MinIO kök kimliğidir")
	}
	if env["COMPOSE_PROFILES"] != "restore,updater,minio" || strings.Contains(env["TOPOLOGY_OPTIONAL_NODES"], "minio-s3") {
		t.Fatalf("yerel kip MinIO profilini açmalı: profiles=%q optional=%q", env["COMPOSE_PROFILES"], env["TOPOLOGY_OPTIONAL_NODES"])
	}
	if env["CLICKHOUSE_STORAGE_CONFIG"] != "./pipeline/clickhouse/storage.local.xml" {
		t.Fatal("soğuk depo ClickHouse'un S3 katmanını açmamalı")
	}
	cfg := coldEnvContract(t, env)
	if cfg.Mode != coldtier.ModeLocal || cfg.Endpoint != "minio:9000" || cfg.Secure || cfg.HotDays != 45 || cfg.ColdYears != 3 || cfg.Bucket != "qs-arsiv" {
		t.Fatalf("sözleşme: %+v", cfg)
	}

	// An existing MinIO (password present, username not written: the compose default) keeps its username; the profile is not duplicated.
	env, err = render(ColdTierSpec{Mode: ColdModeLocal}, map[string]string{"MINIO_ROOT_PASSWORD": "eskiparola0123456789", "COMPOSE_PROFILES": "minio,restore"})
	if err != nil {
		t.Fatal(err)
	}
	if env["MINIO_ROOT_USER"] != "qubesight" || env["QUBESIGHT_COLD_S3_SECRET_KEY"] != "eskiparola0123456789" || env["COMPOSE_PROFILES"] != "minio,restore" {
		t.Fatalf("var olan MinIO: user=%q profiles=%q", env["MINIO_ROOT_USER"], env["COMPOSE_PROFILES"])
	}

	secret := "Ext-Secret/0123+="
	env, err = render(ColdTierSpec{Mode: ColdModeExternal, Endpoint: "https://10.0.0.9:9100", AccessKey: "qs-writer", SecretKey: secret, Bucket: "qs-worm"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(env["COMPOSE_PROFILES"], "minio") {
		t.Fatal("harici depo MinIO profilini açmamalı")
	}
	cfg = coldEnvContract(t, env)
	if cfg.Mode != coldtier.ModeExternal || cfg.Endpoint != "10.0.0.9:9100" || !cfg.Secure || cfg.AccessKey != "qs-writer" || cfg.SecretKey != secret || cfg.Bucket != "qs-worm" {
		t.Fatalf("sözleşme: %+v", cfg)
	}
	// If no secret key is entered on a re-run, the saved external store key is kept; error if there is no saved external store.
	kept, err := render(ColdTierSpec{Mode: ColdModeExternal, Endpoint: "10.0.0.9:9100", AccessKey: "qs-writer"}, env)
	if err != nil || kept["QUBESIGHT_COLD_S3_SECRET_KEY"] != secret {
		t.Fatalf("kayıtlı gizli anahtar korunmalı: %v", err)
	}
	if _, err := render(ColdTierSpec{Mode: ColdModeExternal, Endpoint: "10.0.0.9:9100", AccessKey: "qs-writer"}, map[string]string{"QUBESIGHT_COLD_MODE": "local", "QUBESIGHT_COLD_S3_SECRET_KEY": "minio-root"}); err == nil {
		t.Fatal("yerelden harici depoya geçerken gizli anahtar zorunlu (MinIO kök parolası harici depoya verilmemeli)")
	}

	env, err = render(ColdTierSpec{Mode: ColdModeOff, HotDays: 60}, map[string]string{"COMPOSE_PROFILES": "restore"})
	if err != nil {
		t.Fatal(err)
	}
	if env["QUBESIGHT_COLD_MODE"] != "off" || env["QUBESIGHT_HOT_DAYS"] != "60" || env["COMPOSE_PROFILES"] != "restore" {
		t.Fatalf("kapalı kip: %v", env)
	}
	if cfg := coldEnvContract(t, env); cfg.Enabled() {
		t.Fatal("kapalı kip etkin sayılmamalı")
	}
}

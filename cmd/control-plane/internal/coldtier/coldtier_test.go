// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package coldtier

import (
	"testing"
	"time"
)

func TestValidate(t *testing.T) {
	ok := Config{Mode: ModeExternal, HotDays: 30, ColdYears: 5, Endpoint: "192.0.2.183:9400", Bucket: "qubesight-worm", AccessKey: "a", SecretKey: "s", LiveFinalizeHours: 36}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, mut := range map[string]func(*Config){
		"kip":             func(c *Config) { c.Mode = "cloud" },
		"sıcak az":        func(c *Config) { c.HotDays = 3 },
		"soğuk fazla":     func(c *Config) { c.ColdYears = 31 },
		"adres":           func(c *Config) { c.Endpoint = "minio" },
		"alt çizgi":       func(c *Config) { c.Endpoint = "qubesight_minio:9000" },
		"bucket":          func(c *Config) { c.Bucket = "Big_Bucket" },
		"anahtar yok":     func(c *Config) { c.AccessKey = "" },
		"tırnak":          func(c *Config) { c.SecretKey = "a'b" },
		"kesinleşme kısa": func(c *Config) { c.LiveFinalizeHours = 2 },
		"sıcak kipi":      func(c *Config) { c.HotMode = "size" },
		"disk sınırı az":  func(c *Config) { c.HotDiskPercent = 30 },
		"disk sınırı çok": func(c *Config) { c.HotDiskPercent = 99 },
	} {
		c := ok
		mut(&c)
		if err := c.Validate(); err == nil {
			t.Errorf("%s: kabul edildi", name)
		}
	}
	off := Config{Mode: ModeOff, HotDays: 30, ColdYears: 5, LiveFinalizeHours: 36}
	if err := off.Validate(); err != nil {
		t.Fatalf("kapalı kipte depo alanları gerekmez: %v", err)
	}
}

func TestNormalizeAndFromEnv(t *testing.T) {
	c := Config{Endpoint: " http://10.0.0.5:9100/ "}.Normalize()
	if c.Endpoint != "10.0.0.5:9100" || c.Mode != ModeOff || c.HotDays != DefaultHotDays || c.ColdYears != DefaultColdYears || c.Bucket != DefaultBucket {
		t.Fatalf("%+v", c)
	}
	env := map[string]string{"QUBESIGHT_COLD_MODE": "local", "QUBESIGHT_HOT_DAYS": "45", "QUBESIGHT_COLD_YEARS": "7", "QUBESIGHT_COLD_S3_ENDPOINT": "minio:9000",
		"QUBESIGHT_COLD_S3_ACCESS_KEY": "ak", "QUBESIGHT_COLD_S3_SECRET_KEY": "sk", "QUBESIGHT_COLD_S3_SECURE": "TRUE"}
	got, ok := FromEnv(func(k string) string { return env[k] })
	if !ok || got.Mode != ModeLocal || got.HotDays != 45 || got.ColdYears != 7 || got.Endpoint != "minio:9000" || !got.Secure || got.Bucket != DefaultBucket || got.Validate() != nil {
		t.Fatalf("%+v %v", got, got.Validate())
	}
	if got.HotMode != HotModeDays || got.HotDiskPercent != DefaultHotDiskPercent {
		t.Fatalf("sıcak kipi varsayılanı gün olmalı: %+v", got)
	}
	env["QUBESIGHT_HOT_MODE"], env["QUBESIGHT_HOT_DISK_PERCENT"] = "disk", "88"
	if got, _ := FromEnv(func(k string) string { return env[k] }); got.HotMode != HotModeDisk || got.HotDiskPercent != 88 || got.Validate() != nil {
		t.Fatalf("disk kipi kurulumdan okunmalı: %+v", got)
	}
	if _, ok := FromEnv(func(string) string { return "" }); ok {
		t.Fatal("kurulum değişkeni yokken ayar üretilmemeli")
	}
}

func TestKeysAndGlobs(t *testing.T) {
	b := time.Date(2026, 10, 22, 9, 47, 38, 0, time.UTC)
	if BlockStart(b) != time.Date(2026, 10, 22, 9, 40, 0, 0, time.UTC) {
		t.Fatal(BlockStart(b))
	}
	bs := BlockStart(b)
	if k := DataKeyPattern(bs, KindBlock); k != "activity/v1/d={_partition_id}/blk-1792662000000.parquet" {
		t.Fatal(k)
	}
	if k := DataKey("20261022", bs, KindFinal); k != "activity/v1/d=20261022/fin-1792662000000.parquet" {
		t.Fatal(k)
	}
	if k := ManifestKey(bs, KindBlock); k != "manifests/v1/2026/10/22/blk-1792662000000.json" {
		t.Fatal(k)
	}
	if k := DailyKey("20261022", 2); k != "daily/v1/d=20261022/day-2.parquet" {
		t.Fatal(k)
	}
	if k := DailyManifestKey("20261022", 1); k != "manifests/v1/daily/2026/10/22/day-1.json" {
		t.Fatal(k)
	}
	if g := BraceKeys(DailyPrefix, []string{"d=20261022"}, "/day-1.parquet"); g != "daily/v1/d=20261022/day-1.parquet" {
		t.Fatal(g)
	}
	if g := BraceKeys(DataPrefix, []string{"d=20261020/blk-1", "d=20261021/fin-2"}, ".parquet"); g != "activity/v1/{d=20261020/blk-1,d=20261021/fin-2}.parquet" {
		t.Fatal(g)
	}
	c := Config{ColdYears: 5}
	from := time.Date(2026, 10, 22, 0, 0, 0, 0, time.UTC)
	if c.BlockLock() != 30*24*time.Hour || !c.DailyRetainUntil(from).Equal(time.Date(2031, 10, 22, 0, 0, 0, 0, time.UTC)) {
		t.Fatal(c.BlockLock(), c.DailyRetainUntil(from))
	}
	c.LockDaysForTest = 1
	if c.BlockLock() != 24*time.Hour || !c.DailyRetainUntil(from).Equal(from.Add(48*time.Hour)) {
		t.Fatal("test kilidi")
	}
}

// Cloud identity (iam): no key is requested or given; only on an external store; read from the environment; lock mode GOVERNANCE can be chosen.
func TestConfigIAMAuthAndLockMode(t *testing.T) {
	env := map[string]string{"QUBESIGHT_COLD_MODE": "external", "QUBESIGHT_COLD_S3_ENDPOINT": "s3.us-east-1.amazonaws.com:443", "QUBESIGHT_COLD_S3_SECURE": "true",
		"QUBESIGHT_COLD_S3_BUCKET": "qubesight-archive-123", "QUBESIGHT_COLD_S3_AUTH": "IAM", "QUBESIGHT_COLD_S3_REGION": "eu-west-1", "QUBESIGHT_COLD_LOCK_MODE": "governance"}
	c, ok := FromEnv(func(k string) string { return env[k] })
	if !ok || !c.UsesIAM() || c.Region != "eu-west-1" || c.ObjectLockMode() != LockGovernance {
		t.Fatalf("ortamdan ayar = %+v", c)
	}
	if err := c.Validate(); err != nil {
		t.Fatalf("iam ayarı geçerli olmalı: %v", err)
	}
	withKey := c
	withKey.AccessKey = "AKIA"
	if withKey.Validate() == nil {
		t.Fatal("iam ile erişim anahtarı reddedilmeli")
	}
	local := c
	local.Mode = ModeLocal
	if local.Validate() == nil {
		t.Fatal("iam yalnız harici depoda olmalı")
	}
	bad := c
	bad.LockMode = "WEAK"
	if bad.Validate() == nil {
		t.Fatal("bilinmeyen kilit kipi reddedilmeli")
	}
	keys := Config{Mode: ModeExternal, Endpoint: "10.0.0.5:9400", Bucket: "qubesight-worm", ColdYears: 5, HotDays: 365, LiveFinalizeHours: 36}
	if keys.Validate() == nil {
		t.Fatal("anahtar kipinde erişim anahtarı zorunlu kalmalı")
	}
	if keys.ObjectLockMode() != LockCompliance {
		t.Fatal("varsayılan kilit kipi COMPLIANCE olmalı")
	}
	st, err := Open(Config{Mode: ModeExternal, Endpoint: "s3.us-east-1.amazonaws.com:443", Secure: true, Bucket: "b-1x", AccessKey: "a", SecretKey: "s"})
	if err != nil {
		t.Fatal(err)
	}
	if got := st.URL("k/x.parquet"); got != "https://s3.us-east-1.amazonaws.com/b-1x/k/x.parquet" {
		t.Fatalf("ClickHouse adresi varsayılan portsuz olmalı: %s", got)
	}
	if HostForClient("minio:9000", false) != "minio:9000" || HostForClient("h:80", false) != "h" {
		t.Fatal("HostForClient")
	}
}

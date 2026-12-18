// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package coldtier is the hot/cold tiering of activity logs: the last HotDays days in ClickHouse (hot, fast queries), all data
// in locked (Object Lock, COMPLIANCE) Parquet files on S3/MinIO (cold). Data is written twice: every 10-minute block immediately (short lock,
// BlockLockDays days) and, once the day is final, that day's blocks in a single daily file (long lock, ColdYears years). The daily file is
// at once the proof of immutability, a backup, and the query source for old data that has dropped out of the hot tier; block files are deleted when their short locks expire.
//
// Rule: nobody touches sealed (locked) data. Guardium live (SNMP/LEEF) rows are temporary: they are replaced the next day by the rows coming back from the archive;
// so they are not exported in the block they arrive in, and after LiveFinalizeHours those without a counterpart in the archive are exported as a "fin" file.
package coldtier

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/cloudcreds"
)

// Kipler.
const (
	ModeOff      = "off"      // cold tier disabled (old behavior: data only in ClickHouse, retention set in the lifecycle setting)
	ModeLocal    = "local"    // MinIO on the same server (Community): protects against the application/database admin, not against the server's root
	ModeExternal = "external" // MinIO on a separate server or the organization's Object Lock capable store (Enterprise: immutable_vault)
)

// Defaults.
const (
	DefaultHotDays           = 365
	DefaultColdYears         = 5
	DefaultBucket            = "qubesight-worm"
	BlockMinutes             = 10
	DefaultLiveFinalizeHours = 36
	HotModeDays              = "days"
	HotModeDisk              = "disk"
	DefaultHotDiskPercent    = 85
	// ExportLag: a block is exported this long after it closes (so the worker's last packets get written).
	ExportLag = 2 * time.Minute
	// BlockLockDays: the lock on the 10-minute block files (the bucket's default lock). If the lock would expire before the day is merged it is extended; once merged and
	// the daily file's long lock is set, the block files are deleted.
	BlockLockDays = 30
)

// Config is the cold tier setting (PostgreSQL system_settings 'cold_tier'; secret key encrypted).
type Config struct {
	Mode    string `json:"mode"`     // off | local | external
	HotDays int    `json:"hot_days"` // days to keep in ClickHouse (at least 7; HotMode=days)
	// HotMode: the limit of hot data. days: the last HotDays days; disk: until the ClickHouse disk reaches HotDiskPercent fullness (the oldest months drop out of hot in order,
	// provided they have been exported to the locked store and verified; they remain in cold).
	HotMode        string `json:"hot_mode"`
	HotDiskPercent int    `json:"hot_disk_percent"`
	ColdYears      int    `json:"cold_years"` // lock duration = cold retention period (years)
	Endpoint       string `json:"endpoint"`   // host:port (e.g. 192.0.2.183:9400)
	Secure         bool   `json:"secure"`     // https
	Bucket         string `json:"bucket"`     // kilitli bucket
	Region         string `json:"region"`     // us-east-1 if empty
	AccessKey      string `json:"access_key"` // access key (not secret)
	SecretKey      string `json:"secret_key,omitempty"`
	// Auth: how the store is accessed. Empty: static access key (MinIO, the organization's S3). "iam": cloud identity (AWS: the server's role, IMDSv2;
	// no key is stored, ClickHouse uses the same role). The AWS Marketplace installation uses this.
	Auth string `json:"auth,omitempty"`
	// LockMode: object lock mode. Empty or COMPLIANCE (default: until the lock expires nobody can delete, including the account owner). GOVERNANCE is only
	// for trial/evaluation: an identity with the s3:BypassGovernanceRetention permission can delete (the product's role does not have this permission).
	LockMode  string `json:"lock_mode,omitempty"`
	SecretEnc string `json:"secret_enc,omitempty"` // encrypted secret key (at rest only)
	// Placement: where the product's own managed archive lives. Empty: the placement that ships with the server (local MinIO, vault, or the organization's S3); "witness": MinIO on the witness node
	// (2.0.140; the endpoint is the witness's IP, https, the cluster CA is in CAPEM). Old records load unchanged without these fields.
	Placement string `json:"placement,omitempty"`
	// CAPEM: the CA that signed the endpoint's certificate (public certificate ONLY; a private key is not accepted). Go clients verify with the system roots + this CA;
	// ClickHouse trusts the CA (the cluster CA) in its own openSSL settings.
	CAPEM string `json:"ca_pem,omitempty"`
	// LiveFinalizeHours: how long Guardium live rows are expected to take to merge with the archive; after that the remainder is exported to cold.
	LiveFinalizeHours int `json:"live_finalize_hours"`
	// StartAt: the block where export started (determined at first save; older data is exported backwards as "backfill").
	ConfiguredAt time.Time `json:"configured_at"`
	ConfiguredBy string    `json:"configured_by"`
	// LockDaysForTest: tests only: bucket lock in days instead of years (so test objects do not stay locked for a year). Not stored.
	LockDaysForTest int `json:"-"`
}

// Placements (Config.Placement).
const (
	PlacementWitness = "witness" // product-managed archive on the witness node
	maxCAPEMBytes    = 64 << 10
)

// Nesne kilidi kipleri.
const (
	LockCompliance = "COMPLIANCE"
	LockGovernance = "GOVERNANCE"
)

// ObjectLockMode is the lock mode in use (COMPLIANCE if empty).
func (c Config) ObjectLockMode() string {
	if strings.EqualFold(c.LockMode, LockGovernance) {
		return LockGovernance
	}
	return LockCompliance
}

// UsesIAM reports that the store is accessed with a cloud identity (no static key).
func (c Config) UsesIAM() bool { return strings.EqualFold(c.Auth, cloudcreds.AuthIAM) }

// Enabled reports that the tier is on.
func (c Config) Enabled() bool { return c.Mode == ModeLocal || c.Mode == ModeExternal }

// BlockLock is the lock duration of the block files (the bucket default).
func (c Config) BlockLock() time.Duration {
	if c.LockDaysForTest > 0 {
		return time.Duration(c.LockDaysForTest) * 24 * time.Hour
	}
	return BlockLockDays * 24 * time.Hour
}

// DailyRetainUntil is the lock expiry of the daily file written at time from (ColdYears years).
func (c Config) DailyRetainUntil(from time.Time) time.Time {
	if c.LockDaysForTest > 0 {
		return from.UTC().Add(time.Duration(c.LockDaysForTest+1) * 24 * time.Hour)
	}
	return from.UTC().AddDate(c.ColdYears, 0, 0)
}

// Defaults is the default (disabled) setting.
func Defaults() Config {
	return Config{Mode: ModeOff, HotDays: DefaultHotDays, HotMode: HotModeDays, HotDiskPercent: DefaultHotDiskPercent, ColdYears: DefaultColdYears, Bucket: DefaultBucket,
		LiveFinalizeHours: DefaultLiveFinalizeHours}
}

// Normalize fills empty fields with defaults.
func (c Config) Normalize() Config {
	d := Defaults()
	if c.Mode == "" {
		c.Mode = d.Mode
	}
	if c.HotDays == 0 {
		c.HotDays = d.HotDays
	}
	if c.HotMode == "" {
		c.HotMode = d.HotMode
	}
	if c.HotDiskPercent == 0 {
		c.HotDiskPercent = d.HotDiskPercent
	}
	if c.ColdYears == 0 {
		c.ColdYears = d.ColdYears
	}
	if c.Bucket == "" {
		c.Bucket = d.Bucket
	}
	if c.LiveFinalizeHours == 0 {
		c.LiveFinalizeHours = d.LiveFinalizeHours
	}
	if c.Region == "" {
		c.Region = "us-east-1"
	}
	c.Placement = strings.ToLower(strings.TrimSpace(c.Placement))
	c.CAPEM = strings.TrimSpace(c.CAPEM)
	c.Endpoint = strings.TrimSpace(c.Endpoint)
	c.Endpoint = strings.TrimPrefix(strings.TrimPrefix(c.Endpoint, "http://"), "https://")
	c.Endpoint = strings.TrimRight(c.Endpoint, "/")
	return c
}

// Validate checks the setting (the presence of the secret key is the caller's job: the stored encrypted value may be retained).
func (c Config) Validate() error {
	switch c.Mode {
	case ModeOff, ModeLocal, ModeExternal:
	default:
		return fmt.Errorf("kip off, local ya da external olmalı")
	}
	if c.HotDays < 7 || c.HotDays > 3650 {
		return errors.New("sıcak veri süresi 7 ile 3650 gün arasında olmalı")
	}
	switch c.HotMode {
	case "", HotModeDays, HotModeDisk: // empty: days (Normalize fills it in)
	default:
		return errors.New("sıcak veri kipi days (gün) ya da disk (doluluk) olmalı")
	}
	if c.HotDiskPercent != 0 && (c.HotDiskPercent < 50 || c.HotDiskPercent > 95) {
		return errors.New("sıcak veri disk sınırı %50 ile %95 arasında olmalı")
	}
	if c.ColdYears < 1 || c.ColdYears > 30 {
		return errors.New("soğuk saklama süresi 1 ile 30 yıl arasında olmalı")
	}
	if c.LiveFinalizeHours < 12 || c.LiveFinalizeHours > 24*14 {
		return errors.New("canlı satır kesinleşme süresi 12 saat ile 14 gün arasında olmalı")
	}
	switch c.Placement {
	case "", PlacementWitness:
	default:
		return errors.New("yerleşim boş ya da witness (tanık düğüm) olmalı")
	}
	if err := ValidateCAPEM(c.CAPEM); err != nil {
		return err
	}
	if !c.Enabled() {
		return nil
	}
	if c.CAPEM != "" && !c.Secure {
		return errors.New("CA sertifikası yalnız https (güvenli) bağlantıda anlamlıdır: güvenli bağlantıyı açın")
	}
	if c.Placement == PlacementWitness {
		if c.Mode != ModeExternal || !c.Secure || c.CAPEM == "" {
			return errors.New("tanık düğümdeki arşiv için kip external, https ve küme CA sertifikası (ca_pem) gerekir")
		}
		if h, _, err := net.SplitHostPort(c.Endpoint); err != nil || net.ParseIP(h) == nil {
			return errors.New("tanık düğümdeki arşivin adresi IP:port olmalı (küme IP tabanlıdır)")
		}
	}
	host, port, err := net.SplitHostPort(c.Endpoint)
	if err != nil || host == "" {
		return errors.New("depo adresi host:port biçiminde olmalı (ör. 192.0.2.183:9400)")
	}
	if p, err := strconv.Atoi(port); err != nil || p < 1 || p > 65535 {
		return errors.New("depo portu geçersiz")
	}
	// S3 virtual-host addressing rejects names with underscores (such as the container name "qubesight_minio"): an IP or a valid DNS name is required.
	if strings.Contains(host, "_") {
		return errors.New("depo adresinde alt çizgi olamaz (S3 adres kuralı): IP ya da geçerli bir DNS adı kullanın")
	}
	if !validBucket(c.Bucket) {
		return errors.New("bucket adı 3-63 karakter, küçük harf, rakam, nokta ve tire olmalı")
	}
	switch strings.ToLower(c.Auth) {
	case "", "keys":
		if strings.TrimSpace(c.AccessKey) == "" {
			return errors.New("erişim anahtarı gerekli")
		}
	case cloudcreds.AuthIAM:
		if c.Mode != ModeExternal {
			return errors.New("bulut kimliğiyle (iam) erişim yalnız harici depoda (external) kullanılır")
		}
		if c.AccessKey != "" || c.SecretKey != "" {
			return errors.New("bulut kimliğiyle (iam) erişimde erişim anahtarı verilmez")
		}
	default:
		return errors.New("depo erişimi keys ya da iam olmalı")
	}
	switch strings.ToUpper(c.LockMode) {
	case "", LockCompliance, LockGovernance:
	default:
		return errors.New("kilit kipi COMPLIANCE ya da GOVERNANCE olmalı")
	}
	if strings.ContainsAny(c.AccessKey+c.SecretKey, "'\\\n\r") {
		return errors.New("anahtarlarda tırnak, ters bölü ya da satır sonu olamaz")
	}
	return nil
}

func validBucket(b string) bool {
	if len(b) < 3 || len(b) > 63 {
		return false
	}
	for i, r := range b {
		ok := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || ((r == '-' || r == '.') && i > 0 && i < len(b)-1)
		if !ok {
			return false
		}
	}
	return true
}

// FromEnv builds the initial setting from the environment variables written by the installer (used only if the setting has never been saved).
//
//	QUBESIGHT_COLD_MODE        off | local | external
//	QUBESIGHT_HOT_DAYS         hot days
//	QUBESIGHT_COLD_YEARS       cold (lock) years
//	QUBESIGHT_COLD_S3_ENDPOINT host:port
//	QUBESIGHT_COLD_S3_SECURE   true | false
//	QUBESIGHT_COLD_S3_BUCKET   bucket
//	QUBESIGHT_HOT_MODE         days | disk (hot data limit: days or disk fullness)
//	QUBESIGHT_HOT_DISK_PERCENT fullness limit in disk mode (%50-95, default 85)
//	QUBESIGHT_COLD_S3_ACCESS_KEY / QUBESIGHT_COLD_S3_SECRET_KEY
//	QUBESIGHT_COLD_S3_REGION   region (us-east-1 if empty)
//	QUBESIGHT_COLD_S3_AUTH     empty (key) | iam (cloud identity: AWS instance role)
//	QUBESIGHT_COLD_LOCK_MODE   COMPLIANCE (default) | GOVERNANCE
func FromEnv(getenv func(string) string) (Config, bool) {
	if getenv == nil {
		getenv = os.Getenv
	}
	mode := strings.TrimSpace(getenv("QUBESIGHT_COLD_MODE"))
	// vault: the installation sets up a vault on another server; the vault installation writes the setting to PostgreSQL (no key in .env).
	if mode == "" || mode == "vault" {
		return Config{}, false
	}
	c := Config{Mode: mode, Endpoint: getenv("QUBESIGHT_COLD_S3_ENDPOINT"), Bucket: getenv("QUBESIGHT_COLD_S3_BUCKET"),
		AccessKey: getenv("QUBESIGHT_COLD_S3_ACCESS_KEY"), SecretKey: getenv("QUBESIGHT_COLD_S3_SECRET_KEY"),
		Region: strings.TrimSpace(getenv("QUBESIGHT_COLD_S3_REGION")), Auth: strings.ToLower(strings.TrimSpace(getenv("QUBESIGHT_COLD_S3_AUTH"))),
		LockMode: strings.ToUpper(strings.TrimSpace(getenv("QUBESIGHT_COLD_LOCK_MODE")))}
	c.HotDays, _ = strconv.Atoi(strings.TrimSpace(getenv("QUBESIGHT_HOT_DAYS")))
	c.HotMode = strings.TrimSpace(getenv("QUBESIGHT_HOT_MODE"))
	c.HotDiskPercent, _ = strconv.Atoi(strings.TrimSpace(getenv("QUBESIGHT_HOT_DISK_PERCENT")))
	c.ColdYears, _ = strconv.Atoi(strings.TrimSpace(getenv("QUBESIGHT_COLD_YEARS")))
	c.Secure = strings.EqualFold(strings.TrimSpace(getenv("QUBESIGHT_COLD_S3_SECURE")), "true")
	return c.Normalize(), true
}

// WithHotFromEnv applies the hot data limit chosen by the installer (QUBESIGHT_HOT_MODE, QUBESIGHT_HOT_DISK_PERCENT, QUBESIGHT_HOT_DAYS) to c.
// Used when the setting has never been saved and the cold store is set up outside the installer (vault: -coldtier-vault); empty/invalid values leave c unchanged.
func WithHotFromEnv(c Config, getenv func(string) string) Config {
	if getenv == nil {
		getenv = os.Getenv
	}
	switch m := strings.TrimSpace(getenv("QUBESIGHT_HOT_MODE")); m {
	case HotModeDays, HotModeDisk:
		c.HotMode = m
	}
	if p, err := strconv.Atoi(strings.TrimSpace(getenv("QUBESIGHT_HOT_DISK_PERCENT"))); err == nil && p > 0 {
		c.HotDiskPercent = p
	}
	if d, err := strconv.Atoi(strings.TrimSpace(getenv("QUBESIGHT_HOT_DAYS"))); err == nil && d > 0 {
		c.HotDays = d
	}
	return c
}

// ---- blocks and object names ----

// BlockDur is the duration of a block.
const BlockDur = BlockMinutes * time.Minute

// BlockStart is the start of the block that t falls in (UTC).
func BlockStart(t time.Time) time.Time { return t.UTC().Truncate(BlockDur) }

// Kind: blk = rows that arrived in the block during that interval (excluding Guardium live rows); fin = Guardium live rows that arrived in that block and have not merged
// with the archive (after LiveFinalizeHours).
const (
	KindBlock = "blk"
	KindFinal = "fin"
	// KindLate / KindLateFinal: rows that become visible in a block's time range AFTER that block was exported (replication lag, pieces of an ongoing restore).
	// The original block file is not touched (the locked copy does not change); the missing rows are written to separate files with their own locks, and in the daily merge
	// they enter that day as a second/third daily file. block_start = the start of the original block + sequence number (ms), so the (block_start, kind) key is unique.
	KindLate      = "late"
	KindLateFinal = "latef"
)

// LateKind is the complementary (late rows) kind of a block kind.
func LateKind(base string) string {
	if base == KindFinal {
		return KindLateFinal
	}
	return KindLate
}

// BaseKind returns the base kind that selects the rows of a block kind, and whether the kind is a late-rows kind.
func BaseKind(kind string) (base string, late bool) {
	switch kind {
	case KindLate:
		return KindBlock, true
	case KindLateFinal:
		return KindFinal, true
	}
	return kind, false
}

// IsBlockKind reports that the record is a block kind (base or late rows).
func IsBlockKind(kind string) bool {
	return kind == KindBlock || kind == KindFinal || kind == KindLate || kind == KindLateFinal
}

// DataPrefix is the root of the data files. Files are laid out by EVENT day (d=YYYYMMDD): a query reads only the relevant days from the date range;
// rows of an old archive restored months later also fall on their own day.
const DataPrefix = "activity/v1/"

// DataKeyPattern is the key pattern for ClickHouse's partitioned write ({_partition_id} = YYYYMMDD).
func DataKeyPattern(block time.Time, kind string) string {
	return fmt.Sprintf("%sd={_partition_id}/%s-%d.parquet", DataPrefix, kind, block.UTC().UnixMilli())
}

// DataKey is one block file of one day.
func DataKey(day string, block time.Time, kind string) string {
	return fmt.Sprintf("%sd=%s/%s-%d.parquet", DataPrefix, day, kind, block.UTC().UnixMilli())
}

// ManifestKey is the block's summary (JSON, locked).
func ManifestKey(block time.Time, kind string) string {
	b := block.UTC()
	return fmt.Sprintf("manifests/v1/%04d/%02d/%02d/%s-%d.json", b.Year(), b.Month(), b.Day(), kind, b.UnixMilli())
}

// Manifest is the locked summary of a block export.
type Manifest struct {
	Version    int       `json:"version"`
	Kind       string    `json:"kind"`
	BlockStart time.Time `json:"block_start"`
	BlockEnd   time.Time `json:"block_end"`
	Rows       uint64    `json:"rows"`
	Days       []string  `json:"days"`    // event days of the files (YYYYMMDD)
	Columns    []string  `json:"columns"` // ad:tip
	Digest     string    `json:"digest"`  // sum/XOR of the row digests (read back from the written files)
	ExportedAt time.Time `json:"exported_at"`
	Node       string    `json:"node"`
	Product    string    `json:"product_version"`
}

// DailyPrefix is the root of the daily files: the finalized blocks of an event day in a single file (late rows arriving afterwards get an extra sequence
// number: day-2, day-3...).
const DailyPrefix = "daily/v1/"

// DailyKey is the next daily file of a day.
func DailyKey(day string, batch int) string {
	return fmt.Sprintf("%sd=%s/day-%d.parquet", DailyPrefix, day, batch)
}

// DailyManifestKey is the daily file's summary (JSON, long lock).
func DailyManifestKey(day string, batch int) string {
	return fmt.Sprintf("manifests/v1/daily/%s/%s/%s/day-%d.json", day[:4], day[4:6], day[6:8], batch)
}

// DailySource is a block that goes into the daily file.
type DailySource struct {
	Block time.Time `json:"block_start"`
	Kind  string    `json:"kind"`
}

// DailyManifest is the locked summary of a daily file.
type DailyManifest struct {
	Version   int           `json:"version"`
	Day       string        `json:"day"` // event day (UTC, YYYYMMDD)
	Batch     int           `json:"batch"`
	Rows      uint64        `json:"rows"`
	Columns   []string      `json:"columns"` // ad:tip
	Digest    string        `json:"digest"`  // row count:sum:XOR; same as those of the source block files
	Sources   []DailySource `json:"sources"`
	CreatedAt time.Time     `json:"created_at"`
	Node      string        `json:"node"`
	Product   string        `json:"product_version"`
}

// BraceKeys gathers keys with a common prefix into a single S3 pattern (ClickHouse s3(): "{a,b}" selection; a single key has no pattern).
func BraceKeys(prefix string, rel []string, suffix string) string {
	if len(rel) == 1 {
		return prefix + rel[0] + suffix
	}
	return prefix + "{" + strings.Join(rel, ",") + "}" + suffix
}

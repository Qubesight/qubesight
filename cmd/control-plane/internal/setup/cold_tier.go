// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
)

// Hot/cold data: the last HotDays days stay in ClickHouse (hot, fast queries); every 10-minute block is kept as Parquet in an Object Lock'ed
// (COMPLIANCE) S3/MinIO bucket for ColdYears years (cold). The wizard writes the choice to .env with the SAME keys as install.sh;
// control-plane reads them only on first start (internal/coldtier.FromEnv) and creates the bucket itself.
const (
	ColdModeLocal    = "local"    // MinIO in the same stack (Community; profile minio)
	ColdModeExternal = "external" // Object Lock capable S3/MinIO on another server (Enterprise)
	ColdModeOff      = "off"      // no cold tier

	defaultHotDays    = 365
	defaultColdYears  = 5
	defaultColdBucket = "qubesight-worm"
	// In local mode control-plane connects to MinIO by the compose service name: the container name (qubesight_minio) contains an underscore and
	// S3 addressing rejects names with underscores.
	localColdEndpoint = "minio:9000"
)

// ColdTierSpec is the hot/cold data choice asked at installation (same as install.sh --hot-days/--cold-*).
type ColdTierSpec struct {
	Mode    string `json:"mode"`     // local | external | off (empty: local on a single host, off on a distributed installation)
	HotDays int    `json:"hot_days"` // days to keep in ClickHouse (7-3650; default 365)
	// HotMode: days (the last HotDays days) | disk (until the ClickHouse disk reaches HotDiskPercent fullness); default disk.
	HotMode        string `json:"hot_mode,omitempty"`
	HotDiskPercent int    `json:"hot_disk_percent,omitempty"` // 50-95; default 85
	// BackupLockDays: lock duration of the settings (PostgreSQL) backup in the locked store (1-3650; default 30; while the cold tier is enabled).
	BackupLockDays int    `json:"backup_lock_days,omitempty"`
	ColdYears      int    `json:"cold_years"`           // lock/retention period, years (1-30; default 5)
	Endpoint       string `json:"endpoint,omitempty"`   // external only: host:port
	Secure         bool   `json:"secure,omitempty"`     // external only: https
	Bucket         string `json:"bucket,omitempty"`     // default qubesight-worm
	AccessKey      string `json:"access_key,omitempty"` // external only
	SecretKey      string `json:"secret_key,omitempty"` // external only; does not enter the plan summary/preview, deleted when the job finishes
}

// normalize fills empty fields with defaults and validates (the rules are the same as control-plane's internal/coldtier validation).
func (c *ColdTierSpec) normalize(mode DeploymentMode) error {
	c.Mode = strings.ToLower(strings.TrimSpace(c.Mode))
	if c.Mode == "" {
		c.Mode = ColdModeLocal
		if mode == DeploymentDistributed {
			c.Mode = ColdModeOff
		}
	}
	switch c.Mode {
	case ColdModeLocal, ColdModeExternal, ColdModeOff:
	default:
		return fmt.Errorf("invalid cold storage mode %q (expected local, external or off)", c.Mode)
	}
	if c.Mode == ColdModeLocal && mode == DeploymentDistributed {
		return errors.New("local cold storage (MinIO) is part of the single-host stack; a distributed deployment needs an external Object Lock store or off")
	}
	if c.HotDays == 0 {
		c.HotDays = defaultHotDays
	}
	if c.HotDays < 7 || c.HotDays > 3650 {
		return errors.New("hot data must be kept between 7 and 3650 days")
	}
	c.HotMode = strings.ToLower(strings.TrimSpace(c.HotMode))
	if c.HotMode == "" {
		c.HotMode = "disk" // default: as much data as the disk allows stays hot (85%)
	}
	if c.HotMode != "days" && c.HotMode != "disk" {
		return fmt.Errorf("invalid hot data mode %q (expected days or disk)", c.HotMode)
	}
	if c.HotDiskPercent == 0 {
		c.HotDiskPercent = 85
	}
	if c.HotDiskPercent < 50 || c.HotDiskPercent > 95 {
		return errors.New("hot data disk limit must be between 50 and 95 percent")
	}
	if c.BackupLockDays == 0 {
		c.BackupLockDays = 30
	}
	if c.BackupLockDays < 1 || c.BackupLockDays > 3650 {
		return errors.New("configuration backup lock must be between 1 and 3650 days")
	}
	if c.ColdYears == 0 {
		c.ColdYears = defaultColdYears
	}
	if c.ColdYears < 1 || c.ColdYears > 30 {
		return errors.New("cold storage lock period must be between 1 and 30 years")
	}
	c.Bucket = strings.TrimSpace(c.Bucket)
	if c.Bucket == "" {
		c.Bucket = defaultColdBucket
	}
	if !validColdBucket(c.Bucket) {
		return errors.New("cold storage bucket must be 3-63 characters: lowercase letters, digits, '.' and '-', starting and ending with a letter or digit")
	}
	if c.Mode != ColdModeExternal {
		// In local mode the address and keys come from the stack (minio:9000 + the MinIO root credentials); not used in off mode.
		c.Endpoint, c.Secure, c.AccessKey, c.SecretKey = "", false, "", ""
		return nil
	}
	endpoint, secure, hasScheme := splitColdEndpoint(c.Endpoint)
	c.Endpoint = endpoint
	if hasScheme {
		c.Secure = secure
	}
	if err := validateColdEndpoint(c.Endpoint); err != nil {
		return err
	}
	c.AccessKey = strings.TrimSpace(c.AccessKey)
	if !validColdKey(c.AccessKey, 3) {
		return errors.New("cold storage access key must be 3-128 characters without spaces, quotes, $, # or backslash")
	}
	if !validColdKey(c.SecretKey, 8) {
		return errors.New("cold storage secret key must be 8-128 characters without spaces, quotes, $, # or backslash")
	}
	return nil
}

// splitColdEndpoint, "https://host:port/" -> ("host:port", true, true); hasScheme is false if there is no scheme.
func splitColdEndpoint(raw string) (endpoint string, secure, hasScheme bool) {
	endpoint = strings.TrimSpace(raw)
	switch lower := strings.ToLower(endpoint); {
	case strings.HasPrefix(lower, "https://"):
		endpoint, secure, hasScheme = endpoint[len("https://"):], true, true
	case strings.HasPrefix(lower, "http://"):
		endpoint, hasScheme = endpoint[len("http://"):], true
	}
	if i := strings.Index(endpoint, "/"); i >= 0 {
		endpoint = endpoint[:i]
	}
	return endpoint, secure, hasScheme
}

func validateColdEndpoint(endpoint string) error {
	host, port, err := net.SplitHostPort(endpoint)
	if err != nil || host == "" {
		return fmt.Errorf("cold storage endpoint must be host:port (e.g. 192.0.2.183:9100), got %q", endpoint)
	}
	if p, convErr := strconv.Atoi(port); convErr != nil || p < 1 || p > 65535 {
		return fmt.Errorf("cold storage endpoint port is invalid: %q", port)
	}
	// S3 addressing rejects names with underscores (like the container name "qubesight_minio"): an IP or a valid DNS name is required.
	if strings.Contains(host, "_") {
		return errors.New("cold storage endpoint host cannot contain an underscore (S3 addressing rule): use an IP or a valid DNS name")
	}
	if ip := net.ParseIP(host); ip == nil && !validIPOrHostRegex.MatchString(host) {
		return fmt.Errorf("invalid cold storage endpoint host: %q", host)
	}
	return nil
}

func validColdBucket(b string) bool {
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

// validColdKey: keys are written to .env in plain text (same forbidden set as safeEnvValue).
func validColdKey(k string, min int) bool {
	return len(k) >= min && len(k) <= 128 && safeEnvValue(k)
}

// coldTierEnv converts the plan's cold tier choice into .env keys. minioUser/minioPassword are the access key in local mode;
// existing is the current .env (preserved if the secret key was not re-entered for a saved external store). nil if the mode is empty (non-normalized plan).
func coldTierEnv(c ColdTierSpec, minioUser, minioPassword string, existing map[string]string) (map[string]string, error) {
	if c.Mode == "" {
		return nil, nil
	}
	out := map[string]string{
		"QUBESIGHT_COLD_MODE":  c.Mode,
		"QUBESIGHT_HOT_DAYS":   strconv.Itoa(c.HotDays),
		"QUBESIGHT_COLD_YEARS": strconv.Itoa(c.ColdYears),
	}
	if c.HotMode != "" {
		out["QUBESIGHT_HOT_MODE"] = c.HotMode
	}
	if c.HotDiskPercent != 0 {
		out["QUBESIGHT_HOT_DISK_PERCENT"] = strconv.Itoa(c.HotDiskPercent)
	}
	if c.Mode == ColdModeOff {
		return out, nil
	}
	// The settings backup goes to the locked store (control-plane reads this only when no backup setting has ever been saved). The backup password is not written to .env: on this path
	// the Backup settings ask for it after installation.
	out["QUBESIGHT_BACKUP_METHOD"] = "minio"
	if c.BackupLockDays != 0 {
		out["QUBESIGHT_BACKUP_LOCK_DAYS"] = strconv.Itoa(c.BackupLockDays)
	}
	out["QUBESIGHT_COLD_S3_BUCKET"] = c.Bucket
	if c.Mode == ColdModeLocal {
		out["QUBESIGHT_COLD_S3_ENDPOINT"] = localColdEndpoint
		out["QUBESIGHT_COLD_S3_SECURE"] = "false"
		out["QUBESIGHT_COLD_S3_ACCESS_KEY"] = minioUser
		out["QUBESIGHT_COLD_S3_SECRET_KEY"] = minioPassword
		return out, nil
	}
	secret := c.SecretKey
	if secret == "" && strings.TrimSpace(existing["QUBESIGHT_COLD_MODE"]) == ColdModeExternal {
		secret = strings.TrimSpace(existing["QUBESIGHT_COLD_S3_SECRET_KEY"])
	}
	if secret == "" {
		return nil, errors.New("external cold storage needs a secret key")
	}
	out["QUBESIGHT_COLD_S3_ENDPOINT"] = c.Endpoint
	out["QUBESIGHT_COLD_S3_SECURE"] = strconv.FormatBool(c.Secure)
	out["QUBESIGHT_COLD_S3_ACCESS_KEY"] = c.AccessKey
	out["QUBESIGHT_COLD_S3_SECRET_KEY"] = secret
	return out, nil
}

// withProfile adds name to the comma-separated profile list (if absent).
func withProfile(profiles, name string) string {
	var out []string
	for _, p := range strings.Split(profiles, ",") {
		if p = strings.TrimSpace(p); p != "" {
			if p == name {
				return profiles
			}
			out = append(out, p)
		}
	}
	return strings.Join(append(out, name), ",")
}

// withoutItem removes name from the comma-separated list.
func withoutItem(list, name string) string {
	var out []string
	for _, p := range strings.Split(list, ",") {
		if p = strings.TrimSpace(p); p != "" && p != name {
			out = append(out, p)
		}
	}
	return strings.Join(out, ",")
}

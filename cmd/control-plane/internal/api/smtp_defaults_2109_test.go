// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// 2.0.109 (docs-agent finding): on a new installation the Settings -> Notifications -> outgoing mail server record was rejected because of the Guardium SNMPv3 profile that shares
// the same record but was never configured.
func TestMailServerSaveNotBlockedByUnconfiguredSNMPv3(t *testing.T) {
	cur := defaultSMTPSettings() // new installation: v3, no password, no v3 password in the record
	req := cur
	req.MailHost, req.MailPort, req.MailStarttls, req.MailFrom = "smtp.example.com", 587, "TLS", "alerts@example.com"
	if _, err := normalizeSMTPSettingsInput(req, cur); err != nil {
		t.Fatalf("mail server save on a fresh install rejected: %v", err)
	}
	// A half-entered v3 profile is still rejected.
	half := req
	half.SnmpV3AuthPass = "short"
	if _, err := normalizeSMTPSettingsInput(half, cur); err == nil {
		t.Fatal("a half-entered SNMPv3 profile was accepted")
	}
	// If there is a v3 password in the record and an empty unmasked password is sent (as if the profile were to be deleted) validation still runs.
	stored := cur
	stored.SnmpV3CredentialsStored = true
	if _, err := normalizeSMTPSettingsInput(req, stored); err == nil {
		t.Fatal("empty SNMPv3 passwords accepted although credentials are stored")
	}
}

// 2.0.109: the Vector address of the mail bridge is derived from the installation; the old built-in defaults (development laboratory, document address)
// do not count as a choice in the record.
func TestVectorAddrDerivedFromInstallation(t *testing.T) {
	t.Setenv("VECTOR_SYSLOG_ADDR", "")
	t.Setenv("VECTOR_ADDR", "")
	if got := vectorAddrOrDefault(); got != "vector:5140" {
		t.Fatalf("default vector address = %q, want vector:5140", got)
	}
	t.Setenv("VECTOR_ADDR", "vector-x:5140")
	if got := vectorAddrOrDefault(); got != "vector-x:5140" {
		t.Fatalf("VECTOR_ADDR not used: %q", got)
	}
	t.Setenv("VECTOR_SYSLOG_ADDR", "vector:6000")
	if got := vectorAddrOrDefault(); got != "vector:6000" {
		t.Fatalf("VECTOR_SYSLOG_ADDR not preferred: %q", got)
	}
	if d := defaultSMTPSettings().VectorAddr; d != "" {
		t.Fatalf("built-in default vector address must be empty (derived at read time), got %q", d)
	}
	oldLab := strings.Join([]string{"192", "168", "11", "10"}, ".") + ":5140"
	for _, legacy := range []string{"", oldLab, "192.0.2.10:5140"} {
		req := defaultSMTPSettings()
		req.VectorAddr = legacy
		out, err := normalizeSMTPSettingsInput(req, GuardiumSMTPSettings{VectorAddr: legacy})
		if err != nil {
			t.Fatalf("normalize: %v", err)
		}
		if out.VectorAddr != "vector:6000" {
			t.Fatalf("legacy %q kept: %q", legacy, out.VectorAddr)
		}
	}
	req := defaultSMTPSettings()
	req.VectorAddr = "10.9.8.7:5140"
	if out, _ := normalizeSMTPSettingsInput(req, GuardiumSMTPSettings{}); out.VectorAddr != "10.9.8.7:5140" {
		t.Fatalf("operator's vector address replaced: %q", out.VectorAddr)
	}
}

// 2.0.109: in product code (Go, UI) the address of the development laboratory (192.0.2.x) does not remain as a default or text. Tests, test
// data and development-only paths (those that do not enter the customer package, scripts/release/ship-filter.sh) are excluded.
func TestNoLabAddressInProductCode(t *testing.T) {
	root, err := filepath.Abs("../../../..")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "scripts/release/ship-filter.sh")); err != nil {
		t.Skipf("repository root not found from %s", root)
	}
	lab := regexp.MustCompile(`192\.168\.11\.[0-9]`)
	var hits []string
	for _, dir := range []string{"cmd", "ui/src", "pipeline/vector", "deploy/aws", "deploy/azure", "deploy/cluster"} {
		_ = filepath.WalkDir(filepath.Join(root, dir), func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			rel, _ := filepath.Rel(root, p)
			if d.IsDir() {
				switch d.Name() {
				case "testdata", "tests", "node_modules", ".next":
					return filepath.SkipDir
				}
				return nil
			}
			if strings.HasSuffix(p, "_test.go") || strings.Contains(rel, ".test.") {
				return nil
			}
			switch filepath.Ext(p) {
			case ".go", ".ts", ".tsx", ".js", ".cjs", ".mjs", ".sh", ".yaml", ".yml", ".json", ".toml", ".conf", ".sql":
			default:
				return nil
			}
			b, err := os.ReadFile(p)
			if err == nil && lab.Match(b) {
				hits = append(hits, rel)
			}
			return nil
		})
	}
	if len(hits) > 0 {
		t.Fatalf("lab address 192.0.2.x in product files: %v", hits)
	}
}

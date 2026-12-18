// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build core04d_acceptance

package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestCORE04D_ProductionAcceptance is intentionally a live acceptance test.
// It must run against two separately started production Next servers and the
// real backend rewrites behind them. In particular, this test must not be
// replaced with an in-memory transport, a mocked browser, or a fixture-only
// UI contract: those prove different properties than CORE-04D acceptance.
func TestCORE04D_ProductionAcceptance(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("resolve repository root: %v", err)
	}
	smokeScript := filepath.Join(root, "scripts", "core04d-production-browser-smoke.cjs")
	if _, err := os.Stat(smokeScript); err != nil {
		t.Fatalf("production browser smoke script is unavailable: %v", err)
	}

	username := strings.TrimSpace(os.Getenv("CORE04D_USERNAME"))
	password := os.Getenv("CORE04D_PASSWORD")
	if username == "" || password == "" {
		t.Fatal("CORE04D_USERNAME and CORE04D_PASSWORD are required for the real authenticated production acceptance")
	}

	profiles := []struct {
		name string
		url  string
	}{
		{name: "enabled", url: strings.TrimRight(strings.TrimSpace(os.Getenv("CORE04D_ENABLED_URL")), "/")},
		{name: "disabled", url: strings.TrimRight(strings.TrimSpace(os.Getenv("CORE04D_DISABLED_URL")), "/")},
	}
	origins := make(map[string]string, len(profiles))
	for _, profile := range profiles {
		if profile.url == "" {
			t.Fatalf("CORE04D_%s_URL is required; start a real TCP production Next server first", strings.ToUpper(profile.name))
		}
		parsed, err := url.Parse(profile.url)
		if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.User != nil {
			t.Fatalf("CORE04D_%s_URL must be an http(s) URL without embedded credentials", strings.ToUpper(profile.name))
		}
		origins[profile.name] = parsed.Scheme + "://" + parsed.Host
	}
	if origins["enabled"] == origins["disabled"] {
		t.Fatalf("CORE04D_ENABLED_URL and CORE04D_DISABLED_URL must target separate production Next origins")
	}
	for _, profile := range profiles {
		profile := profile
		t.Run(profile.name, func(t *testing.T) {
			artifact := os.Getenv("CORE04D_BROWSER_RESULTS_DIR")
			if artifact == "" {
				artifact = t.TempDir()
			}
			if err := os.MkdirAll(artifact, 0700); err != nil {
				t.Fatalf("create browser artifact directory: %v", err)
			}
			artifactPath := filepath.Join(artifact, fmt.Sprintf("core04d-%s-browser.json", profile.name))

			cmd := exec.Command("node", smokeScript)
			cmd.Dir = root
			cmd.Env = append(os.Environ(),
				"CORE04D_UI_URL="+profile.url,
				"CORE04D_PROFILE="+profile.name,
				"CORE04D_USERNAME="+username,
				"CORE04D_PASSWORD="+password,
				"CORE04D_BROWSER_RESULTS_PATH="+artifactPath,
			)
			output, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("real %s authenticated browser smoke failed: %v\n%s", profile.name, err, output)
			}
			t.Log(strings.TrimSpace(string(output)))

			data, err := os.ReadFile(artifactPath)
			if err != nil {
				t.Fatalf("read redacted %s browser artifact: %v", profile.name, err)
			}
			var result struct {
				Success       bool   `json:"success"`
				Profile       string `json:"profile"`
				BrowserFamily string `json:"browser_family"`
				Checks        []struct {
					Name   string `json:"name"`
					Status string `json:"status"`
					Detail string `json:"detail"`
				} `json:"checks"`
			}
			if err := json.Unmarshal(data, &result); err != nil {
				t.Fatalf("decode %s browser artifact: %v", profile.name, err)
			}
			if !result.Success || result.Profile != profile.name {
				t.Fatalf("invalid %s browser artifact result: success=%t profile=%q", profile.name, result.Success, result.Profile)
			}
			if result.BrowserFamily != "Brave" && result.BrowserFamily != "Chrome" && result.BrowserFamily != "Chromium" {
				t.Fatalf("%s browser artifact does not prove a Chromium-family browser: browser_family=%q", profile.name, result.BrowserFamily)
			}
			expectedDetails := map[string]string{
				"login page":                "200",
				"login response":            "200",
				"authenticated login":       "redirected",
				"authenticated identity":    "200",
				"capability profile":        "schema_version=1",
				profile.name + " hub tab":   "",
				"pipeline sidebar menu":     "/pipeline",
				profile.name + " deep link": "",
				"backend route boundary":    map[bool]string{true: "200", false: "501"}[profile.name == "enabled"],
				"pipeline deep link":        "200",
				"pipeline boundary":         "200",
				"reports CSRF mutation":     "200",
				"guardium sidebar menu":     "/guardium",
				"guardium deep link":        "200",
				"policies boundary":         "200",
			}
			if profile.name == "enabled" {
				expectedDetails["enabled hub tab"] = "visible"
				expectedDetails["enabled deep link"] = "accessible"
			} else {
				expectedDetails["disabled hub tab"] = "hidden"
				expectedDetails["disabled deep link"] = "blocked"
			}
			if len(result.Checks) != len(expectedDetails) {
				t.Fatalf("%s browser artifact contains %d checks; expected exactly %d authenticated boundary checks", profile.name, len(result.Checks), len(expectedDetails))
			}
			seen := make(map[string]bool, len(result.Checks))
			for _, check := range result.Checks {
				if check.Status != "PASS" {
					t.Fatalf("%s browser artifact contains non-PASS check %q: %q", profile.name, check.Name, check.Status)
				}
				expected, ok := expectedDetails[check.Name]
				if !ok || seen[check.Name] {
					t.Fatalf("%s browser artifact contains an unexpected or duplicate check %q", profile.name, check.Name)
				}
				if expected != "" && !strings.Contains(check.Detail, expected) {
					t.Fatalf("%s browser artifact check %q is missing %q: %q", profile.name, check.Name, expected, check.Detail)
				}
				seen[check.Name] = true
			}
			if len(seen) != len(expectedDetails) {
				t.Fatalf("%s browser artifact is missing one or more required checks", profile.name)
			}
		})
	}
}

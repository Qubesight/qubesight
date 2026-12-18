// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"errors"
	"github.com/qubesight/control-plane/internal/sensitive"
	"sort"
	"strings"
	"time"

	"regexp"
)

// ScanSettings are the general settings of the scan feature.
type ScanSettings struct {
	Enabled          bool `json:"enabled"`            // scheduled automatic scan
	IntervalHours    int  `json:"interval_hours"`     // scan interval if the target does not specify otherwise
	SampleRows       int  `json:"sample_rows"`        // rows sampled per table
	ContentScan      bool `json:"content_scan"`       // value sampling (if off only name/metadata)
	MaxConcurrent    int  `json:"max_concurrent"`     // number of targets scanned at the same time
	MaxTablesContent int  `json:"max_tables_content"` // the most tables whose content is sampled per database (0 = unlimited)
	DiscoverHours    int  `json:"discover_hours"`     // target discovery interval from logs
}

var errScanNoDB = errors.New("hassas veri taraması için PostgreSQL gerekli")

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

// shortHost counts the names "SQLNODE01.corp.example" and "SQLNODE01" as the same host.
func shortHost(h string) string {
	h = strings.ToLower(strings.TrimSpace(h))
	if i := strings.IndexAny(h, ".\\"); i > 0 {
		h = h[:i]
	}
	return h
}

// dasStreamID: the id of the "aws-das:<id>" log_source ("" = not DAS).
func dasStreamID(logSource string) string {
	if id, ok := strings.CutPrefix(logSource, "aws-das:"); ok {
		return id
	}
	return ""
}

// dasResolvedName: whether this service name of the DAS stream is a resolved name (not a source id or a db-/cluster- id).
func dasResolvedName(service, streamID string) bool {
	service = strings.TrimSpace(service)
	return service != "" && service != streamID && !rdsResourceIDRe.MatchString(service)
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

// scanOverlayItem is scan-sourced evidence for a catalog key.
type scanOverlayItem struct {
	DB, Obj    string
	Result     sensitive.Result
	ObjectType string
	Synthetic  bool // never seen in logs; a table found only in the scan
	Table      string
}

func lastSegment(obj string) string {
	parts := sensitive.SplitQualified(obj)
	if len(parts) == 0 {
		return ""
	}
	return strings.ToLower(parts[len(parts)-1])
}

// mergeResults merges two classifications: the larger level/score wins, labels and regulations are a union, evidence is unique by rule id.
func mergeResults(a, b sensitive.Result) sensitive.Result {
	out := a
	out.Labels = append([]string{}, a.Labels...)
	out.Regulations = append([]string{}, a.Regulations...)
	out.Basis = append([]sensitive.Evidence{}, a.Basis...)
	if b.Score > out.Score {
		out.Score = b.Score
	}
	out.Level = sensitive.MergeLevel(a.Level, b.Level)
	if r := sensitive.LevelForScore(out.Score); sensitive.LevelRank(r) > sensitive.LevelRank(out.Level) {
		out.Level = r
	}
	seenL := map[string]bool{}
	for _, l := range out.Labels {
		seenL[l] = true
	}
	for _, l := range b.Labels {
		if !seenL[l] {
			out.Labels = append(out.Labels, l)
		}
	}
	seenR := map[string]bool{}
	for _, g := range out.Regulations {
		seenR[g] = true
	}
	for _, g := range b.Regulations {
		if !seenR[g] {
			out.Regulations = append(out.Regulations, g)
		}
	}
	seenE := map[string]bool{}
	var basis []sensitive.Evidence
	for _, e := range append(append([]sensitive.Evidence{}, b.Basis...), a.Basis...) { // scan evidence first
		k := e.RuleID + "\x00" + e.Matched
		if !seenE[k] {
			seenE[k] = true
			basis = append(basis, e)
		}
	}
	sort.SliceStable(basis, func(i, j int) bool { return basis[i].Weight > basis[j].Weight })
	if len(basis) > 16 {
		basis = basis[:16]
	}
	out.Basis = basis
	sort.Strings(out.Labels)
	sort.Strings(out.Regulations)
	return out
}

// ScanTargetCounts are the counts of targets by state.
type ScanTargetCounts struct {
	Total            int `json:"total"`
	NeedsCredentials int `json:"needs_credentials"`
	Ready            int `json:"ready"`
	Scanning         int `json:"scanning"`
	OK               int `json:"ok"`
	Failed           int `json:"failed"`
	Unsupported      int `json:"unsupported"`
	Ignored          int `json:"ignored"`
	Paused           int `json:"paused"`
	// Stale: servers whose account was not entered or whose scan failed and that sent no log at all in the last scanStaleDays days (mostly old servers restored from
	// the archive). They are not counted in NeedsCredentials/Failed: asking for a scan account for a server that is not monitored today is not a deficiency.
	Stale int `json:"stale"`
	// NeedsCredentialsHosts / FailedHosts: the first few of the counted (current) servers, "server:port engine"; so that the score card warning says which
	// server it is.
	NeedsCredentialsHosts []string `json:"needs_credentials_hosts,omitempty"`
	FailedHosts           []string `json:"failed_hosts,omitempty"`
}

// scanStaleDays: a server that has sent no log for this many days not being scanned is not counted as missing on the score card (the same as the forgetting period of source health).
const scanStaleDays = 30

// ScanSummary is the summary of the scan dashboard.
type ScanSummary struct {
	Targets         ScanTargetCounts `json:"targets"`
	Databases       int64            `json:"databases"`
	Tables          int64            `json:"tables"`
	Columns         int64            `json:"columns"`
	SampledTables   int64            `json:"sampled_tables"`
	Findings        int64            `json:"findings"`         // number of sensitive columns
	SensitiveTables int64            `json:"sensitive_tables"` // number of tables with sensitive columns
	ByLabel         map[string]int64 `json:"by_label"`
	ByLevel         map[string]int64 `json:"by_level"`
	LastScanAt      *time.Time       `json:"last_scan_at"`
	NextScanAt      *time.Time       `json:"next_scan_at"`
	LastDiscovery   *time.Time       `json:"last_discovery"`
	Settings        ScanSettings     `json:"settings"`
	// CredentialsStored: the number of targets with a stored password; DefaultKey: passwords are encrypted with the default key known in the source code (GUARDIUM_SECRET_KEY undefined).
	CredentialsStored int64 `json:"credentials_stored"`
	DefaultKey        bool  `json:"default_key"`
}

// rdsResourceIDRe: the RDS resource id ("db-ABCDEF..." instance, "cluster-ABCDEF..." cluster). The first events of Database Activity Streams carry these ids as the server/service name before the name
// resolution finishes; later ones carry the name (2.0.112 AWS test H8).
var rdsResourceIDRe = regexp.MustCompile(`(?i)^(?:db|cluster)-[a-z0-9]{10,}$`)

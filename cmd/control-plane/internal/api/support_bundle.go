// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"archive/zip"
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"github.com/qubesight/control-plane/internal/buildinfo"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/secrets"
	"github.com/qubesight/control-plane/internal/updater"
)

// Service logs -> support bundle (2.0.100). When an error occurs the user downloads with one button the latest logs of ALL services on this node
// (at most 500 lines per service, the update service's limit) as a zip and attaches it to the support request. Every line is masked twice
// (secrets.RedactString + package rules: Bearer/Authorization, private key blocks, AWS access keys, licence key, DSN password).
// The bundle contains manifest.json: the product version, node, schema version, time range, service list and line counts. Administrator only; every
// download is written to the audit record. On a node without an update service the request is forwarded to the source node (the same path as Live Logs), the bundle carries that
// node's logs; the manifest says which node it is.

const (
	supportBundleTail        = 500              // lines per service (the update service's upper limit)
	supportBundlePerService  = 15 * time.Second // the read time of a single service
	supportBundleIdle        = 3 * time.Second  // if the line stream stalls this long the service is considered finished
	supportBundleMaxBytes    = 64 << 20         // total log bytes written to the zip
	supportBundleConcurrency = 4
)

var supportBundleRedactions = []struct {
	re   *regexp.Regexp
	repl string
}{
	{regexp.MustCompile(`(?i)(authorization\s*[:=]\s*)(bearer|basic|token)?\s*[^\s"',;]+`), "${1}***"},
	{regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/=-]{8,}`), "Bearer ***"},
	{regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?-----END [A-Z ]*PRIVATE KEY-----`), "-----BEGIN PRIVATE KEY----- *** -----END PRIVATE KEY-----"},
	{regexp.MustCompile(`\b(AKIA|ASIA)[A-Z0-9]{16}\b`), "${1}***"},
	{regexp.MustCompile(`(?i)\b(licen[cs]e[_ -]?key|passphrase|pass|pwd|sasl[_ -]?password|conn(ection)?[_ -]?string|sharedaccesskey)\s*[:=]\s*("[^"]*"|[^\s,;&]+)`), "${1}=***"},
	{regexp.MustCompile(`(?i)(password|pwd)=([^&\s;]+)`), "${1}=***"},
}

func redactBundleLine(line string) string {
	line = secrets.RedactString(line)
	for _, r := range supportBundleRedactions {
		line = r.re.ReplaceAllString(line, r.repl)
	}
	return line
}

type supportBundleService struct {
	Name    string `json:"name"`
	Replica string `json:"replica,omitempty"`
	Running bool   `json:"running"`
	Lines   int    `json:"lines"`
	Status  string `json:"status"` // ok | not_running | not_deployed | busy | error | truncated
	Error   string `json:"error,omitempty"`
	File    string `json:"file,omitempty"`
}

type supportBundleManifest struct {
	Product       string                 `json:"product"`
	Version       string                 `json:"version"`
	BuildType     string                 `json:"build_type"` // official | source (internal/buildinfo)
	Node          string                 `json:"node"`
	Relayed       bool                   `json:"relayed"`
	SchemaVersion int                    `json:"schema_version"`
	GeneratedAt   time.Time              `json:"generated_at"`
	GeneratedBy   string                 `json:"generated_by"`
	TailPerSvc    int                    `json:"tail_lines_per_service"`
	OldestLine    string                 `json:"oldest_line_time,omitempty"`
	Services      []supportBundleService `json:"services"`
	Notes         []string               `json:"notes"`
}

// collectServiceLog reads a service's latest lines from the update service (it lets go when the stream switches to following or the time expires).
func (s *LogStreamer) collectServiceLog(ctx context.Context, service string) ([]string, string, string, error) {
	ctx, cancel := context.WithTimeout(ctx, supportBundlePerService)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/v1/logs/%s?tail=%d", s.p.base, url.PathEscape(service), supportBundleTail), nil)
	if err != nil {
		return nil, "", "error", err
	}
	req.Header.Set(auth.HeaderInternalToken, s.p.token)
	resp, err := s.p.client.Do(req)
	if err != nil {
		return nil, "", "error", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		var e updaterError
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		if json.Unmarshal(raw, &e) == nil && e.Code != "" {
			return nil, "", e.Code, nil
		}
		return nil, "", "error", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	type ev struct {
		e   updater.LogEvent
		err error
	}
	ch := make(chan ev, 64)
	go func() {
		defer close(ch)
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			var e updater.LogEvent
			if json.Unmarshal(sc.Bytes(), &e) == nil {
				select {
				case ch <- ev{e: e}:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	var lines []string
	replica := ""
	idle := time.NewTimer(supportBundleIdle)
	defer idle.Stop()
	for {
		select {
		case x, ok := <-ch:
			if !ok {
				return lines, replica, "ok", nil
			}
			switch x.e.Type {
			case "start":
				replica = x.e.Replica
			case "line":
				lines = append(lines, redactBundleLine(x.e.Line))
				if len(lines) >= supportBundleTail {
					return lines, replica, "ok", nil
				}
			case "end":
				return lines, replica, "ok", nil
			}
			if !idle.Stop() {
				select {
				case <-idle.C:
				default:
				}
			}
			idle.Reset(supportBundleIdle)
		case <-idle.C:
			return lines, replica, "ok", nil // past lines are over, the stream is waiting in follow mode
		case <-ctx.Done():
			return lines, replica, "ok", nil
		}
	}
}

// SupportBundleHandler: GET /api/v1/system/logs/bundle - the latest logs of all services (masked) + manifest, zip.
func (s *LogStreamer) SupportBundleHandler(w http.ResponseWriter, r *http.Request) {
	u, ok := requireRole(w, r, auth.RoleAdmin)
	if !ok {
		return
	}
	if !s.hasUpdater() {
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, L("Bu düğümde servis günlükleri okunamıyor (güncelleme servisi yok); paket hazırlanamadı.",
			"Service logs cannot be read on this node (no update service); the bundle could not be prepared."))
		return
	}
	ctx := r.Context()
	targets, code := s.updaterTargets(ctx)
	if code != "ok" {
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, L("Servis listesi alınamadı ("+code+")", "The service list could not be read ("+code+")"))
		return
	}
	sort.Slice(targets, func(i, j int) bool { return targets[i].Service < targets[j].Service })
	now := time.Now().UTC()
	man := supportBundleManifest{Product: "QubeSight", Version: buildVersionForMCP(), BuildType: buildinfo.Label(), Node: nodeName(), Relayed: r.Header.Get(patchForwardedHeader) != "",
		GeneratedAt: now, GeneratedBy: u.Username, TailPerSvc: supportBundleTail, Services: []supportBundleService{},
		Notes: []string{
			"Each line is masked twice (passwords, tokens, keys, DSN credentials, licence keys). Review before sharing.",
			"Only this node's services are included; download the bundle on every cluster node for a full picture.",
		}}
	if db := s.p.a.pg(); db != nil {
		_ = db.QueryRowContext(ctx, `SELECT COALESCE(MAX(version),0) FROM schema_migrations`).Scan(&man.SchemaVersion)
	}
	type result struct {
		svc   supportBundleService
		lines []string
	}
	results := make([]result, len(targets))
	sem := make(chan struct{}, supportBundleConcurrency)
	var wg sync.WaitGroup
	for i, t := range targets {
		results[i].svc = supportBundleService{Name: t.Service, Replica: t.Replica, Running: t.Running}
		if !t.Running {
			results[i].svc.Status = "not_running"
			continue
		}
		wg.Add(1)
		go func(i int, name string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			lines, rep, st, err := s.collectServiceLog(ctx, name)
			results[i].lines = lines
			if rep != "" {
				results[i].svc.Replica = rep
			}
			results[i].svc.Status = st
			if err != nil {
				results[i].svc.Error = redactBundleLine(err.Error())
			}
		}(i, t.Service)
	}
	wg.Wait()
	if ctx.Err() != nil {
		return
	}
	fname := fmt.Sprintf("qubesight-support-%s-%s.zip", sanitizeBundleName(firstNonEmpty(man.Node, "node")), now.Format("20060102-150405"))
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+fname+`"`)
	w.Header().Set("Cache-Control", "no-store")
	zw := zip.NewWriter(w)
	total := 0
	for i := range results {
		res := &results[i]
		if len(res.lines) == 0 {
			res.svc.Lines = 0
			man.Services = append(man.Services, res.svc)
			continue
		}
		res.svc.File = "logs/" + sanitizeBundleName(res.svc.Name) + ".log"
		f, err := zw.Create(res.svc.File)
		if err != nil {
			return
		}
		for _, l := range res.lines {
			if total+len(l)+1 > supportBundleMaxBytes {
				res.svc.Status = "truncated"
				break
			}
			n, _ := io.WriteString(f, l+"\n")
			total += n
			res.svc.Lines++
		}
		if ts := leadingTimestamp(res.lines[0]); ts != "" && (man.OldestLine == "" || ts < man.OldestLine) {
			man.OldestLine = ts
		}
		man.Services = append(man.Services, res.svc)
	}
	mf, err := zw.Create("manifest.json")
	if err == nil {
		enc := json.NewEncoder(mf)
		enc.SetIndent("", "  ")
		_ = enc.Encode(man)
	}
	_ = zw.Close()
	names := make([]string, 0, len(man.Services))
	for _, sv := range man.Services {
		names = append(names, sv.Name)
	}
	s.p.a.auditReq(r, AuditCatConfig, "support_bundle_download", "success", "node", firstNonEmpty(man.Node, "local"),
		map[string]any{"services": names, "bytes": total, "relayed": man.Relayed})
}

var bundleNameRe = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

func sanitizeBundleName(s string) string {
	s = bundleNameRe.ReplaceAllString(s, "_")
	if s == "" {
		return "x"
	}
	return s
}

// leadingTimestamp: the RFC3339-like time at the start of the line (if any) - for the manifest's "oldest line" information.
var leadingTSRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}`)

func leadingTimestamp(line string) string {
	return leadingTSRe.FindString(strings.TrimSpace(line))
}

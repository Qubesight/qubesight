// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"strconv"
	"strings"
	"time"
)

const guardiumSNMPP230Warning = "Guardium p230 yüklü ve SNMP GET yanıt vermiyor. IBM DT498574 kusurunda nftables geçişi SNMP/161 trafiğini engelleyebilir. p9997 sağlık kontrolü ön koşulunu doğrulayıp SNMP düzeltmesini içeren p233 veya IBM'in önerdiği daha yeni yamaya yükseltmeyi planlayın. Yama kurulumu cihazı yeniden başlatır."
const guardiumSNMPP230NoticeURL = "https://www.ibm.com/support/pages/node/7285635"

type guardiumSNMPPatchCacheEntry struct {
	checkedAt time.Time
	level     int
}

type guardiumSNMPCLICredentials struct {
	username string
	password string
}

// The patch report includes health-check and application patches. Only a
// successfully installed Guardium Patch Update (GPU) determines this warning.
func guardiumInstalledGPUPatchLevel(output string) int {
	latest := 0
	complete := false
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "=>"))
		if strings.EqualFold(line, "ok") {
			complete = true
		}
		fields := strings.Fields(line)
		if len(fields) == 0 || !strings.Contains(strings.ToLower(line), "guardium patch update (gpu)") ||
			!strings.Contains(strings.ToLower(line), "done: patch installation succeeded") {
			continue
		}
		level, err := strconv.Atoi(fields[0])
		if err == nil && level > latest {
			latest = level
		}
	}
	if !complete {
		return 0
	}
	return latest
}

// Patch inspection is read-only and runs only after an SNMP timeout. Cache
// results briefly to avoid opening a CLI session on every scheduled sample.
func (gm *GuardiumManager) annotateSNMPP230Timeout(ctx context.Context, sample *GuardiumSNMPSample, credentials guardiumSNMPCLICredentials, forceRefresh bool) {
	if sample == nil || sample.Status == "up" || !strings.Contains(strings.ToLower(sample.Error), "timeout") ||
		credentials.password == "" || ctx.Err() != nil {
		return
	}
	gm.snmpPatchMu.Lock()
	cacheKey := sample.CMIP + "|" + sample.IP
	entry, cached := gm.snmpPatchCache[cacheKey]
	gm.snmpPatchMu.Unlock()
	cacheTTL := 30 * time.Minute
	if entry.level == 0 {
		cacheTTL = 2 * time.Minute
	}
	if forceRefresh || !cached || time.Since(entry.checkedAt) >= cacheTTL {
		level := 0
		if output, err := gm.callHealthSSH(sample.IP, credentials.username, credentials.password, "show system patch installed"); err == nil {
			level = guardiumInstalledGPUPatchLevel(output)
		}
		entry = guardiumSNMPPatchCacheEntry{checkedAt: time.Now(), level: level}
		gm.snmpPatchMu.Lock()
		if gm.snmpPatchCache == nil {
			gm.snmpPatchCache = make(map[string]guardiumSNMPPatchCacheEntry)
		}
		gm.snmpPatchCache[cacheKey] = entry
		gm.snmpPatchMu.Unlock()
	}
	if entry.level != 230 {
		return
	}
	if sample.Details == nil {
		sample.Details = make(map[string]string)
	}
	sample.Details["patch_level"] = "p230"
	sample.Details["warning_code"] = "guardium_snmp_p230_firewall"
	sample.Details["warning"] = guardiumSNMPP230Warning
	sample.Details["warning_url"] = guardiumSNMPP230NoticeURL
}

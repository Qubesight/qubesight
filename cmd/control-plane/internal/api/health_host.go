// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

// Host resource alerts (2.0.139, docs/ALARMS_CLUSTER_SILENCE_AND_HOST.md C2, AM8, AM11). Four state types, per node:
//   - health_host_disk: warning 80% (medium), critical 90% (high); fingerprint host_disk|<node>|<disk>. The built-in "health-disk" rule is migrated
//     to this type (SeedBuiltinRules, AM11); the old health_disk type remains registered for custom rules but produces no
//     result while an active health_host_disk rule exists: one disk never produces two alerts.
//   - health_host_memory: used >= 90%, for 10 minutes (host_metrics). Fingerprint host_mem|<node>.
//   - health_host_cpu: 15-minute average >= 90%. Fingerprint host_cpu|<node>.
//   - health_disk_forecast: days left to the protection threshold < 14. Fingerprint disk_forecast|<node>|<disk>. Not produced with less than 3 days of history.
// Memory and CPU are evaluated only if measured with the server's /proc (AM8): a container limit (e.g. a 1 GB worker) would produce alerts for nothing.
// The witness is not measured and produces no alert.

import (
	"context"
	"fmt"
	"time"

	"github.com/qubesight/control-plane/internal/chlimit"
	"github.com/qubesight/control-plane/internal/hostres"
	"github.com/qubesight/control-plane/internal/notify"
)

// hostNodeLabel is the node's name in texts.
func hostNodeLabel(n hostNode) Loc {
	if n.Node == "" {
		return L("bu sunucu", "this server")
	}
	return L(n.Node, n.Node)
}

// diskPathLabel: the disk's path or name on the server.
func diskPathLabel(d hostres.Disk) string {
	if d.Label != "" && d.Source != hostres.SourceClickHouse {
		return d.Name + " (" + d.Label + ")"
	}
	if d.Source == hostres.SourceClickHouse {
		return "ClickHouse (" + d.Label + ")"
	}
	return d.Name
}

// hostDiskMatches: disk usage per node (path disks or the ClickHouse fallback; the same file system is a single disk).
func hostDiskMatches(v hostResourcesView, warn, critical float64) []Match {
	var ms []Match
	for _, n := range v.Nodes {
		// Witness: if its measurement is stale (older than 15 min) it produces no alert; there is no memory/CPU alert for the witness (the functions below skip it).
		if n.Role == hostRoleWitness && !n.Measured {
			continue
		}
		nl := hostNodeLabel(n)
		for _, d := range n.Disks {
			lv := hostres.DiskLevel(d, warn, critical)
			if lv == hostres.LevelNone {
				continue
			}
			sev, word, wordEN := "medium", "Disk doluyor", "Disk filling up"
			if lv == hostres.LevelCritical {
				sev, word, wordEN = "high", "Disk dolu", "Disk full"
			}
			free := float64(d.Free) / (1 << 30)
			path := diskPathLabel(d)
			sum := fmt.Sprintf("%s düğümünde %s %%%.1f dolu (inode %%%.0f); boş %.1f GB.", nl.TR, path, d.UsedPercent, d.InodePct, free)
			sumEN := fmt.Sprintf("On %s, %s is %.1f%% full (inodes %.0f%%); %.1f GB free.", nl.EN, path, d.UsedPercent, d.InodePct, free)
			if n.ForecastText != nil && d.Has(n.DataDisk) {
				sum += " " + n.ForecastText.TR + "."
				sumEN += " " + n.ForecastText.EN + "."
			}
			sum += " Yapılacak: " + n.Guidance.TR + "."
			sumEN += " What to do: " + n.Guidance.EN + "."
			if n.DocsURL != "" {
				sum += " " + n.DocsURL
				sumEN += " " + n.DocsURL
			}
			ev := map[string]any{"node": n.Node, "disk": d.Name, "path": d.Label, "source": d.Source, "used_percent": d.UsedPercent, "inode_percent": d.InodePct,
				"free_bytes": d.Free, "total_bytes": d.Total, "level": lv, "warn_percent": warn, "critical_percent": critical}
			if n.Forecast != nil && n.Forecast.DaysLeft != nil && d.Has(n.DataDisk) {
				ev["days_left"] = *n.Forecast.DaysLeft
			}
			ms = append(ms, Match{
				Fingerprint: "host_disk|" + n.Node + "|" + d.Name, Severity: sev, Count: 1,
				Title:     fmt.Sprintf("%s: %s, %s %%%.0f", word, nl.TR, path, d.UsedPercent),
				TitleEN:   fmt.Sprintf("%s: %s, %s at %.0f%%", wordEN, nl.EN, path, d.UsedPercent),
				Summary:   sum,
				SummaryEN: sumEN,
				Evidence:  ev,
				Fields: []notify.Field{{Name: "Düğüm", Value: nl.TR, ValueEN: nl.EN}, {Name: "Disk", Value: path, ValueEN: path},
					{Name: "Kullanım", Value: fmt.Sprintf("%%%.1f", d.UsedPercent), ValueEN: fmt.Sprintf("%.1f%%", d.UsedPercent)},
					{Name: "Boş", Value: fmt.Sprintf("%.1f GB", free), ValueEN: fmt.Sprintf("%.1f GB", free)}},
			})
		}
	}
	return ms
}

// hostMemMatches: server memory has been above the threshold for "minutes" minutes (only nodes measured with the server's /proc).
func hostMemMatches(v hostResourcesView, samples map[string][]hostres.MemSample, threshold float64, minutes int, now time.Time, fallback string) []Match {
	var ms []Match
	for _, n := range v.Nodes {
		if n.Role == hostRoleWitness || !n.MemCPUEvaluated || n.Memory == nil {
			continue
		}
		var ss []hostres.MemSample
		for _, k := range metricsNodeKeys(n.Node, fallback) {
			ss = append(ss, samples[k]...)
		}
		if !hostres.MemHighFor(ss, threshold, minutes, now) {
			continue
		}
		nl, what := hostNodeLabel(n), memWhat(n.Memory.Limited)
		avail := float64(n.Memory.Available) / (1 << 30)
		ms = append(ms, Match{
			Fingerprint: "host_mem|" + n.Node, Count: 1,
			Title:     fmt.Sprintf("Bellek dolu: %s %%%.0f", nl.TR, n.Memory.UsedPercent),
			TitleEN:   fmt.Sprintf("Memory full: %s at %.0f%%", nl.EN, n.Memory.UsedPercent),
			Summary:   fmt.Sprintf("%s düğümünde %s belleği %d dakikadır %%%.0f'in üstünde (şu an %%%.1f, kullanılabilir %.1f GB). Bellek tükenirse bileşenler yeniden başlar ve log alımı gecikir. Yapılacak: belleği büyütün ya da bileşen sınırlarını gözden geçirin.", nl.TR, what.TR, minutes, threshold, n.Memory.UsedPercent, avail),
			SummaryEN: fmt.Sprintf("On %s, memory of %s has been above %.0f%% for %d minutes (now %.1f%%, %.1f GB available). If memory runs out, components restart and log intake is delayed. What to do: add memory or review the component limits.", nl.EN, what.EN, threshold, minutes, n.Memory.UsedPercent, avail),
			Evidence:  map[string]any{"node": n.Node, "used_percent": n.Memory.UsedPercent, "available_bytes": n.Memory.Available, "total_bytes": n.Memory.Total, "source": n.Memory.Source, "threshold_percent": threshold, "minutes": minutes},
			Fields: []notify.Field{{Name: "Düğüm", Value: nl.TR, ValueEN: nl.EN},
				{Name: "Kullanım", Value: fmt.Sprintf("%%%.1f", n.Memory.UsedPercent), ValueEN: fmt.Sprintf("%.1f%%", n.Memory.UsedPercent)}},
		})
	}
	return ms
}

// chHostMemory is the server's memory for the ClickHouse limit rule: the worker's own measurement when it reads the server's /proc, otherwise what
// ClickHouse reports (OSMemoryTotal). The worker's container view is never used (its cgroup limit is not the server). 0 = unknown: no guess.
func chHostMemory(n hostNode) uint64 {
	if n.Memory != nil && n.Memory.Source == hostres.SourceHost && n.Memory.Total > 0 {
		return n.Memory.Total
	}
	return n.CHHostMem
}

// chMemLimitMatches: the memory ceiling ClickHouse works with is far below what the host allows (internal/chlimit, the one sizing rule). The host's
// memory comes from chHostMemory, so installs that came by update (no /proc mount in the worker) are covered too; a ClickHouse container without a
// limit sees the host and never qualifies. Fingerprint ch_mem_limit|<node>. Found on the lab on Dec 11 (full pass F3): node 1 had a 4.3 GB
// container on a 31 GB host; round 9 showed the finding never fired there because the worker had no /proc mount.
// The fix is an operator action: ./install.sh --resize-clickhouse (one node at a time; it refuses while another replica is not healthy).
func chMemLimitMatches(v hostResourcesView, percent float64) []Match {
	ms, _ := chMemLimitEval(v, percent)
	return ms
}

// chMemLimitEval is chMemLimitMatches plus the fingerprints of nodes whose facts are unknown or too old this round: an open finding for such a node
// must neither be re-reported nor closed (the evaluator cannot see it, which says nothing about the limit; R10-1).
func chMemLimitEval(v hostResourcesView, percent float64) (ms []Match, keep []string) {
	for _, n := range v.Nodes {
		hostMem := chHostMemory(n)
		if n.Role == hostRoleWitness {
			continue
		}
		// The ceiling is above what the container limit allows: ClickHouse does not see the limit (ClickHouse 24.3 on Docker 29 / cgroup v2), so a
		// heavy query is killed by the kernel instead of failing with a memory error. Fixed by the start wrapper (2.0.140 compose file).
		if chlimit.CeilingAboveLimit(n.CHMemCap, n.CHLimit) {
			ms = append(ms, chMemCeilingMatch(n))
			continue
		}
		if n.CHMemCap == 0 || hostMem == 0 {
			keep = append(keep, "ch_mem_limit|"+n.Node)
			continue
		}
		if !chlimit.FarBelow(n.CHMemCap, hostMem, percent) {
			continue
		}
		nl := hostNodeLabel(n)
		have := float64(n.CHMemCap) / (1 << 30)
		host := float64(hostMem) / (1 << 30)
		rec := chlimit.Recommended(hostMem)
		ms = append(ms, Match{
			Fingerprint: "ch_mem_limit|" + n.Node, Severity: "medium", Count: 1,
			Title:     fmt.Sprintf("ClickHouse belleği sunucudan çok az: %s", nl.TR),
			TitleEN:   fmt.Sprintf("ClickHouse memory limit far below the host: %s", nl.EN),
			Summary:   fmt.Sprintf("%s düğümünde ClickHouse en fazla %.1f GB kullanabiliyor, sunucunun belleği %.1f GB. Büyük sorgular (ör. bir yıllık metin araması) bellek sınırına takılıp dakikalarca sürebilir. Yapılacak: bu düğümde 2.0.140 paketindeki ./install.sh --resize-clickhouse komutunu çalıştırın (sınır %s olur; yalnız ClickHouse yeniden oluşur, veri kalır; kümede düğümleri sırayla çalıştırın, diğer kopya sağlıklı değilse komut durur). Sınırı bilerek düşük tuttuysanız bu uyarıyı yok sayın.", nl.TR, have, host, rec),
			SummaryEN: fmt.Sprintf("On %s, ClickHouse can use at most %.1f GB while the server has %.1f GB of memory. Big queries (for example a one-year text search) hit the memory limit and can take minutes. What to do: on this node run ./install.sh --resize-clickhouse from the 2.0.140 bundle (the limit becomes %s; only ClickHouse is recreated, data stays; in a cluster run it node by node, it stops while another replica is not healthy). If you keep the limit low on purpose, ignore this alert.", nl.EN, have, host, rec),
			Evidence:  map[string]any{"node": n.Node, "clickhouse_memory_cap_bytes": n.CHMemCap, "host_memory_bytes": hostMem, "host_memory_source": chHostMemorySource(n), "recommended_limit": rec, "percent_of_recommended_below": percent},
			Fields: []notify.Field{{Name: "Düğüm", Value: nl.TR, ValueEN: nl.EN},
				{Name: "ClickHouse üst sınırı", NameEN: "ClickHouse ceiling", Value: fmt.Sprintf("%.1f GB", have), ValueEN: fmt.Sprintf("%.1f GB", have)},
				{Name: "Sunucu belleği", NameEN: "Server memory", Value: fmt.Sprintf("%.1f GB", host), ValueEN: fmt.Sprintf("%.1f GB", host)}},
		})
	}
	return ms, keep
}

// chMemCeilingMatch is the finding for a ClickHouse whose memory ceiling is not derived from its container limit (same fingerprint as the other
// ch_mem_limit finding: one remedy, one open alert per node).
func chMemCeilingMatch(n hostNode) Match {
	nl := hostNodeLabel(n)
	ceil := float64(n.CHMemCap) / (1 << 30)
	lim := float64(n.CHLimit) / (1 << 30)
	allowed := float64(chlimit.Ceiling(n.CHLimit)) / (1 << 30)
	return Match{
		Fingerprint: "ch_mem_limit|" + n.Node, Severity: "medium", Count: 1,
		Title:     fmt.Sprintf("ClickHouse bellek sınırını görmüyor: %s", nl.TR),
		TitleEN:   fmt.Sprintf("ClickHouse does not see its memory limit: %s", nl.EN),
		Summary:   fmt.Sprintf("%s düğümünde ClickHouse konteyneri %.1f GB ile sınırlı ama ClickHouse kendini %.1f GB'a kadar kullanabilir sanıyor (olması gereken en çok %.1f GB). Ağır bir sorgu sınırı aşarsa sorgu hata vermek yerine ClickHouse sunucu tarafından kapatılır ve birkaç saniye için yeniden başlar (veri kaybolmaz). Yapılacak: bu düğümde 2.0.140 paketini kurulum dizinine açıp ./install.sh --resize-clickhouse komutunu çalıştırın (yalnız ClickHouse yeniden oluşur, veri kalır; kümede düğümleri sırayla çalıştırın).", nl.TR, lim, ceil, allowed),
		SummaryEN: fmt.Sprintf("On %s, the ClickHouse container is limited to %.1f GB but ClickHouse believes it can use up to %.1f GB (it should be at most %.1f GB). If a heavy query passes the limit, the server kills ClickHouse instead of the query failing with an error; it restarts within seconds (no data is lost). What to do: on this node unpack the 2.0.140 bundle into the install directory and run ./install.sh --resize-clickhouse (only ClickHouse is recreated, data stays; in a cluster run it node by node).", nl.EN, lim, ceil, allowed),
		Evidence:  map[string]any{"node": n.Node, "clickhouse_memory_cap_bytes": n.CHMemCap, "container_limit_bytes": n.CHLimit, "allowed_ceiling_bytes": chlimit.Ceiling(n.CHLimit), "kind": "ceiling_above_container_limit"},
		Fields: []notify.Field{{Name: "Düğüm", Value: nl.TR, ValueEN: nl.EN},
			{Name: "ClickHouse üst sınırı", NameEN: "ClickHouse ceiling", Value: fmt.Sprintf("%.1f GB", ceil), ValueEN: fmt.Sprintf("%.1f GB", ceil)},
			{Name: "Konteyner sınırı", NameEN: "Container limit", Value: fmt.Sprintf("%.1f GB", lim), ValueEN: fmt.Sprintf("%.1f GB", lim)}},
	}
}

// chHostMemorySource names where chHostMemory took the number from (evidence of the finding).
func chHostMemorySource(n hostNode) string {
	if n.Memory != nil && n.Memory.Source == hostres.SourceHost && n.Memory.Total > 0 {
		return "worker_host_proc"
	}
	return "clickhouse_os_memory_total"
}

// hostMonitorMatches: a measured node whose worker has no mount of the server's /proc (an install that came by GUI patch: patches replace images, not the
// compose file), so the memory and CPU alarms are not evaluated. Silent is not acceptable: one low finding per node says so and what to do.
// Fingerprint host_monitor|<node>. The same condition shows the amber notice on Status > Server resources.
func hostMonitorMatches(v hostResourcesView) []Match {
	var ms []Match
	for _, n := range v.Nodes {
		if n.Role == hostRoleWitness || !n.Measured || n.MemCPUEvaluated || !n.MountsMissing {
			continue
		}
		nl := hostNodeLabel(n)
		do, doEN := "kurulum dizinine 2.0.140 paketini açıp ./install.sh --recreate çalıştırın (tek sunucu)", "unpack the 2.0.140 bundle into the install directory and run ./install.sh --recreate (single server)"
		if v.Cluster {
			do = "Sistem ve Küme → Küme → Düğüm dosyalarını yeniden üret önizlemesi yalnız worker'ı yeniden oluşturan komutları verir (sihirbazla eklenmiş düğüm: aynı ekran yeniden üretir); ilk düğümde ./install.sh --recreate kullanmayın"
			doEN = "System & Cluster → Cluster → Re-render node files: the preview gives commands that recreate only the worker (a node added by the wizard is re-rendered there); do not use ./install.sh --recreate on the first node"
		}
		ms = append(ms, Match{
			Fingerprint: "host_monitor|" + n.Node, Severity: "low", Count: 1,
			Title:     fmt.Sprintf("Sunucu bellek ve işlemci izlenmiyor: %s", nl.TR),
			TitleEN:   fmt.Sprintf("Host memory and CPU monitoring is not active: %s", nl.EN),
			Summary:   fmt.Sprintf("%s düğümünde worker'ın sunucu /proc bağlaması yok (kurulum arayüzden yamayla güncellendi; yamalar compose dosyasını değiştirmez), bu yüzden bellek ve işlemci alarmları değerlendirilmiyor. Yapılacak: %s. Diskler ClickHouse'tan okunmaya devam eder.", nl.TR, do),
			SummaryEN: fmt.Sprintf("On %s, the worker has no mount of the server's /proc (the install was updated by a GUI patch, and patches do not change the compose file), so the memory and CPU alarms are not evaluated. What to do: %s. Disks are still read from ClickHouse.", nl.EN, doEN),
			Evidence:  map[string]any{"node": n.Node, "mounts_missing": true, "mem_cpu_evaluated": false},
			Fields:    []notify.Field{{Name: "Düğüm", Value: nl.TR, ValueEN: nl.EN}},
		})
	}
	return ms
}

// hostCPUMatches: the 15-minute CPU average is above the threshold (only nodes measured with the server's /proc).
func hostCPUMatches(v hostResourcesView, threshold float64) []Match {
	var ms []Match
	for _, n := range v.Nodes {
		if n.Role == hostRoleWitness || !n.MemCPUEvaluated || !hostres.CPUHigh(n.CPU, threshold) {
			continue
		}
		nl, what := hostNodeLabel(n), memWhat(n.CPU.Limited)
		ms = append(ms, Match{
			Fingerprint: "host_cpu|" + n.Node, Count: 1,
			Title:     fmt.Sprintf("İşlemci yükü yüksek: %s %%%.0f (15 dk)", nl.TR, n.CPU.Avg15),
			TitleEN:   fmt.Sprintf("High CPU load: %s at %.0f%% (15 min)", nl.EN, n.CPU.Avg15),
			Summary:   fmt.Sprintf("%s düğümünde %s işlemcisinin son 15 dakikalık ortalaması %%%.1f (eşik %%%.0f, %.0f çekirdek). Yük sürerse log işleme geride kalır. Yapılacak: çekirdek ekleyin ya da yükü (ör. ağır raporlar, geri yüklemeler) gözden geçirin.", nl.TR, what.TR, n.CPU.Avg15, threshold, n.CPU.Cores),
			SummaryEN: fmt.Sprintf("On %s, the 15-minute CPU average of %s is %.1f%% (threshold %.0f%%, %.0f cores). If the load persists, log processing falls behind. What to do: add cores or review the load (e.g. heavy reports, restores).", nl.EN, what.EN, n.CPU.Avg15, threshold, n.CPU.Cores),
			Evidence:  map[string]any{"node": n.Node, "avg15_percent": n.CPU.Avg15, "busy_percent": n.CPU.BusyPercent, "cores": n.CPU.Cores, "source": n.CPU.Source, "threshold_percent": threshold},
			Fields: []notify.Field{{Name: "Düğüm", Value: nl.TR, ValueEN: nl.EN},
				{Name: "15 dk ortalama", NameEN: "15-min average", Value: fmt.Sprintf("%%%.1f", n.CPU.Avg15), ValueEN: fmt.Sprintf("%.1f%%", n.CPU.Avg15)}},
		})
	}
	return ms
}

// diskForecastMatches: the days left for the data disk to reach the protection threshold are fewer than "days" (none with less than 3 days of history or if retention fits).
func diskForecastMatches(v hostResourcesView, days float64) []Match {
	var ms []Match
	for _, n := range v.Nodes {
		if n.Role == hostRoleWitness || n.Forecast == nil || !n.Forecast.Alarming(days) {
			continue
		}
		f := *n.Forecast
		nl := hostNodeLabel(n)
		d, _ := n.dataDisk()
		path := diskPathLabel(d)
		txt := forecastText(f)
		ms = append(ms, Match{
			Fingerprint: "disk_forecast|" + n.Node + "|" + n.DataDisk, Count: 1,
			Title:     fmt.Sprintf("Disk %s gün içinde dolacak: %s", daysStr(f.DaysLeft), nl.TR),
			TitleEN:   fmt.Sprintf("Disk full in %s days: %s", daysStr(f.DaysLeft), nl.EN),
			Summary:   fmt.Sprintf("%s düğümünde %s, bu hızla %s gün içinde %%%.0f eşiğine ulaşır. %s. Yapılacak: %s.", nl.TR, path, daysStr(f.DaysLeft), f.GuardPercent, txt.TR, n.Guidance.TR),
			SummaryEN: fmt.Sprintf("On %s, %s reaches the %.0f%% threshold in %s days at the current rate. %s. What to do: %s.", nl.EN, path, f.GuardPercent, daysStr(f.DaysLeft), txt.EN, n.Guidance.EN),
			Evidence: map[string]any{"node": n.Node, "disk": n.DataDisk, "days_left": *f.DaysLeft, "growth_bytes_per_day": f.GrowthPerDay, "guard_percent": f.GuardPercent,
				"retention_days": f.RetentionDays, "suggest_retention_days": f.SuggestRetentionDays, "days_limit": days},
			Fields: []notify.Field{{Name: "Düğüm", Value: nl.TR, ValueEN: nl.EN},
				{Name: "Kalan gün", NameEN: "Days left", Value: daysStr(f.DaysLeft), ValueEN: daysStr(f.DaysLeft)},
				{Name: "Günlük büyüme", NameEN: "Daily growth", Value: gbStr(f.GrowthPerDay), ValueEN: gbStr(f.GrowthPerDay)}},
		})
	}
	return ms
}

// ---- evaluators ----

func evalHealthHostDisk(ctx context.Context, e *AlertEngine, ec evalContext) (evalResult, error) {
	warn := pFloat(ec.Rule.Params, "warn_percent", 80)
	crit := pFloat(ec.Rule.Params, "critical_percent", 90)
	v := e.asr().hostResources(ctx, true)
	return stateful(hostDiskMatches(v, warn, crit)), nil
}

func evalHealthHostMemory(ctx context.Context, e *AlertEngine, ec evalContext) (evalResult, error) {
	thr := pFloat(ec.Rule.Params, "percent", 90)
	minutes := pInt(ec.Rule.Params, "minutes", 10)
	v := e.asr().hostResources(ctx, false)
	if e.gm == nil || e.gm.Repo == nil || e.gm.Repo.Conn == nil {
		_, keep := chMemLimitEval(v, 60)
		return statefulKeep(nil, keep), nil
	}
	// The same rule family also says when ClickHouse's own memory limit is far below the host and when memory/CPU monitoring is not active on a
	// node (2.0.140): neither depends on the samples.
	chm, keep := chMemLimitEval(v, pFloat(ec.Rule.Params, "clickhouse_limit_percent", 60))
	limitMatches := append(chm, hostMonitorMatches(v)...)
	now := ec.Now
	if now.IsZero() {
		now = time.Now()
	}
	samples, err := loadMemSamples(ctx, e.gm.Repo.Conn, minutes, now)
	if err != nil {
		// The table does not exist yet (no worker has written a measurement): counted as no problem, the alert engine does not fail.
		return statefulKeep(limitMatches, keep), nil
	}
	return statefulKeep(append(hostMemMatches(v, samples, thr, minutes, now, hostFallbackNode(ctx, e)), limitMatches...), keep), nil
}

func evalHealthHostCPU(ctx context.Context, e *AlertEngine, ec evalContext) (evalResult, error) {
	thr := pFloat(ec.Rule.Params, "percent", 90)
	return stateful(hostCPUMatches(e.asr().hostResources(ctx, false), thr)), nil
}

func evalHealthDiskForecast(ctx context.Context, e *AlertEngine, ec evalContext) (evalResult, error) {
	days := pFloat(ec.Rule.Params, "days", 14)
	return stateful(diskForecastMatches(e.asr().hostResources(ctx, true), days)), nil
}

// hostFallbackNode: the owner of measurements with an empty name (the first installed node in a cluster, this node on a single server).
func hostFallbackNode(ctx context.Context, e *AlertEngine) string {
	if db := e.asr().pg(); db != nil {
		if sp, ok, err := loadClusterSpec(ctx, db); err == nil && ok && clusterSourceNode(sp) != "" {
			return clusterSourceNode(sp)
		}
	}
	return selfNodeName()
}

// hostDiskRuleActive: is there an active health_host_disk rule (if so the old health_disk type produces no result: one disk does not produce two alerts).
func hostDiskRuleActive(ctx context.Context, e *AlertEngine) bool {
	db := e.pg()
	if db == nil {
		return false
	}
	var ok bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM alert_rules WHERE kind = 'health_host_disk' AND enabled)`).Scan(&ok); err != nil {
		return false
	}
	return ok
}

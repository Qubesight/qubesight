// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"time"

	"github.com/qubesight/control-plane/internal/coldtier"
)

// Archive disk reserve (2.0.140, design section 3 "Witness disk full"). When the free space on the file system of the product-managed archive (the local MinIO or the MinIO on the witness node) falls under the reserve
// the runner PAUSES export and daily merge (reads continue); the alarms are cold_store|disk_low (high) and cold_store|disk_full (critical). When space is freed
// the transfer resumes by itself and no gap is left: the transfer boundary is the data (the newest block in cold_blocks), during the pause the rows wait in ClickHouse and the next round
// continues from the boundary; rewrites go to the same key (s3_truncate_on_insert=1).
//
// Reserve: max(10 GiB, 10%); on the witness, since it may share the disk with the cluster votes (etcd/Keeper), max(20 GiB, 15%). Full: free < max(2 GiB, 2%). The pause is lifted when free space reaches the reserve + max(1 GiB, 2%)
// (prevents flapping). Not valid for company S3 (external, without a witness): the disk is not the product's.

const archiveDiskKey = "cold_tier_archive_disk"

// ColdArchiveDisk: the state of the archive file system (API + alarm).
type ColdArchiveDisk struct {
	Known        bool       `json:"known"`
	Where        string     `json:"where,omitempty"` // witness | node
	Node         string     `json:"node,omitempty"`
	Path         string     `json:"path,omitempty"`
	TotalBytes   uint64     `json:"total_bytes"`
	FreeBytes    uint64     `json:"free_bytes"`
	ReserveBytes uint64     `json:"reserve_bytes"`
	FullBytes    uint64     `json:"full_bytes"`
	Shared       bool       `json:"shared_with_votes,omitempty"`
	Level        string     `json:"level"` // ok | low | full
	Paused       bool       `json:"paused"`
	PausedSince  *time.Time `json:"paused_since,omitempty"`
	CheckedAt    time.Time  `json:"checked_at"`
}

const gib = uint64(1) << 30

func maxU(a, b uint64) uint64 {
	if a > b {
		return a
	}
	return b
}

// archiveDiskLevels: the reserve and "full" thresholds (bytes).
func archiveDiskLevels(total uint64, shared bool) (reserve, full uint64) {
	if shared {
		reserve = maxU(20*gib, total/100*15)
	} else {
		reserve = maxU(10*gib, total/10)
	}
	full = maxU(2*gib, total/100*2)
	return
}

// archiveDiskHook: test only; gives (total, free, shared with the witness).
var archiveDiskHook func(ctx context.Context) (total, free uint64, shared, ok bool)

// archiveDiskMeasure: the disk of the product-managed archive. In witness placement the witness's last measurement (fresher than 15 min), in local mode this server's data disk.
func (s *ColdTierService) archiveDiskMeasure(ctx context.Context, cfg coldtier.Config) ColdArchiveDisk {
	d := ColdArchiveDisk{CheckedAt: time.Now().UTC()}
	if archiveDiskHook != nil {
		if t, f, sh, ok := archiveDiskHook(ctx); ok {
			d.Known, d.TotalBytes, d.FreeBytes, d.Shared, d.Where = true, t, f, sh, "witness"
		}
		return d
	}
	if s.a == nil {
		return d
	}
	switch {
	case cfg.Placement == "witness":
		return s.witnessArchiveDisk(ctx, d)
	case cfg.Mode == coldtier.ModeLocal:
		v := s.a.hostResources(ctx, false)
		for _, n := range v.Nodes {
			if !n.Self {
				continue
			}
			if disk, ok := n.dataDisk(); ok && disk.Total > 0 {
				d.Known, d.Where, d.Node, d.Path = true, "node", n.Node, disk.Label
				d.TotalBytes, d.FreeBytes = disk.Total, disk.Free
			}
		}
	}
	return d
}

// archiveDiskGate: measures the state, gives the pause decision (with hysteresis) and writes it persistently. true = export and merge are skipped in this round.
func (s *ColdTierService) archiveDiskGate(ctx context.Context, cfg coldtier.Config) bool {
	d := s.archiveDiskMeasure(ctx, cfg)
	prev := s.loadArchiveDisk(ctx)
	if !d.Known || d.TotalBytes == 0 {
		if prev.Known || prev.Paused { // cannot be measured: the old decision is deleted (no pause in an unknown state)
			s.saveArchiveDisk(ctx, ColdArchiveDisk{CheckedAt: d.CheckedAt, Level: "ok"})
		}
		return false
	}
	d.ReserveBytes, d.FullBytes = archiveDiskLevels(d.TotalBytes, d.Shared)
	resume := d.ReserveBytes + maxU(gib, d.TotalBytes/100*2)
	switch {
	case d.FreeBytes < d.FullBytes:
		d.Level, d.Paused = "full", true
	case d.FreeBytes < d.ReserveBytes:
		d.Level, d.Paused = "low", true
	case prev.Paused && d.FreeBytes < resume:
		d.Level, d.Paused = "low", true // hysteresis: it continues until it rises slightly above the reserve
	default:
		d.Level = "ok"
	}
	if d.Paused {
		if prev.Paused && prev.PausedSince != nil {
			d.PausedSince = prev.PausedSince
		} else {
			now := time.Now().UTC()
			d.PausedSince = &now
			log.Printf("[coldtier] the archive disk is below the reserve (free %.1f GiB, reserve %.1f GiB): export and merge paused", float64(d.FreeBytes)/float64(gib), float64(d.ReserveBytes)/float64(gib))
		}
	} else if prev.Paused {
		log.Printf("[coldtier] the archive disk is above the reserve (free %.1f GiB): export continues (resumes from the transfer limit, no gap)", float64(d.FreeBytes)/float64(gib))
	}
	s.saveArchiveDisk(ctx, d)
	return d.Paused
}

func (s *ColdTierService) saveArchiveDisk(ctx context.Context, d ColdArchiveDisk) {
	db := s.db()
	if db == nil {
		return
	}
	raw, _ := json.Marshal(d)
	_, _ = db.ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW()) ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, archiveDiskKey, string(raw))
}

func (s *ColdTierService) loadArchiveDisk(ctx context.Context) ColdArchiveDisk {
	var d ColdArchiveDisk
	db := s.db()
	if db == nil {
		return d
	}
	var raw []byte
	if db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, archiveDiskKey).Scan(&raw) == nil {
		_ = json.Unmarshal(raw, &d)
	}
	return d
}

// archiveDiskMatches: alarm matches (cold_store|disk_low, cold_store|disk_full). Not produced if the record is older than 15 minutes (cannot be measured).
func archiveDiskMatches(d ColdArchiveDisk, now time.Time) []Match {
	if !d.Known || d.Level == "" || d.Level == "ok" || now.Sub(d.CheckedAt) > 15*time.Minute {
		return nil
	}
	where, whereEN := "ürünün yönettiği arşivin diski", "the disk of the product-managed archive"
	if d.Node != "" {
		where, whereEN = fmt.Sprintf("%s düğümünün arşiv diski", d.Node), fmt.Sprintf("the archive disk of node %s", d.Node)
	}
	free, reserve := float64(d.FreeBytes)/float64(gib), float64(d.ReserveBytes)/float64(gib)
	ev := map[string]any{"node": d.Node, "free_bytes": d.FreeBytes, "total_bytes": d.TotalBytes, "reserve_bytes": d.ReserveBytes, "level": d.Level, "paused": d.Paused}
	if d.Level == "full" {
		return []Match{{Fingerprint: "cold_store|disk_full", Severity: "critical", Count: 1, Evidence: ev,
			Title:     "Arşiv diski dolu: dışa aktarım durdu",
			TitleEN:   "Archive disk full: exports stopped",
			Summary:   fmt.Sprintf("%s dolu (boş %.1f GiB, rezerv %.1f GiB). Yeni günlük dışa aktarılmıyor ve birleştirme duruyor; satırlar ClickHouse'ta bekliyor, okumalar sürüyor. Yapılacak: diski büyütün ya da arşivin saklama süresini kısaltın.", where, free, reserve),
			SummaryEN: fmt.Sprintf("%s is full (%.1f GiB free, reserve %.1f GiB). New logs are not exported and merging is stopped; rows wait in ClickHouse and reads continue. What to do: enlarge the disk or shorten the archive retention.", whereEN, free, reserve)}}
	}
	return []Match{{Fingerprint: "cold_store|disk_low", Severity: "high", Count: 1, Evidence: ev,
		Title:     "Arşiv diski rezervin altında: dışa aktarım duraklatıldı",
		TitleEN:   "Archive disk below the reserve: exports paused",
		Summary:   fmt.Sprintf("%s rezervin altına indi (boş %.1f GiB, rezerv %.1f GiB). Dışa aktarım ve birleştirme duraklatıldı; yer açılınca kendiliğinden sürer ve aktarım sınırından devam eder (boşluk kalmaz). Yapılacak: diski büyütün ya da saklama süresini kısaltın.", where, free, reserve),
		SummaryEN: fmt.Sprintf("%s dropped below the reserve (%.1f GiB free, reserve %.1f GiB). Exports and merging are paused; they resume by themselves when space is freed, continuing from the export frontier (no gap). What to do: enlarge the disk or shorten the retention.", whereEN, free, reserve)}}
}

// clockSkewMatches: the difference of the store clock from the local clock (the Date header in the probe): a warning above 30 s, an alarm above 300 s (SigV4 rejects after ~15 min).
func clockSkewMatches(reach []coldReach, now time.Time) []Match {
	var ms []Match
	for _, r := range reach {
		if !r.Reachable || now.Sub(r.CheckedAt) > 10*time.Minute || r.ClockSkewSec <= 30 {
			continue
		}
		sev, word, wordEN := "medium", "Uyarı", "Warning"
		fp := "cold_store|clock_skew"
		if r.ClockSkewSec > 300 {
			sev, word, wordEN = "high", "Alarm", "Alarm"
		}
		if r.Node != "" {
			fp += "|" + r.Node
		}
		ms = append(ms, Match{Fingerprint: fp, Severity: sev, Count: 1,
			Title:     fmt.Sprintf("Arşiv sunucusunun saati %d sn farklı (%s)", r.ClockSkewSec, word),
			TitleEN:   fmt.Sprintf("The archive server clock differs by %d s (%s)", r.ClockSkewSec, wordEN),
			Summary:   fmt.Sprintf("%s adresindeki depo ile bu düğümün saati %d sn farklı. Fark ~15 dakikayı geçerse depo imzalı istekleri reddeder ve kilit bitiş tarihleri kayar. Yapılacak: iki sunucuda da zaman eşitlemesini (chrony/NTP) denetleyin.", r.Endpoint, r.ClockSkewSec),
			SummaryEN: fmt.Sprintf("The clock of the store at %s differs from this node by %d s. Beyond ~15 minutes the store rejects signed requests and lock expiry dates drift. What to do: check time synchronisation (chrony/NTP) on both servers.", r.Endpoint, r.ClockSkewSec),
			Evidence:  map[string]any{"node": r.Node, "endpoint": r.Endpoint, "clock_skew_sec": r.ClockSkewSec}})
	}
	return ms
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package archivesize estimates the size of the product-managed locked archive (design 4.2). Community: the archive estimate route
// (GET /api/v1/assurance/cluster/archive/estimate) is Community in the edition manifest; the witness archive checks (clusternode, Enterprise)
// use the same estimate.
package archivesize

import (
	"math"
)

// ArchiveEstimateInput: input of the estimate.
type ArchiveEstimateInput struct {
	EPS             float64 // events/s (measured or given)
	ColdYears       int
	ArchivedRows    int64   // rows stored in the archive's daily files
	ArchivedBytes   int64   // total bytes of the daily files (daily/)
	CHBytesPerEvent float64 // model value (main table bytes per row; 216 when unknown)
	BackupsBytes    int64   // measured backups/ (0: estimated from the PostgreSQL+ClickHouse size)
	PGBytes         int64
	CHOtherBytes    int64
}

// ArchiveEstimate: result of the estimate (bytes).
type ArchiveEstimate struct {
	BytesPerRow  float64 `json:"bytes_per_row"`
	Measured     bool    `json:"measured"` // bytes per row measured from the archive (>= 1M rows)
	YearBytes    float64 `json:"year_bytes"`
	DailyBytes   float64 `json:"daily_bytes"`
	BlocksBytes  float64 `json:"blocks_bytes"`
	ManifestByte float64 `json:"manifest_bytes"`
	BackupsBytes float64 `json:"backups_bytes"`
	NeedBytes    float64 `json:"need_bytes"`
	FixedBytes   float64 `json:"fixed_bytes"` // part independent of growth (blocks + backups + base)
}

// EstimateArchive, design 4.2 formula:
//
//	b_arch   = measured (daily file bytes / rows) if >= 1M rows are archived, else 0.8 * ClickHouse bytes per row
//	daily    = EPS*86400*b_arch*365*cold_years
//	blocks   = EPS*86400*b_arch*1.45*33          (30-day lock + ~3 days to merge)
//	manifest = 0.5 GiB / year
//	backups  = measured, else 2*(PostgreSQL + ClickHouse non-activity tables)
//	need     = (daily+blocks+manifest+backups)*1.2 + 10 GiB
func EstimateArchive(in ArchiveEstimateInput) ArchiveEstimate {
	const gib = 1 << 30
	years := in.ColdYears
	if years < 1 {
		years = 5
	}
	e := ArchiveEstimate{}
	if in.ArchivedRows >= 1_000_000 && in.ArchivedBytes > 0 {
		e.BytesPerRow, e.Measured = float64(in.ArchivedBytes)/float64(in.ArchivedRows), true
	} else {
		ch := in.CHBytesPerEvent
		if ch <= 0 {
			ch = 216
		}
		e.BytesPerRow = 0.8 * ch
	}
	perDay := in.EPS * 86400 * e.BytesPerRow
	e.DailyBytes = perDay * 365 * float64(years)
	e.BlocksBytes = perDay * 1.45 * 33
	e.ManifestByte = 0.5 * gib * float64(years)
	e.BackupsBytes = float64(in.BackupsBytes)
	if e.BackupsBytes == 0 {
		e.BackupsBytes = 2 * float64(in.PGBytes+in.CHOtherBytes)
	}
	e.FixedBytes = (e.BlocksBytes+e.BackupsBytes)*1.2 + 10*gib
	e.NeedBytes = (e.DailyBytes+e.BlocksBytes+e.ManifestByte+e.BackupsBytes)*1.2 + 10*gib
	e.YearBytes = (perDay*365 + 0.5*gib) * 1.2
	return e
}

// MonthsLasting: how many months the free space (GB) lasts at this size (after the fixed part). A very large value when growth is zero.
func (e ArchiveEstimate) MonthsLasting(freeGB float64) float64 {
	perMonth := e.YearBytes / 12
	if perMonth <= 0 {
		return 999
	}
	left := freeGB*1e9 - e.FixedBytes
	if left <= 0 {
		return 0
	}
	return math.Min(999, left/perMonth)
}

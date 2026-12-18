// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package lifecycle is the life cycle of event/log data: the retention period and disk protection (what to do as the disk fills).
//
// The only place that decides is the control-plane (internal/api/storage_lifecycle.go): it measures the disk, deletes the oldest monthly
// partitions that have expired or when the disk is filling, and if in "drop incoming" mode writes the state to the storage_lifecycle_state table. The worker reads this state; in drop mode it
// does not write events to the main table, it only counts them per DB user (storage_dropped_events). The state ends on its own (ExpiresAt):
// if the control-plane stops the worker does not keep dropping.
package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

// What to do when the disk is full.
const (
	// ActionPauseNew (default): incoming events are NOT WRITTEN but are not lost: the worker does not advance the Kafka/Event Hub/Kinesis position, the events wait at the source
	// (in the Redpanda buffer) and are written in order when space is freed. The limit is Redpanda's retention period (default 7 days) and its disk.
	ActionPauseNew = "pause_new"
	// ActionDropNew: incoming events are not written and are LOST (counted only per DB user); old records are kept. Chosen deliberately.
	ActionDropNew = "drop_new"
	// ActionFreeOldest: deletes starting from the oldest monthly partitions (if an archive target is defined it is first exported to the archive -- phase 2). While space is being freed
	// incoming events are never dropped, they wait if necessary.
	ActionFreeOldest = "free_oldest"
)

// Hold, worker'a iletilen yazma kipi.
const (
	HoldNone  = ""      // events are written
	HoldPause = "pause" // not written, wait at the source (lossless)
	HoldDrop  = "drop"  // not written, counted, lost
)

// SettingKey is the PostgreSQL system_settings key.
const SettingKey = "storage_lifecycle"

// Config is the life cycle setting.
type Config struct {
	// RetentionDays: the number of days event/log data is kept; 0 = unlimited (default, the customer decides).
	RetentionDays int       `json:"retention_days"`
	DiskGuard     DiskGuard `json:"disk_guard"`
}

// DiskGuard is the behavior applied when the ClickHouse data disk is filling.
type DiskGuard struct {
	Enabled bool `json:"enabled"`
	// ThresholdPercent: the protection engages at this fill ratio.
	ThresholdPercent int `json:"threshold_percent"`
	// Action: ActionDropNew ya da ActionFreeOldest.
	Action string `json:"action"`
}

// ReleaseMargin: the protection lifts when the fill ratio drops this far below the threshold (prevents flapping); deleting the oldest also frees space down to this level.
const ReleaseMargin = 5

// Default is the default at installation: unlimited retention; when the disk reaches 90% incoming events are held at the source (nothing is deleted or lost).
func Default() Config {
	return Config{DiskGuard: DiskGuard{Enabled: true, ThresholdPercent: 90, Action: ActionPauseNew}}
}

// Validate checks the setting.
func (c Config) Validate() error {
	if c.RetentionDays < 0 || c.RetentionDays > 36500 {
		return errors.New("saklama süresi 0 (süresiz) ile 36500 gün arasında olmalı")
	}
	if c.DiskGuard.ThresholdPercent < 50 || c.DiskGuard.ThresholdPercent > 98 {
		return errors.New("disk koruma eşiği %50 ile %98 arasında olmalı")
	}
	switch c.DiskGuard.Action {
	case ActionPauseNew, ActionDropNew, ActionFreeOldest:
	default:
		return errors.New("disk dolunca davranış pause_new, drop_new ya da free_oldest olmalı")
	}
	return nil
}

// ManagedTable is an event/log table managed (deletable) by the life cycle. All are partitioned by month: PARTITION BY toYYYYMM(<time>).
type ManagedTable struct {
	Name string
	// Label: the name shown in the UI and in records; LabelEN is its counterpart in the English UI.
	Label   string
	LabelEN string
}

// ManagedTables: the event and log tables that fill the disk. Assurance/audit records (self-audit, alarm history), settings and summary tables
// are not in this list and are not deleted by the life cycle.
var ManagedTables = []ManagedTable{
	{Name: "global_db_activity_logs", Label: "Veritabanı aktivite olayları", LabelEN: "Database activity events"},
	{Name: "unparsed_logs_queue", Label: "Ayrıştırılamayan loglar", LabelEN: "Unparsed logs"},
	{Name: "statement_metrics_v1", Label: "İfade süreleri ve yavaş işlem logları", LabelEN: "Statement durations and slow-operation logs"},
	{Name: "db_session_events_v1", Label: "Oturum açılış/kapanış olayları", LabelEN: "Session open/close events"},
}

// Partition is the monthly partition of a managed table.
type Partition struct {
	Table string
	ID    string    // YYYYMM
	Month time.Time // first moment of the month, in the ClickHouse server's time zone (the partition expression toYYYYMM is computed with that zone)
	Bytes uint64    // across all disks
	Rows  uint64
	// DiskBytes: bytes on disk (disk name -> bytes). Old months are mostly on the cold volume; deleting them does not free space while the hot disk is filling.
	DiskBytes map[string]uint64
}

// MonthOf converts the "YYYYMM" partition ID to the first moment of the month (loc: the ClickHouse server's time zone; UTC if nil).
func MonthOf(id string, loc *time.Location) (time.Time, bool) {
	if len(id) != 6 {
		return time.Time{}, false
	}
	for _, c := range id {
		if c < '0' || c > '9' {
			return time.Time{}, false
		}
	}
	y, _ := strconv.Atoi(id[:4])
	m, _ := strconv.Atoi(id[4:])
	if m < 1 || m > 12 || y < 1970 {
		return time.Time{}, false
	}
	if loc == nil {
		loc = time.UTC
	}
	return time.Date(y, time.Month(m), 1, 0, 0, 0, 0, loc), true
}

// ExpiredPartitions returns the partitions whose retention period has fully expired: even the LAST moment of the partition's month is older than the cut-off time.
// (Since partitions are monthly, data is kept at most one month extra; never too little.)
func ExpiredPartitions(parts []Partition, retentionDays int, now time.Time) []Partition {
	if retentionDays <= 0 {
		return nil
	}
	cutoff := now.AddDate(0, 0, -retentionDays)
	var out []Partition
	for _, p := range parts {
		if !p.Month.IsZero() && !p.Month.AddDate(0, 1, 0).After(cutoff) {
			out = append(out, p)
		}
	}
	return out
}

// CurrentMonthMargin: until this much time has passed since the end of the month, that month counts as "the current month" and the disk protection does not delete it
// (a margin for time zone differences and late-arriving events).
const CurrentMonthMargin = 24 * time.Hour

// OldestToFree, starting from the oldest months, selects the partitions that will free at least need bytes on the disk under pressure (freeable).
// The current month (and a month whose end CurrentMonthMargin has not yet passed) is NEVER selected. All tables of a month are selected together.
// Months with no bytes on the disk under pressure are skipped: deleting would not free space, it would only destroy history. Returns: the selection and the bytes to be freed.
func OldestToFree(parts []Partition, need uint64, now time.Time, freeable func(Partition) uint64) ([]Partition, uint64) {
	if need == 0 {
		return nil, 0
	}
	byMonth := map[time.Time][]Partition{}
	var months []time.Time
	for _, p := range parts {
		if p.Month.IsZero() || p.Month.AddDate(0, 1, 0).Add(CurrentMonthMargin).After(now) {
			continue
		}
		if _, ok := byMonth[p.Month]; !ok {
			months = append(months, p.Month)
		}
		byMonth[p.Month] = append(byMonth[p.Month], p)
	}
	sort.Slice(months, func(i, j int) bool { return months[i].Before(months[j]) })
	var out []Partition
	var freed uint64
	for _, m := range months {
		var monthBytes uint64
		for _, p := range byMonth[m] {
			monthBytes += freeable(p)
		}
		if monthBytes == 0 {
			continue
		}
		out = append(out, byMonth[m]...)
		freed += monthBytes
		if freed >= need {
			break
		}
	}
	return out, freed
}

// Disk is a local ClickHouse disk. Inactive: bytes of parts that were deleted but whose files have not yet been removed (about to be freed).
type Disk struct {
	Name     string
	Total    uint64
	Free     uint64
	Inactive uint64
}

// Pressure is the combined fill ratio of local disks that share the same file system (e.g. when default and cold_local are on the same partition).
type Pressure struct {
	Disks            []string
	Total            uint64
	Used             uint64
	Pending          uint64  // about to be freed (deleted parts)
	UsedPercent      float64 // current
	EffectivePercent float64 // once the deleted parts are removed
}

// Pressures groups the disks by file system (those reporting the same total and free space are the same file system) and computes their fill ratios.
// An inconsistent measurement (total 0, free > total) is an error: no deletion decision should be made in that case.
func Pressures(disks []Disk) ([]Pressure, error) {
	type key struct{ total, free uint64 }
	idx := map[key]int{}
	var out []Pressure
	for _, d := range disks {
		if d.Total == 0 || d.Free > d.Total {
			return nil, fmt.Errorf("disk %s ölçümü tutarsız (toplam %d, boş %d)", d.Name, d.Total, d.Free)
		}
		k := key{d.Total, d.Free}
		i, ok := idx[k]
		if !ok {
			i = len(out)
			idx[k] = i
			out = append(out, Pressure{Total: d.Total, Used: d.Total - d.Free})
		}
		out[i].Disks = append(out[i].Disks, d.Name)
		out[i].Pending += d.Inactive
	}
	if len(out) == 0 {
		return nil, errors.New("yerel ClickHouse diski bulunamadı")
	}
	for i := range out {
		p := &out[i]
		if p.Pending > p.Used {
			p.Pending = p.Used
		}
		p.UsedPercent = 100 * float64(p.Used) / float64(p.Total)
		p.EffectivePercent = 100 * float64(p.Used-p.Pending) / float64(p.Total)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UsedPercent > out[j].UsedPercent })
	return out, nil
}

// ---------------------------------------------------------------- ClickHouse tables

// DDL: the state (the single row the worker reads), the operation log and the per-DB-user count of dropped events.
var DDL = []string{
	`CREATE TABLE IF NOT EXISTS storage_lifecycle_state (
		id UInt8,
		mode LowCardinality(String),
		used_percent Float32,
		reason String,
		updated_at DateTime64(3, 'UTC'),
		expires_at DateTime64(3, 'UTC')
	) ENGINE = ReplacingMergeTree(updated_at) ORDER BY id`,
	`CREATE TABLE IF NOT EXISTS storage_lifecycle_log (
		at DateTime64(3, 'UTC'),
		action LowCardinality(String),
		reason LowCardinality(String),
		table_name LowCardinality(String),
		partition_id String,
		rows UInt64,
		bytes UInt64,
		used_percent Float32,
		detail String
	) ENGINE = MergeTree PARTITION BY toYYYYMM(at) ORDER BY at`,
	`CREATE TABLE IF NOT EXISTS storage_dropped_events (
		minute DateTime('UTC'),
		db_user String,
		source LowCardinality(String),
		events UInt64
	) ENGINE = SummingMergeTree(events) PARTITION BY toYYYYMM(minute) ORDER BY (minute, db_user, source)`,
}

// EnsureTables creates the life cycle tables.
func EnsureTables(ctx context.Context, conn driver.Conn) error {
	for _, q := range DDL {
		if err := conn.Exec(ctx, q); err != nil {
			return fmt.Errorf("lifecycle tablosu: %w", err)
		}
	}
	return nil
}

// State is the write mode the worker reads (Hold*).
type State struct {
	Hold        string    `json:"hold"`
	UsedPercent float64   `json:"used_percent"`
	Reason      string    `json:"reason"`
	UpdatedAt   time.Time `json:"updated_at"`
	ExpiresAt   time.Time `json:"expires_at"`
}

// StateTTL: the state is invalid if not refreshed within this time (if the control-plane stopped the worker stops holding/dropping).
const StateTTL = 5 * time.Minute

// WriteState, durumu yazar.
func WriteState(ctx context.Context, conn driver.Conn, s State) error {
	return conn.Exec(ctx, `INSERT INTO storage_lifecycle_state (id, mode, used_percent, reason, updated_at, expires_at) VALUES (1, ?, ?, ?, ?, ?)`,
		s.Hold, float32(s.UsedPercent), s.Reason, s.UpdatedAt.UTC(), s.ExpiresAt.UTC())
}

// ReadState reads the current state. If there is no record or it has expired, events are written (Hold is empty).
func ReadState(ctx context.Context, conn driver.Conn, now time.Time) (State, error) {
	var s State
	var used float32
	err := conn.QueryRow(ctx, `SELECT mode, used_percent, reason, updated_at, expires_at FROM storage_lifecycle_state FINAL WHERE id = 1`).
		Scan(&s.Hold, &used, &s.Reason, &s.UpdatedAt, &s.ExpiresAt)
	if err != nil {
		if strings.Contains(err.Error(), "no rows") {
			return State{}, nil
		}
		return State{}, err
	}
	s.UsedPercent = float64(used)
	if !now.Before(s.ExpiresAt) || (s.Hold != HoldPause && s.Hold != HoldDrop) {
		s.Hold = HoldNone
	}
	return s, nil
}

// DroppedKey is the key of the dropped-event count.
type DroppedKey struct {
	Minute time.Time
	DBUser string
	Source string
}

// RecordDropped writes the count of dropped events. Block deduplication (insert_deduplicate) is off: in a cluster the table is replicated and
// the same count for the same user/source in the same minute (e.g. steady traffic, or a count that failed to write and was retried) makes a block
// with identical content; with deduplication on, the second was counted as "already exists" and silently discarded, so dropped events were under-counted. The counts are summed (SummingMergeTree),
// each block is a separate drop. PrepareBatch does not go through the chmem wrapper: the setting is passed with the query context.
func RecordDropped(ctx context.Context, conn driver.Conn, counts map[DroppedKey]uint64) error {
	if len(counts) == 0 {
		return nil
	}
	ctx = clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{"insert_deduplicate": 0}))
	b, err := conn.PrepareBatch(ctx, "INSERT INTO storage_dropped_events (minute, db_user, source, events)")
	if err != nil {
		return err
	}
	for k, n := range counts {
		if err := b.Append(k.Minute.UTC(), k.DBUser, k.Source, n); err != nil {
			_ = b.Abort()
			return err
		}
	}
	return b.Send()
}

// ServerLocation is the ClickHouse server's time zone (toYYYYMM partition expressions are computed with it). UTC if it cannot be read.
func ServerLocation(ctx context.Context, conn driver.Conn) *time.Location {
	var tz string
	if err := conn.QueryRow(ctx, "SELECT timezone()").Scan(&tz); err == nil {
		if loc, err := time.LoadLocation(tz); err == nil {
			return loc
		}
	}
	return time.UTC
}

// LoadPartitions returns the active monthly partitions of the managed tables (disk by disk, with size and row count).
func LoadPartitions(ctx context.Context, conn driver.Conn, loc *time.Location) ([]Partition, error) {
	names := make([]string, 0, len(ManagedTables))
	for _, t := range ManagedTables {
		names = append(names, t.Name)
	}
	rows, err := conn.Query(ctx, `SELECT table, partition_id, disk_name, sum(bytes_on_disk), sum(rows) FROM system.parts
		WHERE active AND database = currentDatabase() AND table IN (?) GROUP BY table, partition_id, disk_name`, names)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	idx := map[string]int{}
	var out []Partition
	for rows.Next() {
		var table, id, disk string
		var bytes, n uint64
		if err := rows.Scan(&table, &id, &disk, &bytes, &n); err != nil {
			return nil, err
		}
		m, ok := MonthOf(id, loc)
		if !ok {
			continue
		}
		k := table + "/" + id
		i, seen := idx[k]
		if !seen {
			i = len(out)
			idx[k] = i
			out = append(out, Partition{Table: table, ID: id, Month: m, DiskBytes: map[string]uint64{}})
		}
		out[i].Bytes += bytes
		out[i].Rows += n
		out[i].DiskBytes[disk] += bytes
	}
	return out, rows.Err()
}

// LoadDisks returns ClickHouse's local disks (excluding object stores) and, per disk, the bytes of parts that were deleted but not yet removed.
func LoadDisks(ctx context.Context, conn driver.Conn) ([]Disk, error) {
	rows, err := conn.Query(ctx, `SELECT d.name, d.total_space, d.free_space, ifNull(p.b, 0) FROM system.disks AS d
		LEFT JOIN (SELECT disk_name, sum(bytes_on_disk) AS b FROM system.parts WHERE NOT active GROUP BY disk_name) AS p ON p.disk_name = d.name
		WHERE lower(d.type) = 'local'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Disk
	for rows.Next() {
		var d Disk
		if err := rows.Scan(&d.Name, &d.Total, &d.Free, &d.Inactive); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// DropPartition deletes a partition. The table name can come only from ManagedTables, the partition ID only in YYYYMM form.
func DropPartition(ctx context.Context, conn driver.Conn, p Partition) error {
	ok := false
	for _, t := range ManagedTables {
		if t.Name == p.Table {
			ok = true
		}
	}
	if _, valid := MonthOf(p.ID, time.UTC); !ok || !valid {
		return fmt.Errorf("yönetilmeyen tablo ya da geçersiz bölüm: %s/%s", p.Table, p.ID)
	}
	return conn.Exec(ctx, fmt.Sprintf("ALTER TABLE `%s` DROP PARTITION ID '%s'", p.Table, p.ID))
}

// LogEntry is the operation record.
type LogEntry struct {
	At          time.Time `json:"at"`
	Action      string    `json:"action"`
	Reason      string    `json:"reason"`
	Table       string    `json:"table"`
	PartitionID string    `json:"partition_id"`
	Rows        uint64    `json:"rows"`
	Bytes       uint64    `json:"bytes"`
	UsedPercent float64   `json:"used_percent"`
	Detail      string    `json:"detail"`
}

// WriteLog writes an operation record.
func WriteLog(ctx context.Context, conn driver.Conn, e LogEntry) error {
	return conn.Exec(ctx, `INSERT INTO storage_lifecycle_log (at, action, reason, table_name, partition_id, rows, bytes, used_percent, detail) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		e.At.UTC(), e.Action, e.Reason, e.Table, e.PartitionID, e.Rows, e.Bytes, float32(e.UsedPercent), e.Detail)
}

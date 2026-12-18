// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package db

import (
	"context"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The live <-> archive distinction is made by the prefix of the `source` column: rows restored from the archive (restore:<device>) and coming from historical load
// (backfill:<ip>) are ARCHIVE; everything else (live:<ip>, kafka:<topic>, syslog, filebeat:, eventhub:, kinesis:) is the live
// stream. The same criterion is also used in source health (restore: "historical") and in the cluster map volume (vectorVolume).
const ArchiveSourceSQL = "(startsWith(source, 'restore:') OR startsWith(source, 'backfill:'))"

// CWLHistorySourcePrefix: the source label prefix of the CloudWatch Logs historical import (backfill:cloudwatch:<integration name>;
// docs/CLOUDWATCH_HISTORY_IMPORT.md D3). The backfill:<ip> rows of Guardium's two-month historical scan are SEPARATE from this and keep their old behavior:
// alarm, liveness and device volume are separated only by this prefix.
const CWLHistorySourcePrefix = "backfill:cloudwatch:"

// CWLHistorySourceSQL: the CloudWatch historical row condition (ClickHouse).
const CWLHistorySourceSQL = "startsWith(source, '" + CWLHistorySourcePrefix + "')"

// IsArchiveSource says whether the source (source column) is a restore from the archive or a historical load.
func IsArchiveSource(source string) bool {
	return strings.HasPrefix(source, "restore:") || strings.HasPrefix(source, "backfill:")
}

// Live stream silence thresholds. The longest expected silence is derived from the source's own rhythm (the same rule as the asset health in Assurance -> Source Health:
// at least 60 min, 3 x (p95 gap + 60 min) for a regular source, 24 hours for a sparse source); the upper limit for the home page warning
// is 24 hours: a live stream silent for more than a day counts as "silent" whatever its rhythm.
const (
	liveFeedLookbackDays = 14 // the rhythm is computed looking back this far
	liveFeedForgetDays   = 30 // a source that brought no event during this time is not counted as a "defined live source"
	liveFeedMinSilence   = 60
	liveFeedMaxSilence   = 24 * 60
	liveFeedMinActive    = 6
	liveFeedMultiplier   = 3
)

// LiveSourceStatus is the status of a single live source (source).
type LiveSourceStatus struct {
	Source        string    `json:"source"`
	LastReceived  time.Time `json:"last_received"`
	SilentMinutes int64     `json:"silent_minutes"`
	ExpectedMax   int64     `json:"expected_max_silence_minutes"`
	ActiveHours   int       `json:"active_hours"`
	Silent        bool      `json:"silent"`
}

// LiveFeedStatus is the data of the "no live data" warning at the top of the home page and dashboards.
// Configured=false: no event came from any live source in the last 30 days (an installation that uses only the archive) - the warning is not shown.
// Silent=true: ALL defined live sources have been silent longer than expected by their own rhythm.
type LiveFeedStatus struct {
	Configured    bool               `json:"configured"`
	Silent        bool               `json:"silent"`
	LastReceived  *time.Time         `json:"last_received,omitempty"`
	SilentMinutes int64              `json:"silent_minutes"`
	LastArchive   *time.Time         `json:"last_archive_event,omitempty"` // the newest event time of the archive rows (5 min bucket)
	Sources       []LiveSourceStatus `json:"sources"`
	ComputedAt    time.Time          `json:"computed_at"`
}

// liveSourceExpectedMax computes the longest expected silence (min) from the source's active hours (hour starts, ascending, without repeats).
func liveSourceExpectedMax(hours []time.Time) int64 {
	if len(hours) < liveFeedMinActive {
		return liveFeedMaxSilence
	}
	gaps := make([]int64, 0, len(hours)-1)
	for i := 1; i < len(hours); i++ {
		gaps = append(gaps, int64(hours[i].Sub(hours[i-1]).Minutes()))
	}
	sort.Slice(gaps, func(i, j int) bool { return gaps[i] < gaps[j] })
	p95 := gaps[(len(gaps)*95)/100%len(gaps)]
	exp := int64(liveFeedMultiplier) * (p95 + 60)
	if exp < liveFeedMinSilence {
		exp = liveFeedMinSilence
	}
	if exp > liveFeedMaxSilence {
		exp = liveFeedMaxSilence
	}
	return exp
}

// summarizeLiveFeed builds the overall status from the last ingestion time per source and the active hours (no DB; unit tested).
func summarizeLiveFeed(now time.Time, last map[string]time.Time, hours map[string][]time.Time) LiveFeedStatus {
	st := LiveFeedStatus{Sources: []LiveSourceStatus{}, ComputedAt: now}
	allSilent := true
	var newest time.Time
	for src, lr := range last {
		if lr.IsZero() || now.Sub(lr) > liveFeedForgetDays*24*time.Hour {
			continue
		}
		hs := append([]time.Time(nil), hours[src]...)
		sort.Slice(hs, func(i, j int) bool { return hs[i].Before(hs[j]) })
		uniq := hs[:0]
		for i, h := range hs {
			if i == 0 || !h.Equal(hs[i-1]) {
				uniq = append(uniq, h)
			}
		}
		s := LiveSourceStatus{Source: src, LastReceived: lr.UTC(), ActiveHours: len(uniq), ExpectedMax: liveSourceExpectedMax(uniq)}
		s.SilentMinutes = int64(now.Sub(lr).Minutes())
		if s.SilentMinutes < 0 {
			s.SilentMinutes = 0
		}
		s.Silent = s.SilentMinutes > s.ExpectedMax
		if !s.Silent {
			allSilent = false
		}
		if lr.After(newest) {
			newest = lr
		}
		st.Sources = append(st.Sources, s)
	}
	sort.Slice(st.Sources, func(i, j int) bool { return st.Sources[i].LastReceived.After(st.Sources[j].LastReceived) })
	st.Configured = len(st.Sources) > 0
	if st.Configured {
		n := newest.UTC()
		st.LastReceived = &n
		st.SilentMinutes = int64(now.Sub(newest).Minutes())
		if st.SilentMinutes < 0 {
			st.SilentMinutes = 0
		}
		st.Silent = allSilent
	}
	return st
}

// GetLiveFeedStatus returns the silence status of the live sources. It is cheap: the source list and rhythm are read from only the key columns of the 5-minute activity summary
// (activity_event_states_v2: ts5_sql, source); the exact last ingestion time is taken from the raw table in a small range bounded by the sort
// key (sql_timestamp). The result is kept in the dashboard cache.
func (r *ClickHouseRepo) GetLiveFeedStatus(ctx context.Context) (*LiveFeedStatus, error) {
	if c := r.dashCacheGet("live-feed"); c != nil {
		if st, ok := c.(*LiveFeedStatus); ok {
			return st, nil
		}
	}
	st, err := r.computeLiveFeedStatus(ctx)
	if err == nil {
		r.dashCacheSet("live-feed", st)
	}
	return st, err
}

func (r *ClickHouseRepo) computeLiveFeedStatus(ctx context.Context) (*LiveFeedStatus, error) {
	const isoFmt = "'%Y-%m-%d %H:%i:%S'"
	// Buckets that appear in the future because of a time zone shift of the event time (more than an hour) do not take part in the rhythm and the last time.
	q := `SELECT source, max(ts5_sql), groupUniqArrayIf(substring(ts5_sql, 1, 13), ts5_sql >= formatDateTime(now() - toIntervalDay(` + strconv.Itoa(liveFeedLookbackDays) + `), ` + isoFmt + `))
		FROM activity_event_states_v2
		WHERE ts5_sql >= formatDateTime(now() - toIntervalDay(` + strconv.Itoa(liveFeedForgetDays+1) + `), ` + isoFmt + `)
		  AND ts5_sql <= formatDateTime(now() + toIntervalHour(1), ` + isoFmt + `)
		  AND source != '' AND NOT ` + ArchiveSourceSQL + `
		GROUP BY source`
	rows, err := r.Conn.Query(ctx, q)
	if err != nil {
		return nil, err
	}
	last := map[string]time.Time{}
	hours := map[string][]time.Time{}
	lastBucket := map[string]time.Time{}
	for rows.Next() {
		var src, maxTs5 string
		var hs []string
		if err := rows.Scan(&src, &maxTs5, &hs); err != nil {
			rows.Close()
			return nil, err
		}
		if t, err := time.Parse("2006-01-02 15:04:05", maxTs5); err == nil {
			lastBucket[src] = t
			last[src] = t.Add(5 * time.Minute) // the exact value below from the raw table; if it cannot be read, the bucket end
		}
		for _, h := range hs {
			if t, err := time.Parse("2006-01-02 15", h); err == nil {
				hours[src] = append(hours[src], t)
			}
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Exact last ingestion (received_at): the rows from the source's last event bucket back to one hour; since the table is sorted by sql_timestamp
	// only a few granules are read. The ingestion time is measured: the "no events coming" warning is about arrival at QubeSight.
	for src, b := range lastBucket {
		var recv time.Time
		err := r.Conn.QueryRow(ctx, `SELECT max(received_at) FROM global_db_activity_logs
			WHERE sql_timestamp >= ? AND sql_timestamp < ? AND source = ?`,
			b.Add(-time.Hour), b.Add(5*time.Minute), src).Scan(&recv)
		if err == nil && !recv.IsZero() && recv.Year() > 2000 {
			last[src] = recv.UTC()
		}
	}
	now := time.Now().UTC()
	for src, t := range last {
		if t.After(now) {
			last[src] = now
		}
	}
	st := summarizeLiveFeed(now, last, hours)
	// The newest event time of the archive rows: the UI builds the "the data shown is from the archive" sentence only if the archive data is newer than the live.
	var archTs5 string
	if err := r.Conn.QueryRow(ctx, `SELECT max(ts5_sql) FROM activity_event_states_v2 WHERE ts5_sql >= formatDateTime(now() - toIntervalDay(`+strconv.Itoa(liveFeedForgetDays+1)+`), `+isoFmt+`) AND `+ArchiveSourceSQL).Scan(&archTs5); err == nil {
		if t, err := time.Parse("2006-01-02 15:04:05", archTs5); err == nil && t.Year() > 2000 {
			st.LastArchive = &t
		}
	}
	return &st, nil
}

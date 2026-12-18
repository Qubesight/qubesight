// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Guardium instant health summary: the answer to "is there a problem?" in a single request. The data comes from the state table written by the 5-minute report round (guardium_health_state,
// guardium_health_events, guardium_health_runs), from the 1-minute SNMP samples and from the 10-minute Buff Usage samples; no call is made to the Guardium devices
// during this request.

const (
	guardiumHealthStripCells  = 48 // 24 hours, 30-minute cells
	guardiumHealthSparkPoints = 36 // 6 hours, 10-minute points
	guardiumHealthEventLimit  = 60
	guardiumOverviewCacheTTL  = 15 * time.Second
	// Resource thresholds (default; the alarm rule parameters override them).
	healthDiskWarnPercent  = 90.0
	healthDiskCritPercent  = 95.0
	healthBufferWarnFree   = 20.0
	healthBufferCritFree   = 5.0
	healthDataStaleMinutes = 20
)

// GuardiumHealthCounts is the state distribution of a group of entities.
type GuardiumHealthCounts struct {
	Total    int `json:"total"`
	Up       int `json:"up"`
	Degraded int `json:"degraded"`
	Down     int `json:"down"`
	Unknown  int `json:"unknown"`
}

func (c *GuardiumHealthCounts) add(state string) {
	c.Total++
	switch state {
	case healthStateUp:
		c.Up++
	case healthStateDegraded:
		c.Degraded++
	case healthStateDown:
		c.Down++
	default:
		c.Unknown++
	}
}

// GuardiumHealthMetrics is a device's latest SNMP sample.
type GuardiumHealthMetrics struct {
	Status        string                `json:"status"` // up | down | unknown
	SampleAt      *time.Time            `json:"sample_at,omitempty"`
	CPU           *float64              `json:"cpu_percent,omitempty"`
	Memory        *float64              `json:"memory_percent,omitempty"`
	RootDisk      *float64              `json:"root_disk_percent,omitempty"`
	VarDisk       *float64              `json:"var_disk_percent,omitempty"`
	UptimeSeconds *float64              `json:"uptime_seconds,omitempty"`
	RxBps         *float64              `json:"rx_bytes_per_second,omitempty"`
	TxBps         *float64              `json:"tx_bytes_per_second,omitempty"`
	Spark         map[string][]*float64 `json:"spark,omitempty"`
}

// GuardiumHealthBuffer is a device's latest Buff Usage Monitor sample.
type GuardiumHealthBuffer struct {
	SampleAt      *time.Time            `json:"sample_at,omitempty"`
	FreeBuffer    *float64              `json:"free_buffer_percent,omitempty"`
	AnalyzerQueue *float64              `json:"analyzer_queue,omitempty"`
	LoggerQueue   *float64              `json:"logger_queue,omitempty"`
	AnalyzerDrops *float64              `json:"analyzer_drops,omitempty"`
	PriorityDrops *float64              `json:"priority_drops,omitempty"`
	SnifferCPU    *float64              `json:"sniffer_cpu_percent,omitempty"`
	Spark         map[string][]*float64 `json:"spark,omitempty"`
}

// GuardiumHealthFinding is a measurement that exceeds a resource threshold.
type GuardiumHealthFinding struct {
	Metric    string  `json:"metric"` // root_disk | var_disk | free_buffer
	Value     float64 `json:"value"`
	Threshold float64 `json:"threshold"`
	Severity  string  `json:"severity"`
}

// GuardiumHealthDevice is a CM or a managed unit.
type GuardiumHealthDevice struct {
	CMIP         string                  `json:"cm_ip"`
	Key          string                  `json:"key"`
	Name         string                  `json:"name"`
	IP           string                  `json:"ip"`
	Role         string                  `json:"role"`
	State        string                  `json:"state"`
	Reason       string                  `json:"reason"`
	Detail       string                  `json:"detail,omitempty"`
	Version      string                  `json:"version,omitempty"`
	Patch        string                  `json:"patch,omitempty"`
	Policy       string                  `json:"policy,omitempty"`
	Since        *time.Time              `json:"since,omitempty"`
	FirstSeen    *time.Time              `json:"first_seen,omitempty"`
	LastUp       *time.Time              `json:"last_up,omitempty"`
	LastDown     *time.Time              `json:"last_down,omitempty"`
	LastSeen     *time.Time              `json:"last_seen,omitempty"`
	Availability *float64                `json:"availability_24h,omitempty"`
	Strip        []string                `json:"strip"`
	SNMP         *GuardiumHealthMetrics  `json:"snmp,omitempty"`
	Buffer       *GuardiumHealthBuffer   `json:"buffer,omitempty"`
	Agents       GuardiumHealthCounts    `json:"agents"`
	Findings     []GuardiumHealthFinding `json:"findings,omitempty"`
}

// GuardiumHealthGIM, bir GIM istemcisidir.
type GuardiumHealthGIM struct {
	Key       string           `json:"key"`
	Name      string           `json:"name"`
	State     string           `json:"state"`
	Reason    string           `json:"reason"`
	Detail    string           `json:"detail,omitempty"`
	OS        string           `json:"os,omitempty"`
	Vendor    string           `json:"vendor,omitempty"`
	Version   string           `json:"version,omitempty"`
	ClientIP  string           `json:"client_ip,omitempty"`
	ReportsTo string           `json:"reports_to,omitempty"`
	Since     *time.Time       `json:"since,omitempty"`
	Modules   []map[string]any `json:"modules,omitempty"`
	Outdated  []map[string]any `json:"outdated,omitempty"`
}

// GuardiumHealthAgent is an S-TAP / Universal Connector or a GIM client (one that cannot be matched to an S-TAP).
type GuardiumHealthAgent struct {
	CMIP          string             `json:"cm_ip"`
	Key           string             `json:"key"`
	Name          string             `json:"name"`
	Type          string             `json:"type"` // stap | uc | gim
	State         string             `json:"state"`
	Reason        string             `json:"reason"`
	Detail        string             `json:"detail,omitempty"`
	Version       string             `json:"version,omitempty"`
	CollectorKey  string             `json:"collector_key,omitempty"`
	CollectorName string             `json:"collector_name,omitempty"`
	Since         *time.Time         `json:"since,omitempty"`
	FirstSeen     *time.Time         `json:"first_seen,omitempty"`
	LastUp        *time.Time         `json:"last_up,omitempty"`
	LastDown      *time.Time         `json:"last_down,omitempty"`
	LastSeen      *time.Time         `json:"last_seen,omitempty"`
	Availability  *float64           `json:"availability_24h,omitempty"`
	Strip         []string           `json:"strip"`
	Engines       []map[string]any   `json:"engines,omitempty"`
	KTAP          *bool              `json:"ktap,omitempty"`
	TEE           *bool              `json:"tee,omitempty"`
	GIM           *GuardiumHealthGIM `json:"gim,omitempty"`
}

// GuardiumHealthIssue is a problem listed at the top of the screen.
type GuardiumHealthIssue struct {
	ID          string     `json:"id"`
	Severity    string     `json:"severity"` // critical | high | medium
	Kind        string     `json:"kind"`     // unit | agent | gim | collection | resource
	CMIP        string     `json:"cm_ip"`
	Key         string     `json:"key"`
	Name        string     `json:"name"`
	Parent      string     `json:"parent,omitempty"`
	Role        string     `json:"role,omitempty"`
	State       string     `json:"state"`
	Reason      string     `json:"reason"`
	Detail      string     `json:"detail,omitempty"`
	Since       *time.Time `json:"since,omitempty"`
	LastUp      *time.Time `json:"last_up,omitempty"`
	AlertID     int64      `json:"alert_id,omitempty"`
	AlertStatus string     `json:"alert_status,omitempty"`
}

// GuardiumHealthEvent is an event on the timeline.
type GuardiumHealthEvent struct {
	TS        time.Time `json:"ts"`
	CMIP      string    `json:"cm_ip"`
	Kind      string    `json:"kind"`
	Key       string    `json:"key,omitempty"`
	Name      string    `json:"name,omitempty"`
	Source    string    `json:"source"`
	Severity  string    `json:"severity"`
	FromState string    `json:"from_state,omitempty"`
	ToState   string    `json:"to_state,omitempty"`
	Message   string    `json:"message,omitempty"`
}

// GuardiumHealthRun is the latest report round for a CM.
type GuardiumHealthRun struct {
	CMIP        string     `json:"cm_ip"`
	Name        string     `json:"name"`
	LastRunAt   *time.Time `json:"last_run_at,omitempty"`
	LastOK      bool       `json:"last_ok"`
	LastError   string     `json:"last_error,omitempty"`
	LastSuccess *time.Time `json:"last_success_at,omitempty"`
	DurationMS  int64      `json:"duration_ms,omitempty"`
	Stale       bool       `json:"stale"`
	NextRunHint int        `json:"interval_minutes"`
}

// GuardiumPolicyAlarm is the summary of the last 24 hours of Guardium policy alarms.
type GuardiumPolicyAlarm struct {
	Rule     string `json:"rule"`
	Policy   string `json:"policy"`
	Severity string `json:"severity"`
	Count    uint64 `json:"count"`
	LastAt   string `json:"last_at"`
}

// GuardiumHealthAlarms is the summary of open alarms and policy alarms.
type GuardiumHealthAlarms struct {
	OpenHealth   int                   `json:"open_health"`
	OpenCritical int                   `json:"open_critical"`
	OpenPolicy   int                   `json:"open_policy"`
	Policy24h    uint64                `json:"policy_violations_24h"`
	PolicyTop    []GuardiumPolicyAlarm `json:"policy_top,omitempty"`
}

// GuardiumHealthOverview is the /api/v1/guardium/health/overview response.
type GuardiumHealthOverview struct {
	GeneratedAt time.Time                       `json:"generated_at"`
	Configured  bool                            `json:"configured"`
	Verdict     string                          `json:"verdict"` // ok | attention | critical | unknown
	Interval    int                             `json:"interval_minutes"`
	CollectedAt *time.Time                      `json:"collected_at,omitempty"`
	Summary     map[string]GuardiumHealthCounts `json:"summary"`
	Outdated    int                             `json:"gim_outdated"`
	Runs        []GuardiumHealthRun             `json:"runs"`
	Issues      []GuardiumHealthIssue           `json:"issues"`
	Devices     []GuardiumHealthDevice          `json:"devices"`
	Agents      []GuardiumHealthAgent           `json:"agents"`
	Events      []GuardiumHealthEvent           `json:"events"`
	Alarms      GuardiumHealthAlarms            `json:"alarms"`
}

// guardiumHealthAlertRef is a link to an alarm record.
type guardiumHealthAlertRef struct {
	ID       int64
	Status   string
	Severity string
}

// guardiumHealthAlertIndex is the summary of open Guardium alarms (for the problem <-> alarm link).
type guardiumHealthAlertIndex struct {
	ByKey        map[string]guardiumHealthAlertRef // kural|parmak izi
	OpenHealth   int
	OpenCritical int
	OpenPolicy   int
}

// healthRuleIDs is the built-in rule ids by rule kind.
var healthRuleIDs = map[string]string{
	"unit_down":   "guardium-unit-down",
	"unit_tls":    "guardium-unit-tls",
	"agent_down":  "guardium-agent-down",
	"gim_fault":   "guardium-gim-fault",
	"stap_events": "guardium-stap-events",
	"data_stale":  "guardium-data-stale",
	"resource":    "guardium-resource",
}

func healthAlertFingerprint(check, cmIP, kind, key string) string {
	return "guardium_health|" + check + "|" + cmIP + "|" + kind + "|" + key
}

func timePtr(t time.Time) *time.Time {
	if !knownTime(t) {
		return nil
	}
	utc := t.UTC()
	return &utc
}

func fp(v float64) *float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	return &v
}

// healthStateView is the latest row of the state table for an entity.
type healthStateView struct {
	healthEntity
	Since, FirstSeen, LastUp, LastDown, UpdatedAt time.Time
}

// latestHealthStates reads the latest state of each entity (those that are "removed" and those outside the given CM are skipped).
func (gm *GuardiumManager) latestHealthStates(ctx context.Context, cms map[string]bool) ([]healthStateView, error) {
	rows, err := gm.Repo.Conn.Query(ctx, `
		SELECT cm_ip, kind, entity_key, argMax(name, ts), argMax(role, ts), argMax(parent_key, ts), argMax(state, ts), argMax(reason, ts), argMax(detail, ts),
			argMax(version, ts), argMax(last_seen, ts), argMax(since, ts), argMax(first_seen, ts), argMax(last_up, ts), argMax(last_down, ts), argMax(attrs, ts), max(ts)
		FROM guardium_health_state WHERE ts > now() - INTERVAL 14 DAY GROUP BY cm_ip, kind, entity_key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []healthStateView
	for rows.Next() {
		var v healthStateView
		var attrs string
		if err := rows.Scan(&v.CMIP, &v.Kind, &v.Key, &v.Name, &v.Role, &v.ParentKey, &v.State, &v.Reason, &v.Detail, &v.Version, &v.LastSeen,
			&v.Since, &v.FirstSeen, &v.LastUp, &v.LastDown, &attrs, &v.UpdatedAt); err != nil {
			return nil, err
		}
		if v.State == healthStateRemoved || (cms != nil && !cms[v.CMIP]) {
			continue
		}
		if !knownTime(v.LastSeen) {
			v.LastSeen = time.Time{}
		}
		if attrs != "" {
			_ = json.Unmarshal([]byte(attrs), &v.Attrs)
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

type healthStripData struct {
	cells        map[int64]int // 30-minute cell start (unix) -> worst state (0 up, 1 unknown, 2 degraded, 3 down)
	up, bad, all int
}

// ---- SNMP ve Buff Usage ----

type healthDeviceKeys struct {
	byName map[string]string // lower-case name/IP -> unit key
}

func (k healthDeviceKeys) lookup(parts ...string) string {
	for _, part := range parts {
		if key, ok := k.byName[strings.ToLower(strings.TrimSpace(part))]; ok && part != "" {
			return key
		}
	}
	return ""
}

func (gm *GuardiumManager) healthSNMP(ctx context.Context, keys healthDeviceKeys, withSpark bool) (map[string]*GuardiumHealthMetrics, error) {
	out := map[string]*GuardiumHealthMetrics{}
	// CPU, memory and network speed derive from the counter difference: they are absent in the first sample after a restart. For each measurement the latest sample that carries that measurement is taken
	// (the state and time are from the latest sample).
	latest := func(key string) string {
		return "argMaxIf(toNullable(JSONExtractFloat(metrics_json, '" + key + "')), collected_at, JSONHas(metrics_json, '" + key + "'))"
	}
	rows, err := gm.Repo.Conn.Query(ctx, `
		SELECT cm_ip, host, argMax(ip, collected_at), argMax(status, collected_at), max(collected_at),
			`+latest("cpu_used_percent")+`, `+latest("memory_used_percent")+`, `+latest("root_disk_used_percent")+`, `+latest("var_disk_used_percent")+`,
			`+latest("uptime_seconds")+`, `+latest("network_rx_bytes_per_second")+`, `+latest("network_tx_bytes_per_second")+`
		FROM guardium_snmp_health_history WHERE collected_at > now() - INTERVAL 1 DAY GROUP BY cm_ip, host`)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var cm, host, ip, status string
		var at time.Time
		var cpu, mem, root, varDisk, uptime, rx, tx *float64
		if err := rows.Scan(&cm, &host, &ip, &status, &at, &cpu, &mem, &root, &varDisk, &uptime, &rx, &tx); err != nil {
			return out, err
		}
		unit := keys.lookup(ip, host)
		if unit == "" {
			continue
		}
		clean := func(v *float64) *float64 {
			if v == nil {
				return nil
			}
			return fp(*v)
		}
		out[cm+"|"+unit] = &GuardiumHealthMetrics{Status: status, SampleAt: timePtr(at), CPU: clean(cpu), Memory: clean(mem), RootDisk: clean(root), VarDisk: clean(varDisk),
			UptimeSeconds: clean(uptime), RxBps: clean(rx), TxBps: clean(tx)}
	}
	if err := rows.Err(); err != nil || !withSpark {
		return out, err
	}
	spark, err := gm.Repo.Conn.Query(ctx, `
		SELECT cm_ip, host, argMax(ip, collected_at), toUnixTimestamp(toStartOfInterval(collected_at, INTERVAL 10 MINUTE)) AS bucket,
			avgIf(JSONExtractFloat(metrics_json, 'cpu_used_percent'), JSONHas(metrics_json, 'cpu_used_percent')),
			avgIf(JSONExtractFloat(metrics_json, 'memory_used_percent'), JSONHas(metrics_json, 'memory_used_percent')),
			maxIf(JSONExtractFloat(metrics_json, 'root_disk_used_percent'), JSONHas(metrics_json, 'root_disk_used_percent')),
			maxIf(JSONExtractFloat(metrics_json, 'var_disk_used_percent'), JSONHas(metrics_json, 'var_disk_used_percent')),
			avgIf(JSONExtractFloat(metrics_json, 'network_rx_bytes_per_second'), JSONHas(metrics_json, 'network_rx_bytes_per_second')),
			avgIf(JSONExtractFloat(metrics_json, 'network_tx_bytes_per_second'), JSONHas(metrics_json, 'network_tx_bytes_per_second'))
		FROM guardium_snmp_health_history WHERE collected_at > now() - INTERVAL 6 HOUR GROUP BY cm_ip, host, bucket ORDER BY bucket`)
	if err != nil {
		return out, err
	}
	defer spark.Close()
	series := map[string]map[int64][6]float64{}
	for spark.Next() {
		var cm, host, ip string
		var bucket uint32
		var vals [6]float64
		if err := spark.Scan(&cm, &host, &ip, &bucket, &vals[0], &vals[1], &vals[2], &vals[3], &vals[4], &vals[5]); err != nil {
			return out, err
		}
		unit := keys.lookup(ip, host)
		if unit == "" {
			continue
		}
		id := cm + "|" + unit
		if series[id] == nil {
			series[id] = map[int64][6]float64{}
		}
		series[id][int64(bucket)] = vals
	}
	names := [6]string{"cpu", "memory", "root_disk", "var_disk", "rx", "tx"}
	now := time.Now().UTC()
	for id, points := range series {
		m := out[id]
		if m == nil {
			continue
		}
		m.Spark = map[string][]*float64{}
		for i, name := range names {
			m.Spark[name] = sparkSeries(now, 10*60, guardiumHealthSparkPoints, func(bucket int64) *float64 {
				if vals, ok := points[bucket]; ok {
					return fp(vals[i])
				}
				return nil
			})
		}
	}
	return out, spark.Err()
}

func sparkSeries(now time.Time, bucketSeconds int64, points int, value func(bucket int64) *float64) []*float64 {
	out := make([]*float64, points)
	end := now.Unix() / bucketSeconds * bucketSeconds
	for i := 0; i < points; i++ {
		out[i] = value(end - int64(points-1-i)*bucketSeconds)
	}
	return out
}

func bufferField(fields map[string]string, name string) *float64 {
	raw := strings.TrimSpace(fields[name])
	if raw == "" {
		return nil
	}
	var v float64
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		return nil
	}
	return fp(v)
}

func (gm *GuardiumManager) healthBuffer(ctx context.Context, keys healthDeviceKeys, withSpark bool) (map[string]*GuardiumHealthBuffer, error) {
	out := map[string]*GuardiumHealthBuffer{}
	rows, err := gm.Repo.Conn.Query(ctx, `
		SELECT cm_ip, collector_host, argMax(fields_json, report_time), max(report_time)
		FROM guardium_buffer_usage_samples_tz WHERE report_time > now() - INTERVAL 1 DAY GROUP BY cm_ip, collector_host`)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var cm, host, fieldsJSON string
		var at time.Time
		if err := rows.Scan(&cm, &host, &fieldsJSON, &at); err != nil {
			return out, err
		}
		unit := keys.lookup(host)
		if unit == "" {
			continue
		}
		fields := map[string]string{}
		_ = json.Unmarshal([]byte(fieldsJSON), &fields)
		out[cm+"|"+unit] = &GuardiumHealthBuffer{SampleAt: timePtr(at), FreeBuffer: bufferField(fields, "Free Buffer Space"), AnalyzerQueue: bufferField(fields, "Analyzer Queue Length"),
			LoggerQueue: bufferField(fields, "Logger Queue Length"), AnalyzerDrops: bufferField(fields, "Analyzer Queue Drops"), PriorityDrops: bufferField(fields, "Priority Queue Drops"),
			SnifferCPU: bufferField(fields, "% CPU Sniffer")}
	}
	if err := rows.Err(); err != nil || !withSpark {
		return out, err
	}
	spark, err := gm.Repo.Conn.Query(ctx, `
		SELECT cm_ip, collector_host, toUnixTimestamp(toStartOfInterval(report_time, INTERVAL 10 MINUTE)) AS bucket,
			avg(toFloat64OrNull(JSONExtractString(fields_json, 'Free Buffer Space'))), max(toFloat64OrNull(JSONExtractString(fields_json, 'Analyzer Queue Length')))
		FROM guardium_buffer_usage_samples_tz WHERE report_time > now() - INTERVAL 6 HOUR GROUP BY cm_ip, collector_host, bucket ORDER BY bucket`)
	if err != nil {
		return out, err
	}
	defer spark.Close()
	series := map[string]map[int64][2]*float64{}
	for spark.Next() {
		var cm, host string
		var bucket uint32
		var free, queue *float64
		if err := spark.Scan(&cm, &host, &bucket, &free, &queue); err != nil {
			return out, err
		}
		unit := keys.lookup(host)
		if unit == "" {
			continue
		}
		id := cm + "|" + unit
		if series[id] == nil {
			series[id] = map[int64][2]*float64{}
		}
		series[id][int64(bucket)] = [2]*float64{free, queue}
	}
	now := time.Now().UTC()
	for id, points := range series {
		b := out[id]
		if b == nil {
			continue
		}
		b.Spark = map[string][]*float64{}
		for i, name := range []string{"free_buffer", "analyzer_queue"} {
			b.Spark[name] = sparkSeries(now, 10*60, guardiumHealthSparkPoints, func(bucket int64) *float64 {
				if vals, ok := points[bucket]; ok && vals[i] != nil {
					return fp(*vals[i])
				}
				return nil
			})
		}
	}
	return out, spark.Err()
}

// healthResourceFindings extracts from the SNMP and Buff Usage measurements those that exceed a threshold (the empty buffer is evaluated only in the collector role). Memory is deliberately absent: on Guardium devices memory use including cache
// is normally high.
func healthResourceFindings(role string, snmp *GuardiumHealthMetrics, buffer *GuardiumHealthBuffer, diskPercent, bufferFree float64) []GuardiumHealthFinding {
	var out []GuardiumHealthFinding
	disk := func(metric string, value *float64) {
		if value == nil || *value < diskPercent {
			return
		}
		severity := "high"
		if *value >= healthDiskCritPercent {
			severity = "critical"
		}
		out = append(out, GuardiumHealthFinding{Metric: metric, Value: *value, Threshold: diskPercent, Severity: severity})
	}
	if snmp != nil && snmp.Status == "up" {
		disk("root_disk", snmp.RootDisk)
		disk("var_disk", snmp.VarDisk)
	}
	// The sniffer buffer is meaningful only on a collector: Central Managers and application nodes have no sniffer, Buff Usage "empty buffer" shows 0.
	if role == healthRoleCollector && buffer != nil && buffer.FreeBuffer != nil && *buffer.FreeBuffer < bufferFree && buffer.SampleAt != nil && time.Since(*buffer.SampleAt) < 3*bufferUsageSampleInterval {
		severity := "high"
		if *buffer.FreeBuffer < healthBufferCritFree {
			severity = "critical"
		}
		out = append(out, GuardiumHealthFinding{Metric: "free_buffer", Value: *buffer.FreeBuffer, Threshold: bufferFree, Severity: severity})
	}
	return out
}

// ---- events, rounds, policy alarms ----

// healthRuns reads the latest round result per CM; if two rounds written at the same time, the one that failed is taken as the basis.
func (gm *GuardiumManager) healthRuns(ctx context.Context, names map[string]string) ([]GuardiumHealthRun, error) {
	rows, err := gm.Repo.Conn.Query(ctx, `
		SELECT cm_ip, max(ts), argMax(ok, (ts, 1 - ok)), argMax(error, (ts, 1 - ok)), argMax(duration_ms, (ts, 1 - ok)), maxIf(ts, ok = 1)
		FROM guardium_health_runs WHERE ts > now() - INTERVAL 7 DAY GROUP BY cm_ip`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	seen := map[string]bool{}
	var out []GuardiumHealthRun
	for rows.Next() {
		var run GuardiumHealthRun
		var at, success time.Time
		var ok uint8
		var duration uint32
		if err := rows.Scan(&run.CMIP, &at, &ok, &run.LastError, &duration, &success); err != nil {
			return nil, err
		}
		if _, configured := names[run.CMIP]; !configured {
			continue
		}
		seen[run.CMIP] = true
		run.Name = names[run.CMIP]
		run.LastRunAt, run.LastOK, run.LastSuccess, run.DurationMS, run.NextRunHint = timePtr(at), ok == 1, timePtr(success), int64(duration), int(guardiumHealthReportInterval/time.Minute)
		run.Stale = run.LastSuccess == nil || time.Since(*run.LastSuccess) > healthDataStaleMinutes*time.Minute
		out = append(out, run)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for cm, name := range names {
		if !seen[cm] {
			out = append(out, GuardiumHealthRun{CMIP: cm, Name: name, Stale: true, NextRunHint: int(guardiumHealthReportInterval / time.Minute)})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CMIP < out[j].CMIP })
	return out, nil
}

// ---- derleme ----

func healthSeverityRank(severity string) int {
	switch severity {
	case "critical":
		return 0
	case "high":
		return 1
	}
	return 2
}

func healthIssueSeverity(v healthStateView) string {
	switch {
	case v.Kind == healthKindUnit && v.State == healthStateDown:
		return "critical"
	case v.State == healthStateDown:
		return "high"
	}
	return "medium"
}

func healthAlertCheck(v healthStateView) string {
	switch v.Kind {
	case healthKindUnit:
		if v.Reason == reasonTLSUntrusted {
			return "unit_tls"
		}
		return "unit_down"
	case healthKindStap:
		return "agent_down"
	}
	return "gim_fault"
}

func formatFindingValue(f GuardiumHealthFinding) string {
	return strconv.FormatFloat(math.Round(f.Value*10)/10, 'f', -1, 64) + "%"
}

// ---- cache ----

type guardiumOverviewCache struct {
	mu   sync.Mutex
	at   time.Time
	data GuardiumHealthOverview
}

var healthOverviewCache guardiumOverviewCache

func (c *guardiumOverviewCache) clear() {
	c.mu.Lock()
	c.at = time.Time{}
	c.mu.Unlock()
}

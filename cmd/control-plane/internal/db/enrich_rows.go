// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package db

// Query-time filling (S5): the session and performance fields that are EMPTY in the rows of the report and the row inspector are filled from session events
// (db_session_events_v1) and statement metrics (statement_metrics_v1). The event row is not rewritten; the filled fields are written with their kinds to the row's
// hidden "_qs_field_origin" key (the UI shows a "derived" badge):
//
//	session:session_start,session_end,...   from session open/close events
//	session_idle:session_end              no close arrived, idle 8 h -> last activity (estimated close)
//	metric:response_time,...                PostgreSQL duration row / slow operation log
//
// Filling is always optional: if the table does not exist or the query fails the rows return as they are.

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/qubesight/control-plane/internal/sqlkey"
)

// FieldOriginRowKey: the hidden derivation key in the row (the same name as api/guardium_session_fields.go; UI lib/fieldOrigin.ts).
const FieldOriginRowKey = "_qs_field_origin"

// EnrichInputs: the keys from which the session key will be read from the row (report column labels or column names).
type EnrichInputs struct {
	Source, ServerHostname, ServerIP, SessionID, Timestamp, SQL string
}

// Enrichable fields (logical name -> key in the row; not filled if it is not in the row).
var sessionFields = []string{"session_start", "session_end", "client_hostname", "source_program", "os_user", "db_name", "login_succeeded"}
var metricFields = []string{"response_time", "returned_data_count", "records_affected"}

// EnrichableColumns: if one of these columns is in the report selection, filling is done.
var EnrichableColumns = func() map[string]bool {
	m := map[string]bool{}
	for _, f := range append(append([]string{}, sessionFields...), metricFields...) {
		m[f] = true
	}
	return m
}()

// metricMatchWindow: the largest time difference between a statement metric and the SQL event (the duration row is written when the statement ends).
const metricMatchWindow = 5 * time.Second

func rowString(row map[string]interface{}, key string) string {
	if key == "" {
		return ""
	}
	v, ok := row[key]
	if !ok || v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return x
	case *string:
		if x == nil {
			return ""
		}
		return *x
	case time.Time:
		return FormatWall(x)
	default:
		return fmt.Sprint(x)
	}
}

func emptyCell(v interface{}) bool {
	if v == nil {
		return true
	}
	s := strings.TrimSpace(fmt.Sprint(v))
	return s == "" || s == "—" || s == "<nil>"
}

// addOrigin adds "kind:field" to the row's derivation key ("a:x;b:y" form, parsed by the UI).
func addOrigin(row map[string]interface{}, kind string, fields []string) {
	if len(fields) == 0 {
		return
	}
	existing, _ := row[FieldOriginRowKey].(string)
	segs := map[string][]string{}
	var order []string
	for _, seg := range strings.Split(existing, ";") {
		k, list, ok := strings.Cut(seg, ":")
		if !ok || k == "" {
			continue
		}
		if _, seen := segs[k]; !seen {
			order = append(order, k)
		}
		segs[k] = append(segs[k], strings.Split(list, ",")...)
	}
	if _, seen := segs[kind]; !seen {
		order = append(order, kind)
	}
	segs[kind] = append(segs[kind], fields...)
	var parts []string
	for _, k := range order {
		uniq := map[string]bool{}
		var fs []string
		for _, f := range segs[k] {
			if f = strings.TrimSpace(f); f != "" && !uniq[f] {
				uniq[f] = true
				fs = append(fs, f)
			}
		}
		sort.Strings(fs)
		parts = append(parts, k+":"+strings.Join(fs, ","))
	}
	row[FieldOriginRowKey] = strings.Join(parts, ";")
}

// EnrichRows fills the empty session/performance fields in the rows. out: logical field -> row key (only the displayed columns).
func EnrichRows(ctx context.Context, conn driver.Conn, rows []map[string]interface{}, in EnrichInputs, out map[string]string, now time.Time) {
	if conn == nil || len(rows) == 0 || len(out) == 0 {
		return
	}
	needSession, needMetric := false, false
	for _, f := range sessionFields {
		if out[f] != "" {
			needSession = true
		}
	}
	for _, f := range metricFields {
		if out[f] != "" {
			needMetric = true
		}
	}
	keys := make([]SessionKey, len(rows))
	for i, row := range rows {
		at, _ := ParseWall(rowString(row, in.Timestamp))
		keys[i] = SessionKey{Source: rowString(row, in.Source), ServerHostname: rowString(row, in.ServerHostname), ServerIP: rowString(row, in.ServerIP),
			SessionID: rowString(row, in.SessionID), At: at}
	}
	if needSession {
		// Only rows with at least one empty target field are searched.
		var idx []int
		var sub []SessionKey
		for i, row := range rows {
			for _, f := range sessionFields {
				if k := out[f]; k != "" && emptyCell(row[k]) {
					idx, sub = append(idx, i), append(sub, keys[i])
					break
				}
			}
		}
		if len(sub) > 0 {
			got := SessionsForKeys(ctx, conn, sub, now)
			for j, info := range got {
				row := rows[idx[j]]
				var filled, idle []string
				set := func(field, val string) {
					k := out[field]
					if k == "" || val == "" || !emptyCell(row[k]) {
						return
					}
					row[k] = val
					filled = append(filled, field)
				}
				set("session_start", FormatWall(info.Start))
				if !info.End.IsZero() {
					if info.CloseReason == "inferred_idle" {
						if k := out["session_end"]; k != "" && emptyCell(row[k]) {
							row[k] = FormatWall(info.End)
							idle = append(idle, "session_end")
						}
					} else {
						set("session_end", FormatWall(info.End))
					}
				}
				set("client_hostname", info.ClientHostname)
				set("source_program", info.SourceProgram)
				set("os_user", info.OsUser)
				set("db_name", info.DbName)
				set("login_succeeded", info.LoginSucceeded)
				addOrigin(row, "session", filled)
				addOrigin(row, "session_idle", idle)
			}
		}
	}
	if needMetric {
		enrichMetrics(ctx, conn, rows, keys, in, out)
	}
}

type metricRow struct {
	server, serverIP, session, hash, phase string
	at                                     time.Time
	dur                                    float64
	ret, aff                               int64
	used                                   bool
}

func enrichMetrics(ctx context.Context, conn driver.Conn, rows []map[string]interface{}, keys []SessionKey, in EnrichInputs, out map[string]string) {
	ids := map[string]bool{}
	var minAt, maxAt time.Time
	var targets []int
	for i, row := range rows {
		need := false
		for _, f := range metricFields {
			if k := out[f]; k != "" && emptyCell(row[k]) {
				need = true
			}
		}
		if !need || keys[i].SessionID == "" || keys[i].At.IsZero() {
			continue
		}
		targets = append(targets, i)
		ids[keys[i].SessionID] = true
		if minAt.IsZero() || keys[i].At.Before(minAt) {
			minAt = keys[i].At
		}
		if keys[i].At.After(maxAt) {
			maxAt = keys[i].At
		}
		if len(ids) >= maxSessionLookupIDs {
			break
		}
	}
	if len(targets) == 0 {
		return
	}
	list := make([]string, 0, len(ids))
	for id := range ids {
		list = append(list, id)
	}
	q, err := conn.Query(ctx, `SELECT server_hostname, server_ip, session_id, query_hash, plan_summary, toString(event_time), duration_ms, rows_returned, rows_affected
		FROM `+StatementMetricsTable+` FINAL
		WHERE session_id IN (?) AND event_time >= toDateTime64(?, 3) AND event_time <= toDateTime64(?, 3)`,
		list, FormatWall(minAt.Add(-metricMatchWindow)), FormatWall(maxAt.Add(time.Hour)))
	if err != nil {
		return
	}
	var ms []*metricRow
	for q.Next() {
		m := &metricRow{}
		var at string
		if err := q.Scan(&m.server, &m.serverIP, &m.session, &m.hash, &m.phase, &at, &m.dur, &m.ret, &m.aff); err != nil {
			q.Close()
			return
		}
		m.at, _ = ParseWall(at)
		ms = append(ms, m)
	}
	q.Close()
	sort.Slice(ms, func(i, j int) bool { return ms[i].at.Before(ms[j].at) })
	for _, i := range targets {
		k := keys[i]
		row := rows[i]
		h := sqlkey.Hash(rowString(row, in.SQL))
		var best *metricRow
		for _, m := range ms {
			if m.used || m.session != k.SessionID || !sameServer(m.server, m.serverIP, k.ServerHostname, k.ServerIP) {
				continue
			}
			// The metric is written when the statement ends: at most the margin before the event, then duration + margin after.
			lo := k.At.Add(-metricMatchWindow)
			hi := k.At.Add(time.Duration(m.dur*float64(time.Millisecond)) + metricMatchWindow)
			if m.at.Before(lo) || m.at.After(hi) {
				continue
			}
			if m.hash != "" && h != "" {
				if m.hash == h {
					best = m
					break
				}
				continue
			}
			// A duration row without text (log_duration): the first unmatched metric after the event.
			if m.hash == "" && best == nil && !m.at.Before(k.At.Add(-time.Second)) {
				best = m
			}
		}
		if best == nil {
			continue
		}
		best.used = true
		var filled []string
		set := func(field, val string) {
			kk := out[field]
			if kk == "" || val == "" || !emptyCell(row[kk]) {
				return
			}
			row[kk] = val
			filled = append(filled, field)
		}
		if best.dur >= 0 {
			set("response_time", strconv.FormatFloat(best.dur, 'f', -1, 64))
		}
		if best.ret >= 0 {
			set("returned_data_count", strconv.FormatInt(best.ret, 10))
		}
		if best.aff >= 0 {
			set("records_affected", strconv.FormatInt(best.aff, 10))
		}
		addOrigin(row, "metric", filled)
	}
}

func sameServer(mHost, mIP, host, ip string) bool {
	if mHost != "" && host != "" {
		return strings.EqualFold(mHost, host)
	}
	if mIP != "" && ip != "" {
		return mIP == ip
	}
	return true // if there is no server information, the session ID + time is enough
}

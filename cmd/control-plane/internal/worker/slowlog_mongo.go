// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

// MongoDB slow operations (S4): "Slow query" lines with msg = "Slow query" in the mongod diagnostic log (JSON, 4.4+). Even with the profiler off,
// operations above slowOpThresholdMs (default 100 ms) are written. Filebeat reads mongod.log separately from the audit file.
//
//	{"t":{"$date":"2026-11-17T10:00:00.123+00:00"},"s":"I","c":"COMMAND","id":51803,"ctx":"conn123","msg":"Slow query",
//	 "attr":{"type":"command","ns":"sales.orders","appName":"app1","command":{"find":"orders",...},"planSummary":"COLLSCAN",
//	 "keysExamined":0,"docsExamined":5000,"nreturned":12,"durationMillis":150,"remote":"10.0.0.9:51234"}}
//
// Marked as a measurement; not written to the event table.

import (
	"encoding/json"
	"net"
	"strconv"
	"strings"
)

type mongoSlowLine struct {
	T    json.RawMessage `json:"t"`
	Ctx  string          `json:"ctx"`
	Msg  string          `json:"msg"`
	Attr struct {
		Type           string          `json:"type"`
		NS             string          `json:"ns"`
		AppName        string          `json:"appName"`
		Command        json.RawMessage `json:"command"`
		PlanSummary    string          `json:"planSummary"`
		KeysExamined   *int64          `json:"keysExamined"`
		DocsExamined   *int64          `json:"docsExamined"`
		NReturned      *int64          `json:"nreturned"`
		NModified      *int64          `json:"nModified"`
		NDeleted       *int64          `json:"ndeleted"`
		NInserted      *int64          `json:"ninserted"`
		DurationMillis *float64        `json:"durationMillis"`
		Remote         string          `json:"remote"`
	} `json:"attr"`
}

// isMongoSlowQuery: cheaply checks whether the message is a mongod "Slow query" line.
func isMongoSlowQuery(sniff map[string]json.RawMessage) bool {
	var msg string
	if raw, ok := sniff["msg"]; ok && json.Unmarshal(raw, &msg) == nil && msg == "Slow query" {
		_, hasAttr := sniff["attr"]
		return hasAttr
	}
	return false
}

// mapMongoSlow writes the line into raw as a measurement.
func mapMongoSlow(line, host string, raw *RawLog) bool {
	var ev mongoSlowLine
	if err := json.Unmarshal([]byte(line), &ev); err != nil || ev.Msg != "Slow query" || ev.Attr.DurationMillis == nil {
		return false
	}
	m := newMetric(MetricMongoSlow)
	m.DurationMs = *ev.Attr.DurationMillis
	if ev.Attr.NReturned != nil {
		m.RowsReturned = *ev.Attr.NReturned
	}
	if ev.Attr.DocsExamined != nil {
		m.RowsExamined = *ev.Attr.DocsExamined
	}
	if ev.Attr.KeysExamined != nil {
		m.KeysExamined = *ev.Attr.KeysExamined
	}
	var affected int64 = -1
	for _, p := range []*int64{ev.Attr.NModified, ev.Attr.NDeleted, ev.Attr.NInserted} {
		if p != nil {
			if affected < 0 {
				affected = 0
			}
			affected += *p
		}
	}
	m.RowsAffected = affected
	m.PlanSummary = truncateStr(ev.Attr.PlanSummary, 256)
	if len(ev.Attr.Command) > 0 {
		m.SQLText = truncateStr(stripMongoCommandNoise(ev.Attr.Command), 16*1024)
	}
	if t, ok := parseMongoTimestamp(ev.T); ok {
		raw.SqlTimestamp = t.UTC().Format("2006-01-02 15:04:05.000")
	}
	raw.SessionId = strings.TrimPrefix(ev.Ctx, "conn")
	if h, p, err := net.SplitHostPort(ev.Attr.Remote); err == nil {
		raw.ClientIp, raw.ClientPort = h, p
	}
	if db, coll, ok := strings.Cut(ev.Attr.NS, "."); ok {
		raw.DbName, raw.Objects = db, coll
	} else {
		raw.DbName = ev.Attr.NS
	}
	raw.SourceProgram = ev.Attr.AppName
	raw.ServerHostname = host
	raw.ServerType, raw.DbProtocol = "MONGODB", "mongodb"
	raw.metric = m
	raw.RequestType, raw.QueryCategory, raw.Verb = "STATEMENT_METRIC", "METRIC", "SLOW_QUERY"
	raw.ResponseTime = strconv.FormatFloat(m.DurationMs, 'f', -1, 64)
	return true
}

// mongoCommandNoise: fields of the command that do not define the statement and change in every client session/request (session ID, cluster time, signature...).
// If these entered the pattern key the same query would become a separate group in every session and make noise on the screen.
var mongoCommandNoise = map[string]bool{
	"lsid": true, "$clusterTime": true, "$db": true, "txnNumber": true, "$readPreference": true, "$client": true,
	"$configTime": true, "$topologyTime": true, "signature": true, "$audit": true, "apiVersion": true,
	"apiStrict": true, "apiDeprecationErrors": true, "maxTimeMS": true,
}

// stripMongoCommandNoise: removes those in mongoCommandNoise from the top-level keys of the command JSON; the order (command name first) is preserved.
// If it cannot be parsed the command is returned as is.
func stripMongoCommandNoise(cmd json.RawMessage) string {
	dec := json.NewDecoder(strings.NewReader(string(cmd)))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return string(cmd)
	}
	var b strings.Builder
	b.WriteByte('{')
	n := 0
	for dec.More() {
		kt, err := dec.Token()
		key, ok := kt.(string)
		if err != nil || !ok {
			return string(cmd)
		}
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return string(cmd)
		}
		if mongoCommandNoise[key] {
			continue
		}
		if n > 0 {
			b.WriteByte(',')
		}
		kb, _ := json.Marshal(key)
		b.Write(kb)
		b.WriteByte(':')
		b.Write(val)
		n++
	}
	b.WriteByte('}')
	return b.String()
}

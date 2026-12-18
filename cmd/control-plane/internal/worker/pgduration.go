// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

// PostgreSQL duration lines (S3): the output of log_duration and log_min_duration_statement. Until now they were dropped as server lines (pgServerSkip).
//
//	"duration: 12.345 ms"                                      (log_duration: no text; belongs to the previous statement of the same session)
//	"duration: 12.345 ms  statement: SELECT ..."               (log_min_duration_statement, simple protocol)
//	"duration: 0.420 ms  execute <unnamed>: SELECT ..."        (extended protocol; the parse/bind stages can also be separate lines)
//
// The line is marked as a measurement (RawLog.metric); it is not written to the event table. Attached at query time (S5): the same server + session + time window
// + (if any) the SQL key.

import (
	"regexp"
	"strings"
)

var pgDurationMsg = regexp.MustCompile(`(?s)^duration: ([0-9]{1,12}(?:\.[0-9]{1,6})?) ms(?:\s+(statement|execute|parse|bind)(?: [^:]{0,128})?:\s?(.*))?$`)

// pgDurationMetric marks raw as a measurement if the body is a duration line.
func pgDurationMetric(raw *RawLog, body string) bool {
	m := pgDurationMsg.FindStringSubmatch(strings.TrimRight(body, "\r\n"))
	if m == nil {
		return false
	}
	mt := newMetric(MetricPGDuration)
	mt.DurationMs = parseFloatField(m[1])
	if mt.DurationMs < 0 {
		return false
	}
	phase := m[2]
	if phase == "" {
		phase = "duration_only"
	}
	mt.PlanSummary = phase
	mt.SQLText = strings.TrimSpace(m[3])
	raw.metric = mt
	raw.RequestType, raw.QueryCategory, raw.Verb = "STATEMENT_METRIC", "METRIC", "DURATION"
	raw.ResponseTime = m[1]
	return true
}

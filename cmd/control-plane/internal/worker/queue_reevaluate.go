// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"encoding/json"
	"regexp"
	"strings"
	"sync"

	"github.com/segmentio/kafka-go"
)

// "Re-check the Unrecognised queue with the built-in parsers" (2.0.116): the control plane asks what the CURRENT built-in recognisers would do with a queued
// line before it re-sends it (through the stable-id reprocess path), so lines that are still unrecognised are never churned and the result can be reported
// exactly: parsed / dropped under a built-in id / skipped / still unrecognised.

// QueueVerdict kinds.
const (
	QueueVerdictEvent        = "event"
	QueueVerdictDrop         = "drop"
	QueueVerdictUnrecognised = "unrecognised"
	QueueVerdictSkipped      = "skipped"
)

// QueueVerdict: what the built-in parsers do with a queued line. DropID is set for QueueVerdictDrop; Reason for QueueVerdictSkipped.
type QueueVerdict struct {
	Kind   string
	DropID string
	Reason string
}

var classifyMu sync.Mutex

// ClassifyQueuedLine runs the same dispatch a live syslog line takes (appendDecoded: PostgreSQL, HANA, MySQL family, Oracle, drop ids, host system noise;
// the user's taught rules are NOT consulted here: they run in Vector and the re-send passes through them). source is the queue row's source
// ("syslog", "syslog:<peer>", "filebeat:<host>"); other sources are skipped. A Filebeat row is evaluated only when the line itself carries its time zone.
func ClassifyQueuedLine(source, line string) QueueVerdict {
	peer := ""
	switch {
	case source == "syslog":
	case strings.HasPrefix(source, "syslog:"):
		peer = strings.TrimPrefix(source, "syslog:")
	case strings.HasPrefix(source, "filebeat:"):
		if !queuedLineCarriesZone(line) {
			return QueueVerdict{Kind: QueueVerdictSkipped, Reason: "file line without a time zone in the record (the shipper's zone is not known here)"}
		}
	default:
		return QueueVerdict{Kind: QueueVerdictSkipped, Reason: "source is not syslog or Filebeat"}
	}
	if strings.TrimSpace(line) == "" {
		return QueueVerdict{Kind: QueueVerdictUnrecognised}
	}
	b, _ := json.Marshal(map[string]any{"host": peer, "peer": peer, "is_parsed": false, "db_user": "unknown", "raw_payload": line})
	classifyMu.Lock()
	defer classifyMu.Unlock()
	dropMu.Lock()
	dropCapture = []string{}
	dropMu.Unlock()
	w := &IngestionWorker{filebeatEnabled: true}
	batch := w.appendDecoded(nil, kafka.Message{Topic: "qs-reevaluate", Value: b})
	dropMu.Lock()
	ids := dropCapture
	dropCapture = nil
	dropMu.Unlock()
	if len(batch) != 1 {
		return QueueVerdict{Kind: QueueVerdictUnrecognised}
	}
	r := batch[0]
	switch {
	case r.Ignored && len(ids) == 1:
		return QueueVerdict{Kind: QueueVerdictDrop, DropID: ids[0]}
	case r.Ignored:
		return QueueVerdict{Kind: QueueVerdictUnrecognised}
	case r.IsParsed:
		return QueueVerdict{Kind: QueueVerdictEvent}
	}
	return QueueVerdict{Kind: QueueVerdictUnrecognised}
}

var (
	zoneHeader5424 = regexp.MustCompile(`^<\d{1,3}>[1-9]\d? \d{4}-\d\d-\d\dT[\d:.]+(?:Z|[+-]\d\d:\d\d) `)
	zonePgStamp    = regexp.MustCompile(`^\d{4}-\d\d-\d\d \d\d:\d\d:\d\d(?:\.\d+)? (?:UTC|GMT|[+-]\d\d(?:\d\d)?|([A-Z]{3,4}))[ :\[]`)
	zonePercona    = regexp.MustCompile(`^\{"audit_record":.*"timestamp":"\d{4}-\d\d-\d\d[T ]\d\d:\d\d:\d\dZ"`)
)

// queuedLineCarriesZone: the line states its own zone (RFC 5424 header with an offset, a PostgreSQL stamp with UTC / an offset / a known abbreviation,
// a Percona audit_record with "Z"). Never guessed.
func queuedLineCarriesZone(line string) bool {
	l := strings.TrimSpace(line)
	if zoneHeader5424.MatchString(l) || zonePercona.MatchString(l) {
		return true
	}
	if m := zonePgStamp.FindStringSubmatch(l); m != nil {
		if m[1] == "" {
			return true
		}
		_, known := pgZoneAbbrev[m[1]]
		return known
	}
	return false
}

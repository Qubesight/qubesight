// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"bytes"
	"encoding/json"
	"sync/atomic"
	"time"

	"github.com/qubesight/control-plane/internal/ingestallow"
)

// Ingest source counters (ingestallow; PostgreSQL ingest_source_seen): the TCP peer of every event coming from Vector (an accepted syslog source) and the summary records of the sources
// Vector's allow list rejected. The SNMP listener writes its own decisions directly to the same counter.

var sourceSeen atomic.Pointer[ingestallow.SeenRecorder]

// SetSourceSeenRecorder connects the ingest source counter (nil = not counted).
func SetSourceSeenRecorder(r *ingestallow.SeenRecorder) { sourceSeen.Store(r) }

// peerString is a string that stays empty without breaking decoding if a non-text value arrives in the JSON.
type peerString string

func (s *peerString) UnmarshalJSON(b []byte) error {
	var v string
	if json.Unmarshal(b, &v) == nil {
		*s = peerString(v)
	}
	return nil
}

// sourceStat is the summary record written by Vector's rejected_summary transform (vector.yaml.tmpl).
type sourceStat struct {
	Stat      string `json:"qs_source_stat"`
	Transport string `json:"transport"`
	SourceIP  string `json:"source_ip"`
	Count     int64  `json:"count"`
	FirstMs   int64  `json:"first_ms"`
	LastMs    int64  `json:"last_ms"`
}

var sourceStatKey = []byte(`"qs_source_stat"`)

// decodeSourceStat says whether the message is an allow-list summary record. The key is a top-level field set up only by Vector itself:
// the same string in the event text appears escaped inside the JSON (\"qs_source_stat\") and does not match here; even if it matched, since the record carries no event field it would
// appear only in the counter.
func decodeSourceStat(b []byte) (sourceStat, bool) {
	if !bytes.Contains(b, sourceStatKey) {
		return sourceStat{}, false
	}
	var st sourceStat
	if json.Unmarshal(b, &st) != nil || st.Stat != "rejected" {
		return sourceStat{}, false
	}
	if st.Transport == "" {
		st.Transport = ingestallow.TransportSyslog
	}
	if st.Count <= 0 {
		st.Count = 1
	}
	return st, true
}

func recordRejectedSource(st sourceStat) {
	r := sourceSeen.Load()
	if r == nil {
		return
	}
	var first, last time.Time
	if st.FirstMs > 0 {
		first = time.UnixMilli(st.FirstMs)
	}
	if st.LastMs > 0 {
		last = time.UnixMilli(st.LastMs)
	}
	r.Reject(st.Transport, st.SourceIP, st.Count, first, last)
}

// recordAcceptedPeer counts the TCP peer of an event coming from Vector as an accepted syslog source. QubeSight's internal transport (SNMP listener,
// reprocessing; qs_via=internal) is not counted: its peer is the container address, the listener counts the SNMP source itself.
func recordAcceptedPeer(raw *RawLog) {
	r := sourceSeen.Load()
	if r == nil || raw.Peer == "" || raw.Via == "internal" {
		return
	}
	r.Accept(ingestallow.TransportSyslog, string(raw.Peer), 1, time.Now())
}

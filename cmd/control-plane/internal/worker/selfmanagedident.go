// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/segmentio/kafka-go"
)

// Event identity (2.0.114, V1): the event identity (log_id) derives from content and SourceRecordID. Lines of engines on their own server carried no source record
// identity; so legitimately identical lines (3 identical SELECTs in the same second, the 4 pgaudit lines a DROP TABLE writes, 5 identical SQL
// errors) collapsed into a single event (silent loss). The identity now comes from:
//   - Filebeat: host + file path + file identity (fingerprint / inode) + log.offset (Winlogbeat: channel + record_id). Resending the same line gets the same
//     identity, two identical lines at different positions get two separate identities.
//   - syslog: the line identity Vector gives the line (vl:<uuid>; 2.0.106, stays the same across Vector's disk buffer and Kafka redelivery); if absent the position of the Kafka
//     record (topic/partition/offset). If the sender sends the same line twice it becomes two events: a duplicate record is accepted, a loss is not.
//   - export job rows: the engine's own row keys (stableRowID); an overlapping resend by the job stays a single event.

// stableRowID: a stable identity with a prefix, built from parts.
func stableRowID(prefix string, parts ...string) string {
	h := sha256.Sum256([]byte(strings.Join(parts, "\x1f")))
	return prefix + ":" + hex.EncodeToString(h[:16])
}

// syslogLineID: the identity of a line recognised on the syslog path (the Vector line identity, otherwise the Kafka position).
func syslogLineID(raw RawLog, m kafka.Message) string {
	if id := strings.TrimSpace(raw.SequenceOrOffset); id != "" {
		return id
	}
	return fmt.Sprintf("k:%s/%d/%d", m.Topic, m.Partition, m.Offset)
}

// isSelfManagedEvent: was this event produced by the parsers of engines on their own server (excluding cloud and MongoDB/Couchbase).
func isSelfManagedEvent(r RawLog) bool {
	if !r.IsParsed || r.Ignored || r.metric != nil {
		return false
	}
	switch r.Vendor {
	case "PostgreSQL", "MariaDB", "Percona", "MySQL", "ClickHouse", "Oracle":
		return true
	case "SAP":
		return r.ServerType == "HANA"
	case "Microsoft":
		return r.Product == "SQL Server"
	}
	return false
}

// filebeatPositionID: the source position of the Filebeat/Winlogbeat envelope; "" if there is no position (the identity derives from content, as before).
func filebeatPositionID(env filebeatEnvelope) string {
	host := ""
	switch {
	case env.Host != nil && env.Host.Name != "":
		host = env.Host.Name
	case env.Host != nil && env.Host.Hostname != "":
		host = env.Host.Hostname
	case env.Agent != nil:
		host = env.Agent.Name
	}
	if len(env.Winlog) > 0 {
		var wl struct {
			Channel  string      `json:"channel"`
			RecordID json.Number `json:"record_id"`
		}
		if json.Unmarshal(env.Winlog, &wl) == nil && wl.RecordID != "" {
			return stableRowID("wl", host, wl.Channel, wl.RecordID.String())
		}
	}
	if env.Log == nil || env.Log.Offset == "" {
		return ""
	}
	path, fp, inode, dev := "", "", "", ""
	if f := env.Log.File; f != nil {
		path, fp, inode, dev = f.Path, f.Fingerprint, string(f.Inode), string(f.DeviceID)
	}
	if path == "" && fp == "" && inode == "" {
		return ""
	}
	return stableRowID("fb", host, path, fp, dev, inode, env.Log.Offset.String())
}
